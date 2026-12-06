package balancer

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"time"
)

// Target maps a Kubernetes Service to the Pool that balances over its ready endpoints.
type Target struct {
	Pool      *Pool
	Namespace string
	Service   string
	PortName  string // Service port name whose target port the endpoints listen on
}

// EndpointSlices polls the Kubernetes API for the ready endpoints of each target.
//
// Polling once a second with plain HTTP instead of a client-go informer: two Services,
// read-only RBAC on one namespace, no 10 MB dependency. DNS was not an option: the
// cluster DNS caches records (30 s in kind's CoreDNS), hiding new replicas for that long.
// At larger scale a watch/informer is the right tool.
type EndpointSlices struct {
	Targets  []Target
	Interval time.Duration
	OnError  func(target Target, err error) // called on each failed poll; endpoints are kept

	base      string
	tokenPath string
	client    *http.Client
}

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

// InCluster configures the source from the pod's service account.
func InCluster(targets []Target, interval time.Duration) (*EndpointSlices, error) {
	ca, err := os.ReadFile(saDir + "/ca.crt")
	if err != nil {
		return nil, fmt.Errorf("endpoint discovery needs a service account token (automountServiceAccountToken): %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("bad CA in %s/ca.crt", saDir)
	}
	host, port := os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT")
	if host == "" {
		host, port = "kubernetes.default.svc", "443"
	}
	return &EndpointSlices{
		Targets: targets, Interval: interval,
		base:      "https://" + net.JoinHostPort(host, port),
		tokenPath: saDir + "/token",
		client: &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}},
	}, nil
}

// Run polls until ctx ends. The first poll happens immediately.
func (s *EndpointSlices) Run(ctx context.Context) {
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	for {
		for _, tg := range s.Targets {
			addrs, err := s.poll(ctx, tg)
			if err != nil {
				if s.OnError != nil && ctx.Err() == nil {
					s.OnError(tg, err)
				}
				continue // keep the last known endpoints: an API blip must not empty a pool
			}
			tg.Pool.SetEndpoints(addrs)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type sliceList struct {
	Items []struct {
		Ports []struct {
			Name *string `json:"name"`
			Port *int32  `json:"port"`
		} `json:"ports"`
		Endpoints []struct {
			Addresses  []string `json:"addresses"`
			Conditions struct {
				Ready *bool `json:"ready"`
			} `json:"conditions"`
		} `json:"endpoints"`
	} `json:"items"`
}

func (s *EndpointSlices) poll(ctx context.Context, tg Target) ([]string, error) {
	token, err := os.ReadFile(s.tokenPath) // re-read: projected tokens rotate
	if err != nil {
		return nil, err
	}
	u := fmt.Sprintf("%s/apis/discovery.k8s.io/v1/namespaces/%s/endpointslices?labelSelector=%s",
		s.base, tg.Namespace, url.QueryEscape("kubernetes.io/service-name="+tg.Service))
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+string(token))
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("list endpointslices %s/%s: HTTP %d", tg.Namespace, tg.Service, resp.StatusCode)
	}
	var list sliceList
	if err := json.NewDecoder(resp.Body).Decode(&list); err != nil {
		return nil, err
	}
	return ReadyAddrs(list, tg.PortName), nil
}

// ReadyAddrs extracts "ip:port" of ready endpoints for the named port.
func ReadyAddrs(list sliceList, portName string) []string {
	var out []string
	for _, it := range list.Items {
		var port int32
		for _, p := range it.Ports {
			if p.Port != nil && (len(it.Ports) == 1 || (p.Name != nil && *p.Name == portName)) {
				port = *p.Port
			}
		}
		if port == 0 {
			continue
		}
		for _, ep := range it.Endpoints {
			if ep.Conditions.Ready != nil && !*ep.Conditions.Ready {
				continue // nil means ready (API semantics)
			}
			for _, a := range ep.Addresses {
				out = append(out, net.JoinHostPort(a, strconv.Itoa(int(port))))
			}
		}
	}
	sort.Strings(out)
	return out
}

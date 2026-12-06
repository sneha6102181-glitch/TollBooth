# Runbook: a NetworkPolicy blocks traffic it should allow

Policies: `deploy/apps/{serving,gateway,data}/networkpolicy.yaml`. Design:
[ADR-0007](../adr/0007-gitops-and-supply-chain.md).

## What is allowed
Each of `serving`, `gateway` and `data` denies all ingress and egress, then allows:
- **serving:** model servers accept the gateway and Prometheus on `http`; no egress.
- **data:** Postgres and Valkey accept only the gateway; no egress.
- **gateway:** the API on :8080 from anywhere, metrics from Prometheus; out only to DNS,
  Postgres, Valkey, the model servers, Tempo and the API server (:6443, EndpointSlice discovery).

Platform namespaces (monitoring, keda, argocd, ...) have no policies.

## Symptoms
Timeouts, not refusals: a dropped packet looks like a dead service. Typical:
gateway `connect: connection timed out` to Postgres/Valkey/a pool, a Prometheus target
`down` with `context deadline exceeded`, `TollboothEndpointDiscoveryFailing` (API server egress).

## Check
```bash
make netpol-check          # probes 17 flows from inside the real pods; expected 17/17
kubectl get networkpolicy -A
```
A failing probe names the flow. A new flow (a new app, a new port, a scrape from a new
namespace) needs an allow rule in **both** the sender's egress and the receiver's ingress
policy, because both namespaces default-deny.

Add the rule in git and push; Argo CD applies it. A policy deleted or edited with `kubectl`
is put back by self-heal (measured: 1 s), so a quick "delete the policy to test" only works
after `make dev-pause APP=<app>`.

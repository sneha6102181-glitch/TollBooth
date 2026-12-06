# ADR-0003: Autoscale model pools on in-flight requests; scale batch to zero; balance in the gateway

Status: accepted (phase 4). All numbers below were measured on the reference laptop
(Ryzen 7 7700X, 8 cores / 16 threads; Docker VM 12 CPU / 9 GB) with k6 (`loadtest/chat.js`).

## Context
Phase 3 showed 81-93% of model-serving cost was idle capacity: both pools ran fixed
replicas around the clock. Interactive chat needs headroom at peak; batch work is bursty
and can tolerate a short cold start.

## Decision

### 1. Signal: in-flight requests per pool, measured at the gateway
`tollbooth_upstream_inflight_requests{pool}` counts requests being served by, queued for, or
waiting on a pool. Scraped every 5 s.
- **Not CPU.** A llama.cpp replica with 2 slots sits at its CPU limit whether 2 or 20
  requests are waiting. CPU can't tell "busy" from "overloaded".
- **Not llama.cpp's own queue** (`llamacpp:requests_deferred`). It disappears with the pods,
  so it can't wake a pool from zero, and with gateway-side balancing (below) the queue lives
  in the gateway anyway.
- **Target = slots per replica** (`LLAMA_ARG_PARALLEL`: chat 2, batch 1). Chat uses the
  1-minute average: by Little's law average concurrency = arrival rate × time in system, so
  replicas = ⌈avg concurrency / slots⌉. Batch uses the 1-minute *max*: one waiting request
  must wake it.

### 2. KEDA, bounded by the namespace quota
Chat 1-3 replicas (never cold: interactive), batch 0-1. 3×chat + 1×batch = 9 CPU / 5 GiB,
inside the `serving` ResourceQuota (10 CPU / 7 GiB). Scale up immediately (≤2 pods/15 s).
Scale down after a 2-min stabilisation window, then 1 pod/min (measured: 3→2 at 123 s,
2→1 at 185 s after load stopped). Batch goes to zero after 180 s idle (demo value; see
cost below). Fallbacks if Prometheus is unreachable: chat 2, batch 1.

KEDA rather than a plain HPA: the HPA can't scale to zero, and would need a Prometheus
adapter anyway. KEDA costs 88 MiB (operator + metrics server; admission webhook disabled).

### 3. Scale from zero: the gateway holds the request
With no ready replica, the request waits in the gateway (counting as in-flight, the very
signal KEDA reacts to) until a replica is ready or `UPSTREAM_TIMEOUT` (180 s). The response
carries `X-Tollbooth-Upstream-Wait`. Retries only happen when the request provably never
reached a model server (dial failure, or 503 while loading), because a POST that reached
llama.cpp may already have generated tokens.

### 4. Balance in the gateway, not with kube-proxy
The first load tests showed that scaling out did not help much: requests stayed on the old
replica. Two causes, found in turn:
1. **Keep-alive pinning.** kube-proxy picks a backend per *connection*. The gateway's
   connection pool, opened while only one replica existed, kept sending most requests there.
2. **Stranded queue.** llama.cpp accepts every request and queues what its slots can't take.
   Requests dispatched before the scale-out stay queued on the old replica while new
   replicas idle: the timeline showed all ~20 queued requests on one pod for a minute.

So the gateway now dispatches itself (`internal/balancer`). It watches the pool's ready
replicas through EndpointSlices, sends each request to the least-loaded replica, at most
`slots` requests per replica (`POOL_SLOTS=chat=2,batch=1`), and queues the rest FIFO. A
replica that becomes ready takes queued requests immediately. This is the "endpoint
picker" idea of the Kubernetes Gateway API Inference Extension, reduced to what one gateway
needs.
- Discovery polls the API every second (read-only RBAC on EndpointSlices in `serving`;
  only the gateway container gets a token). DNS was not an option: CoreDNS caches records
  for 30 s, so new replicas would stay invisible for that long. At scale, an informer/watch
  would replace polling.
- With N gateway replicas a model replica can get N × slots requests (here up to 4 on a
  2-slot replica): bounded and balanced, not exact.
- If discovery fails at startup the gateway uses the Service URL. If it fails later the last
  known replicas are kept (alert `TollboothEndpointDiscoveryFailing`).

### 5. Model weights on the node's disk
The first cold start took 21.0 s, 15.6 s of it loading the 1.5B model. The weights were read
through the Docker Desktop file share (9p from the Windows drive), where every mmap page
fault is a round trip. Switching llama.cpp to `--no-mmap` cut the load to 4.2 s, then
measured 25.4 s an hour later: the share's speed depends on Windows' file cache. The root
cause was the filesystem, so the fix is too: `make models-node` copies the weights onto the
node's own disk once per cluster (7-34 s, depending on that same cache), and the PV points
there. Model load then measured 1.2-1.7 s with mmap and 1.5 s without, so `--no-mmap` was
reverted: mmap lets replicas on a node share the weights' page cache, and that memory is
reclaimable. In a cloud cluster the equivalent is local NVMe or an OCI model image, not a
network filesystem.

## Results

**Cold start (batch, 1.5B, scale from zero, end to end)**

| Setup | Total | Model load |
|---|---|---|
| weights on 9p share, mmap | 21.0 s | 15.6 s |
| weights on 9p share, no-mmap | 34.7 s | 25.4 s (4.2 s when Windows had the file cached) |
| weights on node disk, no-mmap (3 runs) | 6.2 / 10.2 / 12.3 s | 1.5 s |
| **weights on node disk, mmap** (3 runs) | **8.2 / 8.2 / 8.2 s** | **1.2-1.7 s** |

What remains is mostly the demand signal (5 s scrape + 5 s KEDA poll), pod start (~1-2 s)
and the gateway noticing the new replica (≤1 s).

**Chat pool under 2 req/s** (one replica completes ~1.2 req/s; 4-min plateau after a 30-s
ramp, 58-59 completion tokens/request)

| Configuration | Served | Dropped by k6 | p50 | p95 |
|---|---|---|---|---|
| fixed 1 replica | 1.22/s | 84 | 42.3 s | 75.6 s |
| autoscaled 1→3, Service + keep-alive | 1.90/s | 0 | 3.04 s | 24.7 s |
| autoscaled 1→3, Service, connection per request | 1.91/s | 0 | 2.32 s | 12.3 s |
| **autoscaled 1→3, gateway balancer** | **1.90/s** | **0** | **2.26 s** | **10.4 s** |
| fixed 3 replicas (reference, full cost) | 1.91/s | 0 | 2.27 s | 4.46 s |

With the balancer, the median matches three always-on replicas. The p95 gap to the fixed-3
run is the ramp: queueing starts ~16 s before KEDA reacts and ~22 s before new replicas are
ready. Pre-warming on a schedule or a faster signal would close it, at the cost of more idle time.

**Throughput does not scale linearly on one machine.** At 3 req/s one replica served
1.18 req/s and three served 2.51 req/s (2.1×). Each replica was at its CPU limit
(1.9 of 2 cores) yet did 29% less work than when it ran alone. That points to contention for
a shared resource; LLM decoding reads all weights per token, so memory bandwidth is the
likely bottleneck. Likely, not proven: we didn't measure bandwidth directly.

**Cost** (prices from `config/pricing.yaml` via OpenCost: chat replica $0.0675/h, batch
replica $0.1033/h):
- Idle floor before phase 4 (1 chat + 1 batch, fixed): $0.171/h. Now (1 chat + 0 batch): $0.0675/h, **-60%**.
- Peak capacity (3 chat + 1 batch): $0.306/h, paid only while demand needs it.
- The price of scale to zero is the cold start: ~8 s for the first batch request after 3 min
  idle. A 15-30 min cooldown is a sane production value: idle batch capacity costs ~$0.10/h.

## Consequences
- The gateway is now on the scaling path: it must keep running for pools to wake up and be
  balanced. It is stateless and runs 2 replicas behind a PDB.
- `kubectl scale` on a pool is undone by KEDA. Pin replicas with the
  `autoscaling.keda.sh/paused-replicas` annotation (`scripts/load-test.sh FIXED=n` does this).
- Not solved here: a capacity ceiling. At 3 req/s the pool at max replicas still queues
  (alert `TollboothPoolAtMaxReplicas`). The answer is more nodes (Cluster Autoscaler or
  Karpenter in a cloud), not more replicas on one laptop.

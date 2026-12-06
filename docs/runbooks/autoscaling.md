# Runbook: model pool autoscaling

Alerts: `TollboothAutoscalerErrors`, `TollboothPoolAtMaxReplicas`, `TollboothModelQueueBacklog`,
`TollboothEndpointDiscoveryFailing`.
Design: [ADR-0003](../adr/0003-queue-depth-autoscaling.md).

## How it works (30 seconds)
- The gateway exports `tollbooth_upstream_inflight_requests{pool}`: requests waiting on or being
  served by a pool. Prometheus scrapes it every 5 s.
- KEDA ScaledObjects in `serving` (`deploy/apps/serving/autoscaling.yaml`) turn that into replicas:
  chat 1-3 at 2 in-flight per replica (its llama.cpp slots), batch 0-1 woken by any request.
- KEDA itself scales between 0 and 1. Above 1 it creates an HPA (`keda-hpa-llm-*`) that reads the
  metric through KEDA's metrics server.
- The gateway dispatches to pool replicas itself: least-loaded replica, at most `POOL_SLOTS`
  requests per replica, the rest queued FIFO in the gateway (`tollbooth_gateway_queued_requests`).
  It learns replicas from the pool's EndpointSlices (polled every second).
- A request for a pool with 0 ready pods waits in that queue until a replica is ready or
  `UPSTREAM_TIMEOUT` (180 s) passes. The response carries `X-Tollbooth-Upstream-Wait`.

## First look
```bash
kubectl -n serving get scaledobject,hpa,deploy        # READY/ACTIVE/FALLBACK/PAUSED columns
kubectl -n serving describe scaledobject llm-chat     # Conditions + Events
kubectl -n keda logs deploy/keda-operator --since=15m | grep -i error
```
Prometheus: `sum by (pool) (tollbooth_upstream_inflight_requests)`,
`sum by (pool) (tollbooth_gateway_queued_requests)`, `tollbooth:pool_queue_depth`,
`tollbooth_pool_endpoints`, `keda_scaler_metrics_value`, `tollbooth:pool_replicas:count`.

## TollboothAutoscalerErrors
KEDA cannot run the trigger query. After 3 failures it holds the fallback replica count
(chat 2, batch 1), so service continues at a fixed size.
1. `describe scaledobject` → the error text. It is usually Prometheus being unreachable
   (`kps-prometheus.monitoring.svc:9090`) or a broken query after an edit.
2. Run the trigger query from the ScaledObject in the Prometheus UI. It must return one number.
3. Prometheus down → fix it first (`kubectl -n monitoring get pods`). Pools stay at fallback until then.

## TollboothPoolAtMaxReplicas
The pool is at `maxReplicaCount` and requests still queue: the capacity ceiling.
1. Is the load real? Check `sum by (team) (rate(tollbooth_requests_total[5m]))` for one team
   flooding. A per-team RPM limit in `deploy/apps/gateway/teams.yaml` is the fix for a runaway client.
2. Real demand: raising `maxReplicaCount` needs room in the `serving` ResourceQuota
   (`kubectl -n serving describe resourcequota`) and on the node (`kubectl describe node`).
   On a laptop the ceiling is real. In a cloud cluster add nodes (Cluster Autoscaler/Karpenter).
3. Throughput per replica does not scale linearly on one machine: 3 chat replicas served
   2.1x one replica's throughput in the load test (likely shared memory bandwidth). Don't promise 3x.

## TollboothModelQueueBacklog
Requests queue inside llama.cpp for 3+ minutes.
- Replicas below max → is KEDA reacting? Check the HPA `TARGETS` column. If it shows `<unknown>`,
  see AutoscalerErrors above.
- Queue on one pod only (`max by (pod) (llamacpp:requests_deferred)`): load is not spreading.
  With gateway balancing a replica gets at most (gateway replicas × slots) requests. Check that
  `tollbooth_pool_endpoints{pool}` matches the ready replicas, and look for the gateway log line
  "gateway-side balancing enabled" (without it the gateway fell back to the Service).

## TollboothEndpointDiscoveryFailing
The gateway can't list EndpointSlices, so it keeps balancing over the last known replicas.
New replicas get no traffic; removed ones cause retries.
1. Gateway logs: `kubectl -n gateway logs deploy/gateway | grep discovery`.
2. HTTP 403 → RBAC. This must answer yes (`deploy/apps/serving/gateway-access.yaml`):
   `kubectl auth can-i list endpointslices.discovery.k8s.io -n serving --as=system:serviceaccount:gateway:gateway`
3. Timeouts → API server reachability from the gateway namespace (NetworkPolicy, phase 5).

## Cold starts too slow (batch)
Measured: ~8 s end to end, of which model load 1.2-1.7 s (weights on the node disk). It was
21-35 s while the weights were read through the Docker Desktop file share; see ADR-0003.
- First split the time: pod start (`kubectl -n serving get events | grep llm-batch`, Scheduled
  to Ready) versus the wait before KEDA scaled up. A pod that is Ready within seconds of being
  created means the time went into the signal path (gateway metric, Prometheus scrape, KEDA poll).
- Signal path slow: check that Prometheus scrapes the gateway, with
  `sum(up{namespace="gateway"})` >= 1. Right after a fresh install the gateway ServiceMonitor
  takes about a minute to reach Prometheus's config (kubelet syncs the config secret). The
  requests in that window waited 34-55 s. `make gateway` now waits for the scrape before it finishes.
- `kubectl -n serving logs -l tollbooth.dev/pool=batch | grep -E "loading model|model loaded"` for load time.
- If loads are slow again, check that `make models-node` ran: `/models` on the node must be a
  plain directory, not the `/models-src` share.
- If cold starts hurt users, raise `cooldownPeriod` (fewer cold starts, more idle cost) or set
  `minReplicaCount: 1` during working hours (KEDA cron trigger).

## Pin replicas temporarily (incidents, load tests)
```bash
kubectl -n serving annotate scaledobject llm-chat autoscaling.keda.sh/paused-replicas="2" --overwrite
kubectl -n serving annotate scaledobject llm-chat autoscaling.keda.sh/paused-replicas-   # resume
```
Never `kubectl scale` a pool: KEDA owns `replicas` and will undo it.

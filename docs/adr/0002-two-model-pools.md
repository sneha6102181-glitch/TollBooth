# ADR-0002: Two model pools ("chat" and "batch"), weights mounted from the host

- Status: accepted
- Date: 2026-12-05

## Decision
- **chat**: Qwen2.5-0.5B-Instruct Q4_K_M, 2 vCPU / 1 GiB, 2 slots. Interactive traffic, scaled 1..3.
- **batch**: Qwen2.5-1.5B-Instruct Q4_K_M, 3 vCPU / 2 GiB, 1 slot, 8K context. Used by the SRE
  agent and offline jobs. Scales to zero when idle.
- Both pools share one kustomize base (`deploy/apps/serving/pool-base`). The overlays only set
  model, threads, slots, context and resources, so the two pools can't drift apart.
- Weights live in `.cache/models` on the host and reach the kind node through `extraMounts`.
  Pods read them through a PV/PVC, **not** a pod-level `hostPath`.

## Why
- Two pools give two different cost and latency profiles to report on: cheap and fast
  vs. slower but more capable. On the first smoke test the 0.5B model got a factual
  question wrong (it said an HPA scales *nodes*) and the 1.5B model got it right. Incident
  diagnosis is latency-tolerant and quality-sensitive, so it goes to the batch pool. A
  20–30 s cold start is acceptable there, which makes scale-to-zero safe.
- `requests == limits` gives Guaranteed QoS: steady tokens/s, and the cost tool charges
  exactly what the pool reserves.
- Going through a PVC lets the `serving` namespace enforce the **restricted** Pod Security level
  (which forbids hostPath volumes). In a cloud cluster the PV becomes EFS/Filestore or an OCI
  model artifact, and the Deployments don't change.
- `threads == CPU limit`: more threads than cores means CFS throttling and worse latency.

## Consequences
- The single-node cluster is a deliberate choice: extra kind nodes cost RAM and add no
  CPU. Replica scaling is still meaningful because each replica has its own CPU limit.
- The `serving` ResourceQuota (10 CPU / 7 GiB) caps the total scale, which also serves as a
  blast-radius limit for anything that scales the pools, including the SRE agent's executor.

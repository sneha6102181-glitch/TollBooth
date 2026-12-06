# Requirements

Measured on the reference laptop: Windows 11, 16 logical CPUs, 15.1 GB RAM, Docker Desktop (WSL2).

## Docker / WSL2 resources
Give the Docker VM **9 GB RAM and 4 GB swap**. On Windows, put this in `%USERPROFILE%\.wslconfig`:
```ini
[wsl2]
memory=9GB
swap=4GB
processors=12
```
Then run `wsl --shutdown` and restart Docker Desktop.

## Measured footprint
| Stage | Node memory (`docker stats`) | Notes |
|---|---|---|
| Phase 1: cluster + chat (0.5B) + batch (1.5B) | 1.75 GiB | idle, after one request each |
| Phase 2: + Postgres, Valkey, 2× gateway | 3.49 GiB | after smoke tests; llama-server batch 1.9 GB (incl. mmapped model pages), chat 0.58 GB, kube-apiserver 0.29 GB, Postgres 41 MB, Valkey 9 MB, gateway ~5 MB each |
| Phase 3: + Prometheus, Grafana, Alertmanager, Loki, Alloy, Tempo, OpenCost | 5.5–6.4 GiB | 5.46 GiB right after `make up` + smoke + traffic + demo-budget on a fresh cluster; 6.4 GiB after hours of use (Prometheus TSDB and page cache grow). Grafana 456 MB (Grafana 13 baseline; OOMKilled at a 256Mi limit), kube-apiserver 680 MB (Prometheus Operator CRDs), Prometheus 294 MB, Loki 69 MB, OpenCost 114 MB, Alloy 107 MB, Tempo 83 MB |
| Phase 4: + KEDA; chat scaled to 3 replicas | 5.3 GiB | after load tests, batch at 0. KEDA operator 39 MB + metrics server 49 MB; chat replicas 210-290 MB each (weights mmapped from the node disk, page cache shared); gateway 13 MB |
| Phase 5: + Argo CD, Sealed Secrets | node total not re-measured | Argo CD 383 MiB (controller, repo-server, server, redis; Dex, notifications and ApplicationSet disabled). The Docker VM held 6-8 GB with the cluster up. |

(Updated each phase from real measurements. Node memory from `docker stats` includes page cache,
so treat it as an upper bound; per-container numbers come from `crictl stats`.)

Memory trims applied in phase 3 (measured): dropped Grafana's datasource sidecar (81 MB) and
Loki's rules sidecar (75 MB), and stopped loading ~30 bundled kube-prometheus dashboards.

## Disk
- Models: ~1.6 GB (`.cache/models`, kept across `make down`), plus a 1.5 GB copy on the kind
  node's disk (`make models-node`, recreated with the cluster)
- llama.cpp image: ~0.3 GB archive (`.cache/images`) + 1.2 GB in Docker

## Tools
`make check-tools` verifies: docker, kind, kubectl, helm, terraform, go, uv, k6, jq, curl.
On Windows, install with `winget` and **run `make` from Git Bash**.

`make tools` installs the project CLIs (kubeconform, golangci-lint, opa, cosign, syft, trivy,
kubeseal, infracost, argocd, kind) into `./bin` at the versions in `config/tools.lock`, each
sha256-checked. `make up` runs it.

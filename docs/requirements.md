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

(Updated each phase from real measurements.)

## Disk
- Models: ~1.6 GB (`.cache/models`, kept across `make down`)
- llama.cpp image: ~0.3 GB archive (`.cache/images`) + 1.2 GB in Docker

## Tools
`make check-tools` verifies: docker, kind, kubectl, helm, terraform, go, uv, k6, jq, curl.
On Windows, install with `winget` and **run `make` from Git Bash**.

# ADR-0001: llama.cpp server (not Ollama) for model serving

- Status: accepted
- Date: 2026-12-05

## Context
We need an OpenAI-compatible model server that runs on CPU in a laptop cluster, exposes
metrics we can **autoscale and bill on**, and behaves predictably under concurrency.

## Decision
Use the upstream `llama.cpp` server image (`ghcr.io/ggml-org/llama.cpp:server-bNNNNN`),
pinned to a build tag and configured through `LLAMA_ARG_*` env vars.

## Why
| Need | llama.cpp server | Ollama |
|---|---|---|
| OpenAI-compatible `/v1/chat/completions` | yes | yes |
| Prometheus `/metrics` | **yes**: `requests_processing`, `requests_deferred` (queue), token counters, tokens/s | no native endpoint |
| Explicit concurrency control | `--parallel` slots + continuous batching | implicit |
| Structured output | JSON-schema / grammar-constrained decoding | partial |
| One model per process, immutable config | yes, which fits K8s Deployments | model manager pulls models at runtime |

`requests_deferred` is the queue depth. That number is what lets KEDA scale on demand
instead of CPU (see ADR-0003). Grammar-constrained JSON is what lets a 1.5B model
reliably emit the SRE agent's structured diagnosis (phase 6).

## Consequences
- We manage model files ourselves (`scripts/fetch-models.sh`, pinned SHA-256).
- llama.cpp has no OpenTelemetry. The gateway's upstream span is the deepest span in the trace.
- Flags must be `--flag value` or env vars. `--flag=value` is rejected (we found this the hard way).

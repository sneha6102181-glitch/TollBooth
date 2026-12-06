# Tollbooth — run from Git Bash on Windows, or any shell on macOS/Linux.
SHELL := bash
.SHELLFLAGS := -eu -o pipefail -c
.DEFAULT_GOAL := help
MAKEFLAGS += --no-print-directory

CLUSTER     ?= tollbooth
CTX         := kind-$(CLUSTER)
KUBECTL     := kubectl --context $(CTX)
TF          := terraform -chdir=infra/kind
LLAMA_IMAGE := ghcr.io/ggml-org/llama.cpp:server-b13004
REGISTRY    ?= ghcr.io/sneha6102181-glitch
GATEWAY_IMG := $(REGISTRY)/tollbooth-gateway:dev
HELM        := helm --kube-context $(CTX)

# pinned chart versions (bumped deliberately, never "latest")
KPS_VERSION      := 94.5.0
LOKI_VERSION     := 7.7.0
ALLOY_VERSION    := 1.16.0
OPENCOST_VERSION := 2.5.35
KEDA_VERSION     := 2.21.1
# sealed-secrets: chart version; it ships controller 0.41.2, the same as the pinned kubeseal
SEALED_SECRETS_VERSION := 2.22.0

export CTX

##@ Lifecycle
.PHONY: up down
up: check-tools models cluster models-node images sealed-secrets secrets observability keda serving data gateway ## Build everything from zero
	@echo "Tollbooth is up. Try: make smoke"

down: ## Destroy the local cluster (models stay cached in .cache/)
	$(TF) destroy -auto-approve -input=false

##@ Building blocks
.PHONY: check-tools models cluster models-node images serving sealed-secrets secrets data gateway-image gateway
check-tools: ## Verify prerequisites and Docker memory
	@./scripts/check-tools.sh

models: ## Download + verify GGUF models (cached)
	@./scripts/fetch-models.sh

cluster: ## Create the kind cluster with Terraform
	$(TF) init -input=false -upgrade=false >/dev/null
	$(TF) apply -auto-approve -input=false

models-node: ## Copy model weights onto the kind node's disk (fast loads; the host share is slow)
	@./scripts/models-node.sh $(CLUSTER)-control-plane

images: ## Side-load pinned third-party images into kind (avoids re-pulls)
	@CLUSTER=$(CLUSTER) ./scripts/kind-load.sh $(LLAMA_IMAGE)

serving: ## Deploy the llama.cpp model pools
	$(KUBECTL) apply -k deploy/apps/serving
	$(KUBECTL) -n serving rollout status deploy/llm-chat --timeout=180s
	$(KUBECTL) -n serving rollout status deploy/llm-batch --timeout=180s

sealed-secrets: helm-repos tools ## Sealed Secrets controller; sealing key restored from / backed up to .secrets/
	@CTX=$(CTX) SEALED_SECRETS_VERSION=$(SEALED_SECRETS_VERSION) ./scripts/sealed-secrets.sh

secrets: tools ## Generate dev secrets in .secrets/, seal changed ones into git, apply
	@CTX=$(CTX) ./scripts/secrets.sh

data: ## Deploy Postgres + Valkey
	$(KUBECTL) apply -k deploy/apps/data
	$(KUBECTL) -n data rollout status statefulset/postgres --timeout=180s
	$(KUBECTL) -n data rollout status deploy/valkey --timeout=120s

gateway-image: ## Build the gateway image and load it into kind
	docker build -q -t $(GATEWAY_IMG) --build-arg VERSION=$$(git rev-parse --short HEAD) gateway
	@CLUSTER=$(CLUSTER) ./scripts/kind-load.sh $(GATEWAY_IMG)

gateway: gateway-image ## Deploy the gateway (init container seeds teams + key hashes)
	$(KUBECTL) apply -k deploy/apps/gateway
	@# :dev tag is reused across builds, so force new pods to pick up the new image
	$(KUBECTL) -n gateway rollout restart deploy/gateway
	$(KUBECTL) -n gateway rollout status deploy/gateway --timeout=180s
	@# KEDA sees batch demand only through Prometheus scraping the gateway. A new
	@# ServiceMonitor reaches Prometheus's config through a secret volume, which kubelet
	@# syncs about a minute later; until then a request to the batch pool at zero waits
	@# that minute too. Finish only once the gateway is scraped (instant on re-runs).
	@printf 'waiting for Prometheus to scrape the gateway'; for _ in $$(seq 1 60); do \
	  curl -sf --get http://localhost:9090/api/v1/query --data-urlencode 'query=sum(up{namespace="gateway"})' \
	    | jq -e '.data.result[0].value[1] | tonumber >= 1' >/dev/null 2>&1 && { echo ' ok'; exit 0; }; \
	  printf .; sleep 3; done; echo; echo 'gateway not scraped after 180s: check the ServiceMonitor'; exit 1

.PHONY: helm-repos observability dashboards
helm-repos:
	@helm repo add prometheus-community https://prometheus-community.github.io/helm-charts >/dev/null
	@helm repo add grafana https://grafana.github.io/helm-charts >/dev/null
	@helm repo add opencost https://opencost.github.io/opencost-helm-chart >/dev/null
	@helm repo add kedacore https://kedacore.github.io/charts >/dev/null
	@helm repo add sealed-secrets https://bitnami.github.io/sealed-secrets >/dev/null
	@helm repo update >/dev/null

observability: helm-repos dashboards ## Prometheus, Grafana, Alertmanager, Loki, Alloy, Tempo, OpenCost + rules/dashboards
	$(HELM) upgrade --install kps prometheus-community/kube-prometheus-stack --version $(KPS_VERSION) \
	  -n monitoring -f deploy/platform/kube-prometheus-stack/values.yaml --wait --timeout 10m
	$(HELM) upgrade --install loki grafana/loki --version $(LOKI_VERSION) \
	  -n monitoring -f deploy/platform/loki/values.yaml --wait --timeout 5m
	$(HELM) upgrade --install alloy grafana/alloy --version $(ALLOY_VERSION) \
	  -n monitoring -f deploy/platform/alloy/values.yaml --wait --timeout 5m
	$(HELM) upgrade --install opencost opencost/opencost --version $(OPENCOST_VERSION) \
	  -n monitoring -f deploy/platform/opencost/values.yaml -f config/pricing.yaml --wait --timeout 5m
	$(KUBECTL) apply -k deploy/platform/tempo
	$(KUBECTL) apply -k deploy/platform/observability

dashboards: ## Regenerate Grafana dashboard JSON from tools/dashboards.py
	@python tools/dashboards.py deploy/platform/observability/dashboards

.PHONY: keda
keda: helm-repos ## KEDA (autoscaling for the model pools); before `serving`, which has ScaledObjects
	$(KUBECTL) create namespace keda --dry-run=client -o yaml | $(KUBECTL) apply -f - >/dev/null
	$(KUBECTL) label namespace keda --overwrite pod-security.kubernetes.io/enforce=restricted \
	  tollbooth.dev/cost-center=platform-autoscaling >/dev/null
	$(HELM) upgrade --install keda kedacore/keda --version $(KEDA_VERSION) \
	  -n keda -f deploy/platform/keda/values.yaml --wait --timeout 5m

##@ Test
.PHONY: tools lint test test-race
tools: ## Pinned CLIs (opa, kubeconform, golangci-lint, cosign, ...) into ./bin, sha256-checked
	@./scripts/tools.sh

SHELLCHECK := $(shell command -v shellcheck 2>/dev/null || echo 'MSYS_NO_PATHCONV=1 docker run --rm -v "$(CURDIR):/mnt" -w /mnt koalaman/shellcheck:v0.12.0')
lint: tools ## Everything CI lints: Go, manifests, shell, Terraform, generated dashboards
	cd gateway && test -z "$$(gofmt -l .)" || { gofmt -l .; echo 'gofmt: files above need formatting'; exit 1; }
	cd gateway && go vet ./... && ../bin/golangci-lint run ./...
	./scripts/lint-manifests.sh
	$(SHELLCHECK) -S warning scripts/*.sh
	terraform fmt -check -recursive infra
	@# dashboards are generated: the committed JSON must match tools/dashboards.py
	python tools/dashboards.py deploy/platform/observability/dashboards >/dev/null
	git diff --exit-code -- deploy/platform/observability/dashboards || { echo 'dashboards: run make dashboards and commit'; exit 1; }

test: ## Gateway unit tests
	cd gateway && go vet ./... && go test -count=1 ./...

test-race: ## Gateway tests with -race in a Linux container (race detector needs cgo)
	MSYS_NO_PATHCONV=1 docker run --rm -v "$(CURDIR)/gateway:/src:ro" -v tb-gomod:/go/pkg/mod -w /src \
	  -e GOFLAGS=-buildvcs=false golang:1.27 go test -race -count=1 ./...

##@ Verify
.PHONY: smoke status netpol-check
smoke: ## End-to-end checks: model pools + gateway
	@./scripts/smoke-serving.sh
	@./scripts/smoke-gateway.sh

netpol-check: ## Probe NetworkPolicies from inside the pods: allowed flows open, the rest blocked
	@./scripts/check-netpol.sh

##@ Demos & reports
.PHONY: demo-budget demo-scale load-test traffic report
demo-budget: ## A team blows its budget: warnings -> 429s -> alerts -> dashboard
	@./scripts/demo-budget.sh

demo-scale: ## Scale from zero (batch) and scale out under load (chat), with k6
	./scripts/demo-scale.sh

load-test: ## k6 against the chat pool: RATE=3 HOLD=3m by default [FIXED=n pins n replicas]
	./scripts/load-test.sh

traffic: ## 3 minutes of mixed multi-team traffic (feeds the dashboards)
	@./scripts/traffic.sh 180

report: ## Write the cost report for the last WINDOW (default 7d) to reports/
	@python tools/cost_report.py --window $${WINDOW:-7d}

status: ## Pods, resource usage
	@$(KUBECTL) get pods -A -o wide | grep -v kube-system || true

##@ Help
.PHONY: help
help:
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z_-]+:.*?##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)

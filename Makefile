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

export CTX

##@ Lifecycle
.PHONY: up down
up: check-tools models cluster images serving secrets data gateway ## Build everything from zero
	@echo "Tollbooth is up. Try: make smoke"

down: ## Destroy the local cluster (models stay cached in .cache/)
	$(TF) destroy -auto-approve -input=false

##@ Building blocks
.PHONY: check-tools models cluster images serving secrets data gateway-image gateway
check-tools: ## Verify prerequisites and Docker memory
	@./scripts/check-tools.sh

models: ## Download + verify GGUF models (cached)
	@./scripts/fetch-models.sh

cluster: ## Create the kind cluster with Terraform
	$(TF) init -input=false -upgrade=false >/dev/null
	$(TF) apply -auto-approve -input=false

images: ## Side-load pinned third-party images into kind (avoids re-pulls)
	@CLUSTER=$(CLUSTER) ./scripts/kind-load.sh $(LLAMA_IMAGE)

serving: ## Deploy the llama.cpp model pools
	$(KUBECTL) apply -k deploy/apps/serving
	$(KUBECTL) -n serving rollout status deploy/llm-chat --timeout=180s
	$(KUBECTL) -n serving rollout status deploy/llm-batch --timeout=180s

secrets: ## Generate local dev secrets (.secrets/) and apply them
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

##@ Test
.PHONY: test test-race
test: ## Gateway unit tests
	cd gateway && go vet ./... && go test -count=1 ./...

test-race: ## Gateway tests with -race in a Linux container (race detector needs cgo)
	MSYS_NO_PATHCONV=1 docker run --rm -v "$(CURDIR)/gateway:/src:ro" -v tb-gomod:/go/pkg/mod -w /src \
	  -e GOFLAGS=-buildvcs=false golang:1.27 go test -race -count=1 ./...

##@ Verify
.PHONY: smoke status
smoke: ## End-to-end checks: model pools + gateway
	@./scripts/smoke-serving.sh
	@./scripts/smoke-gateway.sh

status: ## Pods, resource usage
	@$(KUBECTL) get pods -A -o wide | grep -v kube-system || true

##@ Help
.PHONY: help
help:
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z_-]+:.*?##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)

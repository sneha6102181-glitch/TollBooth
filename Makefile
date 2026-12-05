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

export CTX

##@ Lifecycle
.PHONY: up down
up: check-tools models cluster images serving ## Build everything from zero
	@echo "Tollbooth is up. Try: make smoke"

down: ## Destroy the local cluster (models stay cached in .cache/)
	$(TF) destroy -auto-approve -input=false

##@ Building blocks
.PHONY: check-tools models cluster images serving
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

##@ Verify
.PHONY: smoke status
smoke: ## End-to-end check of the model pools
	@./scripts/smoke-serving.sh

status: ## Pods, resource usage
	@$(KUBECTL) get pods -A -o wide | grep -v kube-system || true

##@ Help
.PHONY: help
help:
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z_-]+:.*?##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) }' $(MAKEFILE_LIST)

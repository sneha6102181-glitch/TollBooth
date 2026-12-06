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

# Argo CD chart (= Argo CD v3.6.4, the pinned argocd CLI). The platform charts' versions
# are pinned in deploy/argocd/apps/*.yaml: Argo CD installs them, not this Makefile.
ARGOCD_VERSION := 10.20.4

export CTX

##@ Lifecycle
.PHONY: up down
up: check-tools models cluster models-node images tools argocd sync ## Build everything from zero; Argo CD deploys it from git
	@echo "Tollbooth is up. Try: make smoke   (Argo CD: make argocd-ui)"

down: ## Destroy the local cluster (models stay cached in .cache/)
	$(TF) destroy -auto-approve -input=false

##@ Building blocks
.PHONY: check-tools models cluster models-node images argocd sync secrets dashboards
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

argocd: tools ## Install Argo CD, restore the sealing key, apply the root app (app-of-apps)
	$(KUBECTL) create namespace argocd --dry-run=client -o yaml | $(KUBECTL) apply -f - >/dev/null
	@helm repo add argo https://argoproj.github.io/argo-helm >/dev/null && helm repo update argo >/dev/null
	$(HELM) upgrade --install argocd argo/argo-cd --version $(ARGOCD_VERSION) \
	  -n argocd -f deploy/argocd/values.yaml --wait --timeout 5m
	@# before Argo CD installs the controller, so it decrypts the SealedSecrets in git
	@./scripts/sealed-secrets.sh restore
	$(KUBECTL) apply -f deploy/argocd/root.yaml

sync: ## Wait until Argo CD has every app Synced + Healthy, back up sealing keys
	@./scripts/argocd-wait.sh
	@./scripts/sealed-secrets.sh backup
	@# KEDA sees batch demand only through Prometheus scraping the gateway. A new
	@# ServiceMonitor reaches Prometheus's config through a secret volume, which kubelet
	@# syncs about a minute later; until then a request to the batch pool at zero waits
	@# that minute too. Finish only once the gateway is scraped (instant on re-runs).
	@printf 'waiting for Prometheus to scrape the gateway'; for _ in $$(seq 1 60); do \
	  curl -sf --get http://localhost:9090/api/v1/query --data-urlencode 'query=sum(up{namespace="gateway"})' \
	    | jq -e '.data.result[0].value[1] | tonumber >= 1' >/dev/null 2>&1 && { echo ' ok'; exit 0; }; \
	  printf .; sleep 3; done; echo; echo 'gateway not scraped after 180s: check the ServiceMonitor'; exit 1

secrets: tools ## Generate dev secrets in .secrets/, seal changed ones into git (commit + push them)
	@CTX=$(CTX) ./scripts/secrets.sh

dashboards: ## Regenerate Grafana dashboard JSON from tools/dashboards.py (commit + push to deploy)
	@python tools/dashboards.py deploy/platform/observability/dashboards

##@ Develop (Argo CD deploys main; these step around it for one app)
.PHONY: argocd-ui dev-pause dev-resume gateway-dev
argocd-ui: ## Argo CD UI on http://localhost:8081 (user admin; prints the password)
	@echo "password: $$($(KUBECTL) -n argocd get secret argocd-initial-admin-secret -o jsonpath='{.data.password}' | base64 -d)"
	$(KUBECTL) -n argocd port-forward svc/argocd-server 8081:80

dev-pause: ## Stop Argo CD syncing APP (e.g. APP=serving), to try unpushed changes with kubectl
	@test -n "$(APP)" || { echo 'usage: make dev-pause APP=<application>'; exit 1; }
	@# the root app would put the child's sync policy back from git, so pause it too
	$(KUBECTL) -n argocd patch application root --type merge -p '{"spec":{"syncPolicy":{"automated":null}}}'
	$(KUBECTL) -n argocd patch application $(APP) --type merge -p '{"spec":{"syncPolicy":{"automated":null}}}'

dev-resume: ## Give the cluster back to Argo CD: git wins again (undoes local kubectl changes)
	$(KUBECTL) apply -f deploy/argocd/root.yaml
	@./scripts/argocd-wait.sh

gateway-dev: ## Build the gateway locally and run it instead of the signed image (pauses Argo CD for it)
	@$(MAKE) dev-pause APP=gateway
	docker build -q -t $(GATEWAY_IMG) --build-arg VERSION=$$(git rev-parse --short HEAD)-dirty gateway
	@CLUSTER=$(CLUSTER) ./scripts/kind-load.sh $(GATEWAY_IMG)
	$(KUBECTL) -n gateway set image deploy/gateway gateway=$(GATEWAY_IMG) seed=$(GATEWAY_IMG)
	@# :dev is reused across builds, so force new pods to pick up the new image
	$(KUBECTL) -n gateway rollout restart deploy/gateway
	$(KUBECTL) -n gateway rollout status deploy/gateway --timeout=180s
	@echo "running the local build; make dev-resume returns to the signed image from git"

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
	terraform -chdir=infra/aws-eks-estimate init -backend=false -input=false >/dev/null
	terraform -chdir=infra/aws-eks-estimate validate -no-color
	@# the cost policy: formatted, strict-checked, unit-tested
	test -z "$$(bin/opa fmt --list policies)" || { bin/opa fmt --list policies; echo 'opa fmt: files above need formatting'; exit 1; }
	bin/opa check --strict policies
	bin/opa test policies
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

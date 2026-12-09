CONTROLLER_GEN ?= go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.17.2
CHART := charts/quobyte-flashpin-operator
IMG ?= ghcr.io/eigenmannmartin/quobyte-flashpin-operator:latest

.PHONY: all generate lint test build docker-build e2e-fake e2e-quobyte dev-up dev-e2e

all: generate test build

generate: ## Regenerate deepcopy, CRDs and RBAC
	$(CONTROLLER_GEN) object paths=./api/...
	$(CONTROLLER_GEN) crd:allowDangerousTypes=true rbac:roleName=flashpin-operator paths=./... \
		output:crd:artifacts:config=config/crd output:rbac:artifacts:config=config/rbac
	cp config/crd/*.yaml $(CHART)/crds/
	cp config/rbac/role.yaml $(CHART)/files/role.yaml

lint: ## Lint the Helm chart
	helm lint $(CHART) --set quobyte.apiURL=http://q:7860 --set quobyte.user=u --set quobyte.password=p

test: ## Unit tests
	go vet ./...
	go test ./...

build:
	CGO_ENABLED=0 go build -o bin/manager ./cmd

docker-build:
	docker build -t $(IMG) .

# --- e2e (expects a k3s cluster; see hack/install-k3s.sh) -------------------
e2e-fake: ## Deploy operator + fake Quobyte and run the bats suite
	hack/deploy-operator.sh fake
	QUOBYTE_SVC=fakequobyte QUOBYTE_NAMESPACE=flashpin-system bats test/e2e

e2e-quobyte: ## Install a real Quobyte, deploy the operator, run the bats suite
	hack/install-quobyte.sh
	hack/deploy-operator.sh quobyte
	QUOBYTE_SVC=quobyte-api QUOBYTE_NAMESPACE=quobyte WARM_TIMEOUT=600 bats test/e2e

# --- dev container (.devcontainer) ------------------------------------------
dev-up: ## Start k3s and Quobyte (runs automatically when the dev container starts)
	hack/dev-up.sh

dev-e2e: ## Run the bats suite against that Quobyte, with the operator built from source
	hack/dev-e2e.sh

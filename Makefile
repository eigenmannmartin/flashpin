CONTROLLER_GEN ?= go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.17.2
IMG ?= ghcr.io/eigenmannmartin/quobyte-flashpin-operator:latest

.PHONY: all generate test build docker-build e2e-fake e2e-quobyte e2e-test

all: generate test build

generate: ## Regenerate deepcopy, CRDs and RBAC
	$(CONTROLLER_GEN) object paths=./api/...
	$(CONTROLLER_GEN) crd:allowDangerousTypes=true rbac:roleName=flashpin-operator paths=./... \
		output:crd:artifacts:config=config/crd output:rbac:artifacts:config=config/rbac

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

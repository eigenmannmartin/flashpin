SHELL := bash
.SHELLFLAGS := -euo pipefail -c

CONTROLLER_GEN ?= go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.17.2
GOTESTSUM ?= go run gotest.tools/gotestsum@v1.13.0
KUBE_SCORE ?= go run github.com/zegl/kube-score/cmd/kube-score@v1.20.0
E2E_JOBS ?= 8
CHART := charts/flashpin

.PHONY: generate lint test build dev deploy e2e e2e-run site

generate:
	$(CONTROLLER_GEN) rbac:roleName=flashpin paths=./... output:rbac:artifacts:config=config/rbac

lint:
	for env in $(CHART)/environments/*.yaml; do \
	  values="--values $(CHART)/environments/ci.yaml --values $$env"; \
	  helm lint --strict $(CHART) $$values; \
	  helm template flashpin $(CHART) $$values | $(KUBE_SCORE) score -; \
	done

test:
	go vet ./...
	$(GOTESTSUM) --format testname --junitfile test-results/unit.xml -- -coverpkg=./internal/... -coverprofile=cover.out ./...
	go tool cover -func=cover.out | tail -1

build:
	CGO_ENABLED=0 go build -o bin/manager ./cmd

dev:
	skaffold dev

deploy:
	skaffold run

e2e:
	skaffold run -p e2e
	$(MAKE) e2e-run

e2e-run:
	mkdir -p test-results
	bats --jobs $(E2E_JOBS) --timing --print-output-on-failure --report-formatter junit --output test-results test/e2e

site:
	python3 .github/scripts/site.py

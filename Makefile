CONTROLLER_GEN ?= go run sigs.k8s.io/controller-tools/cmd/controller-gen@v0.17.2
GOTESTSUM ?= go run gotest.tools/gotestsum@v1.13.0
CHART := charts/flashpin

.PHONY: generate crds lint test build dev deploy e2e e2e-run

generate: crds
	$(CONTROLLER_GEN) object paths=./api/...
	$(CONTROLLER_GEN) rbac:roleName=flashpin paths=./... output:rbac:artifacts:config=config/rbac

# Only touches the chart when the CRDs changed, so skaffold dev doesn't redeploy in a loop.
crds:
	@tmp=$$(mktemp -d) && \
	$(CONTROLLER_GEN) crd:allowDangerousTypes=true paths=./api/... output:crd:artifacts:config=$$tmp && \
	if diff -qr $$tmp $(CHART)/crds >/dev/null 2>&1; then rm -rf $$tmp; \
	else rm -rf $(CHART)/crds && mv $$tmp $(CHART)/crds && chmod 755 $(CHART)/crds; fi

lint:
	helm lint --strict $(CHART)

test:
	go vet ./...
	$(GOTESTSUM) --format testname --junitfile test-results/unit.xml -- -coverprofile=cover.out ./...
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
	bats --timing --print-output-on-failure --report-formatter junit --output test-results test/e2e

GO ?= go
COVERAGE_FILE := coverage.out
COVERAGE_THRESHOLD ?= 80

.PHONY: all fmt vet lint test check-fixtures check-catalog tidy-check coverage check-coverage update-golden sync-catalog integration integration-kind integration-ocp presence resolve

all: fmt vet lint test

fmt:
	gofmt -w .

vet:
	$(GO) vet ./...

lint:
	golangci-lint run ./...

# test runs every unit test, including the whole-catalog run against spoofed
# Thanos data and the Tier-0 golden check, after the fixture leak check.
test: check-fixtures
	$(GO) test ./... -race

check-fixtures:
	./hack/check-fixtures.sh

check-catalog:
	go run ./hack/check-catalog

tidy-check:
	$(GO) mod tidy -diff

coverage:
	$(GO) test ./... -coverprofile=$(COVERAGE_FILE) -covermode=atomic
	$(GO) tool cover -func=$(COVERAGE_FILE) | tail -1

check-coverage: coverage
	@total=$$($(GO) tool cover -func=$(COVERAGE_FILE) | tail -1 | awk '{print $$3}' | tr -d '%'); \
	echo "total coverage: $$total%"; \
	awk -v total="$$total" -v min="$(COVERAGE_THRESHOLD)" 'BEGIN { if (total+0 < min+0) { printf "coverage %.1f%% below threshold %d%%\n", total, min; exit 1 } }'

update-golden:
	$(GO) test . -run 'TestEvaluateTier0|TestReportingDocExamples' -update

sync-catalog:
	@test -n "$(REF)" || { echo "usage: make sync-catalog REF=<git ref> [REPO=<path>]"; exit 2; }
	./hack/sync-catalog.sh "$(REF)" $(if $(REPO),--repo "$(REPO)")

# Live integration tests (see docs/integration.md). Tagged, so the offline
# targets above never compile them.
integration:
	@test -n "$$ROSETTA_INTEGRATION_URL" || { echo "set ROSETTA_INTEGRATION_URL; see docs/integration.md" >&2; exit 2; }
	$(GO) test -tags=integration -count=1 -timeout=$${ROSETTA_INTEGRATION_TIMEOUT:-25m} ./integration/...

integration-kind:
	./hack/live-integration.sh kind

integration-ocp:
	./hack/live-integration.sh ocp

# presence reports which catalog measures have source data on a live hub (see
# docs/usage.md#presence-check). Example:
#   THANOS_URL=http://localhost:9090 CLUSTERS=spoke-1 make presence
presence:
	@test -n "$$THANOS_URL" -a -n "$$CLUSTERS" || { echo "set THANOS_URL and CLUSTERS" >&2; exit 2; }
	$(GO) run ./hack/presence $(PRESENCE_ARGS)

# resolve evaluates the Tier-0 measures with the O2IMS inventory resolver and
# reports how each series resolved (see docs/resolver-lab-2026-12.md).
#   THANOS_URL=... O2IMS_URL=... O2IMS_TOKEN=... make resolve RESOLVE_ARGS="-physical"
resolve:
	@test -n "$$THANOS_URL" -a -n "$$O2IMS_URL" || { echo "set THANOS_URL and O2IMS_URL" >&2; exit 2; }
	$(GO) run ./hack/resolve $(RESOLVE_ARGS)

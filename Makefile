GO ?= go
COVERAGE_FILE := coverage.out
COVERAGE_THRESHOLD ?= 80

.PHONY: all fmt vet lint test check-fixtures tidy-check coverage check-coverage update-golden sync-catalog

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
	$(GO) test . -run TestEvaluateTier0 -update

sync-catalog:
	@test -n "$(REF)" || { echo "usage: make sync-catalog REF=<git ref> [REPO=<path>]"; exit 2; }
	./hack/sync-catalog.sh "$(REF)" $(if $(REPO),--repo "$(REPO)")

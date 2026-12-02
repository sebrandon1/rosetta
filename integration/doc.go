//go:build integration

// Package integration holds live-cluster tests for rosetta. It is compiled
// only with the "integration" build tag and is never part of the default test,
// vet, lint, or coverage runs.
//
// The tests point at a real Prometheus/Thanos query API whose URL is given by
// ROSETTA_INTEGRATION_URL. See docs/integration.md and hack/live-integration.sh.
package integration

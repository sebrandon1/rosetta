# Live integration tests

These tests run rosetta against a real Prometheus/Thanos query API. They live
in the `integration` package behind the `integration` build tag, so the normal
`make test`, `go vet`, `golangci-lint`, and coverage runs never compile them.

## What they cover

| Test | Cluster | Checks |
|---|---|---|
| `TestConformanceQueries` | kind, OCP | every rendered catalog measure is accepted by the live query API (empty result = success, `thanos.ErrQuery` = failure) |
| `TestConformanceRange` | kind, OCP | the same queries through `QueryRange` with a `render.PresenceGuard` wrapper |
| `TestSeededEvaluateExactRecords` | kind | exact `PerformanceMeasurementRecord`s from synthetic series, plus a deliberate `DATA_UNAVAILABLE` rejection |
| `TestPresenceSeeded` | kind | `CheckPresence` on the seeded cluster: the `PRESENT` set must equal the runnable mappings whose every source metric is seeded |
| `TestResolutionModes` | kind, OCP | one cluster-scoped catalog query, instant and range (6h), under every `max_source_resolution` × `partial_response` combination; logs series, points and warnings per mode |
| `TestOCPTLSClient` | OCP | the real `thanos-querier` path: TLS (skip-verify) + bearer token |

Vanilla kind and plain OpenShift do not add a `cluster` label to series, so the
conformance tests query with `cluster="<name>"` and expect empty success. The
seeded test deploys `integration/manifests/seeded-exporter.yaml`, whose series
carry the exact catalog metric names and an explicit `cluster` label.

## Running

CI does this for you via `.github/workflows/integration.yaml`. To run by hand,
bring up a cluster, then:

```sh
# kind: quick-k8s with enableClusterMonitoring: true
make integration-kind      # patches Prometheus to 1 replica, seeds, port-forwards, tests

# OpenShift: quick-ocp with enableClusterMonitoring: true
make integration-ocp       # port-forwards thanos-querier over TLS, tests conformance

# Or drive a test run against an existing endpoint:
export ROSETTA_INTEGRATION_URL=http://127.0.0.1:10902
make integration
```

## Environment variables

| Variable | Default | Meaning |
|---|---|---|
| `ROSETTA_INTEGRATION_URL` | unset | query API root; when empty every live test skips |
| `ROSETTA_INTEGRATION_MODE` | `kind` | `kind` or `ocp` |
| `ROSETTA_INTEGRATION_TOKEN` | unset | bearer token (OCP) |
| `ROSETTA_INTEGRATION_TLS_INSECURE` | `0` | `1` skips TLS verification (port-forward only) |
| `ROSETTA_INTEGRATION_CLUSTER` | `rosetta-kind` | `cluster` matcher and seeded label |
| `ROSETTA_INTEGRATION_NODE` | `rosetta-worker-0` | node identity for the seeded node measure |
| `ROSETTA_INTEGRATION_SEED` | `0` | enables the seeded end-to-end test |
| `ROSETTA_INTEGRATION_QUERY_TIMEOUT` | `30s` | per-query timeout |
| `ROSETTA_INTEGRATION_CONCURRENCY` | `8` | query worker count |
| `ROSETTA_INTEGRATION_RESOLUTION` | unset (`0s`) | `max_source_resolution` for every test client, e.g. `auto` |
| `ROSETTA_INTEGRATION_PARTIAL_RESPONSE` | `0` | `1` sends `partial_response=true` |

## Seeded measure

The seeded test asserts two records and one rejection, resolved by class and
name at runtime (not hard-coded IDs):

| Class / Name | Seeded series | Expected |
|---|---|---|
| `NodeCluster` / `clusterCpuCapacityCores` | `cluster:capacity_cpu_cores:sum{cluster="…"} 16` | record, value 16 |
| `KubernetesNode` / `memoryTotalBytes` | `node_memory_MemTotal_bytes{cluster="…",instance="…"} 17179869184` | record, value 16 GiB |
| `NodeCluster` / `clusterMemoryUsageBytes` | not seeded | `DATA_UNAVAILABLE` rejection |

If you add a seeded series, update both `integration/manifests/seeded-exporter.yaml`
and the constants in `integration/seeded_test.go`. The ServiceMonitor must keep
`honorLabels: true`, or the exposed `cluster`/`instance` labels are renamed.

## Mock Thanos server

`thanosmock.New` serves `/api/v1/query` and `/api/v1/query_range` from a
`thanos.Fixture`, so a consumer can drive the engine over HTTP without a
cluster:

```go
fx, err := thanos.LoadFixture("testdata/spoke-1.json")
if err != nil { return err }
srv := httptest.NewServer(thanosmock.New(fx, thanosmock.Scenario{}))
defer srv.Close()

eng.Querier = thanos.NewClient(srv.URL, "", httpx.Options{})
```

A `query_range` request uses a range fixture entry when one exists and
otherwise expands the instant entry into a two-point matrix per series.
`Scenario` switches inject faults: `AbsentMetrics` returns no series for a
matching query, `Partial` drops every second series and adds a warning,
`RepeatTimestamps` makes every range point carry the start time, and `Skew`
shifts every series after the first by the given duration.

## Notes

- The OCP job needs the `OCP_PULL_SECRET` repository secret and `/dev/kvm`. It
  runs only on push to `main` and manual dispatch, never on PRs, so forks and
  Dependabot PRs are unaffected. The `preflight` job checks both prerequisites
  and skips the OCP job when either is missing — including on GitHub-hosted
  runners, which have no `/dev/kvm` — and the aggregate `gate` job treats that
  skip as success. Pointing the job at a KVM-capable runner enables it with no
  other workflow change.
- The `integration (required)` gate is intentionally not a required status check
  yet; require it after the flake rate is known.

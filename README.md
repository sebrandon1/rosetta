# rosetta

rosetta is a Go library. It turns O-RAN O2IMS performance measurement requests into PromQL against ACM Observability's Thanos, then turns the results back into O-RAN `PerformanceMeasurementRecord`s.

It is a prototype of the **translation engine** from the O2IMS Performance API proposal (§5.8.4). It uses the mapping catalog from [openshift-kni/oran-o2ims#5313](https://github.com/openshift-kni/oran-o2ims/pull/5313) as-is.

To try it without writing code, use [rosetta-cli](https://github.com/sebrandon1/rosetta-cli). `rosetta demo` runs offline on spoofed data.

```text
measure IDs + cluster scope
        │
        ▼
 catalog ── overrides     PR #5313 catalog, plus our reviewed fixes
        │
        ▼
 render                   fill ${scope}, ${sourceScope}, ${counterWindow}; one cluster per query
        │
        ▼
 thanos                   instant query: raw resolution, no partial responses
        │
        ▼
 validate                 the PR's resultHandling rules: dimensions, dedupe, ambiguity, unit range
        │
        ▼
 project                  series identity → inventory resource → PerformanceMeasurementRecord
```

## Usage

```go
cat, _ := rosetta.NewDefaultCatalog() // PR #5313 catalog + overrides
m, _ := cat.ByName(catalog.ClassNodeCluster, "clusterCpuCapacityCores")

eng := &rosetta.Engine{
	Catalog:  cat,
	Querier:  &thanos.Client{BaseURL: thanosURL, HTTP: httpClient, Token: token},
	Resolver: myInventory, // implements project.Resolver
	Render:   render.Options{SourceBindings: render.LegacyCollectorBindings()},
}
res, err := eng.Evaluate(ctx, rosetta.Request{
	JobID:         "job-1",
	DefinitionIDs: []string{m.DefinitionID},
	Clusters:      []scope.Cluster{{Name: "spoke-1"}},
	At:            time.Now(),
})
// res.Records: O-RAN records
// res.Rejections: why a measure produced nothing (DATA_UNAVAILABLE, AMBIGUOUS_SERIES, ...)
// res.Diagnostics: non-fatal notes (deduplicated series, out-of-range values, ...)
```

### Streaming and query sharing

`EvaluateStream` yields one `Outcome` per (mapping, cluster) as its query completes, in request order, so a caller can emit records incrementally:

```go
for o, err := range eng.EvaluateStream(ctx, req) {
	if err != nil { return err }
	for _, rec := range o.Records { emit(rec) }
}
```

`Evaluate` drains the same stream, so both produce identical records. Breaking out of the loop cancels the queries still in flight.

Two mappings that render the same PromQL on the same cluster share one Thanos query: the rendered query is the dedupe key, and each mapping still runs its own identity and dimension checks on the shared samples. `Engine.Concurrency` bounds how many of those unique queries run at once.

### Range reads

Set `Request.Range` for a reporting interval: one record per series per grid step.

```go
res, err := eng.Evaluate(ctx, rosetta.Request{
	JobID: "job-1", DefinitionIDs: ids, Clusters: clusters,
	Range: &rosetta.Range{Start: start, End: end, Step: time.Minute},
})
```

`Querier` must also implement `thanos.RangeQuerier`; `thanos.Client` and `thanos.Fixture` do. Without it every measure is rejected as `UNSUPPORTED`. The query goes to `/api/v1/query_range` at raw resolution with `partial_response=false`. A series that is present but misses a grid step produces a diagnostic, never a zero value.

`render.PresenceGuard` builds a companion query that says whether a series existed in the window, for telling a missing step from a missing series. rosetta does not apply it automatically: every one of the 308 mappings carries the same `validationRequired` entry, so it cannot tell which mappings need a presence rule.

This repo is only the library. The command line lives in [rosetta-cli](https://github.com/sebrandon1/rosetta-cli), which imports it through `go.mod`.

## Packages

| Package | Job |
|---|---|
| `catalog` | Loads the PR #5313 files, vendored unchanged under `catalog/data/` (see `SOURCE.md` for the commit). Also exposes the §9.6 Tier-0 set through `Catalog.Tier0()`. |
| `overrides` | Our changes to the catalog, each with a reason and lab evidence, in `overrides.json`. |
| `scope` | Builds escaped label matchers. An empty scope is an error, never an unbounded query. |
| `render` | Fills in template variables. Refuses mappings whose source binding hasn't been verified, as the PR requires. |
| `thanos` | `Querier` interface, an HTTP client, and a fixture replayer for tests. |
| `validate` | Applies the PR's dimension policy and `resultHandling` rules to the query results. |
| `project` | `Resolver` interface (inventory lookup) and the O-RAN record shape. |

## Overrides on top of PR #5313

| Mapping | Change | Why |
|---|---|---|
| `clusterCpuCapacityCores`, `clusterMemoryCapacityBytes` | `sum by (cluster)` | The source rule is split by node role. On the lab hub it returned 24 + 108 cores as two series, and without the sum the PR's own ambiguity rule rejects the mapping. |
| 8 legacy kube-state-metrics names (e.g. `kube_node_status_capacity_pods`) | disabled | Removed in kube-state-metrics v2, and no series exist on the lab clusters. |

Lab evidence: [CNF-30141 findings gist](https://gist.github.com/sebrandon1/de069b79d50d8901b270c045b0aee27f).

To refresh the vendored catalog from an oran-o2ims checkout, run `make sync-catalog REF=<git ref> [REPO=<path>]`. It copies the four JSON files, rewrites `catalog/data/SOURCE.md`, regenerates the Tier-0 golden file and runs the tests.

## Choices worth reviewing

- **Join on cluster name, not `clusterID`.** Series computed by hub rules don't carry `clusterID`. The `Resolver` looks clusters up by name.
- **Dimensions follow the PR's policy.** 245 mappings use `PRESERVE_ALL_REMAINING_LABELS`, so per-pod or per-device series are separate dimensions, not duplicates. Only ACM forwarding labels are dropped (`receive`, `tenant_id`, `prometheus`, `clusterID`, `clusterType`).
- **Equal duplicates are merged, conflicting ones are rejected.** The same series forwarded twice (with and without a `prometheus` label) collapses into one when the values match. If the values differ, the mapping is rejected (`AMBIGUOUS_SERIES`).
- **Units convert only on request.** Percent and ratio are mixed in the catalog. By default rosetta reports values as the source supplies them and flags percent values that look like ratios. Set `Engine.Units` to convert percent to ratio (or the reverse); converted records carry the resulting unit in `measurementDimensions["unit"]`.
- **Source bindings are explicit.** `LegacyCollectorBindings()` declares that the default allowlist channel needs no extra matchers under the legacy collector, which was verified on a live hub. The user-workload channel stays unresolved, so those 41 mappings are refused: on the lab hub the two channels cannot be told apart (35 shared metric names, no channel label), which is recorded in [docs/uwl-channel-evidence.md](docs/uwl-channel-evidence.md). `MCOABindings()` is there for a collector that does distinguish them.

## Catalog coverage today

With legacy-collector bindings, the 308 mappings break down as:

| Outcome | Count |
|---|---:|
| Render and run | 250 |
| Refused: user-workload source binding not verified | 41 |
| Refused: out of scope for this version (recording-rule provenance, BMC identity) | 9 |
| Disabled by override | 8 |

On spoofed data, the whole-catalog test in `make test` runs all 308 metrics end to end, and every one produces records. To do that, the test (and only the test):
- treats the user-workload channel, recording-rule provenance and BareMetalHost identity as verified, which covers 50 mappings;
- re-enables the 8 deprecated names.

Production code still refuses or disables those 58 until the checks are done for real, and `TestEvaluateRejections` covers that.

## Out of scope (for now)

- Automatic presence guards and downsampled reads. Range reads themselves are supported (see above).
- Subscriptions and reporting.
- A real inventory resolver.
- A verified user-workload source binding; see [docs/uwl-channel-evidence.md](docs/uwl-channel-evidence.md).
- Any change to oran-o2ims.

## Tests

```sh
go test -race ./...
golangci-lint run ./...
./hack/check-fixtures.sh
```

The tests run offline. `testdata/spoke-1.json` holds Thanos responses taken from a read-only lab capture, with cluster names, hostnames and IDs replaced. `testdata/tier0-records.golden.json` is the expected output for the 20 Tier-0 measures. Regenerate it with `go test . -update` and review the diff.

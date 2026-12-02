# Usage

Load the catalog and run an evaluation:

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

## Streaming and query sharing

`EvaluateStream` yields one `Outcome` per (mapping, cluster) as its query completes, in request order, so a caller can emit records incrementally:

```go
for o, err := range eng.EvaluateStream(ctx, req) {
	if err != nil { return err }
	for _, rec := range o.Records { emit(rec) }
}
```

`Evaluate` drains the same stream, so both produce identical records. Breaking out of the loop cancels the queries still in flight.

Two mappings that render the same PromQL on the same cluster share one Thanos query: the rendered query is the dedupe key, and each mapping still runs its own identity and dimension checks on the shared samples. `Engine.Concurrency` bounds how many of those unique queries run at once.

## Range reads

Set `Request.Range` for a reporting interval: one record per series per grid step.

```go
res, err := eng.Evaluate(ctx, rosetta.Request{
	JobID: "job-1", DefinitionIDs: ids, Clusters: clusters,
	Range: &rosetta.Range{Start: start, End: end, Step: time.Minute},
})
```

`Querier` must also implement `thanos.RangeQuerier`; `thanos.Client` and `thanos.Fixture` do. Without it every measure is rejected as `UNSUPPORTED`. The query goes to `/api/v1/query_range` with the same resolution and partial-response settings as instant queries (raw, no partial responses by default; see below). Warnings in the range response become `QUERY_WARNING` diagnostics. A series that is present but misses a grid step produces a diagnostic, never a zero value.

`render.PresenceGuard` builds a companion query that says whether a series existed in the window, for telling a missing step from a missing series. rosetta does not apply it automatically: the catalog has no per-mapping flag for it. All 308 mappings share the same four baseline `validationRequired` checks (identity, semantics, uniqueness, collection method), and the more specific entries only describe catalog verification, not whether a series is expected to be present.

## Presence check

`CheckPresence` answers a configuration question without evaluating any job: which catalog measures have source data on these clusters?

```go
report, err := eng.CheckPresence(ctx, []scope.Cluster{{Name: "spoke-1"}, {Name: "spoke-2"}}, time.Now(), 0)
for _, m := range report.Measures {
	// m.Status: PRESENT, ABSENT, NOT_RUNNABLE or QUERY_FAILED
	// m.Clusters["spoke-1"]: every source metric has a series there
	// m.MissingSources: source metrics missing on at least one cluster
}
```

- It checks each mapping's `sourceMetrics`, not the rendered expression, so an absent measure names the input that is missing. Each source is queried as `count by (cluster) (last_over_time({__name__="<metric>",<source binding>,cluster=~"<batch>"}[<lookback>]))`.
- Each distinct source selector is queried once per batch of 50 clusters, however many mappings use it. `Engine.Concurrency` bounds the queries in flight, and cancelling the context stops the check.
- A measure is `PRESENT` when at least one cluster has a series for every source metric, and `ABSENT` otherwise.
- Mappings that `Render` refuses are `NOT_RUNNABLE`, with the refusal code (`DISABLED`, `UNSUPPORTED`, `UNRESOLVED_SOURCE_BINDING`) in `Reason`. They are not queried.
- A failed query makes every measure that uses that source `QUERY_FAILED`, with the error in `Detail`.
- A lookback of zero means `DefaultPresenceLookback`: three forwarding intervals (15m by default).
- Only `Catalog` and `Querier` are required. `Resolver` is not used.

Presence checks metric names and source-binding matchers only. A `PRESENT` measure whose PromQL filters further (for example on a label value) can still come back `DATA_UNAVAILABLE` from `Evaluate`.

From the command line:

```sh
THANOS_URL=http://localhost:9090 CLUSTERS=spoke-1,local-cluster make presence
# THANOS_TOKEN for a bearer token; PRESENCE_ARGS="-json" for the full report, "-insecure" to skip TLS verification
```

The lab hub run is recorded in [presence-lab-2026-12.md](presence-lab-2026-12.md).

## Resolution and partial responses

`thanos.Client` sends two Thanos-specific parameters on every instant and range query:

| Field | Default | Sent as |
|---|---|---|
| `MaxSourceResolution` | `""` | `max_source_resolution=0s` (raw samples only). Also accepts `"auto"` or a duration such as `"5m"` or `"1h"`. |
| `AllowPartialResponse` | `false` | `partial_response=false`. `true` sends `partial_response=true`. |

```go
client := &thanos.Client{BaseURL: thanosURL, MaxSourceResolution: "auto", AllowPartialResponse: true}
```

Any other `MaxSourceResolution` (for example `"1d"` or `"-5m"`) fails with `thanos.ErrInvalidResolution` before a request is sent. In `Engine.Evaluate` that shows up as a `QUERY_FAILED` rejection for each measure.

Trade-offs:

- **`auto` can return downsampled data.** For a long range, Thanos may read 5m or 1h downsampled blocks. Those blocks hold aggregates (min/max/sum/count/counter), not the raw samples the catalog's `resultHandling` rules were written against. Short instant reads usually hit raw data either way. Downsampling only starts once blocks are compacted (40h for 5m, 10d for 1h by default).
- **Partial responses can drop series quietly.** With `partial_response=true`, a store that is down or slow is skipped, and Thanos returns success with a warning. rosetta reports every warning as a `QUERY_WARNING` diagnostic for that measure, but the records themselves look normal. A missing store can then turn into `DATA_UNAVAILABLE` (no series at all) or hide a duplicate that ambiguity detection would otherwise have caught. Consumers that enable partial responses should treat `QUERY_WARNING` as "this answer may be incomplete".

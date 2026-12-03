# Usage

Load the catalog and run an evaluation:

```go
cat, _ := rosetta.NewDefaultCatalog() // PR #5313 catalog + overrides
m, _ := cat.ByName(catalog.ClassNodeCluster, "clusterCpuCapacityCores")

eng := &rosetta.Engine{
	Catalog:  cat,
	Querier:  &thanos.Client{BaseURL: thanosURL, HTTP: httpClient, Token: token},
	Resolver: &inventory.Resolver{Lister: o2ims}, // or any project.Resolver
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

## Inventory resolver

`inventory.Resolver` resolves series against a hub's O2IMS API:

```go
client := inventory.NewClient("https://o2ims.apps.<hub>", token, httpx.Options{})
eng.Resolver = &inventory.Resolver{Lister: client} // TTL defaults to 60s
```

| Class | Resolves to | Unresolved (`ok=false`) when | Error when |
|---|---|---|---|
| NodeCluster | the NodeCluster whose `name` equals the `cluster` label | no NodeCluster has that name | two NodeClusters share the name (`inventory.ErrAmbiguous`, naming both IDs) |
| KubernetesNode | the ClusterResource in that NodeCluster's `clusterResourceIds` whose `name` equals `instance`, or else `node` | no ClusterResource matches | two ClusterResources of the cluster share the name |
| PhysicalServer | the inventory Resource that the ClusterResource's `resourceId` names; for hardware series, the Resource whose `name` equals the BareMetalHost part of a `node_name` value shaped `<namespace>~<name>` | `resourceId` is empty or the nil UUID, is shared with another ClusterResource, or is in no resource pool; no Resource, or several, match the BareMetalHost name | as for KubernetesNode |

- When the series carries ACM's `clusterID` and it differs from the resolved `nodeClusterId`, the series is not resolved, and `Resolver.Stats()` counts the mismatch.
- Hardware mappings whose only identity is the cluster now use `node_name` as an additional identity label, so each server keeps its own series. `Resolver.Stats()` also counts BareMetalHost identities that resolved and those that matched no resource or several.
- NodeClusters and ClusterResources are listed in full once per TTL, so a job over many clusters makes the same handful of requests as one over a single cluster. Resource pools are listed only when a PhysicalServer is resolved.
- The O2IMS list endpoints aren't paged.
- Set `Client.InventoryBaseURL` when the inventory API is reached separately from the cluster API, for example through two port-forwards.
- The resolver is safe for concurrent use with `Engine.Concurrency`.

`make resolve` runs the Tier-0 measures through it against a live hub. The lab run is in [resolver-lab-2026-12.md](resolver-lab-2026-12.md).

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

## Rate window checks

`render.CheckRateWindows` scans a rendered expression for the range selector inside `rate`, `irate`, `increase` and `delta` and reports each window shorter than twice the collection interval. `render.CheckCatalogRateWindows` renders every runnable mapping and returns only the mappings with short windows, so the whole catalog can be checked offline.

```go
findings := render.CheckCatalogRateWindows(cat, render.Options{SourceBindings: render.LegacyCollectorBindings()})
```

The interval defaults to `render.Options.ForwardInterval` (five minutes). PromQL durations in ms, s, m, h, d, w and y are parsed, including compound forms such as `1h30m`. The catalog's four counter mappings use `${counterWindow}`, which is at least three forwarding intervals, so the embedded catalog passes. A hard-coded window, or one derived from a shorter interval, is what this check catches before it reaches a query.

## Identity aggregation

`render.CheckIdentityAggregation` reports the identity labels that a rendered expression's outermost aggregation drops. `sum by (cluster)` on a node measure drops `node`, which can collapse several series into one resource or, when the identity label is absent, produce duplicate records. The engine reports the labels as an `IDENTITY_AGGREGATION_DROPPED` diagnostic and still evaluates the measure.

Set `render.Options.AggregateByIdentity` to wrap such expressions in `sum by (<identity labels>)`. The wrap makes the grouping explicit; it cannot restore a label the inner aggregation already removed, and it never overrides a mapping's explicit `SumBy`.

## Source sample time

Instant queries return the evaluation time, not when the source sampled the value. Set `Engine.CaptureSourceSampleTime` to recover the last source sample time with a short range read and carry it on `project.Record.SourceSampleTime`. `Record.TimeStamp` stays the collection time reported to the SMO.

A second tick that runs before the next forwarding cycle would re-emit the same sample under a new timestamp. Set `Engine.SuppressDuplicateSamples` (it implies capture) to drop a record whose source sample time is unchanged since the previous evaluation of the same definition and resource. When every record repeats, the outcome has no records and a `DUPLICATE_SAMPLE_SUPPRESSED` diagnostic. The suppression map is per `Engine` and concurrency-safe; its size is bounded by the number of definition-and-resource pairs evaluated.

## Multi-input coherence

A formula that combines two source metrics selects each input's latest sample independently, so inputs sampled at different times can produce impossible values. Set `Engine.CheckSampleCoherence` to compare each source metric's latest sample time with a range read. Mappings with more than one `sourceMetrics` entry that exceed `validate.Options.SampleSkewTolerance` (five minutes by default) get an `INPUT_TIME_SKEW` diagnostic. Set `Engine.SkipIncoherentInputs` to withhold the records instead of reporting the diagnostic alongside them. The check costs one range read per source metric and runs only for multi-input mappings.

## Multi-cluster scope

`scope.Cluster` accepts several cluster names through `Names`. Rendering produces one bounded matcher, `cluster=~"a|b"`, so a job covering many clusters issues one query instead of one per cluster. Results are split back per cluster by the forwarding `cluster` label, and each cluster keeps its own `Outcome`, records and rejections; a cluster with no series is reported as `DATA_UNAVAILABLE` for that cluster only. The same split applies to range reads.

`Engine.QueryCount` renders a request and returns the number of distinct queries it would issue, without sending anything, so a job can be sized before it runs. An empty scope is still refused.

## Measurement jobs

`job.New` wraps a configuration (definitions, scope, interval, reporting mode) and an engine in an explicit lifecycle: `PENDING`, `RUNNING`, `SUSPENDED`, `COMPLETED`, `FAILED`. Only the transitions in the table are legal; anything else returns `job.ErrIllegalTransition`.

```go
j, err := job.New(job.Config{
	JobID: "job-1", DefinitionIDs: ids,
	Clusters: []scope.Cluster{{Name: "spoke-1"}}, Interval: 5 * time.Minute,
}, eng, nil) // nil clock means the wall clock
if err != nil { return err }
if err := j.Start(); err != nil { return err }
err = j.Run(ctx, func(res rosetta.Result) { report(res) })
```

`Tick` evaluates once and is legal only while running; a failed evaluation moves the job to `FAILED` and keeps the error. `Run` ticks on the configured interval until the context is cancelled (moving to `COMPLETED`) or the job leaves `RUNNING`. The engine is unchanged; a job calls `Evaluate` with its configuration.

## Subscription reports

`report.New` wraps one collection interval in an envelope: the subscription, the job, the collection time, envelope-level dimensions and the records. `Envelope.Frames` pages the records for streaming; the final frame carries `last: true`, and an empty interval still produces one empty final frame. `Envelope.ApplyDimensions` copies envelope dimensions onto records that do not set them.

```json
{
  "subscriptionId": "sub-1",
  "performanceMeasurementJobId": "job-1",
  "collectedAt": "2026-12-01T12:00:00Z",
  "measurementDimensions": {"site": "lab"},
  "records": [
    {
      "resourceId": "node-1",
      "performanceMeasureDefinitionId": "e999b96b-0004-579c-bc73-ab03f92663ab",
      "timeStamp": "2026-12-01T12:00:00Z",
      "measurementValue": 42,
      "isSuspect": false
    }
  ]
}
```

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

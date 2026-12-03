# Reporting semantics

How rosetta reports a measure that produces no records, and how it carries series dimensions. The PR #5313 design leaves both open (CNF-30141 meeting questions 9 and 10). rosetta already has working answers, and this page turns them into proposals for the SMO-facing API.

Nothing here changes rosetta's behavior. The "Proposed SMO behavior" column is a recommendation for the performance service, not something rosetta does today.

## How rosetta reports

Every `(mapping, cluster)` pair evaluates to one `Outcome` (`rosetta.go`) with three lists:

- **Records**: O-RAN `PerformanceMeasurementRecord`s, ready to deliver.
- **Rejections**: why this measure produced *no* records for this cluster. A rejected outcome has no records.
- **Diagnostics**: non-fatal notes. Records may still be present.

Rejections are about the whole measure on one cluster. Diagnostics are mostly about a single series. A series is dropped or flagged, and the rest of the measure is still reported.

## Proposed SMO behavior in brief

| Kind of outcome | Proposal |
|---|---|
| **Configuration refusals.** The measure can never produce data with this catalog and collector. | **Reject when the job is created** (HTTP 400 or 422 listing the measures), not at report time. A job should never be accepted with measures that will always be silent. |
| **Per-measure "no data".** The query ran, but there was nothing to report. | **Report an explicit status for that measure** in the report or stream message. Silence is ambiguous: the SMO can't tell "no data" from "not collected yet" or "dropped". |
| **Transient infrastructure failure.** Thanos or the inventory is unreachable. | **Raise the PM-job failure alarm** (already in the MVP) once it persists past a threshold, and report the measure's status as failed for that interval. |
| **Per-series notes.** | **Omit the series and keep the record count accurate.** Expose the details in job status or logs, not to the SMO. Suspect values keep `isSuspect: true`. |

## Rejection codes

"Trigger" names the function that issues the code. Function names are used instead of line numbers so the table doesn't go stale on every edit.

| Code | Trigger | Scope | Permanent or transient | Proposed SMO behavior |
|---|---|---|---|---|
| `DATA_UNAVAILABLE` | `evaluatePrepared` / `evaluateRangeOne` (`rosetta.go`): the query returned no series, or none survived validation (for example all values were NaN) | measure | transient (data) | explicit status `DATA_UNAVAILABLE` for that measure and interval |
| `AMBIGUOUS_SERIES` | `validate.NormalizeWith`: two series with the same identity and dimensions but different values (resultHandling `multipleSeriesPerIdentityAndDimensions`) | measure | usually persistent (collector topology), but data-driven | explicit status. If it repeats for N intervals, raise a data-quality alarm, because it needs a source filter or an aggregation override |
| `DISABLED` | `render.Render`: an override disabled the mapping (for example the 8 removed kube-state-metrics v1 names) | measure | permanent (catalog) | reject at job creation |
| `UNSUPPORTED` | `render.Render`: the mapping needs recording-rule provenance or BMC identity (9 mappings). Also issued when the querier can't do range reads | measure | permanent (catalog or deployment) | reject at job creation |
| `UNRESOLVED_SOURCE_BINDING` | `render.Render`: the mapping's channel has no verified source matchers (the 41 user-workload mappings on the legacy collector) | measure | permanent (collector) | reject at job creation |
| `EMPTY_SCOPE` | `stream` / `streamRange`: no clusters in scope. `render.Render` (through `scope`): a blank cluster or node name. rosetta never issues an unbounded query | job or measure | permanent when caused by the request, transient when the inventory scope empties | reject at creation for an empty request. Otherwise explicit status |
| `QUERY_FAILED` | `evaluatePrepared` / `evaluateRangeOne`: Thanos returned an error after retries (transport, 5xx, bad PromQL, or an invalid `max_source_resolution`) | measure, but usually affects the whole job | transient (infrastructure). Bad PromQL or config is permanent | PM-job failure alarm when it persists. Explicit status `FAILED` for the interval |
| `UNKNOWN_DEFINITION` | `stream` / `streamRange`: the requested definition ID isn't in the catalog | measure | permanent (request) | reject at job creation |
| `RESOLVER_FAILED` | `project.Project`: the inventory lookup returned an error | measure, but usually affects the whole job | transient (infrastructure) | same as `QUERY_FAILED`: alarm when it persists, explicit `FAILED` status |
| `NO_SERIES_RESOLVED` | `evaluatePrepared` / `evaluateRangeOne`: series came back, but none matched an inventory resource | measure | persistent when the join key is wrong, transient while the inventory catches up | explicit status. If it persists, it points at the join key (meeting question 12) |

## Diagnostic codes

| Code | Trigger | Scope | Effect on records | Proposed SMO behavior |
|---|---|---|---|---|
| `QUERY_WARNING` | `evaluatePrepared` / `evaluateRangeOne`: Thanos returned warnings, for example a partial response when `AllowPartialResponse` is on | measure | records still reported | mark the measure's records `isSuspect: true` (a proposal; rosetta doesn't do this today), or report a `PARTIAL` status |
| `UNRESOLVED_IDENTITY` | `project.Project`: one series matched no inventory resource (resultHandling `unresolvedResourceIdentity`: "omit and record diagnostic"). With `inventory.Resolver`, this includes a series whose `clusterID` differs from the resolved `nodeClusterId`; the detail then shows the `clusterID` | series | that series omitted | omit. Count in job status |
| `IDENTITY_AGGREGATION_DROPPED` | `noteIdentityAggregation`: the rendered expression's outermost aggregation does not group by every `resourceIdentityLabels` value, for example `sum by (cluster)` on a node measure. With `render.Options.AggregateByIdentity`, `render.Render` wraps the expression in `sum by` the identity labels instead | measure | records still reported; the risk is several series collapsing into one resource, or duplicate records when the identity label is absent | none at the SMO. The diagnostic means the mapping needs an aggregation override; fixing it in the catalog removes the duplicate-record risk |
| `SOURCE_SAMPLE_TIME_UNAVAILABLE` | `annotateSampleTimes`: `CaptureSourceSampleTime` or `SuppressDuplicateSamples` is on, but the querier does not support range reads or the range read failed | measure | records still reported, without `sourceSampleTime` | none (informational) |
| `DUPLICATE_SAMPLE_SUPPRESSED` | `evaluatePrepared`: every record's source sample time matched the previous evaluation of the same definition and resource, so this tick produced no records | measure | no records for this tick | none. Expected when the collection interval is shorter than the forwarding interval |
| `INPUT_TIME_SKEW` | `checkInputSkew`: a mapping with more than one source metric whose latest source samples are farther apart than `validate.Options.SampleSkewTolerance` (default five minutes) | measure | records still reported unless `Engine.SkipIncoherentInputs` is set | treat the measure as suspect for that interval; a persistent skew points at different scrape or forwarding cadences |
| `DATA_UNAVAILABLE` (as a diagnostic) | `evaluateRangeOne`: a range read where a grid step or a series has gaps | grid step or series | missing steps produce no record, never a zero | omit the steps. The record count per interval shows the gap |
| `NON_FINITE_VALUE` | `validate.NormalizeWith`: a NaN or ±Inf sample (resultHandling `nonFiniteValues`) | series | series omitted | omit. If every series is non-finite, the measure becomes `DATA_UNAVAILABLE` |
| `MISSING_IDENTITY_LABEL` | `validate.NormalizeWith`: the series lacks a `resourceIdentityLabels` label | series | series omitted | omit. Count in job status. This is a catalog or collector bug, not an SMO concern |
| `DEDUPLICATED_EQUIVALENT_SERIES` | `validate.NormalizeWith`: the same series was forwarded twice with equal values, and was merged | series | one record kept | none (informational) |
| `VALUE_OUT_OF_UNIT_RANGE` | `validate.checkRange`: the value is outside its unit's plausible range (for example a ratio above 1) | series | record kept with `isSuspect: true` | deliver with `isSuspect: true` (already the behavior) |
| `PERCENT_LOOKS_LIKE_RATIO` | `validate.applyConvention` / `checkRange`: a percent-unit measure whose values are all ≤ 1 | measure | records kept | none at the SMO. Catalog follow-up |
| `UNIT_CONVERTED` | `validate.applyConvention`: `Engine.Units` converted percent to ratio or back | measure | records carry `measurementDimensions.unit` | none (the unit travels with the record) |

## Alarms

`alarm.Definitions` maps every rejection and diagnostic code to a severity, a probable cause, a message and whether the condition is permanent. `alarm.FromOutcome` turns an outcome's codes into payloads; a permanent catalog or request defect produces `CLEAR` (the measure is rejected at job creation), and a transient condition produces `RAISE`.

```json
{
  "code": "DATA_UNAVAILABLE",
  "severity": "MINOR",
  "probableCause": "measurement data absent for the interval",
  "message": "No series were returned for this measure; the feature may be unused or the exporter idle.",
  "action": "RAISE",
  "performanceMeasureDefinitionId": "e999b96b-0004-579c-bc73-ab03f92663ab",
  "cluster": "spoke-1",
  "performanceMeasurementJobId": "job-1",
  "detail": "query returned no series",
  "at": "2026-12-01T12:00:00Z"
}
```

## Example output

Each block below is real `Outcome` JSON generated by `TestReportingDocExamples` (`reporting_doc_test.go`) from synthetic Thanos responses. Run `go test -run TestReportingDocExamples -update .` to regenerate it, and the test fails if the doc is stale.

`Rejection` and `Diagnostic` have no JSON tags, so they marshal with Go field names. Their SMO wire format is part of the proposal, not something rosetta defines.

**A record.** `clusterCpuCapacityCores` on `spoke-1`:

<!-- example:record -->
```json
{
  "DefinitionID": "7f296fc5-6727-532b-80d0-9614ece120c1",
  "Name": "clusterCpuCapacityCores",
  "Cluster": "spoke-1",
  "Records": [
    {
      "performanceMeasurementJobId": "job-1",
      "resourceId": "cluster-spoke-1",
      "resourceTypeId": "type-node-cluster",
      "performanceMeasurementDefinitionId": "7f296fc5-6727-532b-80d0-9614ece120c1",
      "timeStamp": "2026-11-30T21:00:00Z",
      "measurementValue": 16,
      "isSuspect": false
    }
  ],
  "Rejections": null,
  "Diagnostics": null
}
```
<!-- /example -->

**Dimensions.** `diskIoUtilization` on one node with two disks. Both records share `resourceId`, `performanceMeasurementDefinitionId` and `timeStamp`. Only `measurementDimensions.device` tells them apart. Without it, the SMO receives two different values for the same key.

<!-- example:dimensions -->
```json
{
  "DefinitionID": "2c509d85-1e8e-5fb6-851e-85249fefe413",
  "Name": "diskIoUtilization",
  "Cluster": "spoke-1",
  "Records": [
    {
      "performanceMeasurementJobId": "job-1",
      "resourceId": "node-worker-0",
      "resourceTypeId": "type-k8s-node",
      "performanceMeasurementDefinitionId": "2c509d85-1e8e-5fb6-851e-85249fefe413",
      "timeStamp": "2026-11-30T21:00:00Z",
      "measurementValue": 0.12,
      "isSuspect": false,
      "measurementDimensions": {
        "device": "sda"
      }
    },
    {
      "performanceMeasurementJobId": "job-1",
      "resourceId": "node-worker-0",
      "resourceTypeId": "type-k8s-node",
      "performanceMeasurementDefinitionId": "2c509d85-1e8e-5fb6-851e-85249fefe413",
      "timeStamp": "2026-11-30T21:00:00Z",
      "measurementValue": 0.57,
      "isSuspect": false,
      "measurementDimensions": {
        "device": "nvme0n1"
      }
    }
  ],
  "Rejections": null,
  "Diagnostics": null
}
```
<!-- /example -->

**`DATA_UNAVAILABLE`.** The query returned no series. rosetta never substitutes zero.

<!-- example:data-unavailable -->
```json
{
  "DefinitionID": "905dbfb9-2a7d-50f8-84bb-2c3cbf9b68b3",
  "Name": "clusterCpuUtilization",
  "Cluster": "spoke-1",
  "Records": null,
  "Rejections": [
    {
      "DefinitionID": "905dbfb9-2a7d-50f8-84bb-2c3cbf9b68b3",
      "Name": "clusterCpuUtilization",
      "Cluster": "spoke-1",
      "Code": "DATA_UNAVAILABLE",
      "Detail": "query returned no series"
    }
  ],
  "Diagnostics": null
}
```
<!-- /example -->

**`AMBIGUOUS_SERIES`.** Two Prometheus replicas forwarded different values for the same cluster. `prometheus` is a forwarding label and is dropped, so the series collide and the measure is rejected instead of rosetta picking one.

<!-- example:ambiguous-series -->
```json
{
  "DefinitionID": "905dbfb9-2a7d-50f8-84bb-2c3cbf9b68b3",
  "Name": "clusterCpuUtilization",
  "Cluster": "spoke-1",
  "Records": null,
  "Rejections": [
    {
      "DefinitionID": "905dbfb9-2a7d-50f8-84bb-2c3cbf9b68b3",
      "Name": "clusterCpuUtilization",
      "Cluster": "spoke-1",
      "Code": "AMBIGUOUS_SERIES",
      "Detail": "multiple series per identity and dimensions: 2 series for {cluster=\"spoke-1\"}{}"
    }
  ],
  "Diagnostics": null
}
```
<!-- /example -->

**`UNRESOLVED_IDENTITY`.** `worker-9` isn't in the inventory, so its series is omitted and noted, while `worker-0` is still reported.

<!-- example:unresolved-identity -->
```json
{
  "DefinitionID": "c8a7b0e0-4433-54a6-953f-fde0bfecff85",
  "Name": "memoryTotalBytes",
  "Cluster": "spoke-1",
  "Records": [
    {
      "performanceMeasurementJobId": "job-1",
      "resourceId": "node-worker-0",
      "resourceTypeId": "type-k8s-node",
      "performanceMeasurementDefinitionId": "c8a7b0e0-4433-54a6-953f-fde0bfecff85",
      "timeStamp": "2026-11-30T21:00:00Z",
      "measurementValue": 17179869184,
      "isSuspect": false
    }
  ],
  "Rejections": null,
  "Diagnostics": [
    {
      "DefinitionID": "c8a7b0e0-4433-54a6-953f-fde0bfecff85",
      "Name": "memoryTotalBytes",
      "Cluster": "spoke-1",
      "Code": "UNRESOLVED_IDENTITY",
      "Detail": "map[cluster:spoke-1 instance:worker-9]"
    }
  ]
}
```
<!-- /example -->

## Dimensions proposal

**The problem.** 245 of 308 mappings use `PRESERVE_ALL_REMAINING_LABELS`, and others list explicit `measurementDimensionLabels` such as `device`. A per-disk, per-interface or per-mountpoint measure yields several values for one `(resourceId, definitionId, timeStamp)`. The O-Cloud IM record (and PR #5313 §5.7 `MeasurementValue`) has no field to tell them apart.

rosetta carries them in `Record.MeasurementDimensions`, a string map that is omitted when empty, as shown above.

### Option A: a `measurementDimensions` map on the value (recommended)

```yaml
MeasurementValue:
  type: object
  required: [resourceId, performanceMeasurementDefinitionId, timeStamp, measurementValue]
  properties:
    resourceId: {type: string, format: uuid}
    performanceMeasurementDefinitionId: {type: string, format: uuid}
    timeStamp: {type: string, format: date-time}
    measurementValue: {type: number}
    isSuspect: {type: boolean}
    measurementDimensions:
      type: object
      additionalProperties: {type: string}
      description: >-
        Series dimensions that distinguish values of the same measure on the
        same resource (for example device, interface, mountpoint). Absent
        when the measure has none. Together with resourceId,
        performanceMeasurementDefinitionId and timeStamp it forms the
        record's unique key.
      example: {device: nvme0n1}
```

What a STREAM consumer sees: a top-level, documented field. It can key on `(resourceId, definitionId, dimensions, timeStamp)` without knowing anything about the deployment.

This is a deviation from v13 and needs to go to WG6 as a contribution. The performance dictionaries could also list each definition's dimension keys, so a consumer knows in advance that `diskIoUtilization` has `device`.

### Option B: the same data under `extensions`

```yaml
MeasurementValue:
  properties:
    # ... v13 fields unchanged ...
    extensions:
      type: object
      additionalProperties: true
      example:
        measurementDimensions: {device: nvme0n1}
```

What a STREAM consumer sees: v13-conformant records. The uniqueness key only works for consumers that know Red Hat's extension convention. A generic SMO de-duplicates or overwrites on `(resourceId, definitionId, timeStamp)` and silently keeps one disk.

Choose this if we must ship strict v13 for the Tech Preview. Treat it as a stopgap and push for Option A upstream.

### The third choice: aggregate the dimensions away

Sum or average over `device` (or similar) so that there is one value per resource. The costs:

- **Information is lost.** A single saturated disk disappears into a node average, and per-device capacity planning is no longer possible.
- **It's only safe for some mappings.** Summing works for counters and capacities (bytes, IOPS). It's wrong for ratios and utilizations: the mean of two disks' utilization isn't the node's utilization. Each mapping would need a reviewed aggregation override (rosetta's `SumBy` mechanism already does this for `clusterCpuCapacityCores`), which means 245 decisions.
- **It changes the definition's meaning.** It no longer matches the O-Cloud IM definition text for per-device measures.

**Recommendation:** Option A, with Option B as the Tech Preview fallback if strict v13 is required. Aggregate only where a mapping's definition is per-resource by intent, one override at a time.

## Decisions needed

Paste these into the meeting notes:

1. **Config-time refusals** (`DISABLED`, `UNSUPPORTED`, `UNRESOLVED_SOURCE_BINDING`, `UNKNOWN_DEFINITION`, empty scope): reject them when the PM job is created? *Proposed: yes, 4xx with the list of measures.*
2. **Per-measure "no data"** (`DATA_UNAVAILABLE`, `AMBIGUOUS_SERIES`, `NO_SERIES_RESOLVED`): an explicit status in the report or stream, or omit the measure? *Proposed: explicit status.*
3. **Transient failures** (`QUERY_FAILED`, `RESOLVER_FAILED`): do they map to the MVP PM-job failure alarm, and after how many failed intervals? *Proposed: yes, threshold to be decided.*
4. **Partial results** (`QUERY_WARNING`): mark records `isSuspect`, or report a `PARTIAL` status? *Proposed: `isSuspect: true`.*
5. **Per-series drops** (`UNRESOLVED_IDENTITY`, `NON_FINITE_VALUE`, `MISSING_IDENTITY_LABEL`): job status counters only, not delivered to the SMO? *Proposed: yes.*
6. **Dimensions:** Option A (`measurementDimensions` on `MeasurementValue`, a WG6 contribution), Option B (`extensions`, strict v13), or aggregate? *Proposed: A, with B as the Tech Preview fallback.*

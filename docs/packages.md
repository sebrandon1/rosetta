# Packages

| Package | Job |
|---|---|
| `catalog` | Loads the PR #5313 files, vendored unchanged under `catalog/data/` (see `SOURCE.md` for the commit). Also exposes the §9.6 Tier-0 set through `Catalog.Tier0()`. |
| `dictionary` | Projects the catalog into one entry per performance measure definition, grouped by class, with unit, type, description, dimensions and role. Definitions without a runnable mapping are listed separately. Deterministic order, suited to golden tests and dictionary consumers. |
| `overrides` | Our changes to the catalog, each with a reason and lab evidence, in `overrides.json`. |
| `scope` | Builds escaped label matchers. A scope may cover several clusters with one bounded `cluster=~` matcher. An empty scope is an error, never an unbounded query. |
| `render` | Fills in template variables. Refuses mappings whose source binding hasn't been verified, as the PR requires. Also checks that rate-like range selectors span at least two collection intervals. |
| `thanos` | `Querier` interface, an HTTP client, and a fixture replayer for tests. |
| `thanosmock` | An HTTP server over a `thanos.Fixture` for `/api/v1/query` and `/api/v1/query_range`, with scenario switches for absent metrics, partial responses, repeated timestamps and skewed inputs. For tests and downstream consumers, with no external dependency. |
| `validate` | Applies the PR's dimension policy and `resultHandling` rules to the query results. |
| `project` | `Resolver` interface (inventory lookup) and the O-RAN record shape. |
| `inventory` | `Resolver` backed by the O2IMS cluster and inventory APIs: NodeCluster by name, node by ClusterResource name, PhysicalServer through `resourceId` or a BareMetalHost name parsed from `node_name`. Lists are cached for 60s. |
| `spoof` | Deterministic fake Thanos responses and an accept-anything resolver, so the whole catalog can run with no lab (used by tests and `rosetta demo`). |
| `alarm` | Maps every rejection and diagnostic code to an alarm definition (severity, probable cause, message, permanence) and builds payloads with a `RAISE` or `CLEAR` action. A test fails if a code has no definition. |
| `job` | A measurement job: configuration, an explicit state machine (pending, running, suspended, completed, failed) with a transition table, and a tick scheduler that calls `Engine.Evaluate` per interval with an injectable clock. |
| `report` | Subscription and report envelope types, record framing for streaming, and a paging helper. No transport dependency; file delivery is out of scope. |

## Choices worth reviewing

- **Join on cluster name, not `clusterID`.** Series computed by hub rules don't carry `clusterID`. The `Resolver` looks clusters up by name. When a series does carry `clusterID`, it is passed to the resolver as a cross-check only: `inventory.Resolver` drops the series if it differs from `nodeClusterId`. On the lab hub, all 332 checked series matched ([resolver-lab-2026-12.md](resolver-lab-2026-12.md)).
- **Dimensions follow the PR's policy.** 245 mappings use `PRESERVE_ALL_REMAINING_LABELS`, so per-pod or per-device series are separate dimensions, not duplicates. Only ACM forwarding labels are dropped (`receive`, `tenant_id`, `prometheus`, `clusterID`, `clusterType`).
- **Equal duplicates are merged, conflicting ones are rejected.** The same series forwarded twice (with and without a `prometheus` label) collapses into one when the values match. If the values differ, the mapping is rejected (`AMBIGUOUS_SERIES`).
- **Units convert only on request.** Percent and ratio are mixed in the catalog. By default rosetta reports values as the source supplies them and flags percent values that look like ratios. Set `Engine.Units` to convert percent to ratio (or the reverse); converted records carry the resulting unit in `measurementDimensions["unit"]`.
- **Raw data and no partial responses by default.** `thanos.Client` sends `max_source_resolution=0s` and `partial_response=false`, so values are never downsampled aggregates and a missing store fails the query instead of dropping series. The CNF-30141 notes propose `auto`. Both are configurable (`MaxSourceResolution`, `AllowPartialResponse`); see [usage.md](usage.md#resolution-and-partial-responses).
- **Source bindings are explicit.** `LegacyCollectorBindings()` declares that the default allowlist channel needs no extra matchers under the legacy collector, which was verified on a live hub. The user-workload channel stays unresolved, so those 41 mappings are refused: on the lab hub the two channels cannot be told apart (35 shared metric names, no channel label), which is recorded in [uwl-channel-evidence.md](uwl-channel-evidence.md). `MCOABindings()` is there for a collector that does distinguish them.

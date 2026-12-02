# rosetta

[![CI](https://github.com/sebrandon1/rosetta/actions/workflows/ci.yaml/badge.svg)](https://github.com/sebrandon1/rosetta/actions/workflows/ci.yaml)
[![Integration](https://github.com/sebrandon1/rosetta/actions/workflows/integration.yaml/badge.svg)](https://github.com/sebrandon1/rosetta/actions/workflows/integration.yaml)

**rosetta makes an O-RAN O2IMS performance measurement request executable.**

O-RAN's Performance Management API defines what a measurement request looks like, and the O2IMS mapping catalog defines what each measurement means — its PromQL template, identity labels, dimensions and units. What is missing is the part that runs it. rosetta is that part: give it catalog measures and a cluster scope, and it renders them into safe PromQL against the Thanos that ACM Observability already runs on the hub, applies the catalog's result-handling rules, and returns O-RAN `PerformanceMeasurementRecord`s — or a precise reason a measure produced nothing (`DATA_UNAVAILABLE`, `AMBIGUOUS_SERIES`, …).

The leverage is that ~250 already-designed O-RAN measures become queries over data you already collect, with identity, dimension and ambiguity semantics enforced consistently instead of reimplemented per measurement. Every rendered query is checked against a live Thanos on every PR (and against a real OpenShift Thanos querier when the pull secret is configured), not only against fixtures — see [live integration](docs/integration.md).

It is a prototype of the **translation engine** from the O2IMS Performance API proposal (§5.8.4), built on the mapping catalog from [openshift-kni/oran-o2ims#5313](https://github.com/openshift-kni/oran-o2ims/pull/5313) as-is.

## How it works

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
 thanos                   instant query: raw resolution, no partial responses (configurable)
        │
        ▼
 validate                 the PR's resultHandling rules: dimensions, dedupe, ambiguity, unit range
        │
        ▼
 project                  series identity → inventory resource → PerformanceMeasurementRecord
```

To try it without writing code, use [rosetta-cli](https://github.com/sebrandon1/rosetta-cli), which imports this library through `go.mod`. `rosetta demo` runs offline on spoofed data.

## Quick start

```go
cat, _ := rosetta.NewDefaultCatalog()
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
```

## Guides

| Guide | Description |
|-------|-------------|
| [Usage](docs/usage.md) | Evaluating, streaming, query sharing, range reads, and the presence check |
| [Reporting semantics](docs/reporting-semantics.md) | What each rejection and diagnostic code means, proposed SMO behavior, and the dimensions proposal |
| [Packages](docs/packages.md) | What each package does and the design choices behind it |
| [Catalog](docs/catalog.md) | Vendored catalog, overrides, coverage, and re-vendoring |
| [Live integration](docs/integration.md) | Conformance and seeded end-to-end runs against real kind and OpenShift clusters |
| [Development](docs/development.md) | Tests, golden files, and fixtures |

## Out of scope (for now)

Automatic presence guards (the on-demand `CheckPresence` is supported) and downsampled reads. Range reads themselves are supported. Subscriptions and reporting. A real inventory resolver. A verified user-workload source binding (see [docs/uwl-channel-evidence.md](docs/uwl-channel-evidence.md)). Any change to oran-o2ims.

# rosetta

[![CI](https://github.com/sebrandon1/rosetta/actions/workflows/ci.yaml/badge.svg)](https://github.com/sebrandon1/rosetta/actions/workflows/ci.yaml)

rosetta is a Go library. It turns O-RAN O2IMS performance measurement requests into PromQL against ACM Observability's Thanos, then turns the results back into O-RAN `PerformanceMeasurementRecord`s.

It is a prototype of the **translation engine** from the O2IMS Performance API proposal (§5.8.4). It uses the mapping catalog from [openshift-kni/oran-o2ims#5313](https://github.com/openshift-kni/oran-o2ims/pull/5313) as-is.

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
| [Usage](docs/usage.md) | Evaluating, streaming, query sharing, and range reads |
| [Packages](docs/packages.md) | What each package does and the design choices behind it |
| [Catalog](docs/catalog.md) | Vendored catalog, overrides, coverage, and re-vendoring |
| [Development](docs/development.md) | Tests, golden files, and fixtures |

## Out of scope (for now)

Automatic presence guards and downsampled reads. Range reads themselves are supported. Subscriptions and reporting. A real inventory resolver. A verified user-workload source binding (see [docs/uwl-channel-evidence.md](docs/uwl-channel-evidence.md)). Any change to oran-o2ims.

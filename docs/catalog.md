# Catalog

The catalog is the mapping catalog from [openshift-kni/oran-o2ims#5313](https://github.com/openshift-kni/oran-o2ims/pull/5313), vendored unchanged under `catalog/data/`. `catalog/data/SOURCE.md` records the exact commit. Don't edit the JSON; express changes through `overrides/overrides.json`.

## Overrides on top of PR #5313

| Mapping | Change | Why |
|---|---|---|
| `clusterCpuCapacityCores`, `clusterMemoryCapacityBytes` | `sum by (cluster)` | The source rule is split by node role. On the lab hub it returned 24 + 108 cores as two series, and without the sum the PR's own ambiguity rule rejects the mapping. |
| 8 legacy kube-state-metrics names (e.g. `kube_node_status_capacity_pods`) | disabled | Removed in kube-state-metrics v2, and no series exist on the lab clusters. |

Lab evidence: [CNF-30141 findings gist](https://gist.github.com/sebrandon1/de069b79d50d8901b270c045b0aee27f).

To refresh the vendored catalog from an oran-o2ims checkout, run `make sync-catalog REF=<git ref> [REPO=<path>]`. It copies the four JSON files, rewrites `catalog/data/SOURCE.md`, regenerates the Tier-0 golden file and runs the tests.

## Catalog quality checks

`catalog.Check` validates the loaded catalog without refusing to load it. It reports findings for
missing required fields (name, class, unit), unit disagreement between definitions that share a
measurement name, unknown measure-set roles or dimension policies, mappings whose class differs
from their definition, dimension labels that are blank, duplicated or also an identity label, and
publishable flags that disagree with the standards-validation fields. Each finding carries a
severity; the report also counts the publishable definitions.

`make check-catalog` prints the report and fails CI only on error-severity findings. The embedded
draft catalog currently yields no errors and 46 warnings, all definitions without a
`measurementUnit`; that is the set of measures whose dictionary metadata is incomplete.

## Catalog coverage today

With legacy-collector bindings, the 308 mappings break down as:

| Outcome | Count |
|---|---:|
| Render and run | 257 |
| Refused: user-workload source binding not verified | 41 |
| Refused: out of scope for this version (recording-rule provenance) | 2 |
| Disabled by override | 8 |

The 7 `baremetal_*` mappings became runnable when PhysicalServer identity started resolving through BareMetalHost inventory (#58). The lab presence run below predates that, when 250 mappings were runnable.

On the lab hub, 179 of those 250 runnable measures have source data. The other 71 are absent mostly because a feature isn't in use (52 are virtualization measures on a cluster with no VMs), and 4 use metric names that upstream has renamed. See [presence-lab-2026-12.md](presence-lab-2026-12.md).

On spoofed data, the whole-catalog test in `make test` runs all 308 metrics end to end, and every one produces records. To do that, the test (and only the test):
- treats the user-workload channel, recording-rule provenance and BareMetalHost identity as verified, which covers 50 mappings;
- re-enables the 8 deprecated names.

Production code still refuses or disables those 58 until the checks are done for real, and `TestEvaluateRejections` covers that.

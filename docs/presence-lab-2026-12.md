# Catalog presence on the lab hub (2026-12)

Run on 2026-12-02 with `make presence` (`Engine.CheckPresence`, see [usage.md](usage.md#presence-check)) against a read-only lab hub, through a port-forward to the hub's Thanos query service. It answers one question for the CNF-30141 meeting: **of the catalog measures rosetta can run, how many have source data on a real hub?**

## Environment

| Item | Version |
|---|---|
| Hub and spoke OpenShift | 4.22 (nightly 2026-11-03) |
| ACM | 2.17.4 |
| MCE | 2.17.5 |
| Cluster Observability Operator | 1.5.5 |
| Collector | legacy `metrics-collector`, interval 300s (no MCOA) |
| O-Cloud Manager | 4.22.3 |
| Clusters checked | one multi-node spoke, and `local-cluster` (the SNO hub) |
| Lookback | 15m (3 × the 5m forwarding interval) |
| Bindings | `render.LegacyCollectorBindings()` |

## Result

| Status | Reason | Measures |
|---|---|---:|
| PRESENT | | 179 |
| ABSENT | | 71 |
| NOT_RUNNABLE | `UNRESOLVED_SOURCE_BINDING` (user-workload channel) | 41 |
| NOT_RUNNABLE | `UNSUPPORTED` (recording-rule provenance, BMC identity) | 9 |
| NOT_RUNNABLE | `DISABLED` (removed kube-state-metrics v1 names) | 8 |
| QUERY_FAILED | | 0 |

**179 of the 250 runnable measures (72%) have data on this hub.** By class:

| Class | Present | Absent | Not runnable |
|---|---:|---:|---:|
| NodeCluster | 126 | 63 | 47 |
| KubernetesNode | 40 | 8 | 4 |
| PhysicalServer | 13 | 0 | 7 |

Per cluster, the spoke has 163 measures with data and `local-cluster` has 159. Of the 179 present measures, 36 have data on only one of the two clusters. Most of these are hub-only or spoke-only by design: the `mce_hs_addon_*` HyperShift gauges exist only on the hub, and the `acm_rs:cluster:*` right-sizing series exist only for the managed spoke. A few `container_*` and `kube_pod_container_resource_*` series are forwarded only for the spoke on this hub.

## Why the 71 are absent

Every missing source metric is in the hub's `observability-metrics-allowlist`. So **no measure is absent because of the allowlist**: the series are simply not produced on these clusters. Where it says "checked on the spoke", the metric name was queried directly on the spoke's in-cluster Prometheus.

| Cause | Measures | Sources | Evidence |
|---|---:|---|---|
| OpenShift Virtualization in use, but no VMs | 52 | `kubevirt_vm*`, `kubevirt_vmi*`, `cnv:vmi_status_running:count`, `acm_rs_vm:*`, `kube_pod_labels` | The spoke runs the HyperConverged operator but has no VMIs. The allowlist forwards `kube_pod_labels` only for `label_vm_kubevirt_io_name!=""`, so it is VM-only too (310 series exist on the spoke). |
| Feature not in use | 5 | `descheduler:*` (3), `mce_hs_addon_hosted_control_planes_status_gauge`, `mce_hs_addon_request_based_hcp_capacity_current_gauge` | No descheduler operator is installed, and the hub hosts no hosted control planes. The other `mce_hs_addon_*` gauges are present. |
| Deprecated upstream (renamed) | 4 | `etcd_object_counts`, `kubelet_running_container_count`, `kubelet_runtime_operations`, `coredns_forward_responses_total` | Checked on the spoke: the old names have 0 series, and their replacements have data (`apiserver_storage_objects`, `kubelet_running_containers`, `kubelet_runtime_operations_total`, `coredns_proxy_*`). |
| Recording rule or state with no output | 7 | `instance:node_filesystem_usage:sum`, `cluster_health_components_map`, `acm_rs:namespace:{cpu,memory}_request_hard`, `{cluster,policy}:policy_governance_info:propagated_noncompliant_count`, `policyreport_info` | The first two have 0 series on the spoke under OpenShift 4.22. The others depend on state the lab doesn't have: namespace hard quotas, non-compliant policies, and Insights policy reports. |
| Hardware or kernel | 3 | `node_pressure_memory_waiting_seconds_total` (2 measures), `node_accelerator_card_info` | The PSI metrics have 0 series on the spoke (RHCOS doesn't enable PSI by default). The lab has no accelerator cards. |
| BareMetalHost / hardware telemetry | 0 | | The 13 runnable PhysicalServer measures are all present. The BMC-identity ones are among the 9 `UNSUPPORTED`. |

## What this means

- **The deprecated four should be disabled or renamed in the catalog**, the same way the 8 kube-state-metrics v1 names already are. This is a candidate addition to meeting question 6.
- **52 of the 71 are virtualization measures.** Whether a measure is advertised to an SMO should depend on the cluster: a performance dictionary that lists every catalog measure will offer VM measures on clusters that have no VMs. Presence gives the data for that decision. Running it automatically before every `Evaluate` is out of scope here.
- **Absent doesn't mean broken.** Measures in the "state" rows (policy, quota, Insights) start producing data as soon as the state exists. A presence check at job creation should warn, not refuse.
- Presence checks the source metric names and source-binding matchers, not the full rendered query. A present measure can still be rejected later with `DATA_UNAVAILABLE` when its PromQL filters more narrowly.

## Reproducing

```sh
oc -n open-cluster-management-observability port-forward svc/observability-thanos-query 9090:9090 &
THANOS_URL=http://localhost:9090 CLUSTERS=<spoke>,local-cluster make presence
# full report:
THANOS_URL=http://localhost:9090 CLUSTERS=<spoke>,local-cluster PRESENCE_ARGS=-json make presence
```

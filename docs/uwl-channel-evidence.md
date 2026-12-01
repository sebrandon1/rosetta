# User-workload source binding: lab evidence

Checked 2026-12-01 on a read-only SNO lab hub running Cluster Observability
Operator 1.5.5 with the legacy `metrics-collector-deployment`. No
`MultiClusterObservabilityAddon` resource exists on that hub, so this is not a
MCOA deployment.

## What was checked

1. **Do the two allowlists share metric names?** 35 of the 41 source metrics
   used by `uwl_metrics_list.yaml` mappings also appear in the
   `metrics_list.yaml` set. Examples: `ALERTS`,
   `etcd_debugging_mvcc_db_total_size_in_bytes`,
   `apiserver_request_duration_seconds:histogram_quantile_99`.
2. **Is there a label that says which allowlist a series came from?** No.
   Forwarded series carry `cluster`, `clusterID`, `clusterType` (local cluster
   only), `receive` and `tenant_id`, plus whatever labels the original series
   had (`job`, `namespace`, `pod`, ...). There is no `prometheus`, channel or
   allowlist label, and no separate remote-write marker.
3. **Spot checks.** `active_streams_lease:grpc_server_handled_total:sum` and
   `apiserver_request_duration_seconds:histogram_quantile_99` each return one
   series per cluster, with different values per cluster and no distinguishing
   label. `etcd_debugging_mvcc_db_total_size_in_bytes` returns the per-pod
   series from `openshift-etcd`, which is the platform copy.

## Conclusion

The user-workload channel cannot be told apart from the platform channel on
this hub. Because 35 of the 41 metrics are shared, an empty matcher set for
`uwl_metrics_list.yaml` would let a user-workload measure read platform series
and vice versa. The catalog's `sourceBindingPolicy` forbids guessing, so the
41 mappings stay refused, and `render.LegacyCollectorBindings()` keeps binding
only `metrics_list.yaml`.

`render.MCOABindings(platform, userWorkload)` exists for a collector that
*can* prove the distinction (for example a MCOA deployment that forwards the
two allowlists under different labels). Do not populate it from this hub.

## Reproducing

Read-only queries against the hub's Thanos query deployment:

```sh
oc -n open-cluster-management-observability exec \
  $(oc -n open-cluster-management-observability get pod -l app.kubernetes.io/name=thanos-query -o name) \
  -- curl -sG --data-urlencode 'query={__name__="<metric>"}' http://localhost:9090/api/v1/query
```

The counts above come from comparing `sourceMetrics` in
`catalog/data/prometheus-mappings.json` per `sourceChannel`.

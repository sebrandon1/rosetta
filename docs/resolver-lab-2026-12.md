# Inventory resolver on the lab hub (2026-12)

Run on 2026-12-02 with `make resolve` (`hack/resolve`). It evaluates the Tier-0 measures, plus the PhysicalServer measures that share their names, against the lab hub's Thanos, with `inventory.Resolver` reading the hub's O2IMS API. It was a read-only run through port-forwards. The token came from the dev `test-client` service account, with a 2h `oc create token`.

It answers meeting question 13: **can rosetta join on the cluster name, and is that name unique in the O2IMS inventory?**

## Environment

| Item | Value |
|---|---|
| O-Cloud Manager | 4.22.3 |
| ACM | 2.17.4, legacy `metrics-collector` |
| API paths | `/O2ims_infrastructureCluster/v1` and `/O2ims_infrastructureInventory/v2` |
| Inventory | 2 NodeClusters: a 5-node spoke and `local-cluster` (the SNO hub). 5 ClusterResources, all on the spoke. 0 resource pools. |

## Result

| Class | Records | Unresolved series | Rejections |
|---|---:|---:|---|
| NodeCluster | 12 | 0 | none |
| KubernetesNode | 165 | 52 | `NO_SERIES_RESOLVED` × 14 (every node measure on `local-cluster`) |
| PhysicalServer | 0 | 107 | `NO_SERIES_RESOLVED` × 22 (every measure, both clusters) |
| `RESOLVER_FAILED` | | | 0 |

- **NodeCluster:** all 6 cluster measures resolved on both clusters.
- **KubernetesNode:** every series from the spoke's 5 nodes resolved. The Thanos `instance` label equals the ClusterResource `name` (the node FQDN) on all of them. That confirms the earlier lab finding, this time through the real API.

## Answers

- **Duplicate cluster names: none.** Both NodeCluster names are unique. The resolver still treats a duplicate as an error (`ErrAmbiguous`, naming both `nodeClusterId`s), because two clusters with the same name would make the name join unsafe. Uniqueness is the hub's ManagedCluster-name rule, not something O2IMS enforces.
- **clusterID cross-check: 332 series checked, 0 mismatched.** On this hub, the ACM `clusterID` label equals the O2IMS `nodeClusterId` for both clusters. So the doc's `clusterID → nodeClusterId` join would also have worked here, for every series that carries `clusterID`. Joining on the name is still required, because series computed by hub rules don't carry `clusterID`. Keeping the clusterID check as a cross-check costs nothing.

## Every unresolved identity, and why

| Unresolved | Series | Cause |
|---|---:|---|
| KubernetesNode on `local-cluster` (the hub's one node) | 52 | The hub's NodeCluster has an empty `clusterResourceIds`: O-Cloud Manager doesn't inventory the hub's own nodes. Node measures for the hub can't resolve. Its cluster measures do. |
| PhysicalServer on the spoke (5 nodes) | 74 | Every spoke ClusterResource has `resourceId` set to the nil UUID (`00000000-…`), and the inventory has no resource pools. The spoke wasn't hardware-provisioned by O-Cloud Manager, so no ClusterResource → Resource link exists. The resolver treats the nil UUID as unset. |
| PhysicalServer on `local-cluster` | 33 | Same as above, and the hub has no ClusterResources at all. |

The PhysicalServer path is written and unit tested (a set `resourceId`, a nil one, and a `resourceId` shared between ClusterResources). It needs a hardware-provisioned cluster before it can be validated on a lab (meeting question 19).

## Known gaps

- The spoke only appears in the O2IMS cluster API because it has a placeholder `templateId` label (CNF-30141 doc §7). A cluster provisioned through a real ProvisioningRequest is still needed for an end-to-end check.
- The O2IMS list endpoints return plain arrays: the API defines no `nextpage_opaque_marker`. The resolver makes one request per list and caches it for 60s. If paging is added to the API, the client will need to follow it.
- The O2IMS route returned 503 from outside the lab during this run, so the cluster and inventory servers were reached through two port-forwards (`O2IMS_INVENTORY_URL`).

## Reproducing

```sh
oc -n open-cluster-management-observability port-forward svc/observability-thanos-query 9090:9090 &
oc -n oran-o2ims port-forward svc/cluster-server 8443:8443 &
oc -n oran-o2ims port-forward svc/resource-server 8444:8443 &
export THANOS_URL=http://localhost:9090 O2IMS_URL=https://localhost:8443 O2IMS_INVENTORY_URL=https://localhost:8444
export O2IMS_TOKEN=$(oc -n oran-o2ims create token test-client --duration=1h)
make resolve RESOLVE_ARGS="-insecure -physical"
```

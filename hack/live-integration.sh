#!/usr/bin/env bash
# Live integration driver: seed (kind), port-forward, then run the tagged tests.
#
# Usage: hack/live-integration.sh kind|ocp
#
# Assumes a cluster is already up:
#   kind: quick-k8s with enableClusterMonitoring (kube-prometheus + thanos-query)
#   ocp:  quick-ocp with enableClusterMonitoring (openshift-monitoring thanos-querier)
set -euo pipefail

mode="${1:-}"
case "$mode" in
  kind | ocp) ;;
  *) echo "usage: $0 kind|ocp" >&2; exit 2 ;;
esac

workdir="$(mktemp -d)"
pf_pid=""
cleanup() { if [ -n "$pf_pid" ]; then kill "$pf_pid" 2>/dev/null || true; fi; }
trap cleanup EXIT

curl_base=(--max-time 5 --silent --show-error)
auth=()

if [ "$mode" = "kind" ]; then
  ns=monitoring svc=thanos-query local_port=10902 remote_port=9090
  url="http://127.0.0.1:${local_port}"
  export ROSETTA_INTEGRATION_MODE=kind
  export ROSETTA_INTEGRATION_TLS_INSECURE=0
  export ROSETTA_INTEGRATION_SEED=1
  export ROSETTA_INTEGRATION_CLUSTER="${ROSETTA_INTEGRATION_CLUSTER:-rosetta-kind}"
  export ROSETTA_INTEGRATION_NODE="${ROSETTA_INTEGRATION_NODE:-rosetta-worker-0}"

  # One Prometheus replica: no prometheus_replica duplicate series, less RAM.
  kubectl -n monitoring patch prometheus k8s --type=merge -p '{"spec":{"replicas":1}}'
  kubectl -n monitoring rollout status statefulset/prometheus-k8s --timeout=300s

  # kube-prometheus must discover ServiceMonitors in all namespaces.
  kubectl -n monitoring get prometheus k8s -o json | jq -e \
    '((.spec.serviceMonitorSelector // {})|length)==0 and ((.spec.serviceMonitorNamespaceSelector // {})|length)==0' >/dev/null

  kubectl apply -f integration/manifests/seeded-exporter.yaml
  kubectl -n monitoring rollout status deployment/rosetta-seed-exporter --timeout=180s
else
  ns=openshift-monitoring svc=thanos-querier local_port=9091 remote_port=9091
  url="https://127.0.0.1:${local_port}"
  curl_base+=(-k)
  token="${ROSETTA_INTEGRATION_TOKEN:-}"
  [ -n "$token" ] || token="$(oc whoami -t 2>/dev/null || true)"
  [ -n "$token" ] || token="$(oc config view --raw -o jsonpath='{.users[0].user.token}' 2>/dev/null || true)"
  if [ -z "$token" ]; then
    echo "could not obtain an OpenShift token" >&2
    exit 1
  fi
  auth=(-H "Authorization: Bearer ${token}")
  export ROSETTA_INTEGRATION_MODE=ocp
  export ROSETTA_INTEGRATION_TLS_INSECURE=1
  export ROSETTA_INTEGRATION_TOKEN="$token"
  export ROSETTA_INTEGRATION_SEED=0
  export ROSETTA_INTEGRATION_CLUSTER="${ROSETTA_INTEGRATION_CLUSTER:-rosetta-conformance}"
fi

kubectl -n "$ns" port-forward --address 127.0.0.1 "svc/$svc" "${local_port}:${remote_port}" \
  >"$workdir/port-forward.log" 2>&1 &
pf_pid=$!

ready=0
for _ in $(seq 1 90); do
  if curl "${curl_base[@]}" ${auth[@]+"${auth[@]}"} -G --data-urlencode 'query=vector(1)' \
    "${url}/api/v1/query" >/dev/null 2>&1; then
    ready=1
    break
  fi
  if ! kill -0 "$pf_pid" 2>/dev/null; then
    cat "$workdir/port-forward.log" >&2
    echo "port-forward exited" >&2
    exit 1
  fi
  sleep 2
done
if [ "$ready" != 1 ]; then
  cat "$workdir/port-forward.log" >&2
  echo "query API not ready" >&2
  exit 1
fi

if [ "$mode" = "kind" ]; then
  seed_query="cluster:capacity_cpu_cores:sum{cluster=\"${ROSETTA_INTEGRATION_CLUSTER}\"}"
  seeded=0
  for _ in $(seq 1 60); do
    if curl "${curl_base[@]}" -G --data-urlencode "query=${seed_query}" "${url}/api/v1/query" |
      jq -e '(.data.result | length) >= 1' >/dev/null 2>&1; then
      seeded=1
      break
    fi
    sleep 5
  done
  if [ "$seeded" != 1 ]; then
    kubectl -n monitoring get servicemonitor rosetta-seed-exporter -o yaml >&2 || true
    kubectl -n monitoring logs deployment/rosetta-seed-exporter --tail=50 >&2 || true
    curl "${curl_base[@]}" -G --data-urlencode \
      'query=count by (cluster, exported_cluster) ({__name__=~"node_memory_MemTotal_bytes|cluster:capacity_cpu_cores:sum"})' \
      "${url}/api/v1/query" >&2 || true
    echo "seeded series never became queryable" >&2
    exit 1
  fi
fi

export ROSETTA_INTEGRATION_URL="$url"
make integration

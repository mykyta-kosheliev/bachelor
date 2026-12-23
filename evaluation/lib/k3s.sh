#!/usr/bin/env bash

source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

APP=mock-api
NAMESPACE=default
NODE_PORT=30000
SPEC_DIR=$REPO_DIR/configs/k3s
KUBECONFIG_FILE=/etc/rancher/k3s/k3s.yaml
CONTAINERD_PATTERN='^containerd *$'
SHIM_PATTERN='^[^ ]*containerd-shim-runc-v2 .*-namespace k8s\.io'
MASTER_PATTERNS=('^[^ ]*k3s server' "$CONTAINERD_PATTERN" "$SHIM_PATTERN")
WORKER_PATTERNS=('^[^ ]*k3s agent' "$CONTAINERD_PATTERN" "$SHIM_PATTERN")
SERVICE_CREATED=0

setup() {
  local scenario=$1 header=$2 key version

  load_config MASTER_IP WORKER_K_IP WORKER_K_SSH
  WORKER_SSH=$WORKER_K_SSH
  init k3s "$scenario" "$header"

  for key in certificate-authority-data client-certificate-data client-key-data; do
    sudo -n sed -n "s/^ *$key: *//p" "$KUBECONFIG_FILE" | base64 -d > "$WORKDIR/$key"
    [[ -s $WORKDIR/$key ]] || die "$key missing in $KUBECONFIG_FILE"
  done
  K8S=$(sudo -n sed -n 's/^ *server: *//p' "$KUBECONFIG_FILE")
  DEPLOYMENT_URL=$K8S/apis/apps/v1/namespaces/$NAMESPACE/deployments/$APP
  SERVICE_URL=$K8S/api/v1/namespaces/$NAMESPACE/services/$APP
  PODS_URL=$K8S/api/v1/namespaces/$NAMESPACE/pods?labelSelector=app%3D$APP

  kapi "$K8S/readyz" >/dev/null || die "k3s API server is not reachable at $K8S"
  kapi "$K8S/api/v1/nodes" | jq -e --arg ip "$WORKER_K_IP" 'any(.items[];
      any(.status.addresses[]; .address == $ip) and
      any(.status.conditions[]; .type == "Ready" and .status == "True"))' >/dev/null ||
    die "node $WORKER_K_IP is not Ready"
  check_processes master "${MASTER_PATTERNS[@]:0:2}"
  install_remote_sampler
  check_processes worker "${WORKER_PATTERNS[@]:0:2}"

  for version in 1 2; do
    worker sudo -n k3s crictl pull "$MASTER_IP:5000/$APP:v$version" >/dev/null || die "cannot pull $APP:v$version on the worker"
  done

  if [[ $(kapi_code "$SERVICE_URL") == 404 ]]; then
    kapi -X PATCH -H 'Content-Type: application/apply-patch+yaml' --data-binary @"$SPEC_DIR/service.yaml" \
      "$SERVICE_URL?fieldManager=evaluation&force=true" >/dev/null
    SERVICE_CREATED=1
  fi

  k3s_reset
}

setup_cleanup() {
  [[ -n ${K8S:-} ]] || return 0
  ( k3s_reset ) || log "cleanup of $APP failed"
  if (( SERVICE_CREATED )); then
    kapi_code -X DELETE "$SERVICE_URL" >/dev/null
  fi
}

kapi() {
  curl -sf -m 5 --cacert "$WORKDIR/certificate-authority-data" --cert "$WORKDIR/client-certificate-data" \
    --key "$WORKDIR/client-key-data" "$@"
}

kapi_code() {
  curl -s -m 5 -o /dev/null -w '%{http_code}' --cacert "$WORKDIR/certificate-authority-data" \
    --cert "$WORKDIR/client-certificate-data" --key "$WORKDIR/client-key-data" "$@" || true
}

k3s_spec() {
  local version=$1 replicas=$2 file=$WORKDIR/deployment-v$1-$2.yaml
  sed -e "s/<MASTER_IP>/$MASTER_IP/g" -e "s/^  replicas: .*/  replicas: $replicas/" \
    "$SPEC_DIR/deployment-v$version.yaml" > "$file"
  echo "$file"
}

k3s_apply() {
  kapi -X PATCH -H 'Content-Type: application/apply-patch+yaml' --data-binary @"$1" \
    "$DEPLOYMENT_URL?fieldManager=evaluation&force=true" >/dev/null
}

k3s_pods() { kapi "$PODS_URL"; }

k3s_gone() {
  [[ $(kapi_code "$DEPLOYMENT_URL") == 404 ]] || return 1
  k3s_pods | jq -e '.items | length == 0' >/dev/null
}

k3s_reset() {
  kapi_code -X DELETE -H 'Content-Type: application/json' -d '{"propagationPolicy":"Background"}' "$DEPLOYMENT_URL" >/dev/null
  wait_for "$APP removed" k3s_gone
  sleep "$COOLDOWN_SECONDS"
}

K3S_READY_POD='
  .metadata.deletionTimestamp == null and .status.phase == "Running" and
  any(.status.conditions[]?; .type == "Ready" and .status == "True")'

k3s_ready() {
  local replicas=$1 version=$2 ip
  local -a ips
  mapfile -t ips < <(k3s_pods | jq -r --argjson replicas "$replicas" --arg version "$version" "
    select((.items | length) == \$replicas and all(.items[]; $K3S_READY_POD and
      (.spec.containers[0].image | endswith(\":v\" + \$version))))
    | .items[].status.podIP")
  (( ${#ips[@]} == replicas )) || return 1
  for ip in "${ips[@]}"; do
    ping_version "http://$ip:3000" "$version" || return 1
  done
}

k3s_deploy() {
  k3s_apply "$(k3s_spec "$1" "$2")"
  wait_for "$2 x v$1 ready" k3s_ready "$2" "$1"
}

k3s_running() {
  k3s_pods | jq -r '.items[0] | "\(.metadata.name) \(.status.podIP) \(.status.containerStatuses[0].restartCount)"'
}

k3s_recovered() {
  local name=$1 restarts=$2
  k3s_pods | jq -e --arg name "$name" --argjson restarts "$restarts" "
    (.items | length) == 1 and (.items[0] | $K3S_READY_POD and
      (.metadata.name != \$name or .status.containerStatuses[0].restartCount > \$restarts))" >/dev/null || return 1
  k3s_ready 1 1
}

k3s_probe() {
  local timestamp code
  stamp timestamp
  code=$(curl -s -m 1 -o /dev/null -w '%{http_code}' "http://$WORKER_K_IP:$NODE_PORT/ping" || true)
  echo "$timestamp $code"
}

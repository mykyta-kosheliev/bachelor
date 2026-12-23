#!/usr/bin/env bash

source "$(dirname "${BASH_SOURCE[0]}")/common.sh"

APP=mock-api
SPEC_DIR=$REPO_DIR/configs/process-native
MASTER_PATTERNS=('^[^ ]*orchestrator start controller')
WORKER_PATTERNS=('^[^ ]*orchestrator start agent')

setup() {
  local scenario=$1 header=$2 env_file=/etc/orchestrator/controller.env token port

  load_config WORKER_P_IP WORKER_P_SSH
  WORKER_SSH=$WORKER_P_SSH
  init process-native "$scenario" "$header"

  token=$(sudo -n sed -n 's/^ORCHESTRATOR_TOKEN=//p' "$env_file")
  port=$(sudo -n sed -n 's/^ORCHESTRATOR_PORT=//p' "$env_file")
  [[ -n $token && -n $port ]] || die "ORCHESTRATOR_TOKEN or ORCHESTRATOR_PORT missing in $env_file"
  API=http://127.0.0.1:$port
  printf 'Authorization: Bearer %s\n' "$token" > "$WORKDIR/auth.header"

  curl -sf -m 2 "$API/health" >/dev/null || die "controller is not reachable at $API"
  api "$API/nodes" | jq -e 'any(.[]; .status == "ready")' >/dev/null || die "no ready node registered"
  check_processes master "${MASTER_PATTERNS[@]}"
  install_remote_sampler
  check_processes worker "${WORKER_PATTERNS[@]}"

  pn_reset
}

setup_cleanup() {
  [[ -n ${API:-} ]] && { ( pn_reset ) || log "cleanup of $APP failed"; }
}

api() { curl -sf -m 5 -H @"$WORKDIR/auth.header" "$@"; }

pn_spec() {
  local version=$1 replicas=$2 file=$WORKDIR/spec-v$1-$2.yaml
  sed "s/^replicas: .*/replicas: $replicas/" "$SPEC_DIR/$APP-v$version.yaml" > "$file"
  echo "$file"
}

pn_apply() {
  api -X POST -H 'Content-Type: application/yaml' --data-binary @"$1" "$API/applications/$APP" >/dev/null
}

pn_instances() {
  api "$API/instances" | jq -c --arg app "$APP" '[.[] | select(.application_name == $app)]'
}

pn_running_ports() {
  pn_instances | jq -r '.[] | select(.status == "running") | .port'
}

pn_gone() {
  local code
  code=$(curl -s -m 5 -o /dev/null -w '%{http_code}' -H @"$WORKDIR/auth.header" "$API/applications/$APP")
  [[ $code == 404 ]] || return 1
  pn_instances | jq -e 'all(.[]; .status == "stopped" or .status == "failed")' >/dev/null
}

pn_reset() {
  curl -s -m 5 -o /dev/null -X DELETE -H @"$WORKDIR/auth.header" "$API/applications/$APP"
  wait_for "$APP removed" pn_gone
  sleep "$COOLDOWN_SECONDS"
}

pn_ping_all() {
  local replicas=$1 version=$2 port
  local -a ports
  mapfile -t ports < <(pn_running_ports)
  (( ${#ports[@]} == replicas )) || return 1
  for port in "${ports[@]}"; do
    ping_version "http://$WORKER_P_IP:$port" "$version" || return 1
  done
}

pn_ready() {
  local replicas=$1 version=$2
  api "$API/applications/$APP" |
    jq -e --argjson replicas "$replicas" '.status.converged and .status.ready == $replicas' >/dev/null || return 1
  pn_ping_all "$replicas" "$version"
}

pn_deploy() {
  pn_apply "$(pn_spec "$1" "$2")"
  wait_for "$2 x v$1 ready" pn_ready "$2" "$1"
}

pn_running() {
  pn_instances | jq -r '[.[] | select(.status == "running")][0] | "\(.id) \(.pid) \(.port)"'
}

pn_recovered() {
  local id=$1 pid=$2
  pn_instances | jq -e --arg id "$id" --argjson pid "$pid" '
    [.[] | select(.status == "running")] | length == 1 and (.[0].id != $id or .[0].pid != $pid)' >/dev/null || return 1
  pn_ready 1 1
}

pn_probe() {
  local timestamp code
  local -a ports
  stamp timestamp
  mapfile -t ports < <(pn_running_ports)
  if (( ${#ports[@]} > 0 )); then
    code=$(curl -s -m 1 -o /dev/null -w '%{http_code}' "http://$WORKER_P_IP:${ports[PROBE_INDEX % ${#ports[@]}]}/ping" || true)
  else
    code=000
  fi
  echo "$timestamp $code"
}

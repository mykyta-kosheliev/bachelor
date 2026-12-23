#!/usr/bin/env bash

source "$(dirname "$0")/../lib/process-native.sh"

setup s5-crash-recovery "latency_ms,$RESOURCE_HEADER"

measure() {
  local id pid port t0 t1
  pn_deploy 1 1
  read -r id pid port < <(pn_running)

  measure_begin "$SAMPLE_INTERVAL"
  stamp t0
  curl -s -m 2 -o /dev/null -X POST "http://$WORKER_P_IP:$port/crash" || true
  wait_for "replacement ready" pn_recovered "$id" "$pid"
  stamp t1
  measure_end

  ROW=$(( t1 - t0 )),$MEASURE
  pn_reset
}

run_all measure

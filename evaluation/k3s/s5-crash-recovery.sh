#!/usr/bin/env bash

source "$(dirname "$0")/../lib/k3s.sh"

setup s5-crash-recovery "latency_ms,$RESOURCE_HEADER"

measure() {
  local name ip restarts t0 t1
  k3s_deploy 1 1
  read -r name ip restarts < <(k3s_running)

  measure_begin "$SAMPLE_INTERVAL"
  stamp t0
  curl -s -m 2 -o /dev/null -X POST "http://$ip:3000/crash" || true
  wait_for "replacement ready" k3s_recovered "$name" "$restarts"
  stamp t1
  measure_end

  ROW=$(( t1 - t0 )),$MEASURE
  k3s_reset
}

run_all measure

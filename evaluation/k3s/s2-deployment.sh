#!/usr/bin/env bash

source "$(dirname "$0")/../lib/k3s.sh"

setup s2-deployment "latency_ms,$RESOURCE_HEADER"

measure() {
  local spec t0 t1
  spec=$(k3s_spec 1 1)

  measure_begin "$SAMPLE_INTERVAL"
  stamp t0
  k3s_apply "$spec"
  wait_for "1 x v1 ready" k3s_ready 1 1
  stamp t1
  measure_end

  ROW=$(( t1 - t0 )),$MEASURE
  k3s_reset
}

run_all measure

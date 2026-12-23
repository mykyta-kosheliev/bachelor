#!/usr/bin/env bash

source "$(dirname "$0")/../lib/k3s.sh"

setup s3-scale-up "latency_ms,$RESOURCE_HEADER"

measure() {
  local spec t0 t1
  k3s_deploy 1 1
  spec=$(k3s_spec 1 10)

  measure_begin "$SAMPLE_INTERVAL"
  stamp t0
  k3s_apply "$spec"
  wait_for "10 x v1 ready" k3s_ready 10 1
  stamp t1
  measure_end

  ROW=$(( t1 - t0 )),$MEASURE
  k3s_reset
}

run_all measure

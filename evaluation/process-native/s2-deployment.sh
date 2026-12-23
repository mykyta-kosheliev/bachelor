#!/usr/bin/env bash

source "$(dirname "$0")/../lib/process-native.sh"

setup s2-deployment "latency_ms,$RESOURCE_HEADER"

measure() {
  local spec t0 t1
  spec=$(pn_spec 1 1)

  measure_begin "$SAMPLE_INTERVAL"
  stamp t0
  pn_apply "$spec"
  wait_for "1 x v1 ready" pn_ready 1 1
  stamp t1
  measure_end

  ROW=$(( t1 - t0 )),$MEASURE
  pn_reset
}

run_all measure

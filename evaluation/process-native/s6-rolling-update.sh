#!/usr/bin/env bash

source "$(dirname "$0")/../lib/process-native.sh"

setup s6-rolling-update "latency_ms,requests,failed_requests,downtime_ms,$RESOURCE_HEADER"

measure() {
  local spec t0 t1
  pn_deploy 1 3
  spec=$(pn_spec 2 3)

  prober_start pn_probe
  sleep 1
  measure_begin "$SAMPLE_INTERVAL"
  stamp t0
  pn_apply "$spec"
  wait_for "3 x v2 ready, v1 terminated" pn_ready 3 2
  stamp t1
  measure_end
  prober_stop

  ROW=$(( t1 - t0 )),$PROBE_RESULT,$MEASURE
  pn_reset
}

run_all measure

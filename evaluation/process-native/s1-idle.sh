#!/usr/bin/env bash

source "$(dirname "$0")/../lib/process-native.sh"

setup s1-idle "window_s,$RESOURCE_HEADER"

pn_deploy 1 1
log "settling for ${IDLE_SETTLE_SECONDS}s"
sleep "$IDLE_SETTLE_SECONDS"

measure() {
  measure_begin "$IDLE_SAMPLE_INTERVAL"
  sleep "$IDLE_WINDOW_SECONDS"
  measure_end
  ROW=$IDLE_WINDOW_SECONDS,$MEASURE
}

run_all measure

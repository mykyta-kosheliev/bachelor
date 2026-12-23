#!/usr/bin/env bash

set -Eeuo pipefail
umask 077

EVAL_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
LIB_DIR=$EVAL_DIR/lib
REPO_DIR=$(cd "$EVAL_DIR/.." && pwd)

RESOURCE_HEADER=master_cpu_ms,master_cpu_pct,master_rss_avg_kb,master_rss_max_kb,master_pss_avg_kb,master_pss_max_kb,worker_cpu_ms,worker_cpu_pct,worker_rss_avg_kb,worker_rss_max_kb,worker_pss_avg_kb,worker_pss_max_kb

declare -A SAMPLER_FD=() SAMPLER_PID=() SAMPLER_OUT=()
PROBER_PID=""
WORKDIR=""
REMOTE_SAMPLER=""
CSV=""
ROW=""
MEASURE=""
PROBE_RESULT=""

log() { printf '[%(%H:%M:%S)T] %s\n' -1 "$*" >&2; }
die() { log "error: $*"; exit 1; }

stamp() {
  local microseconds=${EPOCHREALTIME/[.,]/}
  printf -v "$1" '%d' $(( microseconds / 1000 ))
}

load_config() {
  local file=${EVAL_ENV:-$EVAL_DIR/eval.env} name
  [[ -r $file ]] || die "missing $file (copy eval.env.example)"
  set -a
  source "$file"
  set +a

  for name in RUNS WARMUP_RUNS SAMPLE_INTERVAL POLL_INTERVAL PROBE_INTERVAL COOLDOWN_SECONDS TIMEOUT_SECONDS \
              IDLE_SETTLE_SECONDS IDLE_WINDOW_SECONDS IDLE_SAMPLE_INTERVAL RESULTS_DIR "$@"; do
    [[ -n ${!name:-} ]] || die "$name is not set in $file"
    [[ ${!name} != *"<"* ]] || die "$name still contains a placeholder in $file"
  done
}

require_commands() {
  local command
  for command in "$@"; do
    command -v "$command" >/dev/null || die "missing command: $command"
  done
}

init() {
  local setup=$1 scenario=$2 header=$3 directory

  require_commands curl jq ssh awk pgrep sudo mkfifo
  sudo -n true 2>/dev/null || sudo -v || die "sudo is required"

  WORKDIR=$(mktemp -d /tmp/eval.XXXXXX)
  SSH_OPTS=(-o BatchMode=yes -o ControlMaster=auto -o "ControlPath=$WORKDIR/ssh-%C" -o ControlPersist=yes)
  trap 'exit 130' INT TERM
  trap cleanup EXIT

  directory=$RESULTS_DIR
  [[ $directory == /* ]] || directory=$EVAL_DIR/$directory
  mkdir -p "$directory/$setup"
  CSV=$directory/$setup/$scenario-$(date +%Y%m%d-%H%M%S).csv
  echo "run,$header" > "$CSV"
  log "results: $CSV"
}

cleanup() {
  local status=$? name
  set +e
  trap '' PIPE INT TERM

  for name in "${!SAMPLER_FD[@]}"; do
    eval "exec ${SAMPLER_FD[$name]}>&-"
    wait "${SAMPLER_PID[$name]}" 2>/dev/null
  done
  [[ -n $PROBER_PID ]] && { touch "$WORKDIR/probe.stop"; wait "$PROBER_PID" 2>/dev/null; }

  if declare -F setup_cleanup >/dev/null; then
    log "cleaning up"
    setup_cleanup
  fi

  [[ -n $REMOTE_SAMPLER ]] && ssh "${SSH_OPTS[@]}" "$WORKER_SSH" rm -f "$REMOTE_SAMPLER"
  [[ -n $WORKDIR ]] && { ssh "${SSH_OPTS[@]}" -O exit "$WORKER_SSH" 2>/dev/null; rm -rf "$WORKDIR"; }

  if (( status == 0 )); then
    log "done: $CSV"
  else
    log "failed with status $status, partial results: $CSV"
  fi
}

worker() { ssh "${SSH_OPTS[@]}" "$WORKER_SSH" "$@"; }

check_processes() {
  local where=$1 pattern
  shift
  for pattern in "$@"; do
    if [[ $where == master ]]; then
      pgrep -f -- "$pattern" >/dev/null || die "no process on vm-master matches: $pattern"
    else
      worker pgrep -f -- "$(printf '%q' "$pattern")" >/dev/null || die "no process on the worker matches: $pattern"
    fi
  done
}

install_remote_sampler() {
  worker true || die "cannot ssh to $WORKER_SSH"
  worker sudo -n true || die "passwordless sudo is required on $WORKER_SSH"
  REMOTE_SAMPLER=$(worker 'file=$(mktemp); cat > "$file"; echo "$file"' < "$LIB_DIR/sampler.sh")
}

wait_for() {
  local description=$1 deadline
  shift
  deadline=$(( SECONDS + TIMEOUT_SECONDS ))
  until "$@"; do
    (( SECONDS < deadline )) || die "timeout after ${TIMEOUT_SECONDS}s waiting for: $description"
    sleep "$POLL_INTERVAL"
  done
}

close_sampler_fds() {
  local fd
  for fd in "${SAMPLER_FD[@]}"; do
    eval "exec $fd>&-"
  done
}

sampler_start() {
  local name=$1 interval=$2 where=$3 fifo out fd deadline
  shift 3
  fifo=$WORKDIR/$name.ctl
  out=$WORKDIR/$name.samples
  rm -f "$fifo"
  mkfifo "$fifo"
  : > "$out"

  if [[ $where == master ]]; then
    ( close_sampler_fds; exec sudo -n bash "$LIB_DIR/sampler.sh" "$interval" "$@" ) < "$fifo" > "$out" 2> "$out.err" &
  else
    ( close_sampler_fds; exec ssh "${SSH_OPTS[@]}" "$WORKER_SSH" sudo -n bash "$REMOTE_SAMPLER" "$interval" "$(printf '%q ' "$@")" ) \
      < "$fifo" > "$out" 2> "$out.err" &
  fi
  SAMPLER_PID[$name]=$!

  exec {fd}> "$fifo"
  SAMPLER_FD[$name]=$fd
  SAMPLER_OUT[$name]=$out

  deadline=$(( SECONDS + 30 ))
  until grep -q '^S ' "$out"; do
    (( SECONDS < deadline )) || die "sampler $name did not start: $(cat "$out.err")"
    sleep 0.01
  done
}

sampler_stop() {
  local name=$1 result
  eval "exec ${SAMPLER_FD[$name]}>&-"
  wait "${SAMPLER_PID[$name]}" || die "sampler $name failed: $(cat "${SAMPLER_OUT[$name]}.err")"
  unset "SAMPLER_FD[$name]" "SAMPLER_PID[$name]"

  result=$(awk '
    $1 == "H" { hz = $2 }
    $1 == "S" { n++; ts[n] = $2; rss[n] = 0; pss[n] = 0 }
    $1 == "P" && n > 0 {
      if (!($2 in base)) base[$2] = (n == 1) ? $3 : 0
      last[$2] = $3; rss[n] += $4; pss[n] += $5
    }
    END {
      if (n < 2 || hz == 0) exit 1
      for (pid in base) ticks += last[pid] - base[pid]
      cpu = ticks * 1000 / hz
      span = ts[n] - ts[1]
      for (i = 1; i <= n; i++) {
        rs += rss[i]; ps += pss[i]
        if (rss[i] > rm) rm = rss[i]
        if (pss[i] > pm) pm = pss[i]
      }
      printf "%.0f,%.2f,%.0f,%d,%.0f,%d\n", cpu, (span > 0 ? cpu / span * 100 : 0), rs / n, rm, ps / n, pm
    }' "${SAMPLER_OUT[$name]}") || die "sampler $name returned too few samples"
  printf -v "$2" '%s' "$result"
}

measure_begin() {
  local interval=$1
  sampler_start master "$interval" master "${MASTER_PATTERNS[@]}"
  sampler_start worker "$interval" worker "${WORKER_PATTERNS[@]}"
}

measure_end() {
  local master_result worker_result
  sampler_stop master master_result
  sampler_stop worker worker_result
  MEASURE=$master_result,$worker_result
}

prober_start() {
  local out=$WORKDIR/probe.log
  rm -f "$WORKDIR/probe.stop"
  : > "$out"
  (
    close_sampler_fds
    PROBE_INDEX=0
    while [[ ! -e $WORKDIR/probe.stop ]]; do
      "$@"
      PROBE_INDEX=$(( PROBE_INDEX + 1 ))
      sleep "$PROBE_INTERVAL"
    done
  ) > "$out" 2>/dev/null &
  PROBER_PID=$!
}

prober_stop() {
  touch "$WORKDIR/probe.stop"
  wait "$PROBER_PID"
  PROBER_PID=""
  PROBE_RESULT=$(awk '
    { n++
      if ($2 == "200") { if (down) { downtime += $1 - start; down = 0 } }
      else { failed++; if (!down) { down = 1; start = $1 } }
      last = $1 }
    END { if (down) downtime += last - start; printf "%d,%d,%d\n", n, failed, downtime }
  ' "$WORKDIR/probe.log")
}

ping_version() {
  curl -sf -m 1 "$1/ping" | jq -e --arg version "$2" '.version == $version' >/dev/null
}

run_all() {
  local function=$1 run
  for (( run = 1 - WARMUP_RUNS; run <= RUNS; run++ )); do
    ROW=""
    "$function"
    if (( run >= 1 )); then
      echo "$run,$ROW" >> "$CSV"
      log "run $run/$RUNS: $ROW"
    else
      log "warm-up: $ROW"
    fi
  done
}

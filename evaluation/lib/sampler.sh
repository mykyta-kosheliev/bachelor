#!/usr/bin/env bash

set -u

interval=$1
shift

printf 'H %s\n' "$(getconf CLK_TCK)"

sample() {
  local timestamp=${EPOCHREALTIME/[.,]/} output="" pattern pid stat key value rss pss
  local -a fields
  local -A seen=()

  for pattern in "$@"; do
    for pid in $(pgrep -f -- "$pattern"); do
      [[ -n ${seen[$pid]:-} ]] && continue
      seen[$pid]=1

      { read -r stat < "/proc/$pid/stat"; } 2>/dev/null || continue
      read -r -a fields <<< "${stat##*) }"

      rss=0
      pss=0
      while read -r key value _; do
        case $key in
          Rss:) rss=$value ;;
          Pss:) pss=$value ;;
        esac
      done 2>/dev/null < "/proc/$pid/smaps_rollup" || continue

      output+="P $pid $(( fields[11] + fields[12] )) $rss $pss"$'\n'
    done
  done

  printf 'S %s\n%s' "$(( timestamp / 1000 ))" "$output"
}

while :; do
  sample "$@"
  read -r -t "$interval" _
  status=$?
  if (( status == 1 )); then
    sample "$@"
    exit 0
  fi
done

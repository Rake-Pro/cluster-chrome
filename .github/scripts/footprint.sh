#!/bin/bash
# Idle footprint of a running container's processes, read from the host:
#   footprint.sh <container> <process name>...
# Memory now, then, after 20 s in which start-up worker threads end (their
# counters go with them), CPU time and wakeups (voluntary context switches)
# over 30 s.
# A 60 Hz repaint loop would show as 1800 wakeups.
set -euo pipefail
container="$1"; shift
pid_of() { docker top "${container}" -eo pid,comm | awk -v n="$1" '$2 == n && !p { p = $1 } END { print p }'; }
field() { sudo awk -v k="$2:" '$1 == k { print $2 }' "/proc/$1/smaps_rollup"; }
cpu_ns() { sudo cat "/proc/$1"/task/*/schedstat | awk '{ s += $1 } END { printf "%d\n", s }'; }
wakeups() { sudo cat "/proc/$1"/task/*/status | awk '$1 == "voluntary_ctxt_switches:" { s += $2 } END { print s }'; }
declare -A pid rss pss cpu wake
for name in "$@"; do
  pid[${name}]="$(pid_of "${name}")"
  [ -n "${pid[${name}]}" ] || { echo "${name} is not running in ${container}" >&2; exit 1; }
  rss[${name}]="$(field "${pid[${name}]}" Rss)"; pss[${name}]="$(field "${pid[${name}]}" Pss)"
done
sleep 20
for name in "$@"; do
  cpu[${name}]="$(cpu_ns "${pid[${name}]}")"; wake[${name}]="$(wakeups "${pid[${name}]}")"
done
sleep 30
printf '%-16s %9s %9s %12s %14s\n' "${container}" "RSS MB" "PSS MB" "CPU ms/30s" "wakeups/30s"
for name in "$@"; do
  p="${pid[${name}]}"
  awk -v n="${name}" -v r="${rss[${name}]}" -v s="${pss[${name}]}" \
    -v c="$(( $(cpu_ns "${p}") - cpu[${name}] ))" -v w="$(( $(wakeups "${p}") - wake[${name}] ))" \
    'BEGIN { printf "%-16s %9.1f %9.1f %12.1f %14d\n", n, r / 1024, s / 1024, c / 1e6, w }'
done

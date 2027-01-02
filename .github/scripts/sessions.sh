#!/bin/bash
# CI checks of the running image that need more than one look at a container.
# POD_ARGS (docker flags for the pod security context) comes from ci.yml.
#   sessions.sh always-on|on-demand|footprint
# shellcheck disable=SC2086
set -euo pipefail
cd "$(dirname "$0")/../.."
image=cluster-chrome:ci
home="--tmpfs /home/chrome:exec,mode=0777"
# /tmp is a volume: like a pod's emptyDir it survives a container restart.
run() { docker run -d --name "$1" ${POD_ARGS} -v /tmp ${home} "${@:2}" > /dev/null; }
# Counted, not grep -q: that closes the pipe early, which pipefail reports.
logged() { docker logs "$1" 2>&1 | grep -c "$2" || true; } # container, pattern
processes() { docker exec "$1" ps -eo comm= | grep -vx ps | sort | tr '\n' ' '; }
fail() { echo "FAILED: $*" >&2; docker ps -a; docker logs "${c:-}" 2>&1 | tail -n 60; exit 1; }
expect_processes() { # container, expected names
  local got=
  for _ in $(seq 1 60); do
    got="$(processes "$1")"
    [ "${got}" = "$2 " ] && { echo "$1: ${got}"; return 0; }
    sleep 0.5
  done
  fail "$1 runs: ${got}; expected: $2"
}
# The entrypoint is done once it has become the command (sleep 3600).
healthy() {
  for _ in $(seq 1 60); do
    if docker exec "$1" pgrep -a -x sleep | grep -q 3600 && docker exec "$1" healthcheck; then return 0; fi
    sleep 0.5
  done
  fail "$1 is not healthy"
}
no_tcp_listener() {
  docker exec "$1" awk '$4 == "0A" { print; n++ } END { exit n > 0 }' /proc/net/tcp /proc/net/tcp6 || fail "$1 listens on TCP"
}
# healthcheck must name a killed piece; a restart must bring it back.
expect_loss_noticed() { # container, names
  local out name
  for name in "${@:2}"; do
    docker exec "$1" pkill -KILL -x "${name}"
    sleep 1
    if out=$(docker exec "$1" healthcheck 2>&1); then fail "healthcheck missed the loss of ${name}"; fi
    echo "${out}"
    [ "${out}" = "${name} is not running" ] || fail "unexpected message"
    docker restart -t 2 "$1" > /dev/null
    healthy "$1"
  done
}
chrome_then_sleep="chrome-gpu --remote-debugging-port=9222 --user-data-dir=/home/chrome/profile --no-first-run about:blank & exec sleep 3600"

always_on() {
  c=bare; run bare "${image}" sleep 3600
  healthy bare
  expect_processes bare "Xvfb sleep tini"
  docker rm -fv bare > /dev/null

  c=desktop; run desktop -e DESKTOP=1 "${image}" sleep 3600
  healthy desktop
  expect_processes desktop "Xvfb blackbox dbus-daemon pipewire pipewire-pulse sleep tini wireplumber"
  no_tcp_listener desktop
  docker exec desktop dbus-send --bus=unix:path=/tmp/desktop-runtime/bus --print-reply \
    --dest=org.freedesktop.DBus / org.freedesktop.DBus.ListNames > /dev/null
  docker exec desktop wmctrl -d
  docker exec -d desktop chrome-gpu --user-data-dir=/home/chrome/profile --no-first-run about:blank
  for _ in $(seq 1 20); do docker exec desktop wmctrl -l -G | grep -i chrome && break; sleep 1; done
  docker exec desktop wmctrl -l | grep -qi chrome || fail "Chrome's window is not managed"
  expect_loss_noticed desktop Xvfb dbus-daemon pipewire wireplumber pipewire-pulse blackbox
  docker rm -fv desktop > /dev/null

  # The second sleep is the compositor's placeholder client.
  c=wayland; run wayland -e DESKTOP=wayland "${image}" sleep 3600
  healthy wayland
  expect_processes wayland "cage dbus-daemon pipewire pipewire-pulse sleep sleep tini wireplumber"
  no_tcp_listener wayland
  docker exec -e XDG_RUNTIME_DIR=/tmp/desktop-runtime -e WAYLAND_DISPLAY=wayland-0 wayland wlr-randr
  expect_loss_noticed wayland dbus-daemon pipewire wireplumber pipewire-pulse cage
  docker rm -fv wayland > /dev/null

  # Chrome runs without any X server and is connected to the compositor.
  c=wayland-chrome; run wayland-chrome -e DESKTOP=wayland "${image}" bash -c "${chrome_then_sleep}"
  healthy wayland-chrome
  for _ in $(seq 1 30); do docker exec wayland-chrome curl -fs http://127.0.0.1:9222/json/version > /dev/null && break; sleep 0.5; done
  docker exec wayland-chrome chrome-probe -browser-gpu -expect-renderer=software || fail "renderer"
  docker exec wayland-chrome grep -c ' 03 .*wayland-0$' /proc/net/unix || fail "no Wayland client connected"
  if docker exec wayland-chrome pgrep -a 'Xvfb|Xwayland'; then fail "an X server is running"; fi
  [ "$(logged wayland-chrome WARNING)" = 0 ] || fail "warning without a render node"
  docker rm -fv wayland-chrome > /dev/null

  # A render node that cannot be used: the session still comes up, loudly.
  c=broken-node; run broken-node --device /dev/null:/dev/dri/renderD128 -e DESKTOP=wayland "${image}" bash -c "${chrome_then_sleep}"
  healthy broken-node
  sleep 20
  docker logs broken-node 2>&1 | grep WARNING
  [ "$(logged broken-node 'session: WARNING')" = 1 ] || fail "compositor fallback not reported"
  [ "$(logged broken-node 'chrome-gpu: WARNING')" = 1 ] || fail "Chrome fallback not reported"
  docker exec broken-node cat /tmp/cage-gpu.log
  docker rm -fv broken-node > /dev/null
}

on_demand() {
  local mode cycle begin idle="chrome-on-deman tini"
  mkdir -p control
  for mode in none 1 wayland; do
    c="on-demand-${mode}"; rm -f control/want
    run "${c}" -v "${PWD}/control:/control:ro" -e DESKTOP="${mode}" "${image}" chrome-on-demand --window-size=1280,720
    sleep 2
    expect_processes "${c}" "${idle}"
    docker exec "${c}" healthcheck || fail "idle is not healthy"
    echo "${c}: idle memory (cgroup): $(docker stats --no-stream --format '{{.MemUsage}}' "${c}")"
    for cycle in 1 2 3; do
      begin=$(date +%s%N); touch control/want
      until docker exec "${c}" curl -fs http://127.0.0.1:9222/json/version > /dev/null; do
        docker exec "${c}" healthcheck || fail "not healthy while starting"
        [ $(( $(date +%s%N) - begin )) -lt 60000000000 ] || fail "DevTools does not answer"
        sleep 0.05
      done
      echo "${c}: cycle ${cycle}: DevTools answers $(( ($(date +%s%N) - begin) / 1000000 )) ms after want"
      sleep 2
      docker exec "${c}" healthcheck || fail "not healthy while running"
      begin=$(date +%s%N); rm control/want
      expect_processes "${c}" "${idle}"
      echo "${c}: cycle ${cycle}: idle again after $(( ($(date +%s%N) - begin) / 1000000 )) ms"
      docker exec "${c}" healthcheck || fail "idle is not healthy"
      [ -z "$(docker exec "${c}" find /tmp/.X11-unix /tmp/desktop-runtime ! -type d 2>/dev/null)" ] || fail "sockets left behind"
    done
    docker exec "${c}" sh -c 'echo "starting 1" > /tmp/chrome-on-demand.state'
    if docker exec "${c}" healthcheck; then fail "a start that never ends is healthy"; fi
    docker exec "${c}" sh -c 'echo idle > /tmp/chrome-on-demand.state'
    # Chrome ending by itself restarts the whole set; SIGTERM stops it cleanly.
    touch control/want
    for _ in $(seq 1 60); do [ "$(logged "${c}" 'DevTools answers')" = 4 ] && break; sleep 0.5; done
    if [ "${mode}" != none ]; then
      docker exec "${c}" pkill -KILL -x pipewire; sleep 1
      if docker exec "${c}" healthcheck; then fail "healthcheck missed the loss of pipewire"; fi
    fi
    docker exec "${c}" pkill -KILL -o -x chrome
    for _ in $(seq 1 60); do [ "$(logged "${c}" 'DevTools answers')" = 5 ] && break; sleep 0.5; done
    docker logs "${c}" 2>&1 | grep 'chrome-on-demand:'
    [ "$(logged "${c}" 'DevTools answers')" = 5 ] || fail "Chrome was not started again"
    begin=$(date +%s%N); docker stop -t 30 "${c}" > /dev/null
    echo "${c}: stopped while running in $(( ($(date +%s%N) - begin) / 1000000 )) ms"
    docker rm -fv "${c}" > /dev/null
  done
}

footprint() {
  run desktop-1 -e DESKTOP=1 "${image}" sleep 3600
  run desktop-wayland -e DESKTOP=wayland "${image}" sleep 3600
  run on-demand "${image}" chrome-on-demand
  sleep 5
  .github/scripts/footprint.sh desktop-1 Xvfb blackbox dbus-daemon pipewire wireplumber pipewire-pulse
  .github/scripts/footprint.sh desktop-wayland cage dbus-daemon pipewire wireplumber pipewire-pulse | tee footprint.txt
  # Nothing to draw, nothing to do: a 60 Hz repaint loop would be 1800 wakeups.
  awk '$1 == "cage" && $5 <= 30 { ok = 1 } END { exit !ok }' footprint.txt || fail "the compositor is not idle"
  .github/scripts/footprint.sh on-demand tini chrome-on-deman
  docker stats --no-stream --format '{{.Name}}: {{.MemUsage}}' desktop-1 desktop-wayland on-demand
  docker rm -fv desktop-1 desktop-wayland on-demand > /dev/null
}

case "$1" in
  always-on) always_on ;;
  on-demand) on_demand ;;
  footprint) footprint ;;
esac

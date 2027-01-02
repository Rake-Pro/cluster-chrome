# shellcheck shell=bash
# The virtual display and the opt-in desktop session, shared by entrypoint
# (starts them once) and chrome-on-demand (starts and stops them repeatedly).
#   DISPLAY   X display to create (default :1)
#   SCREEN    WxHxDepth (default 1920x1080x24)
#   XVFB_ARGS extra Xvfb arguments
#   DESKTOP   unset     Xvfb only
#             1         Xvfb, session bus, sound server, window manager + panel
#             wayland   session bus, sound server, Wayland compositor on the
#                       GPU's render node, idle pointer and keyboard
#                       devices; no Xvfb
# Unix sockets only. Each piece logs to /tmp/<name>.log.

: "${SCREEN:=1920x1080x24}" "${XVFB_ARGS:=}"
session_pids=()

# Names of the processes the chosen mode consists of, for healthcheck.
session_processes() {
  case "${DESKTOP:-0}" in
    1) echo Xvfb dbus-daemon pipewire wireplumber pipewire-pulse blackbox ;;
    wayland) echo dbus-daemon pipewire wireplumber pipewire-pulse cage seat-devices ;;
    *) echo Xvfb ;;
  esac
}

start() { # command [args]
  name="$1"
  "$@" > "/tmp/${name}.log" 2>&1 &
  pid=$!
  session_pids+=("${pid}")
}
ready() { # command that succeeds once the piece started last is ready
  for _ in $(seq 1 100); do
    kill -0 "${pid}" 2>/dev/null || break
    if "$@" > /dev/null 2>&1; then return 0; fi
    sleep 0.1
  done
  return 1
}
wait_for() { # like ready, with an error message
  if ready "$@"; then return 0; fi
  echo "session: ${name} did not come up" >&2
  cat "/tmp/${name}.log" >&2 || true
  return 1
}

# A container restart inside the same pod (OOM kill, crash) keeps the /tmp
# emptyDir, so the previous Xvfb's lock file and socket are still there. Xvfb
# then refuses to start ("Server is already active for display N") while the
# stale socket makes the check below pass and Chrome gets a dead display.
# Nothing else owns these in the container, so the leftovers are ours.
remove_stale() {
  local num="${DISPLAY:-:1}"
  rm -f "/tmp/.X${num#:}-lock" "/tmp/.X11-unix/X${num#:}"
  rm -rf /tmp/desktop-runtime
}

start_xvfb() {
  : "${DISPLAY:=:1}"
  export DISPLAY
  # Xvfb creates /tmp/.X11-unix itself but wants it to exist with the sticky bit
  # when /tmp is a fresh emptyDir; make it ourselves so there is no warning.
  mkdir -p /tmp/.X11-unix && chmod 1777 /tmp/.X11-unix 2>/dev/null || true
  # -nolisten tcp: unix socket only. +extension GLX: llvmpipe GL for anything
  # that insists on GLX (Chrome itself goes through ANGLE/Vulkan, see chrome-gpu).
  # shellcheck disable=SC2086
  start Xvfb "${DISPLAY}" -screen 0 "${SCREEN}" -nolisten tcp -noreset +extension GLX +extension RANDR ${XVFB_ARGS}
  wait_for test -S "/tmp/.X11-unix/X${DISPLAY#:}"
}

start_bus_and_sound() {
  export XDG_RUNTIME_DIR=/tmp/desktop-runtime
  export DBUS_SESSION_BUS_ADDRESS="unix:path=${XDG_RUNTIME_DIR}/bus"
  mkdir -m 0700 "${XDG_RUNTIME_DIR}" || return 1
  start dbus-daemon --session --nofork --nopidfile --address="${DBUS_SESSION_BUS_ADDRESS}"
  wait_for test -S "${XDG_RUNTIME_DIR}/bus" || return 1
  start pipewire
  wait_for test -S "${XDG_RUNTIME_DIR}/pipewire-0" || return 1
  # policy = routing only; the default profile also looks for sound cards,
  # cameras and Bluetooth devices.
  start wireplumber -p policy
  wait_for wpctl inspect @DEFAULT_AUDIO_SINK@ || return 1
  # The PulseAudio protocol, which is what Chrome speaks.
  start pipewire-pulse
  wait_for test -S "${XDG_RUNTIME_DIR}/pulse/native"
}

# The panel is up once the work area is lower than the screen.
panel_ready() {
  local height="${SCREEN#*x}"
  [[ "$(wmctrl -d)" =~ WA:\ [0-9]+,[0-9]+\ [0-9]+x([0-9]+) ]] && [ "${BASH_REMATCH[1]}" -lt "${height%%x*}" ]
}

# The first DRM render node, if the pod was given one.
render_node() { compgen -G '/dev/dri/renderD*' | head -n 1; }

# The headless output starts at 1280x720; it is ready once it has SCREEN's size.
output_ready() {
  local size="${SCREEN%x*}"
  wlr-randr --output HEADLESS-1 --custom-mode "${size}" --scale 1 && wlr-randr | grep -q "${size} px (current"
}
start_compositor() { # wlroots renderer
  # Headless: no logind, KMS or hardware input devices. Cage ends with its client
  # and has none of its own here; Chrome connects to the socket like any other.
  export WLR_BACKENDS=headless WLR_RENDERER="$1"
  start cage -- sleep infinity
}
start_wayland() {
  local node
  unset DISPLAY
  export WAYLAND_DISPLAY=wayland-0 XDG_SESSION_TYPE=wayland
  node="$(render_node)"
  if [ -n "${node}" ]; then
    export WLR_RENDER_DRM_DEVICE="${WLR_RENDER_DRM_DEVICE:-${node}}"
    # wlroots refuses a software GL driver here, so coming up means the GPU.
    start_compositor gles2
    if ready output_ready; then return 0; fi
    stop_last
    cp /tmp/cage.log /tmp/cage-gpu.log
    echo "session: WARNING: the compositor cannot render on ${WLR_RENDER_DRM_DEVICE}, falling back to software; see /tmp/cage-gpu.log" >&2
  fi
  start_compositor pixman
  wait_for output_ready
}

# A headless compositor's seat is empty and pages then see a device without a
# mouse. seat-devices plugs in a pointer and a keyboard, like Xvfb's core
# devices: they only exist, no input event ever comes from them.
start_seat_devices() {
  start seat-devices
  wait_for grep '^ready:' /tmp/seat-devices.log
}

session_start() {
  remove_stale
  case "${DESKTOP:-0}" in
    1)
      start_xvfb && start_bus_and_sound || return 1
      start blackbox -rc /etc/cluster-chrome/blackboxrc
      wait_for panel_ready
      ;;
    wayland) start_bus_and_sound && start_wayland && start_seat_devices ;;
    *) start_xvfb ;;
  esac
}

# Ends a child of this shell, with SIGKILL after 5 s.
stop_child() { # pid
  kill "$1" 2>/dev/null || true
  for _ in $(seq 1 50); do
    kill -0 "$1" 2>/dev/null || break
    sleep 0.1
  done
  kill -KILL "$1" 2>/dev/null || true
  wait "$1" 2>/dev/null || true
}
stop_last() {
  # Children first: Cage waits for its client.
  pkill -TERM -P "${session_pids[-1]}" 2>/dev/null || true
  stop_child "${session_pids[-1]}"
  unset 'session_pids[-1]'
}
session_stop() { # reverse order
  while [ "${#session_pids[@]}" -gt 0 ]; do stop_last; done
  remove_stale
}

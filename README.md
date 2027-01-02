# cluster-chrome

Headful Google Chrome on a virtual display, built for Kubernetes and nothing else.
One small image, one tiny device plugin, one probe. No VNC, no init framework, no
third-party base image; a minimal desktop session is there when asked for
(`DESKTOP=1`, or `DESKTOP=wayland` for OpenGL on the GPU) and not started otherwise.

| Piece | Image / binary | What it is |
| --- | --- | --- |
| Chrome image | `ghcr.io/rake-pro/cluster-chrome:<semver>` | `debian:trixie-slim` (digest-pinned) + Xvfb + Google Chrome stable (Google's apt repo, key pinned by sha256 and fingerprint) + Mesa Vulkan/VA-API. Runs as uid 1000. `tini` is PID 1. |
| DRI device plugin | `ghcr.io/rake-pro/cluster-chrome-dri-plugin:<semver>` | Advertises `/dev/dri/renderD*` as the extended resource `rake-pro.github.io/dri` so an unprivileged pod gets the GPU render node. Go, `FROM scratch`. |
| chrome-probe | in the image at `/usr/local/bin/chrome-probe` | Connects to Chrome's DevTools and reports `navigator.webdriver`, user agent, WebGL vendor/renderer, pointer and hover support, screen and available area, audio outputs and friends. CI gate and node check. |

## Why

- Running a real, headful Chrome in a pod (automation that must not look headless) usually means a desktop-in-a-container stack with many moving parts. This repo keeps exactly what Chrome needs: a display, a GPU path, and its own sandbox.
- Chrome's sandbox stays ON. The pod spec enables it through two host profiles (`deploy/node`), not `--no-sandbox`.
- A real GPU renderer: with the render node in the pod, Chrome renders WebGL through ANGLE on Vulkan and reports the actual GPU (e.g. `ANGLE (AMD, ... RADV ...)`) instead of SwiftShader.

## Image contract

| Item | Value |
| --- | --- |
| User | `chrome` (1000:1000), home `/home/chrome` (volume) |
| Display | Xvfb `$DISPLAY` (default `:1`), `$SCREEN` (default `1920x1080x24`), extra `$XVFB_ARGS` |
| Entrypoint | `tini -- entrypoint <cmd>`: starts Xvfb, waits for the socket, starts the desktop session if `DESKTOP` is set, execs `<cmd>` |
| Desktop session | off; `DESKTOP=1` (X11) or `DESKTOP=wayland` turns it on, see "Desktop session" |
| On demand | `chrome-on-demand` as the command: nothing runs until asked for, see "Chrome on demand" |
| Default CMD | `chrome-smoke`: Chrome with DevTools on 127.0.0.1:9222 + `chrome-probe`, exits with the probe status |
| Launcher | `chrome-gpu [chrome args]`: `google-chrome-stable` plus the ANGLE/Vulkan flags when `/dev/dri/renderD*` exists, or the Wayland flags with `DESKTOP=wayland`; `CHROME_NO_SANDBOX=1` adds `--no-sandbox` (fallback only) |
| Chrome path | `/usr/bin/google-chrome-stable`; version in `/etc/chrome-version` |
| Healthcheck | `healthcheck`: X socket present and Xvfb alive; with `DESKTOP` set every process of that session |
| Writable paths needed | `/tmp` (emptyDir), `/dev/shm` (>= 512Mi tmpfs), `/home/chrome` |
| Ports | 9222 only if your command enables remote debugging; bind it to 127.0.0.1 |

## Pod requirements

- `securityContext`: `runAsNonRoot`, `readOnlyRootFilesystem`, caps `drop: [ALL]`, `allowPrivilegeEscalation: false`, `supplementalGroups: [<render gid>]`, `seccompProfile` and `appArmorProfile` of type `Localhost` from `deploy/node` (see its README for why and for the no-sandbox fallback).
- GPU: deploy `deploy/k8s/dri-device-plugin.yaml` on the GPU node(s), request `rake-pro.github.io/dri: 1`. Without it Chrome falls back to SwiftShader; `chrome-probe -fail-on-swiftshader` catches that.
- Template: `deploy/k8s/chrome-smoke-pod.yaml`.

## Desktop session

For pages and applications that expect an ordinary desktop (audio output, a panel).
Opt-in; without `DESKTOP` nothing below is started.

| | `DESKTOP=1` | `DESKTOP=wayland` |
| --- | --- | --- |
| Display server | Xvfb | `cage`, a headless Wayland compositor |
| WebGL with a render node | GPU through Vulkan | GPU through OpenGL ES |
| WebGL without one | none | software, through OpenGL ES |
| Panel (available height below the screen's) | yes | no |
| Chrome's window | placed by the window manager | fills the output |
| X11 clients (`$DISPLAY`) | yes | no |
| Pointer and keyboard devices, idle | Xvfb's core devices | `seat-devices` |

`DESKTOP=1`:

| Start order | Process | What it gives | Log |
| --- | --- | --- | --- |
| 1 | `dbus-daemon` | session bus, `$DBUS_SESSION_BUS_ADDRESS` | `/tmp/dbus-daemon.log` |
| 2 | `pipewire` | sound server with one output that discards what it plays ("Null Output") | `/tmp/pipewire.log` |
| 3 | `wireplumber -p policy` | routes streams to that output | `/tmp/wireplumber.log` |
| 4 | `pipewire-pulse` | the PulseAudio socket Chrome connects to | `/tmp/pipewire-pulse.log` |
| 5 | `blackbox` | window manager and bottom panel, one process; the work area is the screen minus the panel | `/tmp/blackbox.log` |

`DESKTOP=wayland`, no Xvfb: processes 1 to 4 as above, then

| Start order | Process | What it gives | Log |
| --- | --- | --- | --- |
| 5 | `cage` | Wayland compositor with one output of `$SCREEN`'s size, scale 1; no KMS or hardware input devices | `/tmp/cage.log` |
| 6 | `seat-devices` | an idle virtual pointer and keyboard (US layout) on the compositor's seat | `/tmp/seat-devices.log` |

- Turn it on in a pod:

```
env:
  - name: DESKTOP
    value: "1"
livenessProbe:
  exec: { command: [healthcheck] }
  periodSeconds: 30
```

- `DESKTOP=wayland` on the GPU needs what Chrome needs anyway: a render node from the DRI device plugin (`rake-pro.github.io/dri: 1`) and the host's `render` gid in `supplementalGroups`. No card node, no extra variables. With several render nodes the first is used; `WLR_RENDER_DRM_DEVICE=/dev/dri/renderD129` picks another for the compositor.
- A render node that is there but not used is logged, not fatal: `session: WARNING: the compositor cannot render on ...` (details in `/tmp/cage-gpu.log`) and, if Chrome was started with a fixed `--remote-debugging-port`, `chrome-gpu: WARNING: Chrome does not render through OpenGL on the GPU ...`. Check by hand with `chrome-probe -browser-gpu -expect-renderer=gl-hardware`.
- Pages see a mouse in every mode: `(pointer: fine)`, `(any-pointer: fine)` and `(hover: hover)` match. Without a pointer device sites serve their touch or TV layout.
- `seat-devices` makes the session a complete desktop, it does not simulate a user: its devices never move, click, scroll or type, and it takes no arguments and no commands. It needs `zwlr_virtual_pointer_manager_v1` and `zwp_virtual_keyboard_manager_v1`, both in Debian's `cage`. Once the devices exist it replaces itself with `cat` (under the same process name), which holds the connection until the compositor ends and never wakes up.
- Same pod requirements as without it: uid 1000, read-only root filesystem, no capabilities, the `deploy/node` profiles unchanged.
- Unix sockets only, in `/tmp/desktop-runtime` (`$XDG_RUNTIME_DIR`); no TCP listener, no remote access.
- Your command inherits the session's variables (`$WAYLAND_DISPLAY` too); a shell opened with `kubectl exec` does not, set them there by hand.
- A process that does not come up at start ends the container with its log on stderr.
- A process that dies later is not restarted: `healthcheck` fails and names it. Kubernetes ignores the image's `HEALTHCHECK`, so the restart needs the `livenessProbe` above.
- There is no system bus: one-off `/run/dbus/system_bus_socket` messages in the logs are expected.
- Configuration: `/etc/cluster-chrome/blackboxrc`, `/etc/cluster-chrome/blackbox-menu`, `/etc/pipewire/pipewire.conf.d/10-null-output.conf`.
- Cost when unused: about 50 MB unpacked (20 MB compressed), no processes.

Idle footprint, measured in CI (no GPU) with Chrome not running: memory 5 s after
start, CPU time and wakeups over 30 s.

| Process | RSS `DESKTOP=1` | RSS `DESKTOP=wayland` | CPU / wakeups |
| --- | --- | --- | --- |
| `Xvfb` | 67 MB | - | 0.1 ms / 1 |
| `blackbox` | 9 MB | - | 0.2 ms / 2 |
| `cage` | - | 18 MB | 0 / 0 |
| `seat-devices` | - | 2 MB | 0 / 0 |
| `dbus-daemon` | 4 MB | 4 MB | 0 / 0 |
| `pipewire` | 8 MB | 8 MB | 0 / 0 |
| `wireplumber` | 11 MB | 11 MB | 0 / 0 |
| `pipewire-pulse` | 8 MB | 8 MB | 0 / 0 |
| Whole container (cgroup) | 29 MB | 18 MB | |

- Nothing repaints on a timer: the compositor draws only when a window changed. CI fails if `cage` wakes up more than once a second, or `seat-devices` at all, while idle.
- On a GPU `cage` also loads the OpenGL driver, so expect more memory there than in this table.

## Chrome on demand

For workloads that need Chrome now and then: use `chrome-on-demand` as the command.
The display server, the session chosen with `DESKTOP` and Chrome run only while the
file `want` exists in `$CONTROL_DIR`.

| Variable | Default | |
| --- | --- | --- |
| `CONTROL_DIR` | `/control` | directory to watch; read-only is fine |
| `DEVTOOLS_PORT` | `9222` | DevTools on 127.0.0.1; containers of the same pod reach it |
| `DESKTOP` | unset | as above |

- Idle: only `tini` and the script run, 1 to 2 MB in total.
- `want` appears: display, session, then Chrome with `about:blank` and its profile in `/home/chrome/chrome-on-demand`. Extra arguments go to Chrome.
- `want` disappears: Chrome stops, then the rest in reverse order; sockets and locks are removed.
- Chrome ends by itself while `want` exists: everything is stopped and started again after 5 s.
- `healthcheck`: idle is healthy, a start has 60 s, then the checks of the chosen mode apply.

| Time from `want` to DevTools answering (CI) | no session | `DESKTOP=1` | `DESKTOP=wayland` |
| --- | --- | --- | --- |
| | 0.8 to 2.2 s | 1.5 to 2.6 s | 1.4 to 2.9 s |

Measured while the other session checks run on the same 4-core machine; alone it is under 2 s in every mode.

How to use it in a pod (security context and the other volumes as in `deploy/k8s/chrome-smoke-pod.yaml`):

```
containers:
  - name: chrome
    image: ghcr.io/rake-pro/cluster-chrome:<version>
    args: [chrome-on-demand]
    env:
      - { name: DESKTOP, value: wayland }
    livenessProbe:
      exec: { command: [healthcheck] }
      periodSeconds: 30
    volumeMounts:
      - { name: control, mountPath: /control, readOnly: true }
  - name: worker
    image: example.com/worker:1.0.0
    volumeMounts:
      - { name: control, mountPath: /control }
volumes:
  - name: control
    emptyDir: {}
```

1. The worker creates `/control/want`.
2. It polls `http://127.0.0.1:9222/json/version` until that answers, then uses DevTools.
3. It removes `/control/want` when done.

## chrome-probe

```
chrome-probe -devtools http://127.0.0.1:9222 -wait 30s -expect-webdriver=false -fail-on-swiftshader
```

- Desktop session: `-expect-panel=true` asserts an available height below the screen height, `-expect-audio-output=true` at least one audio output and a running `AudioContext`; `false` asserts the opposite (no panel, no device).
- `-expect-pointer=fine|coarse|none` asserts the primary pointing device (`input.pointer`); `fine` also asserts `input.anyPointer: fine` and `input.hover: hover`.
- `-expect-renderer=gl-hardware|vulkan|software|none` asserts the class of the WebGL renderer (`webgl.class`): a GPU through OpenGL (ES), a GPU through Vulkan, a software renderer, no WebGL.
- `-browser-gpu` prints only the class and name of the GPU renderer, from the browser's own information; it touches no page.
- Audio devices are only visible to a secure page (https or localhost), not to `about:blank`: add `-url https://example.com/` or `-url http://127.0.0.1:9222/json/version`.
- Exit 0 pass, 2 assertion failed, 1 could not talk to Chrome. `-json=false` prints key: value lines; `-url` navigates first.

## Build and release

- `dev` is the working branch; CI builds both images, runs the smoke test with the sandbox on, in the no-sandbox fallback and under the pod security context, each asserting the bare display, repeats the last two with `DESKTOP=1` and `DESKTOP=wayland`, checks the sessions' processes, `chrome-on-demand` cycles and the idle footprint, and Trivy-gates on CRITICAL.
- A promotion PR `dev -> main` (opened automatically by `sync-main.yml`) merges with a merge commit; `release.yml` mints the next semver tag (`release:minor` / `release:major` labels bump more) and pushes both images with `<version>` and `<major.minor>` tags. No `latest` tag.
- `trivy-rescan.yml` rescans the released images weekly at CRITICAL,HIGH.
- Chrome cannot be version-pinned (Google serves only the current stable); every release records the Chrome version it shipped in `/etc/chrome-version` and the image labels. Rebuild by merging any change (or dispatching `release.yml`).
- Go code is vendored; CI fails if `vendor/` drifts from `go.mod`.

## Local

```
docker build -t cluster-chrome:local .
docker run --rm --shm-size=512m --security-opt seccomp=deploy/node/seccomp/cluster-chrome.json cluster-chrome:local
docker run --rm --shm-size=512m --security-opt seccomp=deploy/node/seccomp/cluster-chrome.json -e DESKTOP=1 -e PROBE_ARGS=-expect-panel=true cluster-chrome:local
docker run --rm --shm-size=512m --security-opt seccomp=deploy/node/seccomp/cluster-chrome.json --device /dev/dri --group-add "$(getent group render | cut -d: -f3)" -e DESKTOP=wayland -e PROBE_ARGS=-expect-renderer=gl-hardware cluster-chrome:local
docker run --rm --shm-size=512m --device /dev/dri -e PROBE_ARGS=-fail-on-swiftshader cluster-chrome:local
```

# cluster-chrome

Headful Google Chrome on a virtual display, built for Kubernetes and nothing else.
One small image, one tiny device plugin, one probe. No VNC, no init framework, no
third-party base image; a minimal desktop session is there when asked for
(`DESKTOP=1`) and not started otherwise.

| Piece | Image / binary | What it is |
| --- | --- | --- |
| Chrome image | `ghcr.io/rake-pro/cluster-chrome:<semver>` | `debian:trixie-slim` (digest-pinned) + Xvfb + Google Chrome stable (Google's apt repo, key pinned by sha256 and fingerprint) + Mesa Vulkan/VA-API. Runs as uid 1000. `tini` is PID 1. |
| DRI device plugin | `ghcr.io/rake-pro/cluster-chrome-dri-plugin:<semver>` | Advertises `/dev/dri/renderD*` as the extended resource `rake-pro.github.io/dri` so an unprivileged pod gets the GPU render node. Go, `FROM scratch`. |
| chrome-probe | in the image at `/usr/local/bin/chrome-probe` | Connects to Chrome's DevTools and reports `navigator.webdriver`, user agent, WebGL vendor/renderer, screen and available area, audio outputs and friends. CI gate and node check. |

## Why

- Running a real, headful Chrome in a pod (automation that must not look headless) usually means a desktop-in-a-container stack with many moving parts. This repo keeps exactly what Chrome needs: a display, a GPU path, and its own sandbox.
- Chrome's sandbox stays ON. The pod spec enables it through two host profiles (`deploy/node`), not `--no-sandbox`.
- A real GPU renderer: with the render node in the pod, Chrome renders WebGL through ANGLE on Vulkan and reports the actual GPU (e.g. `ANGLE (AMD, ... RADV ...)`) instead of SwiftShader.

## Image contract

| Item | Value |
| --- | --- |
| User | `chrome` (1000:1000), home `/home/chrome` (volume) |
| Display | Xvfb `$DISPLAY` (default `:1`), `$SCREEN` (default `1920x1080x24`), extra `$XVFB_ARGS` |
| Entrypoint | `tini -- entrypoint <cmd>`: starts Xvfb, waits for the socket, starts the desktop session if `DESKTOP=1`, execs `<cmd>` |
| Desktop session | off; `DESKTOP=1` turns it on, see "Desktop session" |
| Default CMD | `chrome-smoke`: Chrome with DevTools on 127.0.0.1:9222 + `chrome-probe`, exits with the probe status |
| Launcher | `chrome-gpu [chrome args]`: `google-chrome-stable` plus the ANGLE/Vulkan flags when `/dev/dri/renderD*` exists; `CHROME_NO_SANDBOX=1` adds `--no-sandbox` (fallback only) |
| Chrome path | `/usr/bin/google-chrome-stable`; version in `/etc/chrome-version` |
| Healthcheck | `healthcheck`: X socket present and Xvfb alive; with `DESKTOP=1` also every session process |
| Writable paths needed | `/tmp` (emptyDir), `/dev/shm` (>= 512Mi tmpfs), `/home/chrome` |
| Ports | 9222 only if your command enables remote debugging; bind it to 127.0.0.1 |

## Pod requirements

- `securityContext`: `runAsNonRoot`, `readOnlyRootFilesystem`, caps `drop: [ALL]`, `allowPrivilegeEscalation: false`, `supplementalGroups: [<render gid>]`, `seccompProfile` and `appArmorProfile` of type `Localhost` from `deploy/node` (see its README for why and for the no-sandbox fallback).
- GPU: deploy `deploy/k8s/dri-device-plugin.yaml` on the GPU node(s), request `rake-pro.github.io/dri: 1`. Without it Chrome falls back to SwiftShader; `chrome-probe -fail-on-swiftshader` catches that.
- Template: `deploy/k8s/chrome-smoke-pod.yaml`.

## Desktop session

For pages and applications that expect an ordinary desktop (audio output, a panel).
Opt-in with `DESKTOP=1`; any other value, or none, starts nothing below.

| Start order | Process | What it gives | Log |
| --- | --- | --- | --- |
| 1 | `dbus-daemon` | session bus, `$DBUS_SESSION_BUS_ADDRESS` | `/tmp/dbus-daemon.log` |
| 2 | `pipewire` | sound server with one output that discards what it plays ("Null Output") | `/tmp/pipewire.log` |
| 3 | `wireplumber -p policy` | routes streams to that output | `/tmp/wireplumber.log` |
| 4 | `pipewire-pulse` | the PulseAudio socket Chrome connects to | `/tmp/pipewire-pulse.log` |
| 5 | `blackbox` | window manager and bottom panel, one process; the work area is the screen minus the panel | `/tmp/blackbox.log` |

- Turn it on in a pod:

```
env:
  - name: DESKTOP
    value: "1"
livenessProbe:
  exec: { command: [healthcheck] }
  periodSeconds: 30
```

- Same pod requirements as without it: uid 1000, read-only root filesystem, no capabilities, the `deploy/node` profiles unchanged.
- Unix sockets only, in `/tmp/desktop-runtime` (`$XDG_RUNTIME_DIR`); no TCP listener, no remote access.
- Your command inherits both variables; a shell opened with `kubectl exec` does not, set them there by hand.
- A process that does not come up at start ends the container with its log on stderr.
- A process that dies later is not restarted: `healthcheck` fails and names it. Kubernetes ignores the image's `HEALTHCHECK`, so the restart needs the `livenessProbe` above.
- There is no system bus: one-off `/run/dbus/system_bus_socket` messages in the logs are expected.
- Configuration: `/etc/cluster-chrome/blackboxrc`, `/etc/cluster-chrome/blackbox-menu`, `/etc/pipewire/pipewire.conf.d/10-null-output.conf`.
- Cost when unused: about 40 MB unpacked (17 MB compressed), no processes.

## chrome-probe

```
chrome-probe -devtools http://127.0.0.1:9222 -wait 30s -expect-webdriver=false -fail-on-swiftshader
```

- Desktop session: `-expect-panel=true` asserts an available height below the screen height, `-expect-audio-output=true` at least one audio output and a running `AudioContext`; `false` asserts the opposite (no panel, no device).
- Audio devices are only visible to a secure page (https or localhost), not to `about:blank`: add `-url https://example.com/` or `-url http://127.0.0.1:9222/json/version`.
- Exit 0 pass, 2 assertion failed, 1 could not talk to Chrome. `-json=false` prints key: value lines; `-url` navigates first.

## Build and release

- `dev` is the working branch; CI builds both images, runs the smoke test with the sandbox on, in the no-sandbox fallback and under the pod security context, each asserting the bare display, repeats the last two with `DESKTOP=1`, checks the session's processes and Trivy-gates on CRITICAL.
- A promotion PR `dev -> main` (opened automatically by `sync-main.yml`) merges with a merge commit; `release.yml` mints the next semver tag (`release:minor` / `release:major` labels bump more) and pushes both images with `<version>` and `<major.minor>` tags. No `latest` tag.
- `trivy-rescan.yml` rescans the released images weekly at CRITICAL,HIGH.
- Chrome cannot be version-pinned (Google serves only the current stable); every release records the Chrome version it shipped in `/etc/chrome-version` and the image labels. Rebuild by merging any change (or dispatching `release.yml`).
- Go code is vendored; CI fails if `vendor/` drifts from `go.mod`.

## Local

```
docker build -t cluster-chrome:local .
docker run --rm --shm-size=512m --security-opt seccomp=deploy/node/seccomp/cluster-chrome.json cluster-chrome:local
docker run --rm --shm-size=512m --security-opt seccomp=deploy/node/seccomp/cluster-chrome.json -e DESKTOP=1 -e PROBE_ARGS=-expect-panel=true cluster-chrome:local
docker run --rm --shm-size=512m --device /dev/dri -e PROBE_ARGS=-fail-on-swiftshader cluster-chrome:local
```

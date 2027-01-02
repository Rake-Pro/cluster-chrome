# Changelog

Releases are semver tags minted by release.yml on every merge to main; the
section for a version is written when the promotion PR is opened.

## Unreleased

## v1.3.0 - 2027-01-02

### Added
- `DESKTOP=wayland`: the seat has an idle virtual pointer and keyboard
  (`seat-devices`), so pages report `(pointer: fine)` and `(hover: hover)` as
  they do under Xvfb. The devices never send an input event. `healthcheck` and
  `chrome-on-demand` cover the new process.
- `chrome-probe`: `input.pointer`, `input.anyPointer`, `input.hover` and
  `-expect-pointer`; CI asserts `fine` in every mode.
- `fonts-noto-core`, the font family ordinary Linux desktops ship. The image
  grows by about 43 MB (19 MB compressed).

### Fixed
- `chrome-on-demand` replaces its state file in one step; `healthcheck` could
  read it half-written and report a start as unhealthy.

### Changed
- CI: the session, `chrome-on-demand` and footprint checks run at the same
  time, and each image has its own build cache.

## v1.2.0 - 2027-01-02

### Added
- `DESKTOP=wayland`: second opt-in session, a headless Wayland compositor
  (`cage`) that renders on the DRM render node, with the same session bus and
  sound server. Chrome runs as a native Wayland client and renders through
  OpenGL ES. A software fallback with a render node present is logged.
- `chrome-on-demand`: container command that runs the display, the session and
  Chrome only while a file exists in `CONTROL_DIR`.
- `chrome-probe`: `webgl.class`, `-expect-renderer`, `-browser-gpu`.
- CI: three start/stop cycles in every mode, idle footprint of every session
  process.

### Changed
- `entrypoint` and `chrome-on-demand` share `session.sh`; the default mode and
  `DESKTOP=1` start the same processes as before.
- `healthcheck` also notices an Xvfb that died but was not reaped, and names it.
- The image grows by about 9 MB (3 MB compressed).

## v1.1.0 - 2027-01-02

### Added
- `DESKTOP=1`: opt-in desktop session for pages and applications that expect an
  ordinary desktop (audio output, a panel): session bus (`dbus-daemon`), sound
  server with a null output (`pipewire`, `wireplumber`, `pipewire-pulse`),
  window manager with a panel (`blackbox`). Off by default; the image grows by
  about 40 MB (17 MB compressed). `healthcheck` covers the session's processes.
- `chrome-probe`: reports `screen.availWidth`/`availHeight`, the number of audio
  outputs and the `AudioContext` state; `-expect-panel`, `-expect-audio-output`.
- CI: smoke tests under the pod security context (read-only root filesystem, no
  capabilities, seccomp and AppArmor profiles), with and without the session.

## v1.0.0 - unreleased

### Added
- Chrome image: debian trixie-slim (digest-pinned) + Xvfb + Google Chrome stable
  from Google's apt repo (key pinned by sha256 + fingerprint) + Mesa
  Vulkan/VA-API; runs as uid 1000 under tini; `entrypoint`, `chrome-gpu`,
  `chrome-smoke`, `healthcheck`.
- `cmd/dri-device-plugin`: Kubernetes device plugin advertising DRM render
  nodes as `rake-pro.github.io/dri`; `Dockerfile.plugin` (FROM scratch);
  `deploy/k8s/dri-device-plugin.yaml`.
- `cmd/chrome-probe`: CDP fingerprint probe (webdriver, UA, WebGL renderer,
  ...) with assertion flags; shipped in the image.
- `deploy/node`: seccomp + AppArmor profiles that let Chrome keep its own
  sandbox in a pod, with installer and README; `deploy/k8s/chrome-smoke-pod.yaml`.
- CI (build both images, smoke test with sandbox on and the no-sandbox
  fallback, Trivy CRITICAL gate, vendored-module check), release flow
  (dev -> main promotion PR, auto semver, two images), weekly Trivy rescan,
  Dependabot (actions, gomod, docker).

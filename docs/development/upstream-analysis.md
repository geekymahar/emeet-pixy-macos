# Upstream analysis: emeet-pixyd

| Item | Value |
|---|---|
| Repository | https://github.com/LarsArtmann/emeet-pixyd |
| Commit audited | `4852588a40d98e0ea8ec6900f83b24e6c998f41a` (2026-12-14, branch `master`) |
| Latest release | v0.7.0 (2026-12-14) |
| Licence | MIT, Copyright (c) 2026 Lars Artmann |
| Language | Go 1.27, about 33,700 lines including tests |
| Activity | 1,369 commits, 12 stars, 6 forks, 4 open issues (all hardware-support requests) |

## What upstream is

A Linux daemon that turns face tracking on when a call starts and privacy mode on when it ends. It has a CLI over a Unix socket, a web UI (templ templates, DataStar, server-sent events), a Waybar module and a NixOS module. Its README says it is Linux-only by design.

## Findings that matter for macOS

1. **Almost all code is Linux-only.** 117 of the Go files carry `//go:build linux`. The daemon is a flat `package main` built on hidraw, V4L2, `/proc`, netlink and systemd.
2. **The platform-neutral part is small.** `internal/pixy` (domain model, config, IDs, V2 command heads and parsers) has no build tag. It depends on two of the author's personal libraries (`go-error-family`, `go-branded-id`).
3. **Gimbal control upstream is V4L2, which is standard UVC.** Pan, tilt and zoom use the UVC camera-terminal controls. The same controls are reachable on macOS with a USB control request (verified, see `docs/hardware/verification.md`).
4. **Camera mode is HID.** A 9-byte config report plus a 4-byte commit report on report ID `0x09`: mode 0 idle, 1 tracking, 2 privacy. Hardware-verified upstream on Linux.
5. **A lens cover that is positional.** Upstream measured that tilt at or below −85° covers the lens in idle or tracking mode, and that leaving the zone uncovers it. It also found that mode writes sent 1.5–3 s after arriving there are silently dropped until an idle write is sent (`privacy_trap.go`). This is the physical basis for Smart Parking.
6. **The HID motor commands are not hardware-verified upstream.** Units, axis numbering and routing byte are marked as assumptions (`motor.go`, plan item M27). We do not use them for parking.
7. **Upstream holds a decoded command table** from the official app (162 heads, `tools/emhid/cmdtable.json`), including microphone mute get/set (`09 05 00 07/08`). Most are statically derived, not hardware-tested.
8. **Nothing upstream says whether the microphone works in hardware Privacy Mode.** We have to test it.
9. **Web UI dependencies are heavy for our needs:** templ, DataStar, several personal libraries, OpenTelemetry and Prometheus. It also streams camera preview frames, which this project does not want by default.

## Compatibility matrix

Reuse: **direct** (copy with attribution), **adapt** (port the idea or code with changes), **replace** (native macOS implementation), **skip** (not needed). "HW" marks items that need our own hardware check.

| Upstream function | Upstream technology | Decision | macOS approach | HW |
|---|---|---|---|---|
| Device IDs and model table | `internal/pixy/ids.go`, `device_tables_gen.go` | adapt | Keep the PIXY-family IDs; start with `328f:00c0` only as tested | yes |
| Camera mode protocol (idle, tracking, privacy) | hidraw writes | adapt | Same bytes through IOHIDDevice output reports | yes |
| State queries (mode, audio, gesture) | hidraw read | adapt | Same bytes; responses arrive as input reports | yes |
| V2 command heads and response parsers | `internal/pixy/v2head.go` | adapt | Port the constants and parsers we use; drop the personal error library | yes |
| Pan, tilt, zoom | V4L2 via `v4l2-ctl` | replace | UVC control requests through IOKit USB (verified to work unprivileged) | done for pan/tilt |
| Image controls (brightness and so on) | V4L2 | replace | UVC processing-unit controls, later phase | yes |
| Privacy-trap handling | `privacy_trap.go` | adapt | Reuse the timing knowledge in the state machine | yes |
| Device discovery | sysfs walk | replace | IOKit matching by vendor and product ID | done |
| Hotplug | netlink uevents | replace | IOKit matching notifications | yes |
| Camera-in-use detection | `/proc` scan and V4L2 | replace | CoreMediaIO `DeviceIsRunningSomewhere` listener | partly |
| Microphone state | PipeWire, ALSA | replace | CoreAudio device properties (presence, in use) | partly |
| Audio default-device switching | PipeWire | skip | The project must not change the selected microphone | no |
| Sleep and wake | systemd inhibit, logind | replace | IOKit power notifications | yes |
| Daemon lifecycle | systemd unit | replace | per-user launchd LaunchAgent | no |
| Device permissions | udev rules | skip | Not needed on macOS | no |
| CLI over Unix socket | `socket.go`, `internal/pixy/ipc.go` | adapt | Same idea: `pixyctl` talks to the service over a Unix socket in the user's Application Support directory | no |
| Auto mode (track on call start, privacy on call end) | `auto.go` | adapt | New explicit state machine; parking replaces privacy as the default end-of-call action | yes |
| Circuit breaker and reconnect | `circuitbreaker.go` | adapt | Bounded retry with backoff in the command queue | no |
| Presets | `state.json`, HID preset slots | adapt | Software presets first; hardware slots stay unverified | yes |
| Battery and charge | V2 HID | skip for now | The wired PIXY has no battery | no |
| Web UI | templ, DataStar, SSE | adapt | Keep the server-rendered, no-CDN approach; rewrite with `html/template` and a small script so there are no extra dependencies | no |
| Camera preview stream | `stream.go` | skip | No preview in the MVP | no |
| Web security middleware | `middleware.go`, nosurf | adapt | Rewrite: Host and Origin checks, session token, CSRF, rate limit | no |
| Metrics | OpenTelemetry, Prometheus | skip | Not needed for a local single-user tool | no |
| Self-update | `update.go` | skip | Release notifications are an optional later feature | no |
| Waybar, NixOS, Nix flake | Linux desktop | skip | Not applicable | no |
| Firmware extraction tools | `tools/emhid`, `tools/inno661` | skip | Keep as an upstream reference; do not copy | no |
| Tests | Ginkgo, simulators | adapt | Port the protocol test vectors; use the standard `testing` package | no |

## Fork or independent repository

**Decision: an independent repository that credits upstream, not a GitHub fork.**

- Less than a tenth of the upstream code can be used on macOS, and the layout will differ completely. A fork would carry 1,369 commits of Linux history that do not describe this code.
- GitHub shows forks as secondary to their parent and leaves them out of some search results. A macOS user searching for PIXY software should find this project directly.
- Upstream's history contains its own planning and status documents, which we would republish without reason.

How the relationship is kept:

- `LICENSE` keeps the MIT terms. `NOTICE` names upstream, its author, its licence and the audited commit.
- Every file that ports upstream code or constants says so in its header.
- The audited commit is recorded at the top of this file. To take a later upstream fix: read the upstream diff since that commit for `hid.go`, `device.go`, `privacy_trap.go` and `internal/pixy/`, port what applies, then update the commit here.
- Hardware findings from macOS that would help Linux users are reported upstream as issues.

## Supported models, as upstream states them

| Model | USB ID | Upstream status | Status here |
|---|---|---|---|
| EMEET PIXY | `328f:00c0` | Full support, hardware-verified | Under test |
| EMEET PIXY 2K | `328f:0118` | Supported | Not tested |
| EMEET Piko Dual | `328f:0101` | Experimental | Not tested |
| Other EMEET webcams (C960 and so on) | various | Recognised by name, no vendor commands | Out of scope |

## Known upstream limitations we inherit

- HID motor commands, preset slots, tracking variants and most decoded commands have static evidence only.
- The meaning of config bytes 3–7 and response bytes 2–7 is unknown.
- No initialisation handshake is documented; upstream works without one.

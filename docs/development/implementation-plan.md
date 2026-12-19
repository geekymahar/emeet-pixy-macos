# Architecture and implementation plan

Status: proposal after Phase 0 and the first hardware session. It changes when hardware results change.

## Architecture

One background service, one CLI, one small native bridge.

```mermaid
flowchart LR
  subgraph user["User"]
    browser["Browser (only when changing settings)"]
    cli["pixyctl"]
  end
  subgraph service["pixyd (per-user LaunchAgent)"]
    web["Local web server 127.0.0.1"]
    ipc["Unix socket API"]
    engine["Automation state machine"]
    queue["Serial command queue"]
    store["Config and state files"]
    san["Sanitiser"]
  end
  subgraph bridge["Native bridge (Objective-C, cgo)"]
    hid["HID: IOHIDDevice"]
    uvc["UVC: IOKit USB control requests"]
    cmio["Camera in use: CoreMediaIO listener"]
    audio["Microphone presence: CoreAudio"]
    power["Sleep and wake: IOKit power"]
    hot["Plug and unplug: IOKit notifications"]
  end
  cam["EMEET PIXY"]
  browser --> web --> engine
  cli --> ipc --> engine
  engine --> queue --> hid --> cam
  queue --> uvc --> cam
  cmio --> engine
  audio --> engine
  power --> engine
  hot --> engine
  engine --> store
  engine --> san
```

### Language choice

- **Go** for the service, CLI, state machine, web server and tests. Reasons: upstream is Go, so protocol code and test vectors port directly; the standard library covers HTTP, templates and embedding with no third-party dependency; the state machine is easy to test without hardware.
- **Objective-C behind cgo** for the six macOS integrations. Every one of them is a C-level Apple API. `tests/hardware/pixyprobe` already contains working code for four of them.
- No Swift, no Electron, no JavaScript framework. Two languages, with one clear boundary.

The alternative, an all-Swift service, would be one language but would reuse no upstream code and would need a hand-written or third-party HTTP server. Rejected for now; recorded so it can be revisited.

### Platform boundary

The Go core only sees interfaces. A fake implementation of each one drives the tests.

| Interface | Real implementation | Events it emits |
|---|---|---|
| `DeviceWatcher` | IOKit matching | connected, disconnected |
| `Gimbal` | UVC control requests | none (get and set, with ranges) |
| `ModeControl` | HID reports | none (get and set); reports "busy" when another app holds the device |
| `CameraActivity` | CoreMediaIO listener | in use, not in use, unknown |
| `Microphone` | CoreAudio | present, gone, in use |
| `Power` | IOKit power | will sleep, did wake |
| `Store` | files under Application Support | none |

### Smart Parking, as it will work

1. No app uses the camera, the timeout passes: remember pan and tilt, then tilt to the parked angle (default −75°, the lowest range where the camera keeps its microphone on; see verification session 9). No mode write.
2. An app starts using the camera: tilt and pan back to the remembered position. The firmware resumes the last mode by itself, so tracking comes back without a mode write.
   Mode writes (tracking on or off, hardware Privacy Mode) happen only on a user action or a settings change, and never within several seconds of entering or leaving the parked zone (verification log, test 16).
3. The microphone is never touched.

Rules: one hardware command at a time; a newer intent cancels a pending one; if camera activity is unknown, do nothing; hardware Privacy Mode set by the user is never overridden unless they opted in.

The full state list and transition table go in `docs/architecture/automation-state-machine.md` when the engine is written.

### Local web security, in short

Loopback only (listener and a peer-address check), no sign-in since session 12, Host and Origin allow-list, CSRF token on every state-changing request, POST only for changes, strict value validation, no raw HID endpoint. Details in `docs/security/threat-model.md`.

## Phases

| Phase | Content | Gate | State |
|---|---|---|---|
| 0 Research | Upstream audit, matrix, architecture, threat model | Approach documented with sources | done |
| 1 Hardware proof | Probe tool; park, restore, activity detection, microphone | Feasibility shown or scope revised | done; lens-down confirmed by eye; microphone level check still manual |
| 2 Core service | Bridge, interfaces, state machine, config, command queue, CLI | Unit and simulated tests pass | done: state machine, bridge, config, runner, `pixyd`, control socket, `pixyctl`, sanitiser; simulated tests pass under the race detector. Logs go to stderr, or to a size-capped file with `-log-file` |
| 3 Dashboard | Pages, capability-based controls, web security | Works locally with no remote assets | done: status and settings pages, sign-in by one-time link, Host, Origin and CSRF checks, strict CSP; tested in one browser (see verification, session 5). No diagnostics export page yet |
| 4 macOS integration | LaunchAgent, login start, sleep and wake, replug, install and uninstall | Runs without browser or EMEET STUDIO | done except three manual checks: LaunchAgent, log file, `pixyctl service`, install and uninstall tested on hardware (verification, session 6). Sleep and wake, replug, and log out and in are not yet run on hardware |
| 4a Framing and picture | Automatic and manual framing, lens position buttons, picture looks through the camera's own controls | Values read back on hardware | done (verification, session 7); what the picture looks like is unseen |
| 4b Daily-use controls | Off switch, microphone guard, raise on microphone use, Stay up, startup position on every wake, Picture page with live preview and sliders, lasting sign-in | Tests in the service and web packages; hardware session 10 | done; live preview not seen in a browser |
| 4c One mode, light dashboard | One Mode choice (Automatic, Manual, Lens down, Privacy, Off) in the service, CLI and dashboard; light theme; Settings page without the mode switches | Machine, service and web tests; hardware session 11 | done; one known limit (Still open 13) |
| 4d Direct access and shortcuts | Dashboard without sign-in, answered to this Mac only; port check and `--port` at install; keyboard shortcut set in Settings; Siri shortcuts offered at install | Dashboard closed on network addresses; shortcut registered | done except the owner-side checks: the key press itself and the Siri shortcuts were not run (verification session 12, Still open 14) |
| 4e One page, lasting picture | Full-width page; live picture kept while Status and Settings change; Picture page folded in; Mirror; arrows only in Manual; Manual returns to the saved position; shortcut recorder with a taken-combination check | Manual returns to the saved position on hardware | done except the owner-side look at the picture (verification session 13, Still open 15) |
| 4f Menu bar, positions, lock rule | Menu bar icon with modes and positions; up to 8 named lens positions (dashboard, menu, `pixyctl position`); lens down when the Mac is locked or the screen sleeps; quality choice for the dashboard picture | Done. Not checked by hand: the menu clicked, a real lock, 4K in a browser |
| 4g All listed camera controls | Zoom, focus, exposure, gain, white balance, hue, gamma, flicker filter; gesture switch; audio mode (dashboard, menu, `pixyctl`) | Zoom, focus, white balance, gain, hue and gamma write and read back on hardware. Gesture switch and audio mode work with commands found in session 18. Exposure and flicker filter are accepted by the camera and do not change with no app showing the picture (session 17) |
| 4h Dashboard motion and grouping | Adjust panel in five tabs (Looks, Light, Colour, Lens, More) that grows out of its button; press feedback; a line on the pressed control while a request runs; Status and Settings slide past each other while the picture stays; a tick that draws itself on success and a short shake on refusal; a small map of where the lens is inside its travel | Done; not seen by hand: the lens map, the end-of-travel give and the mode pick, which only show in Manual |
| 4i More camera settings | Focus, exposure and white balance locks, on-screen display, tracking target, gesture types 0, 1 and 3 (More tab, `pixyctl extra`) | Set and read back on hardware (session 19). Effect on the picture not seen by a person |
| 4j Manual starts at a chosen position | Setting `manual_position`, Settings page buttons, `pixyctl position manual` | Done; tested on hardware (session 21) except park and wake with the choice set |
| 4k Follow the camera's own mode change; live meters | `SyncFromCamera` every 2 s while an app uses the camera; Meters panel on the picture | Mode follow tested on hardware (session 22); meters tested on a drawn picture only |
| 4l Smooth arrows, finished look | 1 degree steps, press and hold, see-through meters, glass bar, lens mark, mode icons, viewfinder frame | Steps tested on hardware (session 24); look checked in the test browser only |
| 5 Quality and security | Hardware acceptance, benchmarks, privacy and history scans | No critical issue open | not started |
| 6 Release preparation | Binaries, checksums, docs, release notes | Release candidate ready | not started |
| 7 Publication | Final audit, owner approval, publish | Owner says yes | not started |

## Risks found so far

| Risk | Effect | Plan |
|---|---|---|
| EMEET STUDIO holds the HID interface exclusively | No mode control or tracking toggle while it runs | Detect and report it; parking still works over UVC; document that the two should not run together |
| EMEET STUDIO keeps the camera open | Camera always looks "in use", so parking never triggers | Same as above; consider ignoring known helper processes only if CoreMediaIO can tell clients apart (to be tested) |
| Firmware drops mode writes near the parked angle (upstream finding) | Tracking might not resume after wake | Order the wake sequence as tilt first, wait, then mode; re-assert once; test on hardware |
| `GET_CUR` may report the target, not the real position | We cannot confirm arrival | Use time-based settling; ask the owner to confirm visually once |
| Unsigned binaries trigger Gatekeeper | Harder install | Document the safe per-app approval; signing needs a paid Apple Developer account, optional and subject to approval |
| A mode write during a stream stopped the stream in 3 of 6 probe attempts (test 62) | A call could lose video | The service writes a mode only right after a camera start and only when the camera reports the wrong one, or when the user switches framing or privacy; the dashboard warns about switching during a call |

## Resource targets (to be measured, not assumed)

Idle CPU near 0%, resident memory under 50 MB, no network traffic except loopback, no periodic disk writes, wake latency under 2 s from camera start to gimbal command.

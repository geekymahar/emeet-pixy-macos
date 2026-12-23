# Hardware verification log

This file records what was checked on real hardware, how, and what is still open. A feature may be advertised only if it has a "verified" row here or is clearly labelled unverified.

Status words: **verified** (observed directly), **device-reported** (the device accepted the command and reports the new value, but nobody looked at the lens), **blocked**, **not tested**.

No serial numbers, location IDs or device UIDs are recorded here.

## Test setup

| Item | Value |
|---|---|
| Camera | EMEET PIXY, USB `328f:00c0`, device release `0x2004` |
| Computer | Apple Silicon Mac, macOS 27.2 |
| Tool | `tests/hardware/pixyprobe` (whitelisted commands only) |
| Other software running | Session 1: EMEET STUDIO open. Session 2: EMEET STUDIO closed |
| Camera client used for tests | Photo Booth, opened and closed by script |

## Device layout (session 1, 2026-12-16)

| Part | Finding |
|---|---|
| USB interfaces | 0 VideoControl, 1 VideoStreaming, 2 AudioControl, 3 AudioStreaming, 4 HID |
| HID | Vendor usage page `0x83`, report ID `0x09`, 32-byte input and output reports (ID included) |
| UVC camera terminal | ID 1, controls `0x020e6a`: pan/tilt absolute yes, zoom absolute yes, pan/tilt relative no |
| UVC processing unit | ID 3, controls `0x00177f` |
| UVC extension units | 1 (not used) |
| Pan range | −540000 to 540000 arc-seconds (±150°), step 3600 |
| Tilt range | −324000 to 324000 arc-seconds (±90°), step 3600 |
| Zoom | reported current value 100 |
| Microphone | one USB input device, 1 input stream, 48 kHz |

The ranges match upstream's Linux V4L2 values exactly.

## Results (sessions 1 and 2, 2026-12-16)

| # | Test | Result | Evidence |
|---|---|---|---|
| 1 | Find the camera by vendor and product ID without privileges | verified | `pixyprobe info` lists HID, UVC, video and audio parts as a normal user |
| 2 | Read gimbal position and ranges over UVC without root, driver or camera permission | verified | `ptz get` works through the VideoControl interface, also while an app is streaming |
| 3 | Park: tilt to −90° over UVC | verified | `SET_CUR` accepted in 6 of 6 attempts; `GET_CUR` reads −324000; the owner looked at the camera and confirmed the lens points down |
| 4 | Restore: tilt back to 0° | device-reported | `SET_CUR` accepted in 5 of 5 attempts; `GET_CUR` reads 0 |
| 5 | Microphone stays present while parked | verified (presence only) | CoreAudio device alive with 1 input stream after every park and restore |
| 6 | Microphone still delivers sound while parked or in Privacy Mode | not tested | Manual: watch the input level in System Settings → Sound. The service never records audio |
| 7 | See whether the camera is in use without opening it | verified | `kCMIODevicePropertyDeviceIsRunningSomewhere`, PIXY selected by model UID, no capture session |
| 8 | Event when an app starts the camera | verified | 5 of 5 starts reported, 0.9–1.3 s after the app was launched (includes app start-up time) |
| 9 | Event when the app stops the camera | verified | 4 of 4 quits reported, about 0.2 s after the quit command |
| 10 | Camera start is detected while parked | verified | Start event arrived with tilt at −90°; the stream started normally |
| 11 | HID queries with EMEET STUDIO closed | verified | `mode`, `devmode`, `audio`, `gesture`, `motorpos` answer. `track`, `ver`, `devver`, `funcsta`, `micmute` do not answer on this firmware |
| 12 | HID with EMEET STUDIO open | blocked | `IOHIDDeviceOpen` fails with `0xe00002c5` (exclusive access) |
| 13 | Set hardware Privacy Mode over HID | verified (read-back) | After the write, `mode` reads 2 |
| 14 | Microphone present in hardware Privacy Mode | verified (presence only) | CoreAudio device stayed alive, no device-list event. Sound delivery is test 6 |
| 15 | Set tracking and idle over HID during a normal stream | verified (read-back) | `mode` reads 1 and 0; the stream kept running; no audio event |
| 16 | Mode writes soon after leaving the parked position | **problem found** | Once: idle then tracking written 3.4 s and 4.6 s after tilt −90° → 0°. The video stream stopped 0.3 s later and macOS reported an audio device-list change 3 s after that. Not yet reproduced or isolated |
| 17 | Unplug and replug, sleep and wake, other apps (FaceTime, Zoom, Teams, browsers) | not tested | Later sessions |

## Firmware behaviour observed

These are observations from the mode query (`09 01 01 01`, byte 8). Upstream documents values 0, 1 and 2 only.

| Situation | Mode read |
|---|---|
| No app streaming, lens level | 3 (not documented upstream; looks like a standby state) |
| No app streaming, tilt at −90° | 2 (the firmware reports privacy by itself) |
| App starts streaming, lens level | the last mode written: 1 tracking or 0 idle |
| App starts streaming while tilt is −90° | 1 or 0, and the tilt stays at −90° |
| Idle or tracking written while nothing is streaming | still 3; the value takes effect when a stream starts |

Response framing seen: 4-byte head echo, then two 16-bit big-endian fields that look like a count and the payload length, then the payload at byte 8. `GET_MOTOR_POS` returned a 2-byte payload, not the three floats upstream expects, so it is not used.

## What this means

- **Smart Parking is feasible with standard UVC only.** Park and restore need no vendor command, no root and no driver.
- **The camera does not raise itself.** When an app starts the stream while parked, the lens stays down until we send the tilt. The service is needed for the wake, and macOS tells us about the start in time.
- **The firmware remembers the last mode.** Tracking resumes by itself when a stream starts. The wake path therefore does not need to write a mode, which avoids the problem in test 16. Rule for the state machine: no HID mode write within several seconds of entering or leaving the parked zone.
- **The microphone is a separate USB audio function.** It stayed present through parking, waking and hardware Privacy Mode. Whether it still delivers sound in each state is the one manual test left (test 6).
- **EMEET STUDIO conflicts.** It holds HID exclusively and keeps the camera open. With it running, only manual park and restore work.
- Upstream measured on Linux that tilt at or below −85° covers the lens. We did not capture frames, so the visual confirmation is test 3.

## Session 3 (2026-12-18): the service itself

`pixyd` ran in the foreground against the real camera with default settings (10 s timeout). Photo Booth was opened and quit twice by script. EMEET STUDIO was closed. The owner was not watching the lens; positions are from the service log and the device read-back.

| # | Test | Result | Evidence |
|---|---|---|---|
| 18 | Service finds the camera at start and picks the right state | verified | Log: `disconnected → parking-pending` within 50 ms |
| 19 | App starts the camera during the timeout: parking is cancelled | verified | `parking-pending → active` |
| 20 | App stops the camera: park after the timeout | verified | `active → parking-pending`, then `parking` exactly 10.0 s later, `parked` 2.5 s after that; tilt read back as −90° afterwards |
| 21 | App starts the camera while parked: wake | verified | `parked → waking → active` in 1.6 s (1.5 s of that is the fixed settle wait) |
| 22 | Second full cycle | verified | Same transitions and timings |
| 23 | Clean shutdown on SIGTERM | verified | Log: `pixyd stopped`, process gone |
| 24 | State file | verified | `state.json` holds the saved position and privacy flag only, mode 0600 |

Measured after about one minute of running, parked and idle: resident memory 16.7 MB, CPU 0.0%, 0.07 s CPU time in total. Binary size 4.4 MB (arm64, not stripped). These are single measurements, not a benchmark.

## Session 4 (2026-12-18): Privacy Mode and the command line

Real hardware, EMEET STUDIO closed, Photo Booth as the camera app. Readings taken with the probe and with `pixyctl status`. The owner was not watching; nothing here is a visual check.

| # | Test | Result |
|---|---|---|
| 25 | `pixyctl status`, `devices`, `doctor` against the running service | pass: model, USB ID, state, microphone and control channel reported; no serial number or path in the output |
| 26 | Second `pixyd` started while one runs | pass: refuses to start |
| 27 | Privacy written with the lens up and no stream, then an app starts the camera | firmware leaves Privacy Mode by itself: mode reads 0 while streaming and 3 after the stream stops. Privacy does not survive a stream start |
| 28 | Privacy written while an app is streaming | mode reads 2 and macOS reports the camera as no longer in use. The stream stops. Microphone device still alive |
| 29 | Idle written after test 28, app still open | mode reads 3; the stream does not come back until the app restarts it |
| 30 | Lens parked, then raised with no stream | mode keeps reading 2 for at least 11 s with the lens at 0°, until a stream starts |
| 31 | `pixyctl privacy on`, then Photo Booth opened (service running) | pass: state stays `hardware-privacy`, mode reads 2 14 s after the app opened, camera not in use. The service applied privacy again |
| 32 | `pixyctl park` and `pixyctl wake` while Privacy Mode is on | pass: both refused with a message; lens not moved |
| 33 | `pixyctl privacy off` | pass: state `idle`, mode reads 3 |
| 34 | `pixyctl tracking off/on`, `automation off/on` | accepted and shown in status. Whether tracking really starts and stops was not observed |

What tests 27 to 30 changed in the design:

- A mode reading of 2 does not prove the user asked for privacy (test 30). The service treats Privacy Mode as held only when it was requested through `pixyctl` (later also the dashboard). A privacy state set by another program is not detected.
- Because the firmware drops Privacy Mode when a stream starts (test 27), the service writes it again on every camera start while it is held (test 31). There is a short window, not measured, between the stream start and the second write.
- Leaving Privacy Mode uses an idle write; a tracking write follows after the quiet period if tracking is preferred.

## Session 5 (2026-12-18): the dashboard

`pixyd` with the dashboard on 127.0.0.1:8377, real camera, a Chromium-based browser. The owner was not watching the lens.

| # | Test | Kind | Result |
|---|---|---|---|
| 35 | Listening address | macOS | pass: `lsof` shows 127.0.0.1:8377 only |
| 36 | Page without a session; wrong Host header; POST with a foreign Origin | macOS, `curl` | pass: 401, 403, 403 |
| 37 | Sign-in link from `pixyctl dashboard --print` opened in the browser | browser | pass: redirected to the status page; the address bar no longer holds the token |
| 38 | Requests made by the page | browser | pass: only its own stylesheets, script and `/status.json`; no console errors |
| 39 | Park, then Wake, from the buttons | browser + hardware | pass: state went to `parked`, then `manual-override`; page reloaded by itself |
| 40 | Delay changed to 30 seconds and saved | browser | pass: confirmation shown, status page shows the new delay |
| 41 | Hardware Privacy Mode on, Park (refused), Privacy off, through the dashboard's POST endpoint | `curl` + hardware | pass: firmware mode read 2 after "on"; Park answered "Not done"; state left `hardware-privacy` after "off" |
| 42 | Service stopped while the page is open | browser | pass: "The service is not answering" banner within 5 s |
| 43 | Light mode, and a 375 px wide viewport | browser | pass: readable, no sideways scroll |

A bug found by test 39 on the first try: the page sent `Referrer-Policy: no-referrer`, which makes browsers send `Origin: null` on same-origin form posts, so every button was refused by the origin check. The simulated tests had not caught it because they set the Origin header by hand. The policy is now `same-origin`.

Not checked: Safari and Firefox; the page with JavaScript turned off (the fallback is a 5 s refresh); a screen reader.

## Session 6 (2026-12-18): start at login, install and uninstall

Installed with `scripts/install.sh` for one user, real camera, Photo Booth. Removed again afterwards. The owner was not watching the lens.

| # | Test | Result |
|---|---|---|
| 44 | Install without admin rights | pass: programs, LaunchAgent and log created under the home folder; service answered within 10 s |
| 45 | Service under launchd sees the camera | pass: `doctor` reports camera, camera activity, microphone and control channel, with no macOS permission prompt |
| 46 | Runs as the user, not root | pass |
| 47 | Automatic cycle under launchd | pass: parked after the idle delay, `active` 6 s after Photo Booth opened, `parked` again 15 s after it quit |
| 48 | Crash (`kill -9`) | pass: launchd started a new process within 1 s; state returned to `parked` |
| 49 | `pixyctl service stop` | pass: lens raised to tilt 0 first; not loaded in launchd; not started again in the next 35 s |
| 50 | `service start`, `service restart` | pass: answering again; restart gave a new process |
| 51 | Log file | pass: owner-only file in an owner-only folder; no user name or home path in it |
| 52 | Uninstall | pass: no process, no LaunchAgent, nothing listening on the port, programs removed, lens at tilt 0; `state.json` kept as documented |

Measured once, under launchd, lens parked, dashboard on but no page open: 22 MB resident memory, 0.20 s CPU time after about 20 s of running. Not a benchmark.

Not run, because they need a person at the Mac: sleep and wake, unplug and replug, log out and in. The steps are in `docs/usage/install.md`. Sleep, wake and disconnect are covered by simulated tests only.

## Session 7 (2026-12-18): framing, picture controls, privacy timing

Real camera, Photo Booth as the app, service run from a test build. The owner was not at the camera, so nothing here says what the picture looked like.

| # | Test | Result |
|---|---|---|
| 53 | Read the five picture controls | pass: ranges and defaults as listed in `protocol.md` |
| 54 | Studio light and Soften on | pass: read back brightness 143, contrast 133, saturation 136, sharpness 32, backlight 2. Brightness was written at the next camera start, not at once: with no app using the camera its write did not take |
| 55 | Looks survive an app starting the camera | pass: same values read while Photo Booth streamed |
| 56 | Looks off | pass: all five back at their defaults (brightness again at the next camera start) |
| 57 | `pixyctl move`, `save-position` | pass: pan -10, tilt 5 read back after two lefts and one up; centre returned to 0, 0 |
| 58 | Framing manual / automatic while streaming | pass: mode read 0 after `framing manual`, 1 after `framing auto` |
| 59 | Framing kept across camera starts | pass: 5 starts in manual all read mode 0, 3 starts in automatic all read mode 1; the stream ran until the app quit every time. The service wrote the mode once, about 0.3 s after the first start; later starts needed no write |
| 60 | A mode written while no app uses the camera | does not stick: 4 of 4 times the next stream started in tracking, with the service stopped |
| 61 | Held Privacy Mode, app starts the camera | The camera left Privacy Mode by itself each time (mode read 0). The service wrote it back 275, 292 and 284 ms after macOS reported the camera in use. For the next 22 one-second readings the mode stayed privacy. macOS kept reporting the camera as in use while Photo Booth was open |
| 62 | Test 16 again: idle then tracking written by the probe tool during a stream | stream stopped in 3 of 6 attempts (1 of 3 with the writes 4 s after a wake, 2 of 3 with the writes 10 s after). Photo Booth did not get the camera back until restarted |
| 63 | Dashboard: new controls | pass in one browser: Studio light toggled and showed as pressed; lens buttons disabled while parked with the reason shown; "Raising the lens." still shown after the page reloaded itself; no sideways scroll at 375 px; current-page marker readable in light mode (dark text on a light ground) |
| 64 | Microphone input level (`pixyprobe mic-level`) | not measured: macOS showed a permission prompt, which only the owner may answer. The tool measured nothing |

What tests 59, 60 and 62 mean together: a framing mode can only be set while an app is streaming, and a write in mid-stream can stop that app's video. The write the service makes itself, right after a camera start, did not stop the stream in 2 of 2 cases, and it is needed only once after a change. Switching framing by hand in the middle of a call carries the risk seen in test 62; the dashboard says so.

Not seen by anyone: whether automatic framing centres a face, what the looks do to the picture, and whether an app receives any picture in the 0.3 s of test 61.

## Session 8 (2026-12-18): the microphone is muted in the firmware's privacy mode

The owner reported no input level while the lens was parked. Measured with `pixyprobe mic-level` (peak and RMS only, nothing stored) while a system sound played through the Mac's speakers.

| # | Test | Result |
|---|---|---|
| 65 | Level by firmware mode | mode 2 (privacy): RMS about -78 dBFS, peak -65, the same with and without sound, so muted. Mode 3 or 1: RMS about -38, peak -14 with the sound. True at tilt 0 and at tilt -90 |
| 66 | Parking alone | the firmware enters mode 2 by itself at tilt -90, -84 and -80, so the service as built until now muted the microphone on every park. At -70 it stayed in mode 3 |
| 67 | Idle write while parked | mode reads 3, microphone live, lens stays at -90; still so 15 s later |
| 68 | Service with the fix, 5 automatic cycles | one idle write about 0.4 s after each park; mode 3 from the moment the lens arrived; level live while parked (RMS -38.6); streams started in mode 1 as before |
| 69 | Hardware Privacy Mode held by the user | microphone muted (RMS -78.7). This is the camera's behaviour and the service does not change it |
| 70 | Automatic framing, owner in view | fail, reported by the owner: the lens rose and stayed at one position; it did not follow, with the camera's gesture tracking on or off. Mode read 1 and the UVC position read 0, 0 throughout. Cause not found |

| 71 | Tracking with the service stopped, after a replug | pass, seen by the owner: the lens followed in Photo Booth. Status light: blue with tracking on, green with tracking off. Mode read 1 and the UVC position read 0, 0 while the lens was moving, so `GET_CUR` does not show where tracking has pointed the lens |

| 72 | Automatic framing through a full park and wake cycle, service running | pass, seen by the owner: after Photo Booth was quit the lens parked; when it was reopened the lens rose and tracking resumed without the gesture, light blue. The failure in test 70 did not recur; its cause was not pinned down (the camera had received many idle writes from the test tools before it) |

| 73 | Settings page: live lens preview | pass in one browser on the real camera: changing pan and tilt moved the lens within about half a second and the position read back as entered (-8, 28, then -10, 30); an out-of-range number moved nothing; nothing was saved to the settings file |

| 74 | Lens preview with automatic framing, app streaming | pass: mode read 1 before; the first preview paused tracking (mode 0) and the lens read pan 4, tilt 6; saving the settings page put tracking back (mode 1) within 2 s. The stream stayed up through both mode writes. Whether the lens then held still was not watched |

Earlier sessions said the microphone "stays available" while parked and in Privacy Mode. That was presence in macOS only; the level had not been measured, and it was wrong for sound.

## Session 9 (2026-12-18): a parked angle that keeps the microphone on, and the arrow pad

The owner reported that parking still looked wrong: the lens went down and the microphone went off. Session 8 freed the microphone with an idle write after the park; this session looks for an angle where the camera never mutes it. Levels measured as in session 8, with a system sound playing. Each angle: lens to tilt 0, idle write, move to the angle, wait.

| # | Test | Result |
|---|---|---|
| 75 | Firmware mode and level by parked tilt, read after 8 s and 20 s | -78: mode 2, muted (RMS -78.7). -77: mode 3. -76, -74, -72, -70, -65: mode 3, live (RMS about -30, peak -6). The camera enters its own privacy mode between -77 and -78 degrees |
| 76 | One minute at -75 | mode 3 and live at 8 s and at 60 s |
| 77 | Park at -75 straight after a stream | mode 3, live |
| 78 | Service parking at -75 (new default), 2 automatic cycles | mode 3 and live 4 s and 45 s after each park; the service's safety net (the idle write of test 68) was not needed once |
| 79 | Old settings file with -90 | loaded as -75 by the new build; the installed settings file shows -75 |
| 80 | Arrow press during a tracked stream, 3 streams, command line | each stream: a press 5 s in paused tracking (one idle write), a second press 8 s later kept the pause, `framing auto` put tracking back. All three streams ran their full length |
| 81 | The same from the dashboard, 1 stream, one browser | Left: note "Tracking is paused", drawing moved from 5 degrees right to straight ahead. Right, then Save position: tracking written back, stream still up |
| 82 | Three streams with nothing, one probe read, or one status call in mid-stream | all ran their full length (control for test 83) |
| 83 | Earlier build of this session: arrow press from the dashboard during a tracked stream | 2 of 2 streams stopped at about the time of the press, with no pause logged. Not reproduced after the fixes below (tests 80, 81). Cause not found; in one of the two, a `framing auto` write had been made 12 s earlier in the same stream |

Two faults found and fixed with tests 80 and 81: a pause stayed on record after the stream ended, so the next stream's arrow press did not pause tracking; and the check that runs 8 s after a stream starts could switch tracking back on during a pause.

Not checked: whether the lens is covered at -75 degrees. Upstream measured the covered zone as -85 and below, so assume it is not: at -75 the lens points down at the desk and may see part of it. The dashboard says so.

## Session 10 (2026-12-18): microphone-first raise, Stay up, the off switch, the guard, picture sliders

Hardware tests on the installed service. "Lens position" is what the camera reports over UVC.

| # | Test | Result |
|---|---|---|
| 84 | Raise on microphone use (setting on): a tool held the PIXY microphone for 8 s | the lens rose about 1.5 s after the microphone was taken (state idle, "kept up while the microphone is in use", tilt -6); 10 s after it was freed the lens parked at -75 |
| 85 | A 1 s microphone use | lens did not move |
| 86 | Microphone first, then camera (the meeting case) | lens up on the microphone; Photo Booth then started the camera and the state went idle to active with no lens move; both off, lens parked |
| 87 | Stay up on, 18 s, off | lens rose and stayed up with no camera session; parked 10 s after it was switched off |
| 88 | Wake target | every wake in this session went to the saved startup position (pan 5, tilt -6), including the wake after a tracked stream. Before, the position reported before parking was used, which after a tracked stream is not where the lens was |
| 89 | Microphone guard: lens tilted to -80 with the probe, more than 16 s after any park | the guard logged a release; mode 3 at 5 s and at 22 s; level live (RMS -28.0 with the test sound) |
| 90 | Off switch | switching off raised the parked lens once; move, park and stay-up were refused with a message; a Photo Booth stream started and ended with no write and no parking; switching on parked the lens again |
| 91 | Picture slider and look from the dashboard, one browser | contrast set to 150 by hand: page showed "by hand" and the camera read back 150; Vivid on: saturation read back 167 while contrast stayed 150; Auto and Vivid off: 133 and 136 again |
| 92 | Sign-in after a service restart, one browser | the dashboard opened signed in after a reinstall restarted the service; the session file is owner-only and holds hashes, not cookie values |

Not checked on hardware or in a browser:

- The live preview. The browser used for these tests does not allow camera access, so only the refusal path ran (the button went back to "Show preview"). The page is a secure context on `pixy.localhost` in that browser; Safari and Firefox are untested.
- What Vivid and Low light do to the picture, and what the sliders look like in a real picture.
- Raise on microphone use with a real meeting app.

## Session 11 (2026-12-19): one Mode choice, Lens down mode

Hardware tests on the installed service, driven with `pixyctl mode`. "hid" is the camera's mode read over HID (0 idle, 1 tracking, 2 privacy, 3 standby).

| # | Test | Result |
|---|---|---|
| 93 | Lens down chosen with no stream | lens at -75, hid 3, microphone live (RMS -26.9 with the test sound, read during test 94) |
| 94 | Lens down, then Photo Booth started the camera | service state stayed parked; `pixyctl wake` was refused with a message |
| 95 | Same, after the last stream had run in Automatic mode, first build | hid read 1 (tracking) during the stream: the camera resumes the mode of its last stream, so it would raise the lens to look for a face. The position reading still said -75 (see test 71: the reading is the last target, not where tracking moved the lens) |
| 96 | Same, with the fix: the service writes idle and sends the lens down again when the stream starts | written about 1 s after the stream started; hid 0 at 3 s and 8 s. In 3 of 5 runs the app's video then stopped (camera no longer in use at 14 s). Same effect as tests 62 and 83 |
| 97 | An idle write before the stream, to avoid test 96's write | does not help: hid stayed 3, and the camera still resumed tracking when the stream started (2 of 2) |
| 98 | Lens down to Automatic with the camera in use | lens rose to the saved position, tracking written, hid 1 |
| 99 | Automatic to Manual mid-stream | hid 0, Photo Booth kept running |
| 100 | Privacy, then straight to Lens down, then Off, then Automatic | hid 2 and state hardware-privacy; then privacy released, lens at -75, hid 3; then lens raised once and nothing more sent; then Automatic again. No mode left a switch of the mode before it |
| 101 | Mode tiles in one browser | Manual and Automatic chosen from the page; exactly one tile shown as chosen each time |

Not checked: whether the lens really rose during test 95 (nobody was watching; the conclusion comes from the mode reading), and the look of the pages in Safari or Firefox.

## Session 12 (2026-12-19): no sign-in, this Mac only; port check; keyboard shortcut; Siri shortcuts

Automated macOS tests on the installed service. No camera command was new in this session.

| # | Test | Result |
|---|---|---|
| 102 | Dashboard without a cookie, from this Mac | `/` and `/settings` answer 200 at once; no sign-in page |
| 103 | The same port on the Mac's two network addresses | connection refused on both (nothing listens there); the listener is `127.0.0.1:8377` only |
| 104 | Wrong Host name; POST from another origin; POST with no session | 403 each; the mode did not change |
| 105 | Install while another program holds the port (a test server started for this) | the script named the program and the `--port` option; the service ran without the dashboard |
| 106 | Install with the port free | dashboard address printed; service stops and starts cleanly with the new event loop |
| 107 | Keyboard shortcut recorded in the Settings page (key event sent by script inside the page) and saved | field showed ctrl+opt+cmd+U; "Settings saved"; no registration warning in the log |
| 108 | `pixyctl shortcuts install` | two shortcut files built and signed by macOS; the Shortcuts app was opened with each |

Not checked, and nobody but the owner can check them: pressing the keyboard shortcut (this session could not send key presses, so only the registration with macOS is confirmed, not that a press reaches the service); pressing "Add Shortcut" in the two windows; running a shortcut from the Shortcuts app or by Siri, which also needs "Allow Running Scripts" switched on; signing on a Mac that is not signed in to iCloud. The check that a request really comes from this Mac (`RemoteAddr`) is covered by the simulated test `TestOnlyThisMacIsAnswered` only: no request from another device can reach the listener to try it for real.

## Session 13 (2026-12-19): one page with a lasting picture, Manual returns to the saved position, shortcut check

| # | Test | Kind | Result |
|---|---|---|---|
| 109 | Manual mode returns to the saved position | real hardware | lens moved from tilt -20 to -10 with two presses, mode set to Automatic and back to Manual during a stream: position read back as the saved pan 10, tilt -20; log "manual mode: lens moved to the saved position" after the idle write. Run twice |
| 110 | Keyboard shortcut pressed by the owner | real hardware | log shows three presses switching "Lens stays up" off, on, off; the lens parked 10 s after the last one |
| 111 | Shortcut already used by macOS | automated macOS | Shift+Command+4 (the screenshot shortcut) refused from the Settings page and from `pixyctl hotkey` with "is already a macOS shortcut"; Control+Option+Command+Y accepted, then set back to U |
| 112 | Recorder in the Settings page | automated macOS (key events sent by script inside the page) | one modifier refused with a hint; a combination without a letter prompts for one; a valid one is checked and saved without a Save button |
| 113 | Status to Settings and back | automated macOS | the same video element stays in the page across the change and across form posts; address and title change; no sideways scroll at 375 px |
| 114 | Page opened in Lens down mode | automated macOS | the page starts no camera stream and says why; the button to turn the picture on is hidden |

| 115 | Left and right arrows in Manual mode, seen by the owner in the live picture | real hardware, owner's report | correct after the swap |
| 116 | Picture column on the right with its controls on the picture | automated macOS | column stays in view after scrolling 600 px; badge reads "Manual: 10° right, 20° down"; Adjust opens the picture settings over the picture; no sideways scroll at 1600 px |

"AI tracking on" on the badge means: the mode is Automatic and an app is using the camera, which is when this software has switched the camera's own face tracking on. It is not a reading of whether the camera has found a face.

Not checked by this project's tests: the live picture itself and the Mirror switch seen in a picture. The test browser blocks camera access, so only the refusal path ran. The left and right swap rests on the owner's report that the arrows were inverted in the unmirrored picture. A combination that only one app uses in its own menus is not detected by the shortcut check (macOS offers no list of those).

Finding: the camera does not report where its tracking has moved the lens (it answers with the last position it was sent, as in test 27), so the page shows no lens position in Automatic mode.

Finding: the lens staying up for three minutes before this session was the "raise on microphone" setting at work: an app held the PIXY microphone (the log shows idle, then parking 10 s after the hold ended). Not a fault of the 10 second rule.

## Session 14 (2026-12-19): menu bar icon, named positions, lens down on lock, picture quality

| # | Test | Kind | Result |
|---|---|---|---|
| 117 | Named positions from the command line: save two, list, go to the first | real hardware | lens read pan 15 then pan 25 after two presses right; "go" brought it back to pan 15, tilt -20; the list marks the one in use |
| 118 | Unknown position name, and a name with angle brackets | automated macOS | both refused with a plain message; nothing sent to the camera |
| 119 | Menu bar icon | automated macOS | a capture of the menu bar strip shows the camera icon while the service runs and not while it is stopped |
| 120 | Lock and unlock, with "Lens stays up" on and no camera session | real hardware, simulated notice | a posted `com.apple.screenIsLocked` notice parked the lens within 5 s; the unlock notice raised it again; both logged |
| 121 | Lock rule: stays away from a camera session; does nothing when switched off; positions outside the operating range refused | simulated | unit tests pass |
| 122 | Position buttons, "Save as", quality choice and the two new settings on the pages | automated macOS | present; no sideways scroll at 1600 px and 375 px |

The lock test used a notice posted by a test program, not a real lock of the Mac. The menu was not opened or clicked by a test: its items call the same handlers as the command line.

Picture quality is what the dashboard page asks the browser for (720p, 1080p or 4K). The page shows the size that actually arrived. No test here saw a picture, so which sizes this camera delivers to a browser is not verified.

## Session 15 (2026-12-19): the camera's remaining controls, gestures, audio mode

| # | Test | Kind | Result |
|---|---|---|---|
| 123 | Read range, default and current value of the eleven new UVC controls | real hardware (read only) | all eleven answer; ranges are in `protocol.md` |
| 124 | Read the gesture switch and the audio mode | real hardware (read only) | gesture on, audio mode live; the raw answers match the layout in `protocol.md` |
| 125 | Automatic switches and the values they govern; new controls left alone unless set by hand; values clamped | simulated | unit tests pass |
| 126 | New sliders, switches, flicker choice, gesture and audio buttons on the page; disabled in Privacy mode | automated macOS | present; no sideways scroll at 1600 px |

**Not tested: writing any of these.** The camera was in the Privacy mode the owner had chosen for the whole session, and this project does not write to a camera in Privacy mode to try things out. No zoom, focus, exposure, white balance, gain, hue, gamma, flicker, gesture or audio write has been sent yet. Until that is done these features are built but unverified.

## Session 16 (2026-12-19): dashboard motion and grouping

Automated macOS tests only, in the test browser. Nothing was sent to the camera, which stayed in the owner's Privacy mode.

| # | Check | Result |
|---|---|---|
| 127 | Adjust opens from its button and shows one tab at a time | Pass: Looks 1 group, Light 7 controls, Lens 4 (Sharpness, Zoom, Auto focus, Focus); the origin was set from the button |
| 128 | Status to Settings and back with the page transition | Pass: the same video element stays, direction 1 then -1, the transition finishes |
| 129 | A pressed control shows it is busy, a success shows the tick | Pass with Mirror, switched and switched back |
| 130 | No sideways scroll at 1600 px | Pass |

Not tested: the lens map, the give at the end of the lens's travel, the mode pick and the refusal shake (they need Manual mode or a refused request); Safari and Firefox, where the page transition falls back to a plain swap if the browser lacks it; how the motion feels to a person.

## Session 17 (2026-12-19): write tests for the controls of session 15, dashboard effects in Manual

Real hardware, with the owner's go-ahead. The mode was switched from Privacy to Manual for the tests and back to Privacy at the end. No app showed the picture during the tests and nobody looked at one, so "Pass" below means the camera reported the new value, not that the picture was seen to change.

| # | Check | Result |
|---|---|---|
| 131 | Zoom set to 130, read back | Pass |
| 132 | Focus set to 300 | Pass; auto focus read 0 afterwards |
| 133 | White balance set to 4000 | Pass; auto white balance read 0 afterwards |
| 134 | Gain 20, hue 140, gamma 140 | Pass, each read back |
| 135 | Exposure set to 200 (exposure mode to manual first) | **Fail.** The camera accepts both requests and keeps mode 8 (aperture priority) and exposure 300. Its GET_RES says modes 1 and 8 exist |
| 136 | Flicker filter set to 60 Hz | **Fail.** Accepted, value stays 1 (50 Hz). GET_MIN is 1 and GET_MAX is 2, so this camera has no Off |
| 137 | Out-of-range value and unknown control | Pass: refused with the range, nothing sent |
| 138 | Reset of each control | Pass for zoom, hue, gamma and the three automatic switches. Gain stayed at 20 after its reset and was set back to 0 by hand |
| 139 | Hand gestures off, per the upstream command | **Fail.** Accepted; the camera still answers "on" after 0.3 s and after 3 s |
| 140 | Microphone sound to noise cancelling and to original | **Fail.** Accepted; the camera still answers "live" after 0.3 s and after 3 s |
| 141 | Zoom 130, hue 140, focus 300 across lens down (Smart Parking) and `wake` | Pass: same values read while parked and after the lens came up |
| 142 | Dashboard in Manual, test browser: lens map shown; Right moves the dot and the badge (15° to 20°), Left moves both back; pressed arrow shows the busy line | Pass |
| 143 | A refused request (test 139 from the page) shows the red message with the shake | Pass |
| 144 | Privacy chosen on the page: the tile shows busy, then the pick effect; the camera reports privacy | Pass |

Changes made because of these results: a value the camera keeps is now reported as not done and is not stored as a wish; the flicker filter offers only the settings the camera's range allows.

Not tested: any of this while an app shows the picture (exposure and flicker may only change then); what any setting does to the picture; the give at the end of the lens's travel (it would need many moves to the limit); a replug.

## Session 18 (2026-12-19): gesture and audio switches, with commands not in upstream's notes

Real hardware. The owner lifted the "documented commands only" rule for this work. A scratch tool sent single commands and printed every answer; it refused device 0, device 1 category 0 and devices 6 and up.

| # | Check | Result |
|---|---|---|
| 145 | Audio mode set with `09 05 00 03 00 01 00 01 03`, then read | Pass: read 3 (original); set back to 2 (live) |
| 146 | Gesture type 2 set with `09 04 02 00 00 02 00 02 02 00`, then read | Pass: read off; set back to on |
| 147 | The same through `pixyctl gesture off|on` and `pixyctl audio noise-cancelling|original|live` in Manual mode | Pass, five of five, each read back by the service |
| 148 | A set without a value | Audio: refused with status 40, setting unchanged |
| 149 | Microphone after the tests, Manual mode, 2 s level measurement by the probe | Signal present (peak -37.7 dBFS) |

Found on the way, and not good: eight probe queries taken from upstream's table were set commands on this camera (see `protocol.md`). They are removed from the probe. The auto-privacy delay and meter mode read 0 afterwards; what they were before is not known.

Not tested: what gesture types 0 to 4 are; any of the other heads that answered; whether the auto-privacy delay of 0 changes how the camera behaves.

## Session 19 (2026-12-19): more camera settings from the same command family

Real hardware, same rules as session 18 (single commands, devices 0, 1 category 0 and 6 and up never touched). Camera in Manual or Automatic for the tests, Privacy restored at the end. "Pass" means the camera reported the new value; nobody looked at a picture.

| # | Check | Result |
|---|---|---|
| 150 | Focus lock, exposure lock, white balance lock: on, read, off, read | Pass, all three, status `20` |
| 151 | On-screen display on, read, off, read | Pass. What it shows on the picture was not seen |
| 152 | Picture flip: values `01 00` and `00 01` | Accepted, reads back 0 both times: no effect found. Not built |
| 153 | Gesture types 0, 1 and 3 on and off | Pass, each read back. Type 4 refused (`40`), types 5 and 6 read 0 |
| 154 | Tracking target: face, half body | Pass while tracking; full body refused (`40`). Reading it returns 0 when the camera is not tracking, so the page shows it only when read |
| 155 | The same through `pixyctl extra`, and focus lock from the dashboard (More tab) | Pass |
| 156 | Tracking target half body through the service, first try | Fail, read-back too early; passes with a longer wait |

Not tested: what any lock does to a picture; what the on-screen display or gestures 0, 1, 3 are; whether the target survives the camera going idle (it read 0 after a minute with no app using the camera). Not built: privacy delay, focus mode, meter mode, flip (no effect or meaning unknown).

## Session 20 (2026-12-19): exposure and flicker with a picture running

The owner had the dashboard picture on in a browser (camera in use), Manual mode. Automated read-back only; nobody reported what the picture looked like.

| # | Check | Result |
|---|---|---|
| 157 | Exposure mode to manual, exposure 600 | Pass: reads manual and 600. Tests 135 failed the same commands with no picture running |
| 158 | Flicker filter to 60 Hz | Pass: reads 2. Test 136 failed the same command with no picture running |
| 159 | Reset: auto exposure and flicker 50 Hz restored | Pass. The exposure time keeps showing 600 while automatic exposure is on |

So the camera applies exposure and the flicker filter only while an app is showing the picture. This confirms the guess made after session 17. The service still reports "Not done" if the camera keeps the old value, which is what the owner sees with no picture running.

Not tested: what the picture looked like.

## Session 21 (2026-12-19): choosing where Manual mode goes

Real hardware, Manual and Automatic, one temporary position (removed afterwards, the owner's own position untouched).

| # | Check | Result |
|---|---|---|
| 160 | Saved position Desk (pan 10), second position Test Wide (pan 20), Manual starts here set to Test Wide | Pass: the lens moved to pan 20 at once |
| 161 | Automatic, then Manual again | Pass: the lens went to pan 20, not to the saved position |
| 162 | Manual starts here set to none | Pass: the lens went to the saved position (pan 10) |
| 163 | Deleting the position that Manual starts at | Pass: the choice is cleared, Manual falls back to the saved position |
| 164 | Unknown name, missing name | Refused with a message |
| 165 | Settings page buttons "Manual starts here" and "Use the saved position" | Pass in the test browser, with the message shown |

Not tested: park and wake in Manual with the choice set (the owner's app held the camera, so the lens did not park); a restart of the service with the choice set (the choice is stored in the settings file and covered by a unit test of the rule, not by a restart on hardware).

## Session 22 (2026-12-19): following the camera's own mode change, and live meters

Real hardware for the mode follow, the test browser with a drawn test picture for the meters. A real hand gesture was not made: the camera's tracking switch was written once with the mode command instead, which is what a gesture does on the camera.

| # | Check | Result |
|---|---|---|
| 166 | Tool in Manual, an app using the camera; camera mode written to tracking | Pass: the tool showed Automatic within about 7 s, and wrote nothing back |
| 167 | Camera mode written to idle | Pass: the tool showed Manual within about 8 s |
| 168 | Automatic, then camera mode idle, with a different Manual position chosen | The tool showed Manual and ran the move to the Manual position. The lens was already there, so the move itself was not seen |
| 169 | Unit tests: wish follows after the second matching reading; nothing changes with no app on the camera or a privacy reading | Pass (simulated) |
| 170 | Meters panel with a drawn test picture: lighting, noise, sharpness, frame rate, exposure map, reset, hide and show | The numbers appear and change; reset clears them. Frame rate read 1 to 3 because the test pane draws slowly: not a measure |

Not tested: a real hand gesture; the meters on a real picture (the values and the words good, clean, sharp, smooth are this page's own estimates and thresholds, not checked against a reference); frame rate on a real 30 frames a second stream; Safari and Firefox.

## Session 23 (2026-12-19): one Save position button

Real hardware in Manual mode, through the test browser. Desk is the tester's own saved position; it was moved and put back (pan 10, tilt -10). Temporary position "Temp Spot" removed afterwards.

| # | Check | Result |
|---|---|---|
| 171 | Desk in use, arrow right, Save position | Pass: Desk updated to pan 15, no name asked, message shown |
| 172 | No saved position in use: the name field is hidden, first click on Save position shows it and focuses it, Escape hides it, second time typed name and saved | Pass: Temp Spot saved and now in use |
| 173 | A refresh of the page while the name field was open | Pass: it stayed open |
| 174 | Choosing a saved position now moves the lens to that position, not to the Manual-start position | Code path changed and built; the page test and the unit rule pass; not tried with a separate Manual-start position on hardware |
| 175 | Page test (simulated): one Save position button, no Save as, hidden name when one is in use, name field when none is | Pass |

Not tested: Safari and Firefox.

## Session 24 (2026-12-19): 1 degree arrow steps with press and hold

Real hardware, Manual mode, through the test browser with simulated pointer presses. The lens was put back at the owner's saved position (pan 10, tilt -10) afterwards.

| # | Check | Result |
|---|---|---|
| 176 | `pixyctl move right` three times, left three times, down, up | Pass: each press moved exactly 1 degree and the camera reported it |
| 177 | One press on the page | Pass: one request, 1 degree, no double step from the click that follows |
| 178 | Holding right for 2 s | Pass: 17 requests, the lens went from 6 to 22 degrees (about 8 degrees a second); the map dot followed; stopped at release |
| 179 | Held arrows answer with a short JSON reply instead of a page | Pass: a full page took 500 to 750 ms, the short reply about 100 ms |

Not tested: a real mouse or finger hold (the presses were simulated events); whether 8 degrees a second feels smooth to the owner; touch screens; the 1 degree step on the end stops.

## Session 25 (2026-12-23): slow dashboard and menu bar

Automated macOS timing on the installed service, real camera in hardware Privacy Mode. No new camera command was sent. The cause: every dashboard page, every 2 second poll and every menu action read the camera again, and all reads wait for one lock.

| # | Check | Result |
|---|---|---|
| 180 | Before the change: one page, four pages at once, `/status.json`, `pixyctl picture` | 0.6 to 1.1 s; 2.4 to 2.5 s each; 0.13 s; 1.5 s |
| 181 | After the change (status kept 1 s, picture readings 3 s, both dropped by any command that changes something): the same checks | First request after the pause 0.3 to 0.8 s; then 5 ms for a page, 20 to 40 ms for four at once, 1 to 2 ms for `/status.json`, 0 s for a second `pixyctl picture` |

Not tested: the menu bar menu opened by hand (it was not timed); a held arrow and a mode change after the change, on the page; a slow reading when the camera is in use by an app.

## Session 26 (2026-12-23): menu bar slow to open

Automated macOS timing on the installed service. The LaunchAgent had `ProcessType` Background and `LowPriorityIO`, which put the service at the lowest scheduling priority (priority 4 in `ps`). The change makes it Interactive (priority 37).

| # | Check | Result |
|---|---|---|
| 182 | `/status.json` six times with every CPU core busy, old setting (Background applied to the running process with `taskpolicy -b`) | 0.2, 0.001, 1.4, 1.1, 3.2, 0.07 s |
| 183 | The same with the new setting | 0.002 to 0.056 s |

Not tested: the menu opened by a real click (the accessibility timing of a press was not usable: it took about 1.5 s on every press for reasons outside the service, and the service's main thread showed no work of its own while the menu opened); other Macs.

## Still open

1. Visual confirmation that the lens returns to the same framing after a wake (the parked position itself is confirmed).
2. Why automatic framing once did not follow a face (test 70). It worked in tests 71 and 72; watch for it in daily use.
3. Tests in row 17.
4. Does tracking move the lens out of the parked zone by itself during a long call?
5. Whether a frame reaches the app in the 0.3 s before Privacy Mode is restored (test 61), and what the app shows afterwards.
6. What each picture look does to the image (needs a person in view).
7. Why a mode write in mid-stream sometimes stops the stream (test 62), and whether the same happens in apps other than Photo Booth.
8. Sleep and wake, unplug and replug, log out and in on hardware.
9. What the lens sees at the parked angle of -75 degrees (needs a person to look at the picture).
10. Why two streams stopped at an arrow press in an earlier build (test 83).
13. Lens down after an Automatic stream: stopping the camera's own tracking needs a write during the stream, which stopped the app's video in 3 of 5 runs (test 96). No way found to make the camera forget tracking between streams (test 97).
12. The live preview in a real browser, and the looks and sliders seen in a picture (session 10).
11. Whether the threshold of test 75 is the same on other units and firmware versions. The parked angle can be set from -76 to -65 in the settings file.
14. The keyboard shortcut pressed for real, and the two Siri shortcuts run from the Shortcuts app and by voice (session 12).
15. The live picture, Mirror, and left and right seen in a real browser (session 13).
16. The menu bar menu opened and used by hand; a real lock, screen sleep and unlock (session 14).
17. Which picture sizes the browser gets from the camera at 1080p and 4K, and how smooth 4K is (session 14).
18. The controls of session 15 seen in a picture by a person; whether they survive a new stream and a replug.
19. Answered in session 20: yes, they change while an app shows the picture. Not yet seen in a picture.
20. Gesture switch and audio mode work since session 18. Open: which gesture each of the five types is; the switch only changes type 2.
22. The auto-privacy delay reads 0 and its earlier value is unknown (session 18). Watch whether the camera still enters its privacy mode by itself.
21. A reset of gain leaves the camera's value in place (test 138).

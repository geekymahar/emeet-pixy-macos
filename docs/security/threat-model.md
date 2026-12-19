# Threat model (initial)

Status: written before implementation. Each control gets a test in Phase 3 and Phase 5; this file is updated with the test names.

## What we protect

1. **Physical camera control.** Who can raise the lens, move the gimbal, or turn off hardware Privacy Mode.
2. **The user's expectation of privacy.** A parked lens must stay parked unless the user or a real camera session raises it.
3. **Local information.** Device identifiers, logs and settings.
4. **The repository.** No personal data in any commit, artefact or CI log.

## What the service can and cannot do

It can send a fixed set of commands to the camera and read device state. It does not capture video or audio, does not listen on the network, has no remote control channel, sends no telemetry and runs without root.

## Attackers and controls

| Attacker | Attack | Control |
|---|---|---|
| A website the user visits | Sends requests to `http://127.0.0.1:<port>` to move the camera (cross-site request forgery) | State changes need POST, a session cookie and a CSRF token. `Origin` must match the dashboard origin exactly. No CORS headers are ever sent |
| A website using DNS rebinding | Points its own hostname at 127.0.0.1 to pass same-origin checks | `Host` must be `127.0.0.1:<port>` or `localhost:<port>`; anything else gets 421 and no content |
| A website or device on the local network | Connects to the dashboard port | The listener binds to 127.0.0.1 only. There is no setting in the dashboard to change that |
| Another local user on the same Mac | Uses the dashboard or the socket | The socket and data directory are mode 0700/0600 and owned by the user. The dashboard has had no sign-in since session 12 (the owner's choice), so another account logged in on the same Mac can open it. See "No sign-in" below |
| A process running as the same user | Anything | Out of scope: it can already use the camera and USB directly. We avoid making it easier (no world-readable token, no debug endpoints) |
| A malicious or broken USB device | Sends unexpected HID or UVC responses | Fixed-size buffers, length checks, head-echo checks, fuzz tests on every parser. Device text is escaped before display |
| A crafted request to the dashboard | Oversized bodies, bad numbers, path tricks | Body size limit, strict types and ranges for every setting, static files served from an embedded file system only, no file paths taken from requests, rate limit on changes |
| A bug report reader | Finds serial numbers or home paths in shared diagnostics | One sanitiser used by logs, diagnostics and exports. Serial numbers are never read from the device at all |
| A contributor or dependency | Adds code that phones home or leaks data | Minimal dependencies, pinned CI actions with least permissions, secret and privacy scans in CI, no secrets available to pull requests from forks |

## Decisions that follow

- No endpoint, CLI command or config key accepts raw HID bytes.
- No GET request changes hardware state.
- Hardware Privacy Mode is turned off only by an authenticated user action. Automation leaves it alone unless the user opted in.
- Automation raises the lens only on a camera-in-use event for the PIXY itself. If activity state is unknown, it does nothing.
- macOS camera and microphone indicators and permission prompts are never touched.
- The serial-number query exists in the protocol and is deliberately not implemented.
- Security headers on every response: `Content-Security-Policy` with `default-src 'none'` and `'self'` for styles and scripts, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: same-origin`, `Cache-Control: no-store` on dynamic pages.

## Known limits

- Smart Parking is a physical position, not an electrical switch. The sensor is still powered and any app can start it; macOS shows its indicator when that happens. Documentation must say so.
- Any process of the same user can send the same USB commands we do. The service is not a security boundary against local malware.
- While EMEET STUDIO runs it owns the HID channel, so mode state may differ from what the service believes.

## Privacy requirements for the repository

Listed in `AGENTS.md`. Enforcement before the first commit: `.gitignore`, a project privacy scan (home paths, serial-like strings, UUIDs, location IDs, email addresses), Gitleaks for secrets, both as a pre-commit hook and in CI, plus a full-history scan before publication.


## Dashboard as built (phase 3)

Code: `internal/web`. Tests: `internal/web/web_test.go` (simulated) and session 5 in `docs/hardware/verification.md` (real browser).

| Threat | Control | Test |
|---|---|---|
| Another device on the network | Listens on `127.0.0.1` only; the address is not configurable, only the port | `TestListensOnLoopbackOnly`, test 35 |
| DNS rebinding | Host header must be `127.0.0.1:<port>` or `localhost:<port>`, on every path including static files | `TestHostHeaderIsChecked` |
| Another user on this Mac, or a local program | Not stopped since session 12: the sign-in was removed at the owner's request. Anything running on this Mac can load the pages and, with the form token from a page, change settings | accepted risk |
| A web page in the owner's browser posting to the dashboard (CSRF) | POST needs a same-origin Origin (or Referer), `Sec-Fetch-Site: same-origin` when the browser sends it, and a per-session token; the cookie is `SameSite=Strict` and `HttpOnly` | `TestCrossSiteAndTokenlessPostsAreRefused` |
| Changing the camera with a link or an image tag | GET never changes anything | `TestGetNeverChangesAnything` |
| Raw device commands | A fixed list of named actions, mapped to the same fixed command set as `pixyctl` | `TestActionsMapToTheFixedCommandSet` |
| Script injection | `html/template` escaping; CSP `default-src 'none'` with `'self'` for styles and scripts; no inline script or style | `TestActionMessageSurvivesAutoReloadThenExpires`, `TestPagesUseNoRemoteOrInlineCode`, `TestSecurityHeadersOnEveryResponse` |
| Framing (clickjacking) | `frame-ancestors 'none'` and `X-Frame-Options: DENY` | `TestSecurityHeadersOnEveryResponse` |
| Oversized or malformed requests | 8 KB body limit, header and read timeouts, numbers parsed and range-checked | `TestOversizedBodyIsRefused`, `TestSettingsAreValidatedAndSaved` |

Known limits:

- The connection is plain HTTP on loopback. A program on this Mac can open the dashboard itself; no cookie theft is needed.
- (Removed in session 12: the one-time sign-in link.)
- A browser gets a session cookie on its first page. The service keeps only a SHA-256 hash of each cookie with its expiry, in `dashboard-sessions.json` (owner-only), at most 8, for a year. The cookie no longer proves who the user is; it exists so that each form carries a token a web page from elsewhere cannot guess.
- (Removed in session 12: sign-in attempts.)

## Picture controls and lens buttons (added with session 7)

- The bridge can reach five UVC processing-unit controls by number, not by selector byte; an unknown number is refused. Values are clamped to the range the camera reports. Sources are in `docs/hardware/protocol.md`.
- Lens buttons move 5 degrees per press inside the configured pan and tilt limits, never into the parked zone, and are refused while parked or in hardware Privacy Mode.
- Picture looks change settings inside the camera. The service still opens no video or audio session, so it cannot see a face; real retouching or background effects would need a virtual camera (a system extension), which this project does not install.
- `pixyprobe mic-level` is a test tool, not part of the service. It opens the microphone for at most 10 s, prints two level numbers and stores nothing.
- The live preview endpoint (`POST /preview`) and the `move-to` command were removed. The lens is positioned only with the arrow actions, 5 degrees per press inside the operating limits.
- An arrow press during a tracked stream writes the idle mode once (documented in `docs/hardware/protocol.md`) and tracking is written back on save, on a framing choice, or after 2 minutes. No new command is involved.
- Smart Parking now stops at 75 degrees down so the camera does not mute its microphone. The lens is then not covered and may see part of the desk. This is weaker for the picture than the old angle and is stated on the dashboard and in the usage notes; hardware Privacy Mode is the control for a covered lens.
- The dashboard answers to three exact addresses on its port: `127.0.0.1`, `localhost` and `pixy.localhost`. Any other Host is refused (`TestHostHeaderIsChecked` covers look-alike names). The listener is still bound to 127.0.0.1 only. Checked on the installed service: 403 for `evil.pixy.localhost`, sign-in and the lens controls worked through `pixy.localhost` in one browser.

## Master switch, microphone features and the Picture page (added with session 10)

- **Off switch.** With PIXY control off, the service refuses every command that would write to the camera and its background work (parking, waking, framing, picture, the microphone guard, re-applying Privacy Mode) sends nothing. Status reads continue. `TestSwitchedOffSendsNothing`.
- **Microphone guard.** Every 15 s, and after each park, the service reads the camera's mode and ends the privacy mode if the camera entered it by itself. It never ends a Privacy Mode switched on through the service, and it does not write during a stream. This is a deliberate choice by the owner: a privacy mode triggered at the camera itself (for example by tilting the lens down by hand) is ended too, because it mutes the microphone. The setting "Keep the microphone on" turns the guard off.
- **Raise on microphone use.** Uses the same CoreAudio "running somewhere" flag as the status display. The service still opens no audio session and cannot tell which app uses the microphone. Side effect to know: any app that holds the PIXY microphone for more than 1.5 s raises the lens, so the camera is uncovered more often. Off by default.
- **Stay up** keeps the lens up until switched off, and survives restarts. The dashboard and `pixyctl status` show it. It never ends Privacy Mode.
- **Live preview.** The Picture page asks the browser for the camera (`getUserMedia`). The video goes from the camera to the browser only: the service is not involved, nothing is recorded, and the page's Content Security Policy still forbids any connection except to the dashboard itself. `Permissions-Policy` allows the camera for the dashboard's own pages and denies the microphone, location and screen capture. The browser's own camera permission prompt applies. While the preview runs the camera is in use, so the lens rises, as with any other app.
- **Picture sliders.** `POST /picture` takes one control name from a fixed list and one whole number, which must lie in the range the camera reports. Same session, origin and form-token checks as every other change.
- **Mode command.** `mode` takes one of five fixed words. It is a shorthand for switches that already existed (control on or off, tracking, Privacy Mode) plus Lens down, and sends no new kind of command to the camera. Privacy Mode is still only ended by the owner's own choice of another mode, or by an app when the owner switched that option on.

## No sign-in, this Mac only (session 12)

The owner asked for the dashboard to open without the `pixyctl dashboard` step, and for it to stay unreachable from any other device.

What still protects it:

- **The listener.** It is bound to `127.0.0.1` on IPv4 only. The address cannot be configured. Nothing listens on the Mac's network addresses, so another device gets "connection refused" whatever the firewall does (test 103).
- **A second check on every request.** The peer address must be a loopback address, or the answer is 403 before anything else runs (`TestOnlyThisMacIsAnswered`). This matters only if the listener were ever bound wrongly.
- **Websites.** The Host allow-list (DNS rebinding), the same-origin Origin/Referer and `Sec-Fetch-Site` checks, the `SameSite=Strict` cookie and the per-session form token are unchanged. A page on another site cannot read the dashboard or post to it (`TestCrossSiteAndTokenlessPostsAreRefused`, `TestChangesNeedASessionAndItsToken`, test 104).

What no longer protects it: another account on this Mac, or any program running on it, can open the dashboard and change camera settings. Before session 12 that needed the owner's control socket. The actions are the same fixed list as before: no raw command, no firmware write, no video or audio.

Something that forwards the port off this Mac on purpose (an SSH tunnel, a reverse proxy set up by the owner) would make the dashboard reachable from wherever it forwards to. Nothing in this project sets one up.

## Keyboard shortcut and Siri shortcuts (session 12)

- **Keyboard shortcut.** The service registers one key combination with macOS (`RegisterEventHotKey`). macOS reports that combination only; the service cannot see any other key, and needs neither Accessibility nor Input Monitoring permission. The combination comes from the settings and must parse against a fixed list: at least two modifiers plus A to Z, 0 to 9 or F1 to F12 (`internal/hotkey`, `TestParseAcceptsTheFixedSetOnly`, `TestKeyboardShortcutIsValidatedAndSaved`). A press switches "Lens stays up" in Automatic or Manual mode and does nothing in Lens down, Privacy or Off. For this the service now runs the macOS application event loop on its main thread, with no Dock icon, menu or window.
- **Siri shortcuts.** `pixyctl shortcuts install` writes two files for Apple's Shortcuts app, each with one action: run `pixyctl stay-up on` or `off`. The path uses `$HOME`, never root. macOS signs each file (`shortcuts sign`, which uses the Apple account of that Mac and contacts Apple) and the user must press "Add Shortcut" for each, and switch on "Allow Running Scripts" once. Nothing is added silently. The files are built on the user's Mac and are not part of the repository, because a signed file carries the signer's identity.
- **Port check at install.** The install script looks for a listener on the dashboard port after stopping its own service, names the program that holds it and offers `--port N`. It reads only the port number from the settings.

## One page with a lasting picture (session 13)

- **The picture starts by itself.** Opening the dashboard asks the browser for the camera, on both pages. It runs only while the tab is in front, and the user can switch it off (remembered in that browser). The video still goes from the camera to the browser only; the service opens no stream.
- **Not in Privacy or Lens down mode.** A stream ends the camera's own privacy mode and can raise the lens, so in those two modes the page starts no stream and hides the switch (`TestAutomaticHasNoArrowsAndSomeModesNoPicture`, test 114). Hardware Privacy Mode therefore stays in force when the dashboard is opened.
- **Side effect.** While the picture is on, the camera counts as in use, so the lens stays up for as long as the dashboard is the front tab.
- **Page changes without reload.** The script fetches the next page from the same origin and swaps two parts of it in. It evaluates nothing: the Content Security Policy is unchanged (no inline script, no eval), and every form still carries the form token and passes the origin check.
- **Mirror** is a setting that flips the picture in the page with a style. It does not touch the camera. With it the left and right arrows are swapped so that they follow what is on screen.
- **Shortcut check.** Before a combination is stored the service reads the list of macOS system shortcuts and tries a registration that it removes at once. Nothing is read from other apps beyond "taken or free".

## Menu bar icon, positions and the lock rule (session 14)

- The menu bar item belongs to the service process. Its items map to a fixed list of actions (the five modes, Lens stays up, a position by index, open the dashboard); there is no free text.
- Position names are limited to 24 letters, digits, spaces, hyphens and underscores, checked in the service and again in the dashboard. Positions must lie inside the operating range, so a position cannot put the camera into its own privacy range.
- The lock rule listens for the system's "screen locked", "screen unlocked", "screens slept" and "screens woke" notices. It reads nothing about the user or the screen. Any local process can post the lock notice; the worst result is that the lens goes down, or comes back up under the normal rules.
- The lock rule only lowers the lens. It never raises it from Privacy mode and does not touch a camera session.
- The quality choice lives in the browser's storage for this page and changes only what the page asks the browser for.

## More camera controls, gestures and audio mode (session 15)

- The new picture controls are standard UVC controls from a fixed table; a request names a control, never a selector or bytes. Values are checked against the range the camera reports and clamped again when written.
- Gesture and audio mode use two fixed commands with a fixed list of values (2 and 3 values). Anything else is refused before the control channel is opened.
- Neither is sent when the mode is Off. Gesture and audio mode are also refused in Privacy mode.
- The audio mode changes how the camera processes its microphone. It does not mute or unmute it, and the service still never opens an audio stream.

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
| Another local user on the same Mac | Uses the dashboard or the socket | Dashboard needs a random 256-bit session token delivered through `pixyctl dashboard`. The socket and data directory are mode 0700/0600 and owned by the user |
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
| Another user on this Mac, or a local program without the owner's rights | Pages need a session. A session starts only from a one-time link, valid for one minute, handed out over the owner-only control socket | `TestPagesNeedASession`, `TestLoginLinkWorksOnceAndCookieIsLockedDown`, `TestLoginLinkExpires` |
| A web page in the owner's browser posting to the dashboard (CSRF) | POST needs a same-origin Origin (or Referer), `Sec-Fetch-Site: same-origin` when the browser sends it, and a per-session token; the cookie is `SameSite=Strict` and `HttpOnly` | `TestCrossSiteAndTokenlessPostsAreRefused` |
| Changing the camera with a link or an image tag | GET never changes anything | `TestGetNeverChangesAnything` |
| Raw device commands | A fixed list of named actions, mapped to the same fixed command set as `pixyctl` | `TestActionsMapToTheFixedCommandSet` |
| Script injection | `html/template` escaping; CSP `default-src 'none'` with `'self'` for styles and scripts; no inline script or style | `TestActionMessageSurvivesAutoReloadThenExpires`, `TestPagesUseNoRemoteOrInlineCode`, `TestSecurityHeadersOnEveryResponse` |
| Framing (clickjacking) | `frame-ancestors 'none'` and `X-Frame-Options: DENY` | `TestSecurityHeadersOnEveryResponse` |
| Oversized or malformed requests | 8 KB body limit, header and read timeouts, numbers parsed and range-checked | `TestOversizedBodyIsRefused`, `TestSettingsAreValidatedAndSaved` |

Known limits:

- The connection is plain HTTP on loopback. A program that already runs as the owner can read the session cookie from the browser profile or ask the socket for its own link; that program could also run `pixyctl`, so the dashboard adds no new power.
- The one-time link is passed to `/usr/bin/open` as an argument, so other processes of the same user can see it for a moment. It works once and expires after a minute.
- A browser that signed in stays signed in for a year, across restarts of the service and the Mac. The service keeps only a SHA-256 hash of each session cookie with its expiry, in `dashboard-sessions.json` (owner-only, in the data directory); the file cannot be used to sign in. Sign out removes the entry. At most 8 sessions and 8 unused links exist at a time. The owner asked for no sign-in at all; this is the middle: one sign-in per browser. Trade-off against the earlier 12 hours: a copied browser profile stays valid for longer.
- There is no rate limit on sign-in attempts. The token has 256 random bits.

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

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
- Security headers on every response: `Content-Security-Policy` with `default-src 'self'`, `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, `Cache-Control: no-store` on dynamic pages.

## Known limits

- Smart Parking is a physical position, not an electrical switch. The sensor is still powered and any app can start it; macOS shows its indicator when that happens. Documentation must say so.
- Any process of the same user can send the same USB commands we do. The service is not a security boundary against local malware.
- While EMEET STUDIO runs it owns the HID channel, so mode state may differ from what the service believes.

## Privacy requirements for the repository

Listed in `AGENTS.md`. Enforcement before the first commit: `.gitignore`, a project privacy scan (home paths, serial-like strings, UUIDs, location IDs, email addresses), Gitleaks for secrets, both as a pre-commit hook and in CI, plus a full-history scan before publication.

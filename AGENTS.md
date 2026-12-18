# Agent instructions: PIXY for macOS

These rules apply to every AI agent and contributor tool working in this repository. `CLAUDE.md` imports this file, so both stay the same.

## What this project is

An unofficial, open-source macOS controller for EMEET PIXY webcams. Its main feature is Smart Parking: the lens tilts down when no app uses the camera and comes back up when one does, while the microphone stays available. It is derived from [LarsArtmann/emeet-pixyd](https://github.com/LarsArtmann/emeet-pixyd) (MIT). It is not affiliated with EMEET.

## Project isolation

- This project is independent. Do not read, copy or reference files, credentials or knowledge from any other project.
- Keep project knowledge in this repository (`docs/`). Do not write it to global agent settings or global memory.
- Do not change global agent settings.

## Privacy rules (the repository will be public)

Never write these into any tracked file, commit message, test fixture, log sample or screenshot:

- camera serial numbers, hardware UUIDs, USB location IDs, device UIDs, MAC addresses
- usernames, hostnames, home directory paths, personal email addresses, IP addresses
- tokens, keys, certificates, signing credentials
- webcam images, microphone recordings, raw USB captures, unredacted system logs

Public USB vendor and product IDs (for example `328f:00c0`) are fine. Use synthetic identifiers in tests. Runtime data lives under `~/Library/Application Support/PixyForMacOS/`, never in the repository.

## Hardware safety rules

- Send only commands that are documented in `docs/hardware/` with their source. No HID fuzzing, no raw-command endpoint, no firmware writes.
- Clamp gimbal targets to the range the device reports. Avoid needless movement.
- Smart Parking and hardware Privacy Mode are different things. Never describe Smart Parking as disabling the sensor.
- Never wake a camera the user put into hardware Privacy Mode unless they opted in.
- Never open a video or audio capture session in the service.

## Honesty rules

- Do not mark a feature as working without a test. Hardware claims need an entry in `docs/hardware/verification.md` that says how it was checked.
- Keep three kinds of evidence apart: simulated tests, automated macOS tests, tests on real hardware.
- Record what is unverified. Do not invent test results.

## Working rules

- Approval is needed before: making the repository public, pushing, force-pushing or rewriting history, elevated privileges, installing drivers or extensions, anything that needs credentials, any paid service.
- Run the privacy and secret scans before every commit once they exist (`scripts/security/`).
- Prefer the standard library. Add a dependency only with a written reason.
- Keep upstream attribution (`NOTICE`, `LICENSE`) intact. The upstream commit this work is based on is recorded in `docs/development/upstream-analysis.md`.

## Where things are

| Topic | File |
|---|---|
| Upstream audit and compatibility matrix | `docs/development/upstream-analysis.md` |
| Architecture and plan | `docs/development/implementation-plan.md` |
| What was tested on real hardware | `docs/hardware/verification.md` |
| Threat model | `docs/security/threat-model.md` |
| Hardware probe tool | `tests/hardware/pixyprobe/` |

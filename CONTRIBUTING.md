# Contributing

Thank you for helping. Pull requests are welcome.

## Set up

```bash
git clone https://github.com/geekymahar/emeet-pixy-macos.git
cd emeet-pixy-macos
make hooks    # runs the privacy and secret scans before every commit
make test
make vet
```

You need Go 1.24 or newer and the Xcode command line tools. A real EMEET PIXY is needed only for hardware checks.

## Ground rules

These keep the project safe to run on someone's desk. The full list is in [AGENTS.md](AGENTS.md).

- **Hardware commands need a source.** Document every command you send in `docs/hardware/protocol.md` with how you found it. No fuzzing, no raw-command endpoint, no firmware writes, no reboot, factory reset or serial number commands.
- **Be honest about evidence.** Do not mark a feature as working without a test. Say whether a result is simulated, an automated macOS test or a test on real hardware, and add real-hardware results to `docs/hardware/verification.md`.
- **Smart Parking is not Privacy Mode.** Never describe parking as switching the sensor off, and never wake a camera the user put into hardware Privacy Mode unless they opted in.
- **No personal data in the repository.** No serial numbers, hardware UUIDs, USB location IDs, usernames, home paths, hostnames, IP addresses, tokens, webcam images or microphone recordings, in code, tests, logs, screenshots or commit messages. Use synthetic values in tests. `make scan` checks this.
- **The service never captures video or audio.**
- **The dashboard stays local:** `127.0.0.1` only, no CDN, no remote fonts, strict Content Security Policy, a CSRF token on every change, no hardware change through GET.
- **Prefer the standard library.** Add a dependency only with a written reason in the pull request.

## Pull requests

1. Fork, then branch from `main`.
2. Keep one change per pull request, with tests.
3. Run `make test vet scan` and say what you ran and on which camera and macOS version.
4. Describe what is not verified.

By contributing you agree your work is released under the MIT licence.

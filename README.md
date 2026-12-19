# PIXY for macOS

**An open-source controller for EMEET PIXY webcams on macOS. Smart Parking points the lens down when no app is using the camera and raises it when one starts, while the microphone stays on.**

> This is an independent, unofficial open-source project and is not affiliated with, endorsed by, or sponsored by EMEET.

The EMEET PIXY is a USB webcam with a motorised gimbal. EMEET's own software is not required for everyday use, but without it the lens stays pointed at you all day and macOS shows the camera as in use whenever an app has it open. PIXY for macOS is a small background service plus a command line tool and a local dashboard that fix that, and expose most of what the camera can do.

Tags: EMEET PIXY, webcam, macOS, Smart Parking, gimbal, privacy, UVC, HID, Go.

## Contents

- [Features](#features)
- [What you need](#what-you-need)
- [Install](#install)
- [Quick start](#quick-start)
- [The five modes](#the-five-modes)
- [Smart Parking and Privacy Mode are different](#smart-parking-and-privacy-mode-are-different)
- [Dashboard](#dashboard)
- [Command line reference](#command-line-reference)
- [Meetings: no lens rising on camera](#meetings-no-lens-rising-on-camera)
- [Privacy and security](#privacy-and-security)
- [What is tested and what is not](#what-is-tested-and-what-is-not)
- [Uninstall](#uninstall)
- [Troubleshooting](#troubleshooting)
- [Contributing](#contributing)
- [Credits and licence](#credits-and-licence)

## Features

**Smart Parking**
- The lens tilts down when no app is using the camera and comes back to your saved position when one does.
- The microphone stays available the whole time, so dictation, voice notes and calls that only use audio keep working.
- Choose the delay (at once, 5 s, 10 s, 30 s, 1 min, 5 min, 15 min or never).
- Optional: raise the lens as soon as an app uses the microphone, so nobody sees it rise when you join a call.
- Lens goes down at once when you lock the Mac or the screen sleeps.
- Hardware Privacy Mode is never overridden unless you turn that on.

**Five modes, one choice**
- Automatic (the camera follows your face), Manual (the lens holds a position), Lens down, Privacy, Off.
- Choosing a mode ends the one before it, so switches cannot contradict each other.
- Follows changes made on the camera itself, for example a hand gesture that switches tracking.

**Lens control**
- Arrow pad on the live picture: one press moves the lens 1 degree, hold to keep moving (about 8 degrees a second).
- Up to 8 named positions (Desk, Standing, ...). Update one with a single button.
- Choose which position Manual mode starts at.
- Live lens maps show where the lens points, from above and from the side.

**Picture controls (done inside the camera, so every app gets them)**
- Looks: Studio light, Brighter, Low light, Vivid, Soften.
- Brightness, contrast, saturation, sharpness, backlight compensation, hue, gamma.
- Zoom (1.0x to 1.5x), focus, exposure, gain, white balance, each with an auto switch.
- 50 Hz and 60 Hz flicker filter.
- Focus, exposure and white balance locks, on-screen display, what Automatic follows (face or half body), hand gesture types.
- Microphone sound mode: noise cancelling, live, original.

**Live dashboard**
- Full-width local page at `http://pixy.localhost:8377` with the live camera picture on the right and the controls on the picture.
- Picture quality of 720p, 1080p or 4K, a mirror switch and a Meters panel (lighting, noise, sharpness, frame rate, exposure map with lowest, average and highest values).
- Works in any browser. No sign-in, because it answers this Mac only.

**Everywhere on your Mac**
- Menu bar icon with the modes, Lens stays up and your positions.
- A global keyboard shortcut for Lens stays up, recorded live in Settings.
- Siri and Shortcuts phrases: "Camera up" and "Camera down".
- Command line tool `pixyctl` for everything above.

**Built to stay out of the way**
- Runs as you, never as root. No driver, no kernel or system extension, no virtual camera, no change to macOS security settings.
- Never opens a video or audio capture session itself, so macOS privacy indicators behave normally.
- Standard library only: Go plus a small Objective-C bridge.

## What you need

- A Mac with Apple silicon. Tested on macOS 27; other versions are untested.
- An EMEET PIXY (USB `328f:00c0`). Other models are untested.
- Go 1.24 or newer and the Xcode command line tools, to build from source. There is no signed download yet.
- EMEET STUDIO must not be running. It holds the camera's control channel and keeps the camera in use, so the lens would never park.

## Install

```bash
git clone https://github.com/geekymahar/emeet-pixy-macos.git
cd emeet-pixy-macos
scripts/install.sh
```

The script builds `pixyd` (the service) and `pixyctl` (the tool), puts them under `~/Library/Application Support/PixyForMacOS/bin/`, adds a start-at-login entry and starts the service. It asks before it adds the two Siri shortcuts; `scripts/install.sh --no-shortcuts` skips them. If port 8377 is taken, `scripts/install.sh --port 8400` picks another one.

To type `pixyctl` in any Terminal window, add the alias the script prints to `~/.zshrc`.

## Quick start

```bash
pixyctl status       # what the service and camera are doing
pixyctl dashboard    # open http://pixy.localhost:8377
pixyctl doctor       # check the installation (safe to share)
pixyctl help         # every command
```

Then pick Microphone "EMEET PIXY" in System Settings > Sound if you want the camera's microphone.

## The five modes

Set on the dashboard, in the menu bar, or with `pixyctl mode auto|manual|down|privacy|off`.

| Mode | While an app uses the camera | While no app uses it | Microphone |
|---|---|---|---|
| Automatic | the camera follows your face | lens goes down after the delay | on |
| Manual | lens holds your saved position | lens goes down after the delay | on |
| Lens down | lens stays pointed at the desk | lens stays pointed at the desk | on |
| Privacy | the camera's own privacy mode: lens covered, no picture | same | muted |
| Off | this software sends nothing; the camera follows its own rules | same | the camera decides |

## Smart Parking and Privacy Mode are different

- **Smart Parking** tilts the lens to 75 degrees down. The lens points at the desk and may still see part of it. It does not cover the lens and it does not switch the sensor off. The microphone stays on, and any app can still start the camera; the service then raises the lens.
- **Privacy Mode** is the camera firmware's own mode. The lens is covered, there is no picture and the camera mutes its own microphone. Automation never turns it off, and `wake` does not override it. Only you do.

Past about 78 degrees down the camera enters its own privacy mode and mutes its microphone, which is why Smart Parking stops at 75 (measured on one unit).

## Dashboard

Open `http://pixy.localhost:8377` (names ending in `.localhost` point at your Mac by themselves; `http://127.0.0.1:8377` works too).

- **Status page:** what the camera is doing right now, the mode choice, parking rules and recent changes.
- **Settings page:** delay, microphone rules, lock behaviour, menu bar icon, keyboard shortcut, named positions.
- **Picture panel:** your browser asks for camera permission the first time. The picture is shown by the browser only while the dashboard is the tab in front, it never passes through the service and is never stored. While it runs the camera counts as in use, so the lens stays up.
- **Meters:** lighting, noise, sharpness, frame rate and an exposure map (pure white red, pure black blue). They are estimated by the page from the picture it receives. They are not camera readings and nothing is sent anywhere.

## Command line reference

```
pixyctl mode auto|manual|down|privacy|off
pixyctl stay-up on|off
pixyctl park | wake
pixyctl move left|right|up|down|center        # 1 degree per step
pixyctl save-position
pixyctl position list | save NAME | go NAME | delete NAME
pixyctl position manual NAME|none             # where Manual mode starts
pixyctl look brighter|studio|soft|vivid|lowlight on|off
pixyctl picture                               # list the picture controls
pixyctl picture set zoom 130                  # or "auto" to hand it back
pixyctl gesture on|off
pixyctl audio noise-cancelling|live|original
pixyctl extra list | extra NAME VALUE
pixyctl hotkey ctrl+opt+cmd+U | none
pixyctl shortcuts install
pixyctl service status|start|stop|restart
pixyctl devices | doctor | version
```

Full details of every control are in [docs/usage/install.md](docs/usage/install.md).

## Meetings: no lens rising on camera

The lens takes about 1.5 seconds to rise. Two ways to have it up before anyone sees it:

1. Turn on "Raise the lens when an app uses the microphone" in Settings.
2. Turn on Lens stays up before you join (dashboard, menu bar, `pixyctl stay-up on`, the keyboard shortcut, or "Hey Siri, camera up"), then turn it off afterwards.

## Privacy and security

- The dashboard listens on `127.0.0.1` only. A phone or another computer on your network gets no answer. Websites cannot reach it: the Host and Origin headers are checked, every change needs a CSRF token and no hardware change is made by a GET request.
- No remote administration, no telemetry, no uploads of logs or crash reports.
- No raw command endpoint: the service sends only commands documented in [docs/hardware/protocol.md](docs/hardware/protocol.md).
- No camera serial numbers, hardware UUIDs or location IDs are stored or published. `pixyctl doctor` output is safe to share.
- Anything else running on your Mac, including another user account on it, can open the dashboard. There is no sign-in.
- The threat model is in [docs/security/threat-model.md](docs/security/threat-model.md).

## What is tested and what is not

Evidence is kept in three separate kinds: simulated tests, automated macOS tests and tests on real hardware. Every hardware claim has an entry in [docs/hardware/verification.md](docs/hardware/verification.md) that says how it was checked.

- Run the automated tests with `make test`, `make vet` and `make scan` (the privacy and secret scans).
- Real-hardware checks were done on **one** PIXY on **one** Mac (macOS 27, Apple silicon).
- Not verified yet: what each of the extra settings and hand gestures does to the picture, Safari and Firefox, a signed release, sleep and wake and unplug and replug on other setups.

If it works (or does not) on your camera or macOS version, please open an issue with the output of `pixyctl doctor`.

## Uninstall

```bash
scripts/uninstall.sh          # keeps your settings and logs
scripts/uninstall.sh --purge  # removes those too
```

## Troubleshooting

- **"The service is not running":** `pixyctl service start`. The log is `~/Library/Logs/PixyForMacOS/pixyd.log`.
- **The lens never parks:** EMEET STUDIO or another app is using the camera. Run `pixyctl status` to see.
- **Automatic, Manual and Privacy are greyed out:** EMEET STUDIO holds the camera's control channel. Quit it.
- **The dashboard asks for the camera and nothing shows:** allow the camera for the page in your browser's site settings, then press Turn picture on.
- **Port 8377 is taken:** reinstall with `scripts/install.sh --port 8400`.

## Contributing

Pull requests are welcome, from new settings to support for other EMEET models. See [CONTRIBUTING.md](CONTRIBUTING.md). The most useful contribution is a real-hardware test on a camera or macOS version that has not been checked.

## Credits and licence

MIT licensed: use it, change it and share it however you like. See [LICENSE](LICENSE).

Protocol knowledge and constants are derived from [emeet-pixyd](https://github.com/LarsArtmann/emeet-pixyd) by Lars Artmann (MIT). See [NOTICE](NOTICE).

EMEET and PIXY are trademarks of their owners. They are used here only to say which camera this works with.

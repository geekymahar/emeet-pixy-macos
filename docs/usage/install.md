# Install, run and remove

PIXY for macOS installs for one user. It needs no admin rights, no driver, no system extension and no change to macOS security settings.

## What you need

- A Mac with Apple silicon. Tested on macOS 27; other versions are untested.
- An EMEET PIXY (USB `328f:00c0`). Other models are untested.
- Go 1.24 or newer and the Xcode command line tools, to build from source. There is no signed download yet.
- EMEET STUDIO must not be running. It holds the camera's control channel and keeps the camera in use, so the lens would never park.

## Install

```bash
scripts/install.sh
```

The script builds the two programs and puts everything under your home folder:

| What | Where |
|---|---|
| `pixyd` and `pixyctl` | `~/Library/Application Support/PixyForMacOS/bin/` |
| Start-at-login entry | `~/Library/LaunchAgents/com.pixyformacos.pixyd.plist` |
| Settings and state | `~/Library/Application Support/PixyForMacOS/` |
| Log (1 MB, plus one older file) | `~/Library/Logs/PixyForMacOS/pixyd.log` |

The service starts at once and at every login. It runs as you, never as root. macOS may show a "background item added" notice; that is the start-at-login entry.

To type `pixyctl` in any Terminal window, add the alias the script prints to `~/.zshrc`.

## Use

```bash
pixyctl status
```

```bash
pixyctl dashboard
```

```bash
pixyctl doctor
```

`pixyctl help` lists every command.

## Start, stop, restart

```bash
pixyctl service stop
```

```bash
pixyctl service start
```

```bash
pixyctl service restart
```

`stop` raises the lens first, so the camera is not left facing down with nothing to raise it. Hardware Privacy Mode is left as you set it.

If the service crashes, macOS starts it again. After a clean stop it stays stopped until the next login or `service start`.

## Remove

```bash
scripts/uninstall.sh
```

This stops the service, removes the start-at-login entry and the two programs, and keeps your settings and logs. To remove those too:

```bash
scripts/uninstall.sh --purge
```

The script removes only files it names; it never deletes a folder with its contents.

## Checks to run yourself

These need a person at the Mac and have not been run yet (see `docs/hardware/verification.md`):

1. **Sleep and wake.** Let the lens park, put the Mac to sleep for a minute, wake it. `pixyctl status` should show `parked`, and opening a camera app should raise the lens.
2. **Unplug and replug.** Unplug the camera: status shows `disconnected`. Plug it back in: within about five seconds the state returns, and the lens parks again if no app uses the camera.
3. **Log out and in.** After logging in, `pixyctl service status` should show all three lines as `yes`.

## Framing and picture

```
pixyctl framing auto        # the camera looks for your face and keeps it centred
pixyctl framing manual      # the lens stays where you put it
pixyctl move left           # also right, up, down, center: 5 degrees per step
pixyctl save-position       # the lens returns here after every wake
pixyctl look brighter on    # also studio, soft; "off" to remove
pixyctl picture             # what the camera's picture controls are set to
```

The same controls are on the dashboard, in the Lens panel: two drawings show where the lens points (from above and from the side), and an arrow pad moves it 5 degrees per press. Save position keeps the current position as the one the lens returns to.

If automatic framing is on and an app is using the camera, the first arrow press pauses tracking, because tracking would move the lens straight back. Tracking returns when you press Save position, when you choose Automatic again, or 2 minutes after your last press. The pause ends when the app stops the camera.

- Automatic framing is done by the camera. It centres the face; it cannot be told to keep you on the left or right. For that, use manual framing and point the lens so that you sit where you want.
- Switching framing while an app is using the camera can stop that app's video until you restart the camera in the app. Switch before the call when you can.
- The looks are settings inside the camera (brightness, contrast, saturation, sharpening, backlight compensation), so every app gets the same picture. Soften lowers sharpening. It is not face retouching: that needs software that processes the video, which this project does not do.
- A look you switch on while no app is using the camera is completed when the next app starts the camera.

## Microphone

Choose "EMEET PIXY" as the input in System Settings > Sound, or in the meeting app.

- With the lens parked by Smart Parking the microphone works. The lens parks at 75 degrees down, not all the way: from 78 degrees down the camera switches to its own privacy mode and mutes the microphone (measured on one unit, see `docs/hardware/verification.md`, session 9).
- At 75 degrees down the lens points at the desk and may still see part of it. It is not covered. Use hardware Privacy Mode when the lens must be covered.
- The parked angle is `park_tilt_degrees` in the settings file, -76 to -65. A value from an older version (-90 to -85) is changed to -75 when the service starts.
- In hardware Privacy Mode the camera mutes its own microphone. That is how the camera is built; use Smart Parking when you want the lens away and the microphone on.

## Dashboard address

`pixyctl dashboard` opens `http://pixy.localhost:8377`. Names ending in `.localhost` point at this Mac by themselves, so nothing on the system is changed. `http://127.0.0.1:8377` works too; a sign-in belongs to the address it was made on.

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
pixyctl move left           # also right, up, down, center: 1 degree per step
pixyctl save-position       # the lens returns here after every wake
pixyctl look brighter on    # also studio, soft, vivid, lowlight; "off" to remove
pixyctl picture set contrast 150   # by hand; "auto" instead of the number hands it back
pixyctl stay-up on          # keep the lens up until "stay-up off"
pixyctl picture             # what the camera's picture controls are set to
```

The same controls are on the dashboard, in the Lens panel: two drawings show where the lens points (from above and from the side), and an arrow pad moves it 1 degree per press. Save position keeps the current position as the one the lens returns to.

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

## Meetings: keep the lens from rising on camera

The lens takes about 1.5 seconds to rise. Two ways to have it up before anyone can see it:

- **Raise the lens when an app uses the microphone** (Settings). When a call starts using the PIXY microphone the lens rises while your camera is still off. It parks when microphone and camera are both free. It also rises for dictation and voice modes.
- **Lens stays up** (Status page, under the modes, or `pixyctl stay-up on`). The lens stays up until you switch it back.

## The five modes

The Status page has one Mode choice (`pixyctl mode auto|manual|down|privacy|off`). Choosing a mode ends the one before it, so the switches cannot contradict each other.

| Mode | While an app uses the camera | While no app uses it | Microphone |
|---|---|---|---|
| Automatic | the camera follows your face | lens goes down after the delay, or stays up if you chose that | on |
| Manual | lens holds your saved position | same as Automatic | on |
| Lens down | lens stays pointed at the desk | lens stays pointed at the desk | on |
| Privacy | the camera's own privacy mode: lens covered, no picture | same | muted |
| Off | this software sends nothing; the camera follows its own rules | same | the camera decides |

Lens down may still show part of the desk. If the last app used the camera in Automatic mode, the first app that starts the camera in Lens down mode can lose its video once, because the camera's own tracking has to be stopped at that moment; start the camera in that app again.

The older commands (`pixyctl park`, `wake`, `privacy`, `framing`, `automation`) still work and change the same switches.

## The live picture

The right side of the dashboard shows the camera's picture. It stays in view when you scroll and when you change between Status and Settings. Its controls lie on the picture: a badge that says what the lens is doing ("AI tracking on" while the camera follows you in Automatic mode, or the lens position in Manual), the Adjust, Mirror and picture on/off buttons, and in Manual mode the arrows with Save position. Your browser asks for camera permission the first time. The picture does not pass through the service and is not stored.

- It runs only while the dashboard is the tab in front. While it runs the camera counts as in use, so the lens stays up. Change to another tab or press "Turn picture off" and the lens goes down after the delay.
- In Privacy and Lens down mode there is no picture, because starting the camera would end those modes.
- Mirror flips this picture only. Apps get the normal picture. The left and right arrows follow what you see.
- Adjust opens the picture settings over the picture: the looks (Studio light, Brighter, Low light, Vivid, Soften) and a slider each for brightness, contrast, saturation and sharpness, plus backlight compensation. A control you move is set by hand until you press Auto. Esc closes it.
- In Automatic mode the camera steers the lens itself and does not report where it points, so no position is shown and there are no arrows. Choosing Manual moves the lens to your saved position.

## Dashboard address

Open `http://pixy.localhost:8377` in any browser on this Mac. There is no sign-in. If the service is stopped the page cannot load; start it with `pixyctl service start` (it starts by itself at login).

`pixyctl dashboard` opens the same address. Names ending in `.localhost` point at this Mac by themselves, so nothing on the system is changed. `http://127.0.0.1:8377` works too.

The dashboard answers this Mac only. It listens on `127.0.0.1`, so a phone or another computer on your network gets no answer, whatever your firewall is set to. Websites cannot reach it either. Anything running on this Mac itself, including another user account logged in on it, can open it.

If another program already uses port 8377, the install script says so and names it. Choose another port with:

```bash
scripts/install.sh --port 8400
```

## Keyboard shortcut

In Settings, press "Record shortcut" and then the keys you want, for example Control+Option+Command+U. It is checked and saved at once. If macOS or another app already uses the combination, the page says so and you try other keys; a shortcut that only exists inside one app's menus cannot be detected. From Terminal: `pixyctl hotkey ctrl+opt+cmd+U`, or `pixyctl hotkey none`. Pressing the shortcut anywhere on the Mac switches "Lens stays up" on or off, silently: raise the lens before you turn your camera on in a meeting, and press again to let it go down afterwards. It works in Automatic and Manual mode. macOS asks for no permission for this.

## Siri shortcuts

The install script offers two shortcuts for Apple's Shortcuts app: "Camera up" (the lens rises and stays up) and "Camera down". macOS opens a window for each; press "Add Shortcut". Then, once, open Shortcuts > Settings > Advanced and switch on "Allow Running Scripts". After that say "Hey Siri, camera up", or run them from the menu bar or Spotlight.

Skip them with `scripts/install.sh --no-shortcuts`; add them later with `pixyctl shortcuts install`. The Mac must be signed in to iCloud, because macOS signs each shortcut before it accepts it. In a meeting, prefer the keyboard shortcut: a spoken command is heard by the other people.

## Menu bar icon

A small camera icon at the top of the screen shows the lens state (filled: lens up; outline: lens down, not connected or Off; crossed eye: Privacy). Its menu has the five modes, Lens stays up, your positions and Open dashboard. Switch it off under Settings, "Show the menu bar icon".

## Lens positions

Up to 8 named places for the lens, for example Desk and Standing.

- Add one: choose Manual, place the lens with the arrows on the picture, type a name and press Save as. From the command line: `pixyctl position save NAME`.
- Use one: press its button on the picture, pick it in the menu bar menu, or run `pixyctl position go NAME`. It becomes the saved position. In Manual mode the lens turns there at once; in Automatic it is where the lens starts before the camera's tracking takes over.
- Remove one: Settings, "Lens positions", or `pixyctl position delete NAME`.

Manual mode can start at a different position from the saved one: on the Settings page press "Manual starts here" on a position, or run `pixyctl position manual NAME`. `pixyctl position manual none` goes back to the saved position. Automatic still starts at the saved position.

## Lens down when the Mac is locked

On by default. When you lock the Mac or its screen sleeps, the lens goes down at once and stays down until you are back, also when Lens stays up is on. An app that is using the camera is left alone. Switch it off under Settings.

## Picture quality on the dashboard

The choice on the picture (720p, 1080p, 4K) is what the page asks the browser for; the size that arrived is shown under the badge. It affects only the dashboard picture. Meeting apps choose their own quality. 4K uses more of the Mac's processor, and the browser may deliver less than you asked for.

## More camera controls

Adjust on the picture also has the camera's other controls: zoom (100 to 150, which is 1.0x to 1.5x), auto focus and focus, auto exposure, exposure and gain, auto white balance and white balance, hue, gamma, and the flicker filter (50 Hz or 60 Hz on the tested camera).

- They are settings inside the camera, so every app gets the result.
- The tool leaves them as the camera has them until you change one. Reset puts a control back to the camera's default.
- Moving focus, exposure, gain or white balance switches the matching automatic control off. Auto switches it back on.
- On the tested camera, exposure and the flicker filter change only while an app is showing the picture. With no picture running the tool says "Not done" and keeps nothing.
- From the command line: `pixyctl picture` lists them, `pixyctl picture set zoom 130` sets one, `pixyctl picture set zoom auto` resets it.

## Hand gestures and microphone sound

At the bottom of Adjust, in the menu bar menu, and as `pixyctl gesture on|off` and `pixyctl audio noise-cancelling|live|original`. Gestures are the camera's own; the tool only switches them on or off. The microphone sound mode is how the camera processes its microphone for every app. Both are off limits in Privacy mode and when the mode is Off.

The gesture switch changes one of the camera's five gesture types (type 2); which gesture that is has not been identified yet.

## More camera settings

In Adjust, More tab, and as `pixyctl extra list` and `pixyctl extra NAME VALUE`: focus lock, exposure lock, white balance lock, the camera's on-screen display, what Automatic follows (face or half body), and three more hand gesture types. They were found on the tested camera and read back, but what each does to the picture has not been confirmed by a person. A setting the camera does not answer for is not shown. What Automatic follows is read only while the camera is tracking.

## Gestures that change the mode, and the meters

When a hand gesture on the camera switches tracking on or off while an app uses the camera, the tool follows within a few seconds: it shows Automatic or Manual, and a switch to Manual goes to the Manual position. It does not follow while no app uses the camera, because the camera's mode reading cannot be trusted then.

With the picture on, the Meters button shows lighting, noise, sharpness, frame rate and an exposure map (pure white red, pure black blue) over the picture, each with its lowest, average and highest since the last reset. They are estimated by this page from the picture it receives and from a reduced copy of it. They are not camera readings, and nothing is sent anywhere.

## Saving positions

In Manual mode there is one Save position button under the arrows. If a saved position is in use (its button on the picture is highlighted), pressing it updates that position to where the lens points now. If none is in use, pressing it asks for a name and saves a new position. Choose a saved position by pressing its name on the picture.

## Arrows and look

The arrows move the lens 1 degree for a press. Hold one to keep moving; the lens follows about 8 degrees a second. The Meters cards are see-through, and the picture sits in a dark viewfinder frame.

// pixyctl controls the pixyd service from the command line.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/geekymahar/emeet-pixy-macos/internal/config"
	"github.com/geekymahar/emeet-pixy-macos/internal/ipc"
)

var version = "0.0.0-dev"

const usage = `pixyctl - control PIXY for macOS

PIXY for macOS is a background service, pixyd. It lowers the lens when no app
uses the camera and raises it when one does. pixyctl talks to that service.

The service
  It starts by itself when you log in. To run it by hand:
  pixyctl service status     is it running?
  pixyctl service start      start it now
  pixyctl service stop       stop it. The lens is raised first, so the camera
                             is not left facing down. It starts again at the
                             next login.
  pixyctl service restart    stop and start, for example after a problem
  pixyctl service install    add the start-at-login entry (the install script
                             does this; no admin rights needed)
  pixyctl service uninstall  stop it and remove the start-at-login entry
  If a command says the service is not running: pixyctl service start
  The log is in ~/Library/Logs/PixyForMacOS/pixyd.log

See what is happening
  pixyctl status [--json]    the service and camera state, and the mode
  pixyctl devices            the connected camera (no serial numbers)
  pixyctl doctor             check the installation (safe to share)
  pixyctl dashboard [--print]
                             open the web page, http://pixy.localhost:8377
                             (this Mac only; --print just shows the address)
  pixyctl version

Choose how the camera behaves
  pixyctl mode auto|manual|down|privacy|off
                             auto     the camera follows your face
                             manual   the lens holds your saved position
                             down     the lens stays down, microphone on
                             privacy  the camera's own privacy mode,
                                      microphone muted
                             off      the service sends nothing to the camera
  pixyctl stay-up on|off     keep the lens up (for a meeting) until switched off
  pixyctl shortcuts install  add "Camera up" and "Camera down" to Apple's
                             Shortcuts app, which makes them Siri phrases
  pixyctl hotkey KEYS|none   the keyboard shortcut for stay-up, for example
                             ctrl+opt+cmd+U. Also set on the Settings page.

Move the lens and tune the picture
  pixyctl park               Smart Parking: tilt the lens down now
  pixyctl wake               raise the lens to its saved position
  pixyctl move left|right|up|down|center
                             move the lens 5 degrees
  pixyctl save-position      use the current lens position after every wake
  pixyctl position list | save NAME | go NAME | delete NAME
  pixyctl position manual NAME|none   where Manual mode goes (none: the saved position)
                             named lens positions, for example Desk and
                             Standing. "save" keeps where the lens is now;
                             "go" makes it the saved position and, in Manual
                             mode, turns the lens there
  pixyctl look brighter|studio|soft|vivid|lowlight on|off
                             picture looks, done by the camera itself
  pixyctl picture            show the camera's picture controls
  pixyctl picture set NAME VALUE|auto
                             set a control by hand; "auto" hands it back.
                             Names: brightness, contrast, saturation,
                             sharpness, backlight, zoom, focus-auto, focus,
                             exposure-auto, exposure, gain,
                             white-balance-auto, white-balance, hue, gamma,
                             flicker (0 off, 1 50 Hz, 2 60 Hz)
  pixyctl gesture on|off     the camera's own hand gesture control
  pixyctl extra list | extra NAME VALUE
                             more camera settings: focus, exposure and white
                             balance lock, what Automatic follows, single gestures
  pixyctl audio noise-cancelling|live|original
                             how the camera processes its microphone

Single switches (the mode command sets these for you)
  pixyctl privacy on|off     the camera's own hardware Privacy Mode
  pixyctl framing auto|manual
                             follow your face, or stay where the lens was put
  pixyctl automation on|off  the master switch; "off" is the same as mode off

Smart Parking and Privacy Mode are different things:
  park     points the lens down at the desk. The microphone stays on and any app
           can still start the camera; the service then raises the lens.
  privacy  is the camera firmware's own mode. Automation never turns it off,
           and "wake" does not override it. Only "privacy off" does.

Settings and the remembered state are kept in
~/Library/Application Support/PixyForMacOS/. To remove everything, run
scripts/uninstall.sh from the project folder.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(out, usage)
		return 0
	}
	if args[0] == "version" {
		fmt.Fprintln(out, version)
		return 0
	}
	dir, err := config.Dir()
	if err != nil {
		fmt.Fprintln(errOut, "cannot find the data directory")
		return 1
	}
	sock := filepath.Join(dir, ipc.SocketName)

	onOff := func() (*bool, bool) {
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			fmt.Fprintf(errOut, "usage: pixyctl %s on|off\n", args[0])
			return nil, false
		}
		v := args[1] == "on"
		return &v, true
	}

	switch args[0] {
	case "status":
		st, code := fetch(sock, errOut)
		if st == nil {
			return code
		}
		if len(args) > 1 && args[1] == "--json" {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			_ = enc.Encode(st)
			return 0
		}
		printStatus(out, st)
		return 0
	case "devices":
		st, code := fetch(sock, errOut)
		if st == nil {
			return code
		}
		if !st.DeviceConnected {
			fmt.Fprintln(out, "No compatible camera connected.")
			return 0
		}
		fmt.Fprintf(out, "%s  (USB %s)\n", orUnknown(st.Model), st.USBID)
		return 0
	case "park", "wake":
		return simple(sock, ipc.Request{Cmd: args[0]}, map[string]string{
			"park": "Parking the lens.", "wake": "Raising the lens."}[args[0]], out, errOut)
	case "framing":
		if len(args) != 2 || (args[1] != "auto" && args[1] != "manual") {
			fmt.Fprintln(errOut, "usage: pixyctl framing auto|manual")
			return 2
		}
		auto := args[1] == "auto"
		return simple(sock, ipc.Request{Cmd: ipc.CmdTracking, On: &auto}, "framing: "+args[1], out, errOut)
	case "move":
		if len(args) != 2 {
			fmt.Fprintln(errOut, "usage: pixyctl move left|right|up|down|center")
			return 2
		}
		return simple(sock, ipc.Request{Cmd: ipc.CmdMove, Arg: args[1]}, "Lens moved.", out, errOut)
	case "gesture":
		if len(args) != 2 || (args[1] != "on" && args[1] != "off") {
			fmt.Fprintln(errOut, "usage: pixyctl gesture on|off")
			return 2
		}
		on := args[1] == "on"
		return simple(sock, ipc.Request{Cmd: ipc.CmdGesture, On: &on}, "hand gestures: "+args[1], out, errOut)
	case "extra":
		if len(args) == 2 && args[1] == "list" {
			st, code := fetch(sock, errOut)
			if code != 0 {
				return code
			}
			for _, d := range ipc.Extras {
				now, names := "not read", []string{}
				for _, v := range d.Values {
					names = append(names, v.Name)
					if got, ok := st.Extras[d.Name]; ok && got == v.V {
						now = v.Name
					}
				}
				fmt.Fprintf(out, "%-20s %-10s (%s)  %s\n", d.Name, now, strings.Join(names, "|"), d.Help)
			}
			return 0
		}
		if len(args) == 3 {
			for _, d := range ipc.Extras {
				for _, v := range d.Values {
					if d.Name == args[1] && v.Name == args[2] {
						val := v.V
						return simple(sock, ipc.Request{Cmd: ipc.CmdExtra, Arg: d.Name, Value: &val}, d.Name+": "+v.Name, out, errOut)
					}
				}
			}
		}
		if len(args) == 2 {
			for _, d := range ipc.Extras {
				if d.Name == args[1] {
					names := []string{}
					for _, v := range d.Values {
						names = append(names, v.Name)
					}
					fmt.Fprintf(errOut, "%s needs a value: pixyctl extra %s %s\n", d.Name, d.Name, strings.Join(names, "|"))
					return 2
				}
			}
			fmt.Fprintf(errOut, "no setting called %q. Run: pixyctl extra list\n", args[1])
			return 2
		}
		fmt.Fprintln(errOut, "usage: pixyctl extra list | pixyctl extra NAME VALUE")
		return 2
	case "audio":
		if len(args) != 2 {
			fmt.Fprintln(errOut, "usage: pixyctl audio noise-cancelling|live|original")
			return 2
		}
		return simple(sock, ipc.Request{Cmd: ipc.CmdAudio, Arg: args[1]}, "microphone sound: "+args[1], out, errOut)
	case "position":
		if len(args) >= 2 && args[1] == "manual" {
			name := strings.Join(args[2:], " ")
			if name == "" {
				fmt.Fprintln(errOut, "usage: pixyctl position manual NAME | pixyctl position manual none")
				return 2
			}
			say := "Manual mode goes to " + name + "."
			if name == "none" {
				name, say = "", "Manual mode goes to the saved position."
			}
			return simple(sock, ipc.Request{Cmd: ipc.CmdPosManual, Arg: name}, say, out, errOut)
		}
		verbs := map[string]string{"save": ipc.CmdPosSave, "go": ipc.CmdPosGo, "delete": ipc.CmdPosDelete}
		if len(args) == 2 && args[1] == "list" {
			st, code := fetch(sock, errOut)
			if code != 0 {
				return code
			}
			if len(st.Positions) == 0 {
				fmt.Fprintln(out, "No positions yet. Place the lens in Manual mode, then: pixyctl position save NAME")
			}
			for _, p := range st.Positions {
				mark := " "
				if p.Active {
					mark = "*"
				}
				note := ""
				if p.Manual {
					note = "  <- Manual starts here"
				}
				fmt.Fprintf(out, "%s %-24s pan %d, tilt %d degrees%s\n", mark, p.Name, p.Pan, p.Tilt, note)
			}
			return 0
		}
		if len(args) < 3 || verbs[args[1]] == "" {
			fmt.Fprintln(errOut, "usage: pixyctl position list | save NAME | go NAME | delete NAME")
			return 2
		}
		name := strings.Join(args[2:], " ")
		return simple(sock, ipc.Request{Cmd: verbs[args[1]], Arg: name}, "position "+args[1]+": "+name, out, errOut)
	case "save-position":
		return simple(sock, ipc.Request{Cmd: ipc.CmdSavePos}, "Position saved. The lens returns here after a wake.", out, errOut)
	case "look":
		if len(args) != 3 || (args[2] != "on" && args[2] != "off") {
			fmt.Fprintln(errOut, "usage: pixyctl look brighter|studio|soft|vivid|lowlight on|off")
			return 2
		}
		on := args[2] == "on"
		return simple(sock, ipc.Request{Cmd: ipc.CmdLook, Arg: args[1], On: &on}, fmt.Sprintf("look %s: %s", args[1], args[2]), out, errOut)
	case "picture":
		if len(args) > 1 {
			if len(args) != 4 || args[1] != "set" {
				fmt.Fprintln(errOut, "usage: pixyctl picture set NAME VALUE|auto   (names: run pixyctl picture)")
				return 2
			}
			req := ipc.Request{Cmd: ipc.CmdPictureSet, Arg: args[2]}
			if args[3] != "auto" {
				v, err := strconv.Atoi(args[3])
				if err != nil {
					fmt.Fprintln(errOut, "the value must be a whole number or auto")
					return 2
				}
				req.Value = &v
			}
			return simple(sock, req, fmt.Sprintf("%s: %s", args[2], args[3]), out, errOut)
		}
		resp, err := ipc.Call(sock, ipc.Request{Cmd: ipc.CmdPicture})
		if err != nil {
			fmt.Fprintln(errOut, explain(err))
			return 1
		}
		if len(resp.Picture) == 0 {
			fmt.Fprintln(out, "The camera reports no picture controls (or is not connected).")
			return 0
		}
		for _, p := range resp.Picture {
			by := "auto"
			if p.Manual {
				by = "by hand"
			}
			fmt.Fprintf(out, "%-19s now %4d   wanted %4d (%s)   range %d to %d   default %d\n", p.Name, p.Current, p.Target, by, p.Min, p.Max, p.Default)
		}
		return 0
	case "mode":
		if len(args) != 2 {
			fmt.Fprintln(errOut, "usage: pixyctl mode auto|manual|down|privacy|off")
			return 2
		}
		return simple(sock, ipc.Request{Cmd: ipc.CmdMode, Arg: args[1]}, "mode: "+args[1], out, errOut)
	case "hotkey":
		if len(args) != 2 {
			fmt.Fprintln(errOut, "usage: pixyctl hotkey ctrl+opt+cmd+U   (or: pixyctl hotkey none)")
			return 2
		}
		return simple(sock, ipc.Request{Cmd: ipc.CmdHotkey, Arg: args[1]}, "keyboard shortcut: "+args[1], out, errOut)
	case "privacy", "tracking", "automation", "stay-up":
		on, ok := onOff()
		if !ok {
			return 2
		}
		return simple(sock, ipc.Request{Cmd: args[0], On: on}, fmt.Sprintf("%s: %s", args[0], args[1]), out, errOut)
	case "dashboard":
		resp, err := ipc.Call(sock, ipc.Request{Cmd: ipc.CmdDashboard})
		if err != nil {
			fmt.Fprintln(errOut, explain(err))
			return 1
		}
		if !resp.OK || resp.URL == "" {
			fmt.Fprintln(errOut, "Not done:", resp.Error)
			return 1
		}
		if len(args) > 1 && args[1] == "--print" {
			fmt.Fprintln(out, resp.URL)
			return 0
		}
		if err := exec.Command("/usr/bin/open", resp.URL).Run(); err != nil {
			fmt.Fprintln(errOut, "Could not open a browser. Use: pixyctl dashboard --print")
			return 1
		}
		fmt.Fprintln(out, "Dashboard opened in your browser.")
		return 0
	case "service":
		return serviceCmd(args[1:], sock, out, errOut)
	case "shortcuts":
		return shortcutsCmd(args[1:], out, errOut)
	case "doctor":
		return doctor(sock, dir, out)
	}
	fmt.Fprintf(errOut, "unknown command %q\n\n%s", args[0], usage)
	return 2
}

func fetch(sock string, errOut io.Writer) (*ipc.Status, int) {
	resp, err := ipc.Call(sock, ipc.Request{Cmd: ipc.CmdStatus})
	if err != nil {
		fmt.Fprintln(errOut, explain(err))
		return nil, 1
	}
	if !resp.OK || resp.Status == nil {
		fmt.Fprintln(errOut, "pixyd:", resp.Error)
		return nil, 1
	}
	return resp.Status, 0
}

func simple(sock string, req ipc.Request, okText string, out, errOut io.Writer) int {
	resp, err := ipc.Call(sock, req)
	if err != nil {
		fmt.Fprintln(errOut, explain(err))
		return 1
	}
	if !resp.OK {
		fmt.Fprintln(errOut, "Not done:", resp.Error)
		return 1
	}
	fmt.Fprintln(out, okText)
	return 0
}

func explain(err error) string {
	if errors.Is(err, ipc.ErrNotRunning) {
		return "pixyd is not running. Start it with: pixyctl service start"
	}
	return err.Error()
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown model"
	}
	return s
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func onOffText(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func printStatus(out io.Writer, st *ipc.Status) {
	row := func(k, v string) { fmt.Fprintf(out, "%-22s %s\n", k, v) }
	if st.DeviceConnected {
		row("Camera", fmt.Sprintf("%s (USB %s)", orUnknown(st.Model), st.USBID))
	} else {
		row("Camera", "not connected")
	}
	row("State", st.State)
	lens := "up"
	if st.Parked {
		lens = "parked (pointing down, microphone on)"
	}
	row("Lens", lens)
	row("Camera in use", map[string]string{"in-use": "yes", "idle": "no"}[st.Camera]+unknownIf(st.Camera == "unknown"))
	row("Hardware Privacy Mode", onOffText(st.HardwarePrivacy))
	mic := "not present"
	if st.MicPresent {
		mic = "available"
		if st.MicInUse {
			mic += " (an app is using it)"
		}
	}
	row("Microphone", mic)
	if name := map[string]string{"auto": "automatic (follows your face)", "manual": "manual (holds your saved position)", "down": "lens down (microphone on)", "privacy": "privacy (microphone muted)", "off": "off"}[st.Mode]; name != "" {
		row("Mode", name)
	}
	if st.Automation {
		row("PIXY control", "on")
	} else {
		row("PIXY control", "off (the service sends nothing to the camera)")
	}
	switch {
	case st.StayUp:
		row("Lens kept up", "yes, until you run: pixyctl stay-up off")
	case st.LensHeld:
		row("Lens kept up", "yes, while the microphone is in use")
	}
	timeout := fmt.Sprintf("%d s", st.ParkTimeoutSeconds)
	if st.ParkTimeoutSeconds == config.NeverPark {
		timeout = "never"
	}
	row("Smart Parking", onOffText(st.SmartParking)+", after "+timeout)
	framing := "manual (lens stays where you put it)"
	if st.Tracking {
		framing = "automatic (camera centres your face)"
	}
	row("Framing", framing)
	if st.Gesture != "" {
		row("Hand gestures", st.Gesture)
	}
	if st.AudioMode != "" {
		row("Microphone sound", st.AudioMode)
	}
	if st.PositionKnown {
		row("Lens position", fmt.Sprintf("pan %d, tilt %d degrees", st.PanDegrees, st.TiltDegrees))
	}
	looks := []string{}
	for name, on := range map[string]bool{"brighter": st.Brighter, "studio light": st.StudioLight, "soften": st.Soften} {
		if on {
			looks = append(looks, name)
		}
	}
	sort.Strings(looks)
	if len(looks) == 0 {
		looks = []string{"none"}
	}
	row("Picture looks", strings.Join(looks, ", "))
	ch := map[string]string{
		"ok":          "ok",
		"busy":        "busy: another app holds it (quit EMEET STUDIO)",
		"unavailable": "unavailable",
	}[st.ControlChannel]
	row("Control channel", ch)
	row("Service version", st.Version)
}

func unknownIf(b bool) string {
	if b {
		return "unknown"
	}
	return ""
}

// doctor prints checks that are safe to paste into a bug report: no serial
// numbers, no paths, no user or host names.
func doctor(sock, dir string, out io.Writer) int {
	problems := 0
	check := func(ok bool, good, bad string) {
		if ok {
			fmt.Fprintln(out, "ok    ", good)
			return
		}
		problems++
		fmt.Fprintln(out, "check ", bad)
	}
	fmt.Fprintln(out, "pixyctl", version)

	if info, err := os.Stat(dir); err == nil {
		check(info.Mode().Perm() == 0o700, "data directory is private to you", "data directory is readable by others; run: chmod 700 on the PixyForMacOS folder in Application Support")
	}
	if agentInstalled() {
		fmt.Fprintln(out, "ok    ", "starts at login (LaunchAgent installed)")
	} else {
		fmt.Fprintln(out, "note  ", "does not start at login; set it up with: pixyctl service install")
	}
	resp, err := ipc.Call(sock, ipc.Request{Cmd: ipc.CmdStatus})
	running := err == nil && resp.OK && resp.Status != nil
	check(running, "service is running", "service is not running")
	if !running {
		return 1
	}
	st := resp.Status
	fmt.Fprintln(out, "       service version", st.Version, "state", st.State)
	check(st.DeviceConnected, "camera connected: "+orUnknown(st.Model)+" (USB "+st.USBID+")", "no compatible camera connected")
	if st.DeviceConnected {
		check(st.Camera != "unknown", "macOS reports camera activity", "macOS does not report camera activity; automation will not move the lens")
		check(st.MicPresent, "microphone is available", "the camera's microphone is not visible to macOS")
		check(st.ControlChannel == "ok", "control channel works (tracking and Privacy Mode available)",
			"control channel "+st.ControlChannel+": tracking and Privacy Mode cannot be changed; Smart Parking still works")
	}
	// EMEET's own app takes the control channel and keeps the camera open.
	studio := exec.Command("/usr/bin/pgrep", "-qf", "EMEET STUDIO.app").Run() == nil
	check(!studio, "EMEET STUDIO is not running", "EMEET STUDIO is running; it blocks the control channel and keeps the camera in use, so parking will not happen")
	if problems == 0 {
		fmt.Fprintln(out, "No problems found.")
		return 0
	}
	fmt.Fprintf(out, "%d item(s) to check.\n", problems)
	return 1
}

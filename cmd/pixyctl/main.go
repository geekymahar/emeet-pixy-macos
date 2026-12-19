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

Usage:
  pixyctl status [--json]    show the service and camera state
  pixyctl devices            show the connected camera (no serial numbers)
  pixyctl park               Smart Parking: tilt the lens down now
  pixyctl wake               raise the lens to its operating position
  pixyctl privacy on|off     the camera's own hardware Privacy Mode
  pixyctl framing auto|manual
                             auto: the camera finds your face and keeps it centred
                             manual: the lens stays where you put it
  pixyctl move left|right|up|down|center
                             move the lens 5 degrees (for manual framing)
  pixyctl save-position      use the current lens position after every wake
  pixyctl look brighter|studio|soft|vivid|lowlight on|off
                             picture looks, done by the camera itself
  pixyctl picture            show the camera's picture controls
  pixyctl picture set NAME VALUE|auto
                             set brightness, contrast, saturation, sharpness
                             or backlight by hand; "auto" hands it back
  pixyctl mode auto|manual|down|privacy|off
                             the one choice: follow your face, hold your saved
                             position, keep the lens down (microphone on),
                             the camera's privacy mode (microphone muted), or
                             send nothing to the camera
  pixyctl shortcuts install  add "Camera up" and "Camera down" to Apple's
                             Shortcuts app, which makes them Siri phrases
  pixyctl stay-up on|off     keep the lens up (for a meeting) until switched off
  pixyctl automation on|off  the master switch. Off: the service keeps running
                             but sends nothing to the camera
  pixyctl dashboard [--print]  open the local web page (--print shows its address)
  pixyctl service install|uninstall|start|stop|restart|status
                             run pixyd at login (per-user, no admin rights)
  pixyctl doctor             check the installation (safe to share)
  pixyctl version

Smart Parking and Privacy Mode are different things:
  park     points the lens down at the desk. The microphone stays on and any app
           can still start the camera; the service then raises the lens.
  privacy  is the camera firmware's own mode. Automation never turns it off,
           and "wake" does not override it. Only "privacy off" does.

The microphone is not changed by any of these commands.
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
				fmt.Fprintln(errOut, "usage: pixyctl picture set brightness|contrast|saturation|sharpness|backlight VALUE|auto")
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
			fmt.Fprintf(out, "%-11s now %4d   wanted %4d (%s)   range %d to %d   default %d\n", p.Name, p.Current, p.Target, by, p.Min, p.Max, p.Default)
		}
		return 0
	case "mode":
		if len(args) != 2 {
			fmt.Fprintln(errOut, "usage: pixyctl mode auto|manual|down|privacy|off")
			return 2
		}
		return simple(sock, ipc.Request{Cmd: ipc.CmdMode, Arg: args[1]}, "mode: "+args[1], out, errOut)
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
		return "pixyd is not running."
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

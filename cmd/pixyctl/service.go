package main

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/geekymahar/emeet-pixy-macos/internal/ipc"
)

// agentLabel names the per-user LaunchAgent. It runs as the logged-in user,
// never as root, and only while that user is logged in.
const agentLabel = "com.pixyformacos.pixyd"

func agentPlistPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents", agentLabel+".plist"), nil
}

func logFilePath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "Logs", "PixyForMacOS", "pixyd.log"), nil
}

func xmlText(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// agentPlist is the LaunchAgent definition.
//
//   - RunAtLoad starts the service at login.
//   - KeepAlive/SuccessfulExit=false restarts it after a crash but not after
//     a clean stop.
//   - ThrottleInterval stops a failing service from restarting in a tight loop.
//   - ProcessType Interactive: the service owns the menu bar icon, and a
//     Background process can wait seconds for CPU time when the Mac is busy,
//     which made the menu slow to open. It is idle almost all the time, so
//     the higher priority costs nothing.
func agentPlist(pixyd, logFile string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + agentLabel + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + xmlText(pixyd) + `</string>
		<string>-log-file</string>
		<string>` + xmlText(logFile) + `</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>30</integer>
	<key>ProcessType</key>
	<string>Interactive</string>
</dict>
</plist>
`
}

func launchctl(args ...string) (string, error) {
	out, err := exec.Command("/bin/launchctl", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func guiDomain() string   { return fmt.Sprintf("gui/%d", os.Getuid()) }
func agentTarget() string { return guiDomain() + "/" + agentLabel }

func agentLoaded() bool {
	_, err := launchctl("print", agentTarget())
	return err == nil
}

func agentInstalled() bool {
	p, err := agentPlistPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(p)
	return err == nil
}

func waitFor(cond func() bool, limit time.Duration) bool {
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(200 * time.Millisecond)
	}
	return cond()
}

func serviceAnswers(sock string) bool {
	_, err := ipc.Call(sock, ipc.Request{Cmd: ipc.CmdStatus})
	return err == nil
}

const serviceUsage = `Usage:
  pixyctl service status     is pixyd running?
  pixyctl service start      start it now
  pixyctl service stop       stop it until the next login, or until "start"
  pixyctl service restart    stop and start
  pixyctl service install    start pixyd at login (per-user LaunchAgent, no admin rights)
  pixyctl service uninstall  stop it and remove the LaunchAgent

"stop" and "uninstall" raise the lens first, so the camera is not left
facing down with nothing to raise it. Hardware Privacy Mode is left as it is.
`

const seeLog = "See ~/Library/Logs/PixyForMacOS/pixyd.log"

func serviceCmd(args []string, sock string, out, errOut io.Writer) int {
	if len(args) != 1 {
		fmt.Fprint(errOut, serviceUsage)
		return 2
	}
	plist, err := agentPlistPath()
	if err != nil {
		fmt.Fprintln(errOut, "cannot find the home directory")
		return 1
	}
	fail := func(what, detail string) int {
		fmt.Fprintf(errOut, "%s failed. %s\n", what, detail)
		return 1
	}
	bootstrap := func() error {
		if msg, err := launchctl("bootstrap", guiDomain(), plist); err != nil {
			return errors.New(msg)
		}
		return nil
	}
	stop := func() {
		if serviceAnswers(sock) {
			// Leave the camera usable. Refused while Privacy Mode is on: that stays.
			if resp, err := ipc.Call(sock, ipc.Request{Cmd: ipc.CmdWake}); err == nil && resp.OK {
				time.Sleep(2500 * time.Millisecond)
			}
		}
		if agentLoaded() {
			_, _ = launchctl("bootout", agentTarget())
			waitFor(func() bool { return !agentLoaded() }, 10*time.Second)
		}
	}
	answers := func() bool { return waitFor(func() bool { return serviceAnswers(sock) }, 10*time.Second) }

	switch args[0] {
	case "install":
		self, err := os.Executable()
		if err != nil {
			return fail("Install", "Cannot find pixyctl's own location.")
		}
		pixyd := filepath.Join(filepath.Dir(self), "pixyd")
		if info, err := os.Stat(pixyd); err != nil || info.IsDir() {
			return fail("Install", "pixyd must be in the same folder as pixyctl. Run scripts/install.sh.")
		}
		logFile, err := logFilePath()
		if err != nil {
			return fail("Install", "Cannot find the home directory.")
		}
		if serviceAnswers(sock) && !agentLoaded() {
			return fail("Install", "A pixyd started by hand is running. Stop it first.")
		}
		stop()
		if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
			return fail("Install", "Cannot create the LaunchAgents folder.")
		}
		if err := os.WriteFile(plist, []byte(agentPlist(pixyd, logFile)), 0o644); err != nil {
			return fail("Install", "Cannot write the LaunchAgent file.")
		}
		if err := bootstrap(); err != nil {
			return fail("Install", "launchctl said: "+err.Error())
		}
		if !answers() {
			return fail("Install", "The service was registered but does not answer. "+seeLog)
		}
		fmt.Fprintln(out, "Installed. pixyd is running and starts at login.")
		return 0
	case "uninstall":
		stop()
		if err := os.Remove(plist); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fail("Uninstall", "Cannot remove the LaunchAgent file.")
		}
		fmt.Fprintln(out, "Removed. pixyd no longer starts at login. Settings and logs were kept.")
		return 0
	case "start":
		if !agentInstalled() {
			return fail("Start", "The service is not installed. Run: pixyctl service install")
		}
		if !agentLoaded() {
			if err := bootstrap(); err != nil {
				return fail("Start", "launchctl said: "+err.Error())
			}
		} else if !serviceAnswers(sock) {
			_, _ = launchctl("kickstart", agentTarget())
		}
		if !answers() {
			return fail("Start", "The service does not answer. "+seeLog)
		}
		fmt.Fprintln(out, "pixyd is running.")
		return 0
	case "stop":
		if !agentLoaded() {
			fmt.Fprintln(out, "pixyd was not running as a login service.")
			return 0
		}
		stop()
		fmt.Fprintln(out, "pixyd stopped. It starts again at the next login, or with: pixyctl service start")
		return 0
	case "restart":
		if !agentInstalled() {
			return fail("Restart", "The service is not installed. Run: pixyctl service install")
		}
		if agentLoaded() {
			if msg, err := launchctl("kickstart", "-k", agentTarget()); err != nil {
				return fail("Restart", "launchctl said: "+msg)
			}
			time.Sleep(500 * time.Millisecond)
		} else if err := bootstrap(); err != nil {
			return fail("Restart", "launchctl said: "+err.Error())
		}
		if !answers() {
			return fail("Restart", "The service does not answer. "+seeLog)
		}
		fmt.Fprintln(out, "pixyd restarted.")
		return 0
	case "status":
		fmt.Fprintln(out, "Starts at login:  ", yesNo(agentInstalled()))
		fmt.Fprintln(out, "Loaded in launchd:", yesNo(agentLoaded()))
		fmt.Fprintln(out, "Answering:        ", yesNo(serviceAnswers(sock)))
		return 0
	}
	fmt.Fprint(errOut, serviceUsage)
	return 2
}

package main

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/geekymahar/emeet-pixy-macos/internal/config"
)

// A Siri shortcut is a file for Apple's Shortcuts app with one action: run
// pixyctl. The script names the program through $HOME, so the file holds no
// user name or home folder path.
type siriShortcut struct{ Name, Command string }

var siriShortcuts = []siriShortcut{
	{"Camera up", "stay-up on"},
	{"Camera down", "stay-up off"},
}

const shortcutScript = `"$HOME/Library/Application Support/PixyForMacOS/bin/pixyctl" `

const shortcutPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>WFWorkflowActions</key>
	<array>
		<dict>
			<key>WFWorkflowActionIdentifier</key>
			<string>is.workflow.actions.runshellscript</string>
			<key>WFWorkflowActionParameters</key>
			<dict>
				<key>Script</key>
				<string>%s</string>
				<key>Shell</key>
				<string>/bin/zsh</string>
				<key>InputMode</key>
				<string>to stdin</string>
				<key>RunAsRoot</key>
				<false/>
			</dict>
		</dict>
	</array>
	<key>WFWorkflowClientVersion</key>
	<string>2607.0.2</string>
	<key>WFWorkflowHasShortcutInputVariables</key>
	<false/>
	<key>WFWorkflowIcon</key>
	<dict>
		<key>WFWorkflowIconGlyphNumber</key>
		<integer>59511</integer>
		<key>WFWorkflowIconStartColor</key>
		<integer>463140863</integer>
	</dict>
	<key>WFWorkflowImportQuestions</key>
	<array/>
	<key>WFWorkflowInputContentItemClasses</key>
	<array/>
	<key>WFWorkflowMinimumClientVersion</key>
	<integer>900</integer>
	<key>WFWorkflowMinimumClientVersionString</key>
	<string>900</string>
	<key>WFWorkflowOutputContentItemClasses</key>
	<array/>
	<key>WFWorkflowTypes</key>
	<array/>
</dict>
</plist>
`

// shortcutFile returns the unsigned shortcut as a property list.
func shortcutFile(s siriShortcut) []byte {
	var script bytes.Buffer
	_ = xml.EscapeText(&script, []byte(shortcutScript+s.Command))
	return []byte(fmt.Sprintf(shortcutPlist, script.String()))
}

const shortcutsUsage = `usage: pixyctl shortcuts install

Adds two shortcuts to Apple's Shortcuts app, which also makes them Siri
phrases: "Camera up" (the lens rises and stays up) and "Camera down".
macOS asks you to confirm each one.
`

// shortcutsCmd builds, signs and opens the shortcut files. macOS offers no
// way to add a shortcut without the user's confirmation, and none is wanted.
func shortcutsCmd(args []string, out, errOut io.Writer) int {
	if len(args) != 1 || args[0] != "install" {
		fmt.Fprint(errOut, shortcutsUsage)
		return 2
	}
	tool, err := exec.LookPath("shortcuts")
	if err != nil {
		fmt.Fprintln(errOut, "This Mac has no Shortcuts command (it needs macOS 12 or later). Skipped.")
		return 1
	}
	have, _ := exec.Command(tool, "list").Output()
	names := map[string]bool{}
	for _, line := range strings.Split(string(have), "\n") {
		names[strings.TrimSpace(line)] = true
	}
	data, err := config.Dir()
	if err != nil {
		fmt.Fprintln(errOut, "Cannot use the data folder:", err)
		return 1
	}
	dir := filepath.Join(data, "shortcuts")
	if err := os.MkdirAll(filepath.Join(dir, "unsigned"), 0o700); err != nil {
		fmt.Fprintln(errOut, "Cannot make the shortcuts folder:", err)
		return 1
	}
	opened := 0
	for _, s := range siriShortcuts {
		if names[s.Name] {
			fmt.Fprintf(out, "Shortcut %q is already there.\n", s.Name)
			continue
		}
		raw := filepath.Join(dir, "unsigned", s.Name+".shortcut")
		signed := filepath.Join(dir, s.Name+".shortcut")
		if err := os.WriteFile(raw, shortcutFile(s), 0o600); err != nil {
			fmt.Fprintln(errOut, "Cannot write the shortcut file:", err)
			return 1
		}
		// Signing is done by macOS with the Apple account of this Mac. A
		// Mac that is not signed in to iCloud cannot do it.
		if msg, err := exec.Command(tool, "sign", "--input", raw, "--output", signed).CombinedOutput(); err != nil {
			fmt.Fprintf(errOut, "macOS could not sign the shortcut %q, so it was not added. This needs a Mac signed in to iCloud. %s\n", s.Name, firstLine(msg))
			return 1
		}
		if err := exec.Command("/usr/bin/open", signed).Run(); err != nil {
			fmt.Fprintf(errOut, "Could not open the shortcut %q in the Shortcuts app.\n", s.Name)
			return 1
		}
		opened++
	}
	if opened > 0 {
		fmt.Fprintf(out, `The Shortcuts app is asking to add %d shortcut(s): press "Add Shortcut" for each.
Then, once: Shortcuts > Settings > Advanced > switch on "Allow Running Scripts".
After that, say "Hey Siri, camera up" or "Hey Siri, camera down".
`, opened)
	}
	return 0
}

func firstLine(b []byte) string {
	line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	return line
}

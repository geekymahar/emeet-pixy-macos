package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

func TestShortcutFilesAreWellFormedAndHoldNoHomePath(t *testing.T) {
	for _, s := range siriShortcuts {
		raw := shortcutFile(s)
		d := xml.NewDecoder(bytes.NewReader(raw))
		for {
			if _, err := d.Token(); err == io.EOF {
				break
			} else if err != nil {
				t.Fatalf("%s: not well-formed: %v", s.Name, err)
			}
		}
		text := string(raw)
		if !strings.Contains(text, `&#34;$HOME/Library/Application Support/PixyForMacOS/bin/pixyctl&#34; `+s.Command+"<") {
			t.Errorf("%s: script is not the pixyctl command: %s", s.Name, text[:400])
		}
		if strings.Contains(text, "/Users/") || strings.Contains(text, "RunAsRoot</key>\n\t\t\t\t<true") {
			t.Errorf("%s: holds a home folder path or asks for root", s.Name)
		}
	}
}

func TestShortcutsCommandNeedsInstall(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := shortcutsCmd([]string{"remove"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "usage: pixyctl shortcuts install") {
		t.Fatalf("code %d, %q", code, errOut.String())
	}
}

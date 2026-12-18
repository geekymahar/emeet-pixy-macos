package main

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

func TestAgentPlistIsWellFormedAndUnprivileged(t *testing.T) {
	// Synthetic paths with characters that must be escaped.
	p := agentPlist("/Applications/A & B/<pixyd>", "/tmp/logs/pixyd.log")
	dec := xml.NewDecoder(strings.NewReader(p))
	var text []string
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("plist is not well-formed XML: %v", err)
		}
		if c, ok := tok.(xml.CharData); ok && strings.TrimSpace(string(c)) != "" {
			text = append(text, strings.TrimSpace(string(c)))
		}
	}
	joined := strings.Join(text, "\n")
	for _, want := range []string{agentLabel, "/Applications/A & B/<pixyd>", "-log-file", "/tmp/logs/pixyd.log", "RunAtLoad", "SuccessfulExit", "Background"} {
		if !strings.Contains(joined, want) {
			t.Errorf("plist lacks %q", want)
		}
	}
	for _, banned := range []string{"UserName", "GroupName", "root", "Sockets", "MachServices", "WatchPaths"} {
		if strings.Contains(p, banned) {
			t.Errorf("plist contains %q", banned)
		}
	}
}

func TestServiceCommandRejectsBadArguments(t *testing.T) {
	for _, args := range [][]string{{}, {"frobnicate"}, {"start", "extra"}} {
		var out, errOut bytes.Buffer
		if code := serviceCmd(args, "/nonexistent/sock", &out, &errOut); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
		if !strings.Contains(errOut.String(), "pixyctl service install") {
			t.Errorf("%v: no usage shown", args)
		}
	}
}

func TestHelpKeepsParkingAndPrivacyApart(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"help"}, &out, io.Discard); code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"Smart Parking", "Privacy Mode", "sensor stays powered", "service install", "dashboard"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("help lacks %q", want)
		}
	}
}

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDefaultIsValid(t *testing.T) {
	if err := Default().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsOutOfRange(t *testing.T) {
	cases := map[string]func(*Config){
		"timeout negative":     func(c *Config) { c.ParkTimeoutSeconds = -2 },
		"timeout huge":         func(c *Config) { c.ParkTimeoutSeconds = MaxParkTimeoutSeconds + 1 },
		"park tilt too high":   func(c *Config) { c.ParkTiltDegrees = -64 },
		"park tilt too low":    func(c *Config) { c.ParkTiltDegrees = -77 },
		"operating tilt low":   func(c *Config) { c.OperatingTilt = -61 },
		"operating tilt high":  func(c *Config) { c.OperatingTilt = 91 },
		"operating pan beyond": func(c *Config) { c.OperatingPan = 151 },
	}
	for name, change := range cases {
		c := Default()
		change(&c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestSettingsMapping(t *testing.T) {
	c := Default()
	c.ParkTimeoutSeconds = 30
	if s := c.Settings(); s.ParkDelay != 30*time.Second || s.NeverPark || !s.Automation {
		t.Fatalf("settings = %+v", s)
	}
	c.ParkTimeoutSeconds = NeverPark
	if s := c.Settings(); !s.NeverPark || s.ParkDelay != 0 {
		t.Fatalf("never: settings = %+v", s)
	}
}

func TestSaveLoadRoundTripAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	want := Default()
	want.ParkTimeoutSeconds = 60
	want.OperatingTilt = 5
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
	got, err := LoadConfig(path)
	if err != nil || got != want {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".tmp-*"))
	if len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
}

func TestLoadMissingFileGivesDefaults(t *testing.T) {
	got, err := LoadConfig(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || got != Default() {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestLoadBadFilesFallBackToDefaults(t *testing.T) {
	bad := map[string]string{
		"not json":      "{",
		"unknown field": `{"automation": true, "raw_hid": "09"}`,
		"wrong type":    `{"park_timeout_seconds": "soon"}`,
		"out of range":  `{"park_tilt_degrees": 0}`,
	}
	for name, body := range bad {
		path := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := LoadConfig(path)
		if err == nil {
			t.Errorf("%s: no error", name)
		}
		if got != Default() {
			t.Errorf("%s: did not fall back to defaults", name)
		}
		if err != nil && strings.Contains(err.Error(), filepath.Dir(path)) {
			t.Errorf("%s: error leaks the directory path: %v", name, err)
		}
	}
}

func TestStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	want := State{HasSavedPosition: true, SavedPan: 7200, SavedTilt: -3600, PrivacyHeld: true}
	if err := Save(path, want); err != nil {
		t.Fatal(err)
	}
	var got State
	if err := Load(path, &got); err != nil || got != want {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestOldParkAngleIsMovedToTheNewDefault(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	old := Default()
	old.ParkTiltDegrees = -90 // what earlier versions saved; the camera mutes its microphone there
	if err := Save(path, old); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil || c.ParkTiltDegrees != DefaultParkTilt {
		t.Fatalf("park tilt = %d, err = %v", c.ParkTiltDegrees, err)
	}
}

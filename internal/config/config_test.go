package config

import (
	"os"
	"path/filepath"
	"reflect"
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
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v; want %+v", got, err, want)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".tmp-*"))
	if len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
}

func TestLoadMissingFileGivesDefaults(t *testing.T) {
	got, err := LoadConfig(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || !reflect.DeepEqual(got, Default()) {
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
		if !reflect.DeepEqual(got, Default()) {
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
	if err := Load(path, &got); err != nil || !reflect.DeepEqual(got, want) {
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

func TestPositionNamesAndLimits(t *testing.T) {
	for name, ok := range map[string]bool{"Desk": true, "Standing 2": true, "white-board": true, "": false, " Desk": false, "-x": false, "a\tb": false, "<b>": false, "1234567890123456789012345": false} {
		if ValidPositionName(name) != ok {
			t.Errorf("ValidPositionName(%q) = %v, want %v", name, !ok, ok)
		}
	}
	c := Default()
	c.Positions = []Position{{Name: "Desk", Pan: 10, Tilt: -20}}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Positions = []Position{{Name: "Floor", Pan: 0, Tilt: -80}} // inside the camera's own privacy range
	if c.Validate() == nil {
		t.Error("a position below the operating range was accepted")
	}
	c.Positions = make([]Position, MaxPositions+1)
	for i := range c.Positions {
		c.Positions[i] = Position{Name: "P" + string(rune('a'+i))}
	}
	if c.Validate() == nil {
		t.Error("more than the maximum number of positions was accepted")
	}
}

func TestManualPositionChoosesWhereManualGoes(t *testing.T) {
	c := Default()
	c.OperatingPan, c.OperatingTilt = 5, -10
	c.Positions = []Position{{Name: "Desk", Pan: 20, Tilt: -25}, {Name: "Wide", Pan: -15, Tilt: 0}}

	c.TrackingOnWake = false
	if p, tl := c.Home(); p != 5 || tl != -10 {
		t.Fatalf("no choice: Manual goes to the saved position, got %d, %d", p, tl)
	}
	c.ManualPosition = "wide"
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if p, tl := c.Home(); p != -15 || tl != 0 {
		t.Fatalf("Manual must go to Wide, got %d, %d", p, tl)
	}
	c.TrackingOnWake = true
	if p, tl := c.Home(); p != 5 || tl != -10 {
		t.Fatalf("Automatic still starts at the saved position, got %d, %d", p, tl)
	}
	c.ManualPosition = "Gone"
	if c.Validate() == nil {
		t.Fatal("a Manual position that is not saved must be refused")
	}
}

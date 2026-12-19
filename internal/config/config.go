// Package config loads, validates and stores user settings and the small
// amount of state the service must remember across restarts.
//
// Files live in the user's Application Support directory, never in the
// repository. They hold no device identifiers.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/geekymahar/emeet-pixy-macos/internal/hotkey"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/geekymahar/emeet-pixy-macos/internal/automation"
	"github.com/geekymahar/emeet-pixy-macos/internal/picture"
)

// AppDirName is the folder under ~/Library/Application Support.
const AppDirName = "PixyForMacOS"

// NeverPark is the ParkTimeoutSeconds value for "Never".
const NeverPark = -1

// Config is what the user can change.
type Config struct {
	Automation      bool `json:"automation"`
	SmartParking    bool `json:"smart_parking"`
	AutoWake        bool `json:"auto_wake"`
	RestorePosition bool `json:"restore_position"`
	TrackingOnWake  bool `json:"tracking_on_wake"`
	WakeFromPrivacy bool `json:"wake_from_privacy"`
	// RaiseOnMic raises the lens as soon as an app uses the camera's
	// microphone, so it is already up when the camera is switched on in a call.
	RaiseOnMic bool `json:"raise_on_microphone"`
	// KeepMicOn releases the privacy mode the camera enters by itself,
	// because that mode mutes the microphone. It never touches a Privacy
	// Mode the user switched on through this service.
	KeepMicOn          bool `json:"keep_microphone_on"`
	ParkTimeoutSeconds int  `json:"park_timeout_seconds"`
	ParkTiltDegrees    int  `json:"park_tilt_degrees"`
	OperatingPan       int  `json:"operating_pan_degrees"`
	OperatingTilt      int  `json:"operating_tilt_degrees"`
	// Picture holds the looks applied through the camera's own picture controls.
	// Hotkey is the keyboard shortcut that raises or lowers the lens, for
	// example "ctrl+opt+cmd+U". Empty: none.
	Hotkey string `json:"hotkey"`

	// Positions are named places for the lens. Choosing one makes it the
	// saved position (OperatingPan and OperatingTilt).
	Positions []Position `json:"positions,omitempty"`
	// ManualPosition names the position Manual mode goes to. Empty: the saved
	// position, which is also where Automatic starts.
	ManualPosition string `json:"manual_position,omitempty"`
	// ParkOnLock lowers the lens when the Mac is locked or its screen
	// sleeps, unless an app is using the camera.
	ParkOnLock bool `json:"park_on_lock"`
	// MenuBar shows the menu bar icon.
	MenuBar bool `json:"menu_bar"`

	// MirrorPreview flips the dashboard's preview like a mirror. It changes
	// what the dashboard shows, not what the camera sends to apps.
	MirrorPreview bool `json:"mirror_preview"`

	Picture picture.Look `json:"picture"`
	// Dashboard turns the local web page on. It listens on 127.0.0.1 only.
	Dashboard     bool `json:"dashboard"`
	DashboardPort int  `json:"dashboard_port"`
}

// Position is a named place for the lens, in whole degrees.
type Position struct {
	Name string `json:"name"`
	Pan  int    `json:"pan"`
	Tilt int    `json:"tilt"`
}

// MaxPositions is how many named positions can be kept.
const MaxPositions = 8

// ValidPositionName reports whether a name is 1 to 24 letters, digits,
// spaces, hyphens or underscores, starting with a letter or digit.
func ValidPositionName(name string) bool {
	if len(name) < 1 || len(name) > 24 || name != strings.TrimSpace(name) {
		return false
	}
	for i, r := range name {
		letter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
		if !letter && (i == 0 || (r != ' ' && r != '-' && r != '_')) {
			return false
		}
	}
	return true
}

// DefaultDashboardPort is the loopback port the dashboard listens on.
const DefaultDashboardPort = 8377

// Default returns the settings a new installation starts with.
func Default() Config {
	return Config{
		Automation:         true,
		SmartParking:       true,
		AutoWake:           true,
		RestorePosition:    true,
		TrackingOnWake:     true,
		KeepMicOn:          true,
		ParkOnLock:         true,
		MenuBar:            true,
		ParkTimeoutSeconds: 10,
		ParkTiltDegrees:    DefaultParkTilt,
		Dashboard:          true,
		DashboardPort:      DefaultDashboardPort,
	}
}

// Limits. The parked tilt points the lens down at the desk but stays above
// the angle where the camera's firmware enters its own privacy mode and
// mutes the microphone: measured at -78 degrees (muted) and -77 (live), see
// docs/hardware/verification.md, session 9. The operating tilt must lie
// clearly above the parked range.
const (
	MaxParkTimeoutSeconds = 24 * 60 * 60
	ParkTiltMin           = -76
	ParkTiltMax           = -65
	DefaultParkTilt       = -75
	OperatingTiltMin      = -60
	OperatingTiltMax      = 90
	PanLimit              = 150
)

// Validate reports the first setting that is out of range.
func (c Config) Validate() error {
	switch {
	case c.ParkTimeoutSeconds != NeverPark && (c.ParkTimeoutSeconds < 0 || c.ParkTimeoutSeconds > MaxParkTimeoutSeconds):
		return fmt.Errorf("park_timeout_seconds must be %d (never) or 0 to %d", NeverPark, MaxParkTimeoutSeconds)
	case c.ParkTiltDegrees < ParkTiltMin || c.ParkTiltDegrees > ParkTiltMax:
		return fmt.Errorf("park_tilt_degrees must be %d to %d", ParkTiltMin, ParkTiltMax)
	case c.OperatingTilt < OperatingTiltMin || c.OperatingTilt > OperatingTiltMax:
		return fmt.Errorf("operating_tilt_degrees must be %d to %d", OperatingTiltMin, OperatingTiltMax)
	case c.OperatingPan < -PanLimit || c.OperatingPan > PanLimit:
		return fmt.Errorf("operating_pan_degrees must be %d to %d", -PanLimit, PanLimit)
	case c.DashboardPort < 1024 || c.DashboardPort > 65535:
		return errors.New("dashboard_port must be 1024 to 65535")
	}
	if len(c.Positions) > MaxPositions {
		return fmt.Errorf("at most %d positions can be kept", MaxPositions)
	}
	for _, p := range c.Positions {
		if !ValidPositionName(p.Name) || p.Pan < -PanLimit || p.Pan > PanLimit || p.Tilt < OperatingTiltMin || p.Tilt > OperatingTiltMax {
			return errors.New("a saved position has a bad name or lies outside the allowed range")
		}
	}
	if c.ManualPosition != "" {
		if _, ok := c.positionNamed(c.ManualPosition); !ok {
			return errors.New("manual_position is not one of the saved positions")
		}
	}
	if c.Hotkey != "" {
		if _, err := hotkey.Parse(c.Hotkey); err != nil {
			return err
		}
	}
	return nil
}

// Settings converts the configuration to what the state machine needs.
func (c Config) Settings() automation.Settings {
	return automation.Settings{
		Automation:      c.Automation,
		SmartParking:    c.SmartParking,
		AutoWake:        c.AutoWake,
		WakeFromPrivacy: c.WakeFromPrivacy,
		NeverPark:       c.ParkTimeoutSeconds == NeverPark,
		ParkDelay:       time.Duration(max(c.ParkTimeoutSeconds, 0)) * time.Second,
	}
}

// State is what the service remembers between runs.
type State struct {
	HasSavedPosition bool  `json:"has_saved_position"`
	SavedPan         int32 `json:"saved_pan_arcsec"`
	SavedTilt        int32 `json:"saved_tilt_arcsec"`
	PrivacyHeld      bool  `json:"privacy_held"`
	// StayUp keeps the lens up until the user switches it off.
	StayUp bool `json:"stay_up"`
	// LensDown: the Lens down mode is on.
	LensDown bool `json:"lens_down"`
}

// Dir returns the data directory, creating it with owner-only access.
func Dir() (string, error) {
	base, err := os.UserConfigDir() // ~/Library/Application Support on macOS
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, AppDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, os.Chmod(dir, 0o700)
}

// Load reads a JSON file into v. A missing file is not an error: v keeps
// the values it had. Unknown fields are rejected so typos are noticed.
func Load(path string, v any) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return nil
}

// LoadConfig reads and validates the settings file. On any problem it
// returns the defaults together with the error, so the service can still run.
func LoadConfig(path string) (Config, error) {
	c := Default()
	if err := Load(path, &c); err != nil {
		return Default(), err
	}
	// Settings written by an earlier version parked at -90 to -85 degrees,
	// where the camera mutes its microphone. Move them to the new default.
	if c.ParkTiltDegrees < ParkTiltMin {
		c.ParkTiltDegrees = DefaultParkTilt
	}
	if err := c.Validate(); err != nil {
		return Default(), err
	}
	return c, nil
}

// Save writes v as JSON with owner-only access, replacing the file in one step.
func Save(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (c Config) positionNamed(name string) (Position, bool) {
	for _, p := range c.Positions {
		if strings.EqualFold(p.Name, name) {
			return p, true
		}
	}
	return Position{}, false
}

// Home is where the lens goes when it rises: in Manual mode the chosen
// Manual position if there is one, otherwise the saved position.
func (c Config) Home() (pan, tilt int) {
	if !c.TrackingOnWake && c.ManualPosition != "" {
		if p, ok := c.positionNamed(c.ManualPosition); ok {
			return p.Pan, p.Tilt
		}
	}
	return c.OperatingPan, c.OperatingTilt
}

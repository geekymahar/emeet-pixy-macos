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

	// MirrorPreview flips the dashboard's preview like a mirror. It changes
	// what the dashboard shows, not what the camera sends to apps.
	MirrorPreview bool `json:"mirror_preview"`

	Picture picture.Look `json:"picture"`
	// Dashboard turns the local web page on. It listens on 127.0.0.1 only.
	Dashboard     bool `json:"dashboard"`
	DashboardPort int  `json:"dashboard_port"`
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

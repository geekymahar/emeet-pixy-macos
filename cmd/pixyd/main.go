//go:build darwin

// pixyd is the background service of PIXY for macOS. It parks the webcam
// lens when no app uses the camera and raises it when one does.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/geekymahar/emeet-pixy-macos/internal/hotkey"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/geekymahar/emeet-pixy-macos/internal/automation"
	"github.com/geekymahar/emeet-pixy-macos/internal/config"
	"github.com/geekymahar/emeet-pixy-macos/internal/ipc"
	"github.com/geekymahar/emeet-pixy-macos/internal/logfile"
	"github.com/geekymahar/emeet-pixy-macos/internal/picture"
	"github.com/geekymahar/emeet-pixy-macos/internal/platform/darwin"
	"github.com/geekymahar/emeet-pixy-macos/internal/privacy"
	"github.com/geekymahar/emeet-pixy-macos/internal/service"
	"github.com/geekymahar/emeet-pixy-macos/internal/web"
)

var version = "0.0.0-dev"

// camera adapts the macOS bridge to the service's hardware interface.
type camera struct{ c darwin.Camera }

func (a *camera) Present() bool { ok, _ := a.c.Present(); return ok }
func (a *camera) Position() (service.Position, error) {
	p, err := a.c.PTZ()
	return service.Position{Pan: p.Pan, Tilt: p.Tilt}, err
}
func (a *camera) Move(p service.Position) error    { return a.c.Move(p.Pan, p.Tilt) }
func (a *camera) Mode() (uint8, error)             { return a.c.Mode() }
func (a *camera) SetMode(m uint8) error            { return a.c.SetMode(m) }
func (a *camera) CameraInUse() (inUse, known bool) { return a.c.InUse() }
func (a *camera) MicInUse() bool                   { _, inUse := a.c.Mic(); return inUse }
func (a *camera) Picture(control int) (picture.Range, error) {
	r, err := a.c.Picture(control)
	return picture.Range{Cur: r.Cur, Min: r.Min, Max: r.Max, Def: r.Def}, err
}
func (a *camera) SetPicture(control int, v int32) error { return a.c.SetPicture(control, v) }

type fileStore struct{ path string }

func (f fileStore) SaveState(s config.State) error { return config.Save(f.path, s) }

// Models that have been recognised. Only 00c0 is tested on hardware.
var models = map[int]string{0x00c0: "EMEET PIXY", 0x0118: "EMEET PIXY 2K", 0x0101: "EMEET Piko Dual"}

// control answers pixyctl requests.
type control struct {
	svc        *service.Service
	cam        *camera
	configPath string
	saveMu     sync.Mutex

	dash *web.Server // nil when the dashboard is off

	evMu   sync.Mutex
	events []web.Event // newest first, in memory only

	// Reading the camera takes a lock and a few hundred milliseconds, and
	// the dashboard asks several times a second. Answers are therefore kept
	// for a moment and shared; any command that changes something drops them.
	snapMu sync.Mutex
	snapAt time.Time
	snap   *ipc.Status
	picMu  sync.Mutex
	picAt  time.Time
	pic    []ipc.PictureControl

	featMu   sync.Mutex
	featAt   time.Time // when gesture and audio were last read
	gesture  string
	audioSet string
	extras   map[string]int
}

var audioModes = map[string]uint8{"noise-cancelling": 1, "live": 2, "original": 3}

var extraFeat = map[string]int{
	"tracking-target": darwin.FeatTrackTarget, "focus-lock": darwin.FeatFocusLock, "exposure-lock": darwin.FeatExposureLock,
	"white-balance-lock": darwin.FeatWhiteLock, "on-screen-display": darwin.FeatOSD,
	"gesture-0": darwin.FeatGesture0, "gesture-1": darwin.FeatGesture1, "gesture-3": darwin.FeatGesture3,
}

// extraValues returns the further settings as last read by features.
func (c *control) extraValues() map[string]int {
	c.featMu.Lock()
	defer c.featMu.Unlock()
	if c.featAt.IsZero() {
		return nil
	}
	out := make(map[string]int, len(c.extras))
	for k, v := range c.extras {
		out[k] = v
	}
	return out
}

// features returns the camera's gesture switch and audio mode. Reading
// them opens the control channel, so the answer is kept for a minute.
func (c *control) features() (gesture, audio string) {
	c.featMu.Lock()
	defer c.featMu.Unlock()
	st := c.svc.Status()
	if !st.Connected || !c.svc.Config().Automation {
		c.featAt = time.Time{}
		return "", ""
	}
	if time.Since(c.featAt) < time.Minute {
		return c.gesture, c.audioSet
	}
	c.gesture, c.audioSet = "", ""
	if v, err := c.cam.c.Feature(darwin.FeatGesture); err == nil {
		c.gesture = map[bool]string{true: "on", false: "off"}[v == 1]
	}
	if v, err := c.cam.c.Feature(darwin.FeatAudio); err == nil {
		for name, b := range audioModes {
			if b == v {
				c.audioSet = name
			}
		}
	}
	c.extras = map[string]int{}
	for _, d := range ipc.Extras {
		if v, err := c.cam.c.Feature(extraFeat[d.Name]); err == nil {
			c.extras[d.Name] = int(v)
		}
	}
	c.featAt = time.Now()
	return c.gesture, c.audioSet
}

// setFeature writes the gesture switch or the audio mode and reads it back.
func (c *control) setFeature(feature int, value uint8) ipc.Response {
	st := c.svc.Status()
	switch {
	case !st.Connected:
		return ipc.Response{Error: privacy.Sanitize(darwin.ErrNotFound.Error())}
	case st.Privacy:
		return ipc.Response{Error: "The camera is in Privacy mode. Choose another mode first."}
	}
	err := c.cam.c.SetFeature(feature, value)
	c.featMu.Lock()
	c.featAt = time.Time{}
	c.featMu.Unlock()
	if err != nil {
		return ipc.Response{Error: privacy.Sanitize(err.Error())}
	}
	// Some settings (the tracking target) take a moment to show.
	for try := 0; try < 6; try++ {
		time.Sleep(300 * time.Millisecond)
		if got, err := c.cam.c.Feature(feature); err == nil && got == value {
			return ipc.Response{OK: true}
		}
	}
	return ipc.Response{Error: "The camera accepted the command but did not report the new setting."}
}

const maxEvents = 20

func (c *control) record(from, to automation.State) {
	c.evMu.Lock()
	defer c.evMu.Unlock()
	c.events = append([]web.Event{{Time: time.Now(), From: from.String(), To: to.String()}}, c.events...)
	if len(c.events) > maxEvents {
		c.events = c.events[:maxEvents]
	}
}

// The methods below make control the dashboard's backend.

func (c *control) Status() *ipc.Status             { return c.status() }
func (c *control) Do(req ipc.Request) ipc.Response { return c.handle(req) }
func (c *control) Config() config.Config           { return c.svc.Config() }

func (c *control) Events() []web.Event {
	c.evMu.Lock()
	defer c.evMu.Unlock()
	return append([]web.Event(nil), c.events...)
}

func (c *control) SetConfig(cfg config.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	old := c.svc.Config()
	c.svc.UpdateConfig(cfg)
	if resp := c.save(cfg); !resp.OK {
		return errors.New(resp.Error)
	}
	if cfg.Hotkey != old.Hotkey {
		if err := applyHotkey(cfg.Hotkey); err != nil {
			return errors.New("Saved, but macOS did not accept the keyboard shortcut. Another app may be using it; choose a different one.")
		}
	}
	if cfg.TrackingOnWake != old.TrackingOnWake {
		if err := c.svc.SetTracking(cfg.TrackingOnWake); err != nil {
			return errors.New("Saved, but tracking could not be changed now: " + privacy.Sanitize(err.Error()))
		}
	}
	return nil
}

// How long a camera reading is reused.
const (
	statusKeep  = 1 * time.Second
	pictureKeep = 3 * time.Second
)

// forget drops the kept readings so that the next question reads the camera.
func (c *control) forget() {
	c.snapMu.Lock()
	c.snapAt = time.Time{}
	c.snapMu.Unlock()
	c.picMu.Lock()
	c.picAt = time.Time{}
	c.picMu.Unlock()
}

func (c *control) handle(req ipc.Request) ipc.Response {
	switch req.Cmd {
	case ipc.CmdStatus, ipc.CmdPicture, ipc.CmdDashboard:
		return c.dispatch(req)
	}
	c.forget() // a command may change what the camera shows
	resp := c.dispatch(req)
	c.forget() // and again afterwards, for readings made during the command
	return resp
}

func (c *control) dispatch(req ipc.Request) ipc.Response {
	needOn := func() (bool, *ipc.Response) {
		if req.On == nil {
			return false, &ipc.Response{Error: "this command needs on or off"}
		}
		return *req.On, nil
	}
	fail := func(err error) ipc.Response { return ipc.Response{Error: privacy.Sanitize(err.Error())} }

	// Switched off, the service sends nothing to the camera. Reading and
	// the switch itself still work.
	switch req.Cmd {
	case ipc.CmdStatus, ipc.CmdPicture, ipc.CmdDashboard, ipc.CmdAutomation, ipc.CmdMode, ipc.CmdHotkey:
	default:
		if !c.svc.Config().Automation {
			return ipc.Response{Error: "PIXY control is switched off. Switch it on first."}
		}
	}

	switch req.Cmd {
	case ipc.CmdStatus:
		return ipc.Response{OK: true, Status: c.status()}
	case ipc.CmdHotkey:
		return c.setHotkey(req.Arg)
	case ipc.CmdGesture:
		on, bad := needOn()
		if bad != nil {
			return *bad
		}
		return c.setFeature(darwin.FeatGesture, map[bool]uint8{true: 1, false: 0}[on])
	case ipc.CmdExtra:
		for _, d := range ipc.Extras {
			if d.Name != req.Arg || req.Value == nil {
				continue
			}
			for _, v := range d.Values {
				if v.V == *req.Value {
					return c.setFeature(extraFeat[d.Name], uint8(v.V))
				}
			}
		}
		return ipc.Response{Error: "no such camera setting or value. Run: pixyctl extra list"}
	case ipc.CmdAudio:
		v, ok := audioModes[req.Arg]
		if !ok {
			return ipc.Response{Error: "audio needs noise-cancelling, live or original"}
		}
		return c.setFeature(darwin.FeatAudio, v)
	case ipc.CmdPosManual:
		return c.manualPosition(strings.TrimSpace(req.Arg))
	case ipc.CmdPosSave, ipc.CmdPosGo, ipc.CmdPosDelete:
		return c.position(req.Cmd, strings.TrimSpace(req.Arg))
	case ipc.CmdPark:
		if !c.svc.Status().Connected {
			return fail(darwin.ErrNotFound)
		}
		if c.svc.Status().Privacy {
			return ipc.Response{Error: "Hardware Privacy Mode is on. Turn it off first."}
		}
		c.svc.Post(automation.Event{Kind: automation.EvManualPark})
		return ipc.Response{OK: true}
	case ipc.CmdWake:
		if !c.svc.Status().Connected {
			return fail(darwin.ErrNotFound)
		}
		if c.svc.Status().Privacy {
			return ipc.Response{Error: "Hardware Privacy Mode is on and Wake does not override it. Turn it off first."}
		}
		if c.svc.Status().Down {
			return ipc.Response{Error: "The Lens down mode is on. Choose Automatic or Manual to raise the lens."}
		}
		c.svc.Post(automation.Event{Kind: automation.EvManualWake})
		return ipc.Response{OK: true}
	case ipc.CmdPrivacy:
		on, bad := needOn()
		if bad != nil {
			return *bad
		}
		if err := c.svc.SetPrivacy(on); err != nil {
			return fail(err)
		}
		return ipc.Response{OK: true}
	case ipc.CmdTracking:
		on, bad := needOn()
		if bad != nil {
			return *bad
		}
		if err := c.svc.SetTracking(on); err != nil {
			return fail(err)
		}
		return c.save(c.svc.Config())
	case ipc.CmdMove:
		steps, ok := map[string][2]int{"left": {-1, 0}, "right": {1, 0}, "up": {0, 1}, "down": {0, -1}, "center": {0, 0}}[req.Arg]
		if !ok {
			return ipc.Response{Error: "move needs left, right, up, down or center"}
		}
		if err := c.svc.Nudge(steps[0], steps[1]); err != nil {
			return fail(err)
		}
		return ipc.Response{OK: true}
	case ipc.CmdSavePos:
		if st := c.svc.Status(); !st.Connected || st.Parked || st.Privacy {
			return fail(service.ErrLensNotUp)
		}
		pos, err := c.svc.LensPosition()
		if err != nil {
			return fail(err)
		}
		cfg := c.svc.Config()
		cfg.OperatingPan = int(pos.Pan / service.ArcsecPerDegree)
		cfg.OperatingTilt = int(pos.Tilt / service.ArcsecPerDegree)
		if err := cfg.Validate(); err != nil {
			return ipc.Response{Error: "this position is outside the allowed range"}
		}
		c.svc.UpdateConfig(cfg)
		return c.save(cfg)
	case ipc.CmdLook:
		on, bad := needOn()
		if bad != nil {
			return *bad
		}
		cfg := c.svc.Config()
		switch req.Arg {
		case "brighter":
			cfg.Picture.Brighter = on
		case "studio":
			cfg.Picture.StudioLight = on
		case "soft":
			cfg.Picture.Soften = on
		case "vivid":
			cfg.Picture.Vivid = on
		case "lowlight":
			cfg.Picture.LowLight = on
		default:
			return ipc.Response{Error: "look needs brighter, studio, soft, vivid or lowlight"}
		}
		if !c.svc.Status().Connected {
			return fail(darwin.ErrNotFound)
		}
		c.svc.UpdateConfig(cfg)
		return c.save(cfg)
	case ipc.CmdPicture:
		return ipc.Response{OK: true, Picture: c.picture()}
	case ipc.CmdPictureSet:
		if !c.svc.Status().Connected {
			return fail(darwin.ErrNotFound)
		}
		cfg := c.svc.Config()
		before := cfg.Picture.Manual
		var reset []int // controls to write back to the camera's default
		switch {
		case req.Arg == "all" && req.Value == nil:
			for _, pc := range picture.Controls {
				if o := cfg.Picture.Manual.Of(pc.ID); o.On && pc.ID > picture.Backlight && picture.Governor(pc.ID) == 0 {
					reset = append(reset, pc.ID)
				}
			}
			cfg.Picture.Manual = picture.Manual{}
		case picture.ID(req.Arg) == 0:
			return ipc.Response{Error: "the camera has no picture control called " + privacy.Sanitize(req.Arg) + ". Run: pixyctl picture"}
		case req.Value == nil:
			reset = cfg.Picture.Manual.Clear(picture.ID(req.Arg))
		default:
			// The value must lie in the range the camera reports. It is
			// clamped again when written.
			id, ok := picture.ID(req.Arg), false
			for _, r := range c.svc.PictureStatus() {
				if r.Name == req.Arg {
					ok = int64(*req.Value) >= int64(r.Range.Min) && int64(*req.Value) <= int64(r.Range.Max)
					if !ok {
						return ipc.Response{Error: fmt.Sprintf("%s must be %d to %d", req.Arg, r.Range.Min, r.Range.Max)}
					}
				}
			}
			if !ok {
				return ipc.Response{Error: "the camera does not have this picture control"}
			}
			cfg.Picture.Manual.Set(id, int32(*req.Value))
		}
		c.svc.UpdateConfig(cfg)
		for _, id := range reset {
			if err := c.svc.ResetPicture(id); err != nil {
				return fail(err)
			}
		}
		// A camera can accept a value and keep the old one. Then say so and
		// do not keep the wish, or the page would show a setting that is not there.
		if req.Value != nil && cfg.Automation {
			if cur, kept := c.keptPicture(req.Arg, int32(*req.Value)); kept {
				cfg.Picture.Manual = before
				c.svc.UpdateConfig(cfg)
				return ipc.Response{Error: fmt.Sprintf("the camera accepted the command but kept %s at %d. It may only change this while an app shows the picture", req.Arg, cur), Picture: c.pictureNow()}
			}
		}
		resp := c.save(cfg)
		resp.Picture = c.pictureNow()
		return resp
	case ipc.CmdStayUp:
		on, bad := needOn()
		if bad != nil {
			return *bad
		}
		c.svc.SetStayUp(on)
		return ipc.Response{OK: true}
	case ipc.CmdMode:
		return c.setMode(req.Arg)
	case ipc.CmdDashboard:
		if c.dash == nil {
			return ipc.Response{Error: "the dashboard is turned off or its port is in use"}
		}
		return ipc.Response{OK: true, URL: c.dash.URL()}
	case ipc.CmdAutomation:
		on, bad := needOn()
		if bad != nil {
			return *bad
		}
		cfg := c.svc.Config()
		cfg.Automation = on
		c.svc.UpdateConfig(cfg)
		return c.save(cfg)
	}
	return ipc.Response{Error: "unknown command"}
}

// applyHotkey registers the keyboard shortcut from the settings, or removes it.
func applyHotkey(text string) error {
	if text == "" {
		return darwin.SetHotkey(-1, 0)
	}
	k, err := hotkey.Parse(text)
	if err != nil {
		return err
	}
	return darwin.SetHotkey(k.Code, k.Mods)
}

// manualPosition chooses where Manual mode goes: a saved position, or none
// for the saved position. In Manual mode with the lens up it goes there now.
func (c *control) manualPosition(name string) ipc.Response {
	cfg := c.svc.Config()
	if name == "" || strings.EqualFold(name, "none") {
		cfg.ManualPosition = ""
	} else {
		found := ""
		for _, p := range cfg.Positions {
			if strings.EqualFold(p.Name, name) {
				found = p.Name
			}
		}
		if found == "" {
			return ipc.Response{Error: "there is no position called " + privacy.Sanitize(name)}
		}
		cfg.ManualPosition = found
	}
	if err := cfg.Validate(); err != nil {
		return ipc.Response{Error: privacy.Sanitize(err.Error())}
	}
	c.svc.UpdateConfig(cfg)
	resp := c.save(cfg)
	if resp.OK && !cfg.TrackingOnWake {
		if err := c.svc.MoveToSaved(); err != nil && !errors.Is(err, service.ErrLensNotUp) {
			return ipc.Response{Error: privacy.Sanitize(err.Error())}
		}
	}
	return resp
}

// position keeps, chooses or removes a named lens position.
func (c *control) position(cmd, name string) ipc.Response {
	if !config.ValidPositionName(name) {
		return ipc.Response{Error: "a position name is 1 to 24 letters, digits, spaces or hyphens"}
	}
	cfg := c.svc.Config()
	at := -1
	for i, p := range cfg.Positions {
		if strings.EqualFold(p.Name, name) {
			at = i
		}
	}
	list := append([]config.Position(nil), cfg.Positions...) // never change the slice the service holds
	switch cmd {
	case ipc.CmdPosSave:
		if st := c.svc.Status(); !st.Connected || st.Parked || st.Privacy {
			return ipc.Response{Error: privacy.Sanitize(service.ErrLensNotUp.Error())}
		}
		pos, err := c.svc.LensPosition()
		if err != nil {
			return ipc.Response{Error: privacy.Sanitize(err.Error())}
		}
		p := config.Position{Name: name, Pan: int(pos.Pan / service.ArcsecPerDegree), Tilt: int(pos.Tilt / service.ArcsecPerDegree)}
		switch {
		case at >= 0:
			list[at] = p
		case len(list) >= config.MaxPositions:
			return ipc.Response{Error: fmt.Sprintf("there are already %d positions. Remove one first.", config.MaxPositions)}
		default:
			list = append(list, p)
		}
		cfg.Positions, cfg.OperatingPan, cfg.OperatingTilt = list, p.Pan, p.Tilt
		if err := cfg.Validate(); err != nil {
			return ipc.Response{Error: "this position is outside the allowed range"}
		}
	case ipc.CmdPosGo:
		if at < 0 {
			return ipc.Response{Error: "there is no position called " + name}
		}
		cfg.OperatingPan, cfg.OperatingTilt = list[at].Pan, list[at].Tilt
	case ipc.CmdPosDelete:
		if at < 0 {
			return ipc.Response{Error: "there is no position called " + name}
		}
		if strings.EqualFold(cfg.ManualPosition, list[at].Name) {
			cfg.ManualPosition = "" // it falls back to the saved position
		}
		cfg.Positions = append(list[:at], list[at+1:]...)
	}
	c.svc.UpdateConfig(cfg)
	resp := c.save(cfg)
	// In Manual mode with the lens up the lens goes there now. In
	// Automatic it is where the lens starts; tracking then takes over.
	if cmd == ipc.CmdPosGo && resp.OK && !cfg.TrackingOnWake {
		if err := c.svc.MoveToPosition(list[at].Pan, list[at].Tilt); err != nil && !errors.Is(err, service.ErrLensNotUp) {
			return ipc.Response{Error: privacy.Sanitize(err.Error())}
		}
	}
	return resp
}

// Menu bar item tags.
const (
	menuStay      = 10
	menuDashboard = 20
	menuGesture   = 11
	menuAudio     = 30  // plus 0 noise-cancelling, 1 live, 2 original
	menuPosition  = 100 // plus the position's index
)

var menuAudioModes = [][2]string{{"noise-cancelling", "Noise cancelling"}, {"live", "Live"}, {"original", "Original"}}

var menuModes = []string{"auto", "manual", "down", "privacy", "off"}

// menu describes the menu bar icon for the state as it is now.
func (c *control) menu() (symbol, tip string, items []darwin.MenuItem) {
	st := c.status()
	names := map[string]string{"auto": "Automatic", "manual": "Manual", "down": "Lens down", "privacy": "Privacy", "off": "Off"}
	head := "Lens up"
	symbol = "web.camera.fill"
	switch {
	case !st.DeviceConnected:
		head, symbol = "Camera not connected", "web.camera"
	case st.Mode == "off":
		head, symbol = "Off: nothing is sent to the camera", "web.camera"
	case st.HardwarePrivacy:
		head, symbol = "Privacy: lens covered, microphone muted", "eye.slash"
	case st.Parked:
		head, symbol = "Lens down, microphone on", "web.camera"
	case st.Camera == "in-use" && st.Mode == "auto":
		head = "Camera in use, AI tracking on"
	case st.Camera == "in-use":
		head = "Camera in use"
	}
	items = append(items, darwin.MenuItem{Title: head, Disabled: true}, darwin.MenuItem{Separator: true})
	channel := st.DeviceConnected && st.ControlChannel == "ok"
	for i, m := range menuModes {
		can := m == "off" || (m == "down" && st.DeviceConnected) || channel
		items = append(items, darwin.MenuItem{Tag: i + 1, Title: names[m], Checked: st.Mode == m, Disabled: !can})
	}
	framing := st.Mode == "auto" || st.Mode == "manual"
	items = append(items, darwin.MenuItem{Separator: true},
		darwin.MenuItem{Tag: menuStay, Title: "Lens stays up", Checked: st.StayUp, Disabled: !framing || !st.DeviceConnected})
	if len(st.Positions) > 0 {
		items = append(items, darwin.MenuItem{Title: "Position", Submenu: true})
		for i, p := range st.Positions {
			items = append(items, darwin.MenuItem{Tag: menuPosition + i, Title: p.Name, Checked: p.Active})
		}
		items = append(items, darwin.MenuItem{EndMenu: true})
	}
	if st.Gesture != "" {
		items = append(items, darwin.MenuItem{Tag: menuGesture, Title: "Hand gestures", Checked: st.Gesture == "on", Disabled: st.HardwarePrivacy})
	}
	if st.AudioMode != "" {
		items = append(items, darwin.MenuItem{Title: "Microphone sound", Submenu: true})
		for i, m := range menuAudioModes {
			items = append(items, darwin.MenuItem{Tag: menuAudio + i, Title: m[1], Checked: st.AudioMode == m[0], Disabled: st.HardwarePrivacy})
		}
		items = append(items, darwin.MenuItem{EndMenu: true})
	}
	items = append(items, darwin.MenuItem{Separator: true}, darwin.MenuItem{Tag: menuDashboard, Title: "Open dashboard"})
	return symbol, "PIXY for macOS: " + head, items
}

// menuPicked carries out the menu item the user chose.
func (c *control) menuPicked(tag int, log *slog.Logger) {
	var resp ipc.Response
	switch {
	case tag >= 1 && tag <= len(menuModes):
		resp = c.handle(ipc.Request{Cmd: ipc.CmdMode, Arg: menuModes[tag-1]})
	case tag == menuStay:
		on := !c.svc.Status().StayUp
		resp = c.handle(ipc.Request{Cmd: ipc.CmdStayUp, On: &on})
	case tag == menuGesture:
		on := c.status().Gesture != "on"
		resp = c.handle(ipc.Request{Cmd: ipc.CmdGesture, On: &on})
	case tag >= menuAudio && tag < menuAudio+len(menuAudioModes):
		resp = c.handle(ipc.Request{Cmd: ipc.CmdAudio, Arg: menuAudioModes[tag-menuAudio][0]})
	case tag == menuDashboard:
		if c.dash == nil {
			return
		}
		if err := exec.Command("/usr/bin/open", c.dash.URL()).Run(); err != nil {
			log.Warn("could not open the dashboard", "error", err.Error())
		}
		return
	case tag >= menuPosition:
		if list := c.svc.Config().Positions; tag-menuPosition < len(list) {
			resp = c.handle(ipc.Request{Cmd: ipc.CmdPosGo, Arg: list[tag-menuPosition].Name})
		}
	}
	if resp.Error != "" {
		log.Warn("menu bar choice not carried out", "error", resp.Error)
	}
}

// keepMenu shows, updates or removes the menu bar icon as the state and the
// settings change.
func (c *control) keepMenu(ctx context.Context, log *slog.Logger) {
	var last string
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		if !c.svc.Config().MenuBar {
			if last != "off" {
				darwin.SetMenu("", "", nil, nil)
				last = "off"
			}
		} else {
			symbol, tip, items := c.menu()
			if sig := fmt.Sprint(symbol, tip, items); sig != last {
				darwin.SetMenu(symbol, tip, items, func(tag int) { c.menuPicked(tag, log) })
				last = sig
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// setHotkey stores a new keyboard shortcut after checking that nothing else
// on this Mac uses it. An empty text, or "none", removes the shortcut.
func (c *control) setHotkey(text string) ipc.Response {
	cfg := c.svc.Config()
	text = strings.TrimSpace(text)
	if text == "" || text == "none" {
		cfg.Hotkey = ""
	} else {
		k, err := hotkey.Parse(text)
		if err != nil {
			return ipc.Response{Error: err.Error()}
		}
		if k.String() != cfg.Hotkey {
			switch darwin.HotkeyTaken(k.Code, k.Mods) {
			case 1:
				return ipc.Response{Error: k.Symbols() + " is already a macOS shortcut. Try other keys."}
			case 2:
				return ipc.Response{Error: k.Symbols() + " is already used by another app. Try other keys."}
			}
		}
		cfg.Hotkey = k.String()
	}
	if err := c.SetConfig(cfg); err != nil {
		return ipc.Response{Error: err.Error()}
	}
	return ipc.Response{OK: true}
}

// hotkeyPressed switches "Lens stays up". It is the silent way to raise the
// lens before turning the camera on in a meeting.
func (c *control) hotkeyPressed(log *slog.Logger) {
	cfg, st := c.svc.Config(), c.svc.Status()
	if mode := modeOf(cfg, st); mode != "auto" && mode != "manual" {
		log.Info("keyboard shortcut ignored in this mode", "mode", mode)
		return
	}
	c.svc.SetStayUp(!st.StayUp)
	log.Info("keyboard shortcut pressed", "lens_stays_up", !st.StayUp)
}

// modeOf names the one mode that the settings and state add up to.
func modeOf(cfg config.Config, st service.Status) string {
	switch {
	case !cfg.Automation:
		return "off"
	case st.Privacy:
		return "privacy"
	case st.Down:
		return "down"
	case cfg.TrackingOnWake:
		return "auto"
	}
	return "manual"
}

// setMode moves to one of the five modes. Each mode sets every switch it
// depends on, so no leftover from the previous mode can contradict it.
func (c *control) setMode(mode string) ipc.Response {
	switch mode {
	case "auto", "manual", "down", "privacy", "off":
	default:
		return ipc.Response{Error: "mode needs auto, manual, down, privacy or off"}
	}
	fail := func(err error) ipc.Response { return ipc.Response{Error: privacy.Sanitize(err.Error())} }
	st := c.svc.Status()
	if mode != "off" && !st.Connected {
		return fail(darwin.ErrNotFound)
	}
	if cfg := c.svc.Config(); mode != "off" && !(cfg.Automation && cfg.SmartParking && cfg.AutoWake) {
		cfg.Automation, cfg.SmartParking, cfg.AutoWake = true, true, true
		c.svc.UpdateConfig(cfg)
	}
	switch mode {
	case "privacy":
		if err := c.svc.SetPrivacy(true); err != nil {
			return fail(err)
		}
		c.svc.SetLensDown(false)
	case "down":
		if st.Privacy {
			if err := c.svc.SetPrivacy(false); err != nil {
				return fail(err)
			}
		}
		c.svc.SetLensDown(true)
	case "auto", "manual":
		if st.Privacy {
			if err := c.svc.SetPrivacy(false); err != nil {
				return fail(err)
			}
		}
		c.svc.SetLensDown(false)
		var err error
		if mode == "auto" {
			err = c.svc.SetTracking(true)
		} else {
			err = c.svc.SetManual()
		}
		if err != nil {
			return fail(err)
		}
	case "off":
		if st.Privacy {
			if err := c.svc.SetPrivacy(false); err != nil {
				return fail(err)
			}
		}
		c.svc.SetLensDown(false)
		cfg := c.svc.Config()
		cfg.Automation = false
		c.svc.UpdateConfig(cfg)
	}
	return c.save(c.svc.Config())
}

// picture answers from a reading at most pictureKeep old.
func (c *control) picture() []ipc.PictureControl {
	c.picMu.Lock()
	defer c.picMu.Unlock()
	if c.pic != nil && time.Since(c.picAt) < pictureKeep {
		return append([]ipc.PictureControl(nil), c.pic...)
	}
	c.pic = c.readPicture()
	c.picAt = time.Now()
	return append([]ipc.PictureControl(nil), c.pic...)
}

// pictureNow reads the camera again, for the answer to a change.
func (c *control) pictureNow() []ipc.PictureControl {
	c.picMu.Lock()
	c.picAt = time.Time{}
	c.picMu.Unlock()
	return c.picture()
}

func (c *control) readPicture() []ipc.PictureControl {
	manual := c.svc.Config().Picture.Manual
	var out []ipc.PictureControl
	for _, r := range c.svc.PictureStatus() {
		o := manual.Of(picture.ID(r.Name))
		out = append(out, ipc.PictureControl{Name: r.Name, Current: r.Range.Cur, Min: r.Range.Min, Max: r.Range.Max,
			Default: r.Range.Def, Target: r.Target, Manual: o != nil && o.On})
	}
	return out
}

// keptPicture reports whether the camera still shows another value for a
// control a moment after it was set, and that value.
func (c *control) keptPicture(name string, want int32) (int32, bool) {
	var cur int32
	for try := 0; try < 3; try++ {
		time.Sleep(250 * time.Millisecond)
		for _, r := range c.svc.PictureStatus() {
			if r.Name == name {
				if cur = r.Range.Cur; cur == want {
					return cur, false
				}
			}
		}
	}
	return cur, true
}

func (c *control) save(cfg config.Config) ipc.Response {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	if err := config.Save(c.configPath, cfg); err != nil {
		return ipc.Response{Error: "applied, but the setting could not be saved: " + privacy.Sanitize(err.Error())}
	}
	return ipc.Response{OK: true}
}

// status answers from a reading at most statusKeep old. Callers that arrive
// together wait for one reading instead of each making their own.
func (c *control) status() *ipc.Status {
	c.snapMu.Lock()
	defer c.snapMu.Unlock()
	if c.snap == nil || time.Since(c.snapAt) >= statusKeep {
		c.snap = c.readStatus()
		c.snapAt = time.Now()
	}
	cp := *c.snap
	return &cp
}

func (c *control) readStatus() *ipc.Status {
	st := c.svc.Status()
	cfg := c.svc.Config()
	out := &ipc.Status{
		Version:            version,
		State:              st.State.String(),
		DeviceConnected:    st.Connected,
		Camera:             map[automation.Camera]string{automation.CameraInUse: "in-use", automation.CameraIdle: "idle"}[st.Camera],
		Parked:             st.Parked,
		HardwarePrivacy:    st.Privacy,
		ControlChannel:     "unavailable",
		Automation:         cfg.Automation,
		SmartParking:       cfg.SmartParking,
		Tracking:           cfg.TrackingOnWake,
		ParkTimeoutSeconds: cfg.ParkTimeoutSeconds,
		Brighter:           cfg.Picture.Brighter,
		StudioLight:        cfg.Picture.StudioLight,
		Soften:             cfg.Picture.Soften,
		TrackingPaused:     c.svc.PreviewPaused(),
		Vivid:              cfg.Picture.Vivid,
		LowLight:           cfg.Picture.LowLight,
		StayUp:             st.StayUp,
		LensHeld:           st.Hold && cfg.Automation,
		RaiseOnMic:         cfg.RaiseOnMic,
		KeepMicOn:          cfg.KeepMicOn,
		Mode:               modeOf(cfg, st),
	}
	if k, err := hotkey.Parse(cfg.Hotkey); err == nil {
		out.Hotkey = k.Symbols()
	}
	for _, p := range cfg.Positions {
		out.Positions = append(out.Positions, ipc.Position{Name: p.Name, Pan: p.Pan, Tilt: p.Tilt,
			Active: p.Pan == cfg.OperatingPan && p.Tilt == cfg.OperatingTilt, Manual: strings.EqualFold(p.Name, cfg.ManualPosition)})
	}
	out.ManualPosition = cfg.ManualPosition
	out.Away = c.svc.Away() && cfg.ParkOnLock
	out.Gesture, out.AudioMode = c.features()
	out.Extras = c.extraValues()
	if out.Camera == "" {
		out.Camera = "unknown"
	}
	if ok, pid := c.cam.c.Present(); ok {
		out.DeviceConnected = true
		out.USBID = fmt.Sprintf("328f:%04x", pid)
		out.Model = models[pid]
		out.MicPresent, out.MicInUse = c.cam.c.Mic()
		if pos, err := c.cam.Position(); err == nil {
			out.PositionKnown = true
			out.PanDegrees, out.TiltDegrees = int(pos.Pan/service.ArcsecPerDegree), int(pos.Tilt/service.ArcsecPerDegree)
		}
		switch _, err := c.cam.Mode(); {
		case err == nil:
			out.ControlChannel = "ok"
		case errors.Is(err, darwin.ErrBusy):
			out.ControlChannel = "busy"
		}
	}
	return out
}

// The macOS event loop, which delivers the keyboard shortcut, must own the
// process's first thread. The service itself runs beside it.
func init() { runtime.LockOSThread() }

func main() {
	go func() {
		run()
		os.Exit(0)
	}()
	darwin.RunMain()
}

func run() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	logPath := flag.String("log-file", "", "write the log to this file instead of standard error")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	var logTo io.Writer = os.Stderr
	if *logPath != "" {
		f, err := logfile.Open(*logPath, 1<<20) // 1 MB, plus one old file
		if err != nil {
			fmt.Fprintln(os.Stderr, "cannot open the log file:", privacy.Sanitize(err.Error()))
			os.Exit(1)
		}
		defer f.Close()
		logTo = f
	}
	// Every log line passes through the sanitiser.
	log := slog.New(privacy.NewHandler(slog.NewTextHandler(logTo, nil)))

	dir, err := config.Dir()
	if err != nil {
		log.Error("cannot use the data directory", "error", err)
		os.Exit(1)
	}
	listener, err := ipc.Listen(filepath.Join(dir, ipc.SocketName))
	if errors.Is(err, ipc.ErrAlreadyRunning) {
		log.Error("pixyd is already running; not starting a second copy")
		os.Exit(0) // not a failure: launchd must not keep retrying
	}
	if err != nil {
		log.Error("cannot open the control socket", "error", err)
		os.Exit(1)
	}

	configPath := filepath.Join(dir, "config.json")
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		log.Warn("settings file ignored, using defaults", "error", err)
	}
	statePath := filepath.Join(dir, "state.json")
	var st config.State
	if err := config.Load(statePath, &st); err != nil {
		log.Warn("state file ignored", "error", err)
		st = config.State{}
	}

	cam := &camera{}
	svc := service.New(cam, fileStore{statePath}, cfg, st, service.DefaultTiming, log)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ctl := &control{svc: svc, cam: cam, configPath: configPath}
	darwin.Events(func(kind darwin.EventKind) {
		switch kind {
		case darwin.DeviceArrived:
			// Give macOS time to attach the video and audio drivers.
			time.AfterFunc(2*time.Second, svc.Resync)
		case darwin.DeviceRemoved:
			svc.Post(automation.Event{Kind: automation.EvDisconnected})
		case darwin.CameraChanged:
			go svc.CameraChanged()
		case darwin.AudioChanged:
			go svc.MicChanged()
		case darwin.HotkeyPressed:
			go ctl.hotkeyPressed(log)
		case darwin.Away:
			go svc.SetAway(true)
		case darwin.Back:
			go svc.SetAway(false)
		case darwin.WillSleep:
			svc.Post(automation.Event{Kind: automation.EvSleep})
		case darwin.DidWake:
			// USB devices come back a moment after the system does.
			time.AfterFunc(3*time.Second, func() { svc.Post(automation.Event{Kind: automation.EvWake}) })
		}
	})

	svc.OnChange = ctl.record
	if cfg.Dashboard {
		dash, err := web.New(ctl, cfg.DashboardPort, filepath.Join(dir, "dashboard-sessions.json"))
		if err == nil {
			err = dash.Serve(ctx, log)
		}
		if err != nil {
			log.Warn("dashboard not started; the service runs without it", "error", err)
		} else {
			ctl.dash = dash
			log.Info("dashboard listening", "address", dash.Addr())
		}
	}
	go ipc.Serve(ctx, listener, ctl.handle, log)

	// Microphone guard: a read every 15 s, a write only when the camera has
	// muted its microphone by itself.
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				svc.GuardMic()
			}
		}
	}()

	// Gestures on the camera can switch tracking on or off. Follow them, so
	// the tool shows the real mode and Manual goes to its position.
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				changed, tracking := svc.SyncFromCamera()
				if !changed {
					continue
				}
				ctl.save(svc.Config())
				if !tracking {
					if err := svc.MoveToSaved(); err != nil && !errors.Is(err, service.ErrLensNotUp) {
						log.Warn("could not move to the Manual position", "error", err.Error())
					}
				}
			}
		}
	}()

	go func() {
		if err := applyHotkey(cfg.Hotkey); err != nil {
			log.Warn("the keyboard shortcut could not be registered", "error", err.Error())
		}
	}()

	go ctl.keepMenu(ctx, log)

	log.Info("pixyd started", "version", version)
	go svc.Resync()
	svc.Run(ctx)
	os.Remove(filepath.Join(dir, ipc.SocketName))
	log.Info("pixyd stopped")
}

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

func (c *control) handle(req ipc.Request) ipc.Response {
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
		switch {
		case req.Arg == "all" && req.Value == nil:
			cfg.Picture.Manual = picture.Manual{}
		case picture.ID(req.Arg) == 0:
			return ipc.Response{Error: "picture-set needs brightness, contrast, saturation, sharpness or backlight"}
		case req.Value == nil:
			*cfg.Picture.Manual.Of(picture.ID(req.Arg)) = picture.Override{}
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
			*cfg.Picture.Manual.Of(id) = picture.Override{On: true, Value: int32(*req.Value)}
		}
		c.svc.UpdateConfig(cfg)
		resp := c.save(cfg)
		resp.Picture = c.picture()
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

func (c *control) picture() []ipc.PictureControl {
	manual := c.svc.Config().Picture.Manual
	var out []ipc.PictureControl
	for _, r := range c.svc.PictureStatus() {
		o := manual.Of(picture.ID(r.Name))
		out = append(out, ipc.PictureControl{Name: r.Name, Current: r.Range.Cur, Min: r.Range.Min, Max: r.Range.Max,
			Default: r.Range.Def, Target: r.Target, Manual: o != nil && o.On})
	}
	return out
}

func (c *control) save(cfg config.Config) ipc.Response {
	c.saveMu.Lock()
	defer c.saveMu.Unlock()
	if err := config.Save(c.configPath, cfg); err != nil {
		return ipc.Response{Error: "applied, but the setting could not be saved: " + privacy.Sanitize(err.Error())}
	}
	return ipc.Response{OK: true}
}

func (c *control) status() *ipc.Status {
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

	go func() {
		if err := applyHotkey(cfg.Hotkey); err != nil {
			log.Warn("the keyboard shortcut could not be registered", "error", err.Error())
		}
	}()

	log.Info("pixyd started", "version", version)
	go svc.Resync()
	svc.Run(ctx)
	os.Remove(filepath.Join(dir, ipc.SocketName))
	log.Info("pixyd stopped")
}

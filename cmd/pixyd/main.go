//go:build darwin

// pixyd is the background service of PIXY for macOS. It parks the webcam
// lens when no app uses the camera and raises it when one does.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/geekymahar/emeet-pixy-macos/internal/automation"
	"github.com/geekymahar/emeet-pixy-macos/internal/config"
	"github.com/geekymahar/emeet-pixy-macos/internal/ipc"
	"github.com/geekymahar/emeet-pixy-macos/internal/platform/darwin"
	"github.com/geekymahar/emeet-pixy-macos/internal/privacy"
	"github.com/geekymahar/emeet-pixy-macos/internal/service"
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
}

func (c *control) handle(req ipc.Request) ipc.Response {
	needOn := func() (bool, *ipc.Response) {
		if req.On == nil {
			return false, &ipc.Response{Error: "this command needs on or off"}
		}
		return *req.On, nil
	}
	fail := func(err error) ipc.Response { return ipc.Response{Error: privacy.Sanitize(err.Error())} }

	switch req.Cmd {
	case ipc.CmdStatus:
		return ipc.Response{OK: true, Status: c.status()}
	case ipc.CmdPark:
		if !c.svc.Status().Connected {
			return fail(darwin.ErrNotFound)
		}
		if c.svc.Status().Privacy {
			return ipc.Response{Error: "hardware Privacy Mode is on; turn it off first (pixyctl privacy off)"}
		}
		c.svc.Post(automation.Event{Kind: automation.EvManualPark})
		return ipc.Response{OK: true}
	case ipc.CmdWake:
		if !c.svc.Status().Connected {
			return fail(darwin.ErrNotFound)
		}
		if c.svc.Status().Privacy {
			return ipc.Response{Error: "hardware Privacy Mode is on; wake does not override it (use pixyctl privacy off)"}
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
	}
	if out.Camera == "" {
		out.Camera = "unknown"
	}
	if ok, pid := c.cam.c.Present(); ok {
		out.DeviceConnected = true
		out.USBID = fmt.Sprintf("328f:%04x", pid)
		out.Model = models[pid]
		out.MicPresent, out.MicInUse = c.cam.c.Mic()
		switch _, err := c.cam.Mode(); {
		case err == nil:
			out.ControlChannel = "ok"
		case errors.Is(err, darwin.ErrBusy):
			out.ControlChannel = "busy"
		}
	}
	return out
}

func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	// Every log line passes through the sanitiser.
	log := slog.New(privacy.NewHandler(slog.NewTextHandler(os.Stderr, nil)))

	dir, err := config.Dir()
	if err != nil {
		log.Error("cannot use the data directory", "error", err)
		os.Exit(1)
	}
	listener, err := ipc.Listen(filepath.Join(dir, ipc.SocketName))
	if errors.Is(err, ipc.ErrAlreadyRunning) {
		log.Error("pixyd is already running; not starting a second copy")
		os.Exit(1)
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

	darwin.Events(func(kind darwin.EventKind) {
		switch kind {
		case darwin.DeviceArrived:
			// Give macOS time to attach the video and audio drivers.
			time.AfterFunc(2*time.Second, svc.Resync)
		case darwin.DeviceRemoved:
			svc.Post(automation.Event{Kind: automation.EvDisconnected})
		case darwin.CameraChanged:
			go svc.CameraChanged()
		case darwin.WillSleep:
			svc.Post(automation.Event{Kind: automation.EvSleep})
		case darwin.DidWake:
			// USB devices come back a moment after the system does.
			time.AfterFunc(3*time.Second, func() { svc.Post(automation.Event{Kind: automation.EvWake}) })
		}
	})

	ctl := &control{svc: svc, cam: cam, configPath: configPath}
	go ipc.Serve(ctx, listener, ctl.handle, log)

	log.Info("pixyd started", "version", version)
	go svc.Resync()
	svc.Run(ctx)
	os.Remove(filepath.Join(dir, ipc.SocketName))
	log.Info("pixyd stopped")
}

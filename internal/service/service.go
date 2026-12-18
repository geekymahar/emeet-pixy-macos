// Package service connects the state machine to the hardware. It runs the
// actions the machine asks for, one at a time, and feeds results back as events.
package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/geekymahar/emeet-pixy-macos/internal/automation"
	"github.com/geekymahar/emeet-pixy-macos/internal/config"
	"github.com/geekymahar/emeet-pixy-macos/internal/picture"
)

// ArcsecPerDegree converts degrees to the gimbal's unit.
const ArcsecPerDegree = 3600

// ParkZoneTilt is the tilt at or below which the lens is covered. Upstream
// measured -85 degrees; the lens position at -90 was confirmed by eye here.
const ParkZoneTilt = -85 * ArcsecPerDegree

// Camera modes on the wire.
const (
	ModeIdle     uint8 = 0
	ModeTracking uint8 = 1
	ModePrivacy  uint8 = 2
)

// Position is pan and tilt in arc-seconds.
type Position struct{ Pan, Tilt int32 }

// Hardware is everything the service needs from the camera.
type Hardware interface {
	Present() bool
	Position() (Position, error)
	Move(Position) error
	Mode() (uint8, error)
	SetMode(uint8) error
	CameraInUse() (inUse, known bool)
	Picture(control int) (picture.Range, error)
	SetPicture(control int, value int32) error
}

// Timing can be shortened in tests.
type Timing struct {
	ParkSettle time.Duration // wait after a park before reporting it done
	WakeSettle time.Duration // wait after a wake
	// ModeQuiet is how long after a move into or out of the parked zone no
	// mode may be written. A write in that window once stopped the video
	// stream (docs/hardware/verification.md, test 16).
	ModeQuiet time.Duration
	// PreviewHold is how long tracking stays paused after the last lens
	// preview if the settings are never saved. Zero means no time limit.
	PreviewHold time.Duration
}

// DefaultTiming is used in production.
var DefaultTiming = Timing{ParkSettle: 2500 * time.Millisecond, WakeSettle: 1500 * time.Millisecond, ModeQuiet: 8 * time.Second, PreviewHold: 2 * time.Minute}

// Store persists state between runs.
type Store interface {
	SaveState(config.State) error
}

// Service owns the machine. All machine access happens on the Run goroutine.
type Service struct {
	// OnChange, if set before Run, is called after every state change.
	OnChange func(from, to automation.State)

	hw     Hardware
	store  Store
	log    *slog.Logger
	timing Timing
	events chan automation.Event
	wg     sync.WaitGroup

	mu       sync.Mutex // guards the fields below
	machine  *automation.Machine
	cfg      config.Config
	state    config.State
	lastZone time.Time // last move into or out of the parked zone
	closed   bool
	// trackingPending: the tracking preference changed while the lens was
	// parked or in Privacy Mode. It is written after the next wake.
	trackingPending bool
	// previewPaused: tracking was switched off so that a lens preview from
	// the settings page is not undone by the camera. EndPreview restores it.
	previewPaused bool
	previewTimer  *time.Timer
}

// New builds a service. Call Run to start it.
func New(hw Hardware, store Store, cfg config.Config, st config.State, timing Timing, log *slog.Logger) *Service {
	return &Service{
		hw: hw, store: store, log: log, timing: timing,
		events:  make(chan automation.Event, 64),
		machine: automation.New(cfg.Settings()),
		cfg:     cfg, state: st,
	}
}

// Post queues an event. It never blocks for long and is safe from any goroutine.
func (s *Service) Post(ev automation.Event) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return
	}
	select {
	case s.events <- ev:
	default:
		s.log.Warn("event queue full, event dropped", "kind", int(ev.Kind))
	}
}

// Status is a snapshot for the CLI and dashboard.
type Status struct {
	Connected bool
	State     automation.State
	Camera    automation.Camera
	Parked    bool
	Privacy   bool
}

// Status returns the current snapshot.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{Connected: s.machine.Connected(), State: s.machine.State(), Camera: s.machine.Camera(), Parked: s.machine.Parked(), Privacy: s.machine.Privacy()}
}

// Run processes events until ctx ends, then waits for running commands.
func (s *Service) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			s.closed = true
			s.mu.Unlock()
			s.wg.Wait()
			return
		case ev := <-s.events:
			s.handle(ev)
		}
	}
}

func (s *Service) handle(ev automation.Event) {
	s.mu.Lock()
	before := s.machine.State()
	actions := s.machine.Handle(ev)
	after := s.machine.State()
	s.mu.Unlock()
	if before != after {
		s.log.Info("state changed", "from", before.String(), "to", after.String())
		if s.OnChange != nil {
			s.OnChange(before, after)
		}
	}
	for _, a := range actions {
		a := a
		switch a.Kind {
		case automation.ActStartTimer:
			time.AfterFunc(a.Delay, func() {
				s.Post(automation.Event{Kind: automation.EvTimer, Timer: a.Timer, Gen: a.Gen})
			})
		case automation.ActPark:
			s.spawn(func() { s.finish(a.Gen, s.park()) })
		case automation.ActWake:
			s.spawn(func() { s.finish(a.Gen, s.wake()) })
		case automation.ActSetPrivacy:
			s.spawn(func() { s.setPrivacy(a.On) })
		case automation.ActResync:
			s.spawn(s.Resync)
		}
	}
}

func (s *Service) spawn(f func()) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		f()
	}()
}

func (s *Service) finish(gen uint64, err error) {
	if err != nil {
		s.log.Warn("gimbal command failed", "error", err.Error())
	}
	s.Post(automation.Event{Kind: automation.EvCommandDone, Gen: gen, Err: err})
}

// park remembers where the lens was and tilts it down.
func (s *Service) park() error {
	pos, err := s.hw.Position()
	if err != nil {
		return err
	}
	s.mu.Lock()
	cfg := s.cfg
	if pos.Tilt > ParkZoneTilt { // do not overwrite a good position with a parked one
		s.state.HasSavedPosition = true
		s.state.SavedPan, s.state.SavedTilt = pos.Pan, pos.Tilt
	}
	st := s.state
	s.mu.Unlock()
	s.persist(st)

	if err := s.hw.Move(Position{Pan: pos.Pan, Tilt: int32(cfg.ParkTiltDegrees) * ArcsecPerDegree}); err != nil {
		return err
	}
	s.markZoneMove()
	time.Sleep(s.timing.ParkSettle)
	s.spawn(s.keepMicLive)
	return nil
}

// keepMicLive takes the firmware out of the privacy mode it enters by
// itself when the lens is parked. In that mode the camera mutes its
// microphone (docs/hardware/verification.md, tests 65 to 67), which Smart
// Parking must not do. An idle write releases it and the lens stays down.
//
// It does nothing when the user asked for Privacy Mode, and nothing while
// an app is streaming: the firmware leaves privacy by itself on stream
// start, and a write in mid-stream can stop the video (test 62).
func (s *Service) keepMicLive() {
	// The firmware enters privacy a moment after the lens arrives, and may
	// ignore a write sent too early, so watch for a while instead of
	// writing once.
	step := s.timing.ParkSettle / 2
	for waited := time.Duration(0); waited < 2*s.timing.ModeQuiet; waited += step {
		s.mu.Lock()
		held := s.machine.Privacy()
		s.mu.Unlock()
		if held {
			return
		}
		if inUse, known := s.hw.CameraInUse(); known && inUse {
			return
		}
		mode, err := s.hw.Mode()
		if err != nil {
			return
		}
		if mode == ModePrivacy {
			if err := s.hw.SetMode(ModeIdle); err != nil {
				s.log.Warn("could not release the firmware's privacy mode; the microphone may be muted", "error", err.Error())
				return
			}
			s.log.Info("released the firmware's own privacy mode so the microphone stays live")
		}
		time.Sleep(step)
	}
}

// wake returns the lens to the remembered or configured position. It writes
// no mode: the firmware resumes the last mode when the stream starts.
func (s *Service) wake() error {
	s.mu.Lock()
	target := Position{Pan: int32(s.cfg.OperatingPan) * ArcsecPerDegree, Tilt: int32(s.cfg.OperatingTilt) * ArcsecPerDegree}
	if s.cfg.RestorePosition && s.state.HasSavedPosition && s.state.SavedTilt > ParkZoneTilt {
		target = Position{Pan: s.state.SavedPan, Tilt: s.state.SavedTilt}
	}
	s.mu.Unlock()
	if err := s.hw.Move(target); err != nil {
		return err
	}
	s.markZoneMove()
	time.Sleep(s.timing.WakeSettle)
	s.mu.Lock()
	pending := s.trackingPending
	s.trackingPending = false
	s.mu.Unlock()
	s.spawn(func() { s.applyTracking(pending) })
	return nil
}

// applyTracking makes the camera's mode match the framing preference:
// tracking for automatic framing, idle for manual. It waits until mode
// writes are safe.
//
// With force it always writes. Without, it writes only when an app is
// using the camera and the camera reports the other mode; that is the only
// time the reading is trustworthy (see docs/hardware/verification.md,
// tests 27 and 30).
func (s *Service) applyTracking(force bool) {
	s.waitModeQuiet()
	s.mu.Lock()
	mode := ModeIdle
	if s.cfg.TrackingOnWake {
		mode = ModeTracking
	}
	skip := s.machine.Privacy() || s.machine.Parked() // never leave Privacy Mode as a side effect
	s.mu.Unlock()
	if skip {
		return
	}
	if !force {
		if inUse, known := s.hw.CameraInUse(); !known || !inUse {
			return
		}
		cur, err := s.hw.Mode()
		if err != nil || cur == mode || (cur != ModeIdle && cur != ModeTracking) {
			return
		}
	}
	if err := s.hw.SetMode(mode); err != nil {
		s.log.Warn("could not change tracking", "error", err.Error())
		return
	}
	s.log.Info("framing mode written", "tracking", mode == ModeTracking, "on_request", force)
}

// PictureReading is one picture control with the value the current look asks for.
type PictureReading struct {
	Name   string
	Range  picture.Range
	Target int32
}

// PictureStatus reads every picture control the camera has.
func (s *Service) PictureStatus() []PictureReading {
	s.mu.Lock()
	look := s.cfg.Picture
	s.mu.Unlock()
	var out []PictureReading
	for _, c := range picture.Controls {
		r, err := s.hw.Picture(c.ID)
		if err != nil {
			continue
		}
		out = append(out, PictureReading{Name: c.Name, Range: r, Target: picture.Target(c.ID, r, look)})
	}
	return out
}

// ApplyPicture writes the picture controls that differ from what the look
// asks for. A control the camera lacks is skipped.
func (s *Service) ApplyPicture() error {
	s.mu.Lock()
	look := s.cfg.Picture
	s.mu.Unlock()
	var first error
	for _, c := range picture.Controls {
		r, err := s.hw.Picture(c.ID)
		if err != nil {
			continue
		}
		if t := picture.Target(c.ID, r, look); t != r.Cur {
			if err := s.hw.SetPicture(c.ID, t); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

// NudgeStep is how far one press of a direction button moves the lens.
const NudgeStep = 5 * ArcsecPerDegree

// ErrLensNotUp is returned when the lens cannot be positioned right now.
var ErrLensNotUp = errors.New("the lens is parked or in Hardware Privacy Mode")

// Nudge moves the lens by a number of steps, or to the centre when both
// are zero. It stays inside the configured limits and out of the parked zone.
func (s *Service) Nudge(panSteps, tiltSteps int) error {
	s.mu.Lock()
	blocked := !s.machine.Connected() || s.machine.Parked() || s.machine.Privacy()
	s.mu.Unlock()
	if blocked {
		return ErrLensNotUp
	}
	pos, err := s.hw.Position()
	if err != nil {
		return err
	}
	target := Position{}
	if panSteps != 0 || tiltSteps != 0 {
		target = Position{Pan: pos.Pan + int32(panSteps)*NudgeStep, Tilt: pos.Tilt + int32(tiltSteps)*NudgeStep}
	}
	target.Pan = min(max(target.Pan, -config.PanLimit*ArcsecPerDegree), config.PanLimit*ArcsecPerDegree)
	target.Tilt = min(max(target.Tilt, config.OperatingTiltMin*ArcsecPerDegree), config.OperatingTiltMax*ArcsecPerDegree)
	if target == pos {
		return nil
	}
	return s.hw.Move(target)
}

// ErrOutOfRange is returned for a lens position outside the allowed limits.
var ErrOutOfRange = errors.New("that position is outside the allowed range")

// MoveTo points the lens at a position given in whole degrees. Unlike the
// gimbal's own clamp it refuses a value outside the operating limits, so a
// preview can never reach the parked zone.
func (s *Service) MoveTo(panDeg, tiltDeg int) error {
	if panDeg < -config.PanLimit || panDeg > config.PanLimit || tiltDeg < config.OperatingTiltMin || tiltDeg > config.OperatingTiltMax {
		return ErrOutOfRange
	}
	s.mu.Lock()
	blocked := !s.machine.Connected() || s.machine.Parked() || s.machine.Privacy()
	s.mu.Unlock()
	if blocked {
		return ErrLensNotUp
	}
	s.pauseTrackingForPreview()
	return s.hw.Move(Position{Pan: int32(panDeg) * ArcsecPerDegree, Tilt: int32(tiltDeg) * ArcsecPerDegree})
}

// pauseTrackingForPreview switches the camera's tracking off while the user
// tries lens positions, because tracking would move the lens straight back.
// It only acts when tracking is really running: the preference is on, an app
// is streaming and the camera reports tracking.
func (s *Service) pauseTrackingForPreview() {
	s.mu.Lock()
	want, paused := s.cfg.TrackingOnWake, s.previewPaused
	s.mu.Unlock()
	if want && !paused {
		if inUse, known := s.hw.CameraInUse(); known && inUse {
			if mode, err := s.hw.Mode(); err == nil && mode == ModeTracking {
				if err := s.hw.SetMode(ModeIdle); err != nil {
					s.log.Warn("could not pause tracking for the preview", "error", err.Error())
				} else {
					s.log.Info("tracking paused for a lens preview")
					paused = true
				}
			}
		}
	}
	if !paused {
		return
	}
	s.mu.Lock()
	s.previewPaused = true
	if s.previewTimer != nil {
		s.previewTimer.Stop()
	}
	if s.timing.PreviewHold > 0 {
		s.previewTimer = time.AfterFunc(s.timing.PreviewHold, s.EndPreview)
	}
	s.mu.Unlock()
}

// PreviewPaused reports whether tracking is paused for a lens preview.
func (s *Service) PreviewPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.previewPaused
}

// EndPreview puts tracking back if a preview paused it. It runs when the
// settings are saved and when the time limit passes.
func (s *Service) EndPreview() {
	s.mu.Lock()
	was := s.previewPaused
	s.previewPaused = false
	if s.previewTimer != nil {
		s.previewTimer.Stop()
		s.previewTimer = nil
	}
	s.mu.Unlock()
	if was {
		s.applyTracking(false) // writes tracking only if it is still wanted and an app is streaming
	}
}

// LensPosition reads where the lens points now.
func (s *Service) LensPosition() (Position, error) { return s.hw.Position() }

// SetTracking stores the tracking preference and applies it now, or after
// the next wake if the lens is parked. The caller persists the setting.
// It fails when the control channel is not usable.
func (s *Service) SetTracking(on bool) error {
	if _, err := s.hw.Mode(); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg.TrackingOnWake = on
	later := s.machine.Parked() || s.machine.Privacy()
	if later {
		s.trackingPending = true
	}
	s.mu.Unlock()
	if !later {
		s.spawn(func() { s.applyTracking(true) })
	}
	return nil
}

// SetPrivacy asks for hardware Privacy Mode on or off. It fails up front
// when the control channel is not usable, so the user is not told the lens
// is private when the camera never got the command.
func (s *Service) SetPrivacy(on bool) error {
	if _, err := s.hw.Mode(); err != nil {
		return err
	}
	kind := automation.EvPrivacyOff
	if on {
		kind = automation.EvPrivacyOn
	}
	s.Post(automation.Event{Kind: kind})
	return nil
}

// Config returns the settings in use.
func (s *Service) Config() config.Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

func (s *Service) markZoneMove() {
	s.mu.Lock()
	s.lastZone = time.Now()
	s.mu.Unlock()
}

// waitModeQuiet blocks until mode writes are safe again.
func (s *Service) waitModeQuiet() {
	s.mu.Lock()
	wait := s.timing.ModeQuiet - time.Since(s.lastZone)
	s.mu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
	}
}

// setPrivacy turns the firmware's Privacy Mode on or off and remembers the
// choice, so it survives a replug or restart.
//
// Leaving Privacy Mode needs an idle write: the firmware ignores a tracking
// write while it is in privacy (upstream finding, seen here too). Tracking,
// if preferred, is written afterwards once the quiet period has passed.
func (s *Service) setPrivacy(on bool) {
	s.mu.Lock()
	s.state.PrivacyHeld = on
	st := s.state
	tracking := s.cfg.TrackingOnWake
	s.mu.Unlock()
	s.persist(st)
	s.waitModeQuiet()
	mode := ModeIdle
	if on {
		mode = ModePrivacy
	}
	before, _ := s.hw.Mode()
	if err := s.hw.SetMode(mode); err != nil {
		s.log.Warn("could not change privacy mode", "on", on, "error", err.Error())
		return
	}
	s.log.Info("privacy mode written", "on", on, "mode_before", int(before))
	if !on && tracking {
		s.markZoneMove() // start a quiet period before the tracking write
		s.spawn(func() { s.applyTracking(true) })
	}
}

func (s *Service) persist(st config.State) {
	if s.store == nil {
		return
	}
	if err := s.store.SaveState(st); err != nil {
		s.log.Warn("could not save state", "error", err.Error())
	}
}

// Resync reads the device and tells the machine what is true now. It is
// called at start, after a replug and after system wake.
func (s *Service) Resync() {
	if !s.hw.Present() {
		s.Post(automation.Event{Kind: automation.EvDisconnected})
		return
	}
	pos, err := s.hw.Position()
	if err != nil {
		s.log.Warn("camera present but position unreadable", "error", err.Error())
		s.Post(automation.Event{Kind: automation.EvDisconnected})
		return
	}
	parked := pos.Tilt <= ParkZoneTilt

	s.mu.Lock()
	held := s.state.PrivacyHeld
	s.mu.Unlock()
	mode, merr := s.hw.Mode()
	switch {
	case merr != nil:
		// Usually EMEET STUDIO holding the control channel. Parking still works.
		s.log.Warn("camera mode unreadable; tracking and privacy controls unavailable", "error", merr.Error())
	case held && mode != ModePrivacy:
		// The camera lost Privacy Mode (power cycle, or an app started the
		// camera while the service was not running). Put it back: the user asked for it.
		s.waitModeQuiet()
		if err := s.hw.SetMode(ModePrivacy); err != nil {
			s.log.Warn("could not restore privacy mode", "error", err.Error())
		}
	case !held && mode == ModePrivacy:
		s.spawn(s.keepMicLive)
	}
	// A privacy reading that the user did not ask for is not treated as a
	// choice: the firmware reports privacy by itself while parked, and keeps
	// reporting it after the lens is raised until an app starts the camera.

	if err := s.ApplyPicture(); err != nil {
		s.log.Warn("could not apply picture settings", "error", err.Error())
	}
	s.Post(automation.Event{Kind: automation.EvConnected, Camera: s.cameraState(), Parked: parked, Privacy: held})
}

// CameraChanged re-reads camera activity after a macOS notification.
func (s *Service) CameraChanged() {
	cam := s.cameraState()
	s.Post(automation.Event{Kind: automation.EvCamera, Camera: cam})
	if cam == automation.CameraInUse {
		// An app just started the camera: make sure it frames and looks as chosen.
		s.spawn(func() {
			if err := s.ApplyPicture(); err != nil {
				s.log.Warn("could not apply picture settings", "error", err.Error())
			}
			s.applyTracking(false)
		})
	}
}

func (s *Service) cameraState() automation.Camera {
	inUse, known := s.hw.CameraInUse()
	switch {
	case !known:
		return automation.CameraUnknown
	case inUse:
		return automation.CameraInUse
	default:
		return automation.CameraIdle
	}
}

// UpdateConfig applies new settings. The caller validates and stores them.
func (s *Service) UpdateConfig(cfg config.Config) {
	s.mu.Lock()
	lookChanged := s.cfg.Picture != cfg.Picture
	s.cfg = cfg
	s.mu.Unlock()
	if lookChanged {
		if err := s.ApplyPicture(); err != nil {
			s.log.Warn("could not apply picture settings", "error", err.Error())
		}
	}
	s.EndPreview()
	s.Post(automation.Event{Kind: automation.EvSettings, Settings: cfg.Settings()})
}

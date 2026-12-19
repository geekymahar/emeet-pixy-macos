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

// ParkZoneTilt is the tilt at or below which the lens counts as parked. It
// lies between the lowest operating tilt (-60) and the parked range (-65 and
// below).
const ParkZoneTilt = -65 * ArcsecPerDegree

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
	MicInUse() bool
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
	away bool // the Mac is locked or its screen sleeps; guarded by mu
	// OnChange, if set before Run, is called after every state change.
	OnChange func(from, to automation.State)

	hw     Hardware
	store  Store
	log    *slog.Logger
	timing Timing
	events chan automation.Event
	wg     sync.WaitGroup

	// modeMu makes "read the pause and the camera's mode, then write a
	// mode" one step, so a pause and the start-of-stream check cannot
	// interleave and undo each other.
	modeMu   sync.Mutex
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
	// syncSeen counts readings in a row where the camera framed differently
	// from the wish (a hand gesture changed it on the camera).
	syncSeen int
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
	Hold      bool // lens kept up without a camera session
	StayUp    bool // the user asked for that
	Down      bool // the Lens down mode is on
}

// Status returns the current snapshot.
func (s *Service) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{Connected: s.machine.Connected(), State: s.machine.State(), Camera: s.machine.Camera(), Parked: s.machine.Parked(), Privacy: s.machine.Privacy(), Hold: s.machine.Hold(), StayUp: s.state.StayUp, Down: s.state.LensDown}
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
	if !s.guardsMic() {
		return
	}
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

// wake raises the lens to the startup position the user saved. It writes
// no mode: the firmware resumes the last mode when the stream starts.
//
// It does not return to "where the lens was before parking": after a
// tracked stream the camera reports a position that is not where the lens
// was (docs/hardware/verification.md, test 71), which sent the lens to 0, 0.
func (s *Service) wake() error {
	s.mu.Lock()
	hp, ht := s.cfg.Home()
	target := Position{Pan: int32(hp) * ArcsecPerDegree, Tilt: int32(ht) * ArcsecPerDegree}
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
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	s.mu.Lock()
	mode := ModeIdle
	if s.cfg.TrackingOnWake {
		mode = ModeTracking
	}
	skip := s.machine.Privacy() || s.machine.Parked() // never leave Privacy Mode as a side effect
	skip = skip || !s.cfg.Automation                  // switched off: send nothing
	paused := s.previewPaused
	down := s.state.LensDown && s.cfg.Automation && !s.machine.Privacy()
	parkTilt := int32(s.cfg.ParkTiltDegrees) * ArcsecPerDegree
	s.mu.Unlock()
	if down {
		s.keepDown(parkTilt)
		return
	}
	if skip {
		return
	}
	if force {
		s.dropPreview() // the user chose a framing mode: that ends a pause
	} else {
		if paused {
			return // the lens is being positioned by hand; EndPreview restores tracking
		}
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

// keepDown is the Lens down mode's answer to a stream that starts. The
// camera resumes the mode of its last stream, and if that was tracking it
// raises the lens to look for a face (docs/hardware/verification.md, test
// 95). Tracking is switched off and the lens is sent down again.
func (s *Service) keepDown(parkTilt int32) {
	if inUse, known := s.hw.CameraInUse(); !known || !inUse {
		return
	}
	if cur, err := s.hw.Mode(); err != nil || cur != ModeTracking {
		return
	}
	if err := s.hw.SetMode(ModeIdle); err != nil {
		s.log.Warn("could not stop tracking in lens down mode", "error", err.Error())
		return
	}
	pos, err := s.hw.Position()
	if err == nil {
		err = s.hw.Move(Position{Pan: pos.Pan, Tilt: parkTilt})
	}
	if err != nil {
		s.log.Warn("could not lower the lens again", "error", err.Error())
		return
	}
	s.log.Info("an app started the camera in lens down mode; tracking stopped and the lens sent down again")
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
	look, on := s.cfg.Picture, s.cfg.Automation
	s.mu.Unlock()
	if !on {
		return nil // switched off: the camera keeps whatever it has
	}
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

// ResetPicture writes one control back to the default the camera reports.
func (s *Service) ResetPicture(control int) error {
	s.mu.Lock()
	on := s.cfg.Automation
	s.mu.Unlock()
	if !on {
		return nil
	}
	r, err := s.hw.Picture(control)
	if err != nil || r.Cur == r.Def || r.Min > r.Max {
		return err
	}
	return s.hw.SetPicture(control, r.Def)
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
	s.pauseTrackingForPreview()
	if target == pos {
		return nil
	}
	return s.hw.Move(target)
}

// pauseTrackingForPreview switches the camera's tracking off while the user
// positions the lens by hand, because tracking would move it straight back.
// It only acts when tracking is really running: the preference is on, an app
// is streaming and the camera reports tracking.
func (s *Service) pauseTrackingForPreview() {
	s.modeMu.Lock()
	defer s.modeMu.Unlock()
	s.mu.Lock()
	want, paused := s.cfg.TrackingOnWake, s.previewPaused
	s.mu.Unlock()
	if !want {
		return
	}
	if inUse, known := s.hw.CameraInUse(); !known || !inUse {
		return // nothing tracks while no app streams
	}
	if mode, err := s.hw.Mode(); err != nil {
		return
	} else if mode == ModeTracking {
		// Also the case when a pause is on record but the camera tracks
		// again: write idle again rather than trust the record.
		if err := s.hw.SetMode(ModeIdle); err != nil {
			s.log.Warn("could not pause tracking for the lens", "error", err.Error())
			return
		}
		s.log.Info("tracking paused while the lens is positioned")
	} else if !paused {
		return // tracking is not running, so there is nothing to pause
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

// dropPreview forgets a pause without writing to the camera. It runs when
// the stream ends: the next stream starts with the chosen framing anyway.
func (s *Service) dropPreview() {
	s.mu.Lock()
	s.previewPaused = false
	if s.previewTimer != nil {
		s.previewTimer.Stop()
		s.previewTimer = nil
	}
	s.mu.Unlock()
}

// PreviewPaused reports whether tracking is paused for a lens preview.
func (s *Service) PreviewPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.previewPaused
}

// EndPreview puts tracking back if positioning paused it. It runs when the
// position or the settings are saved and when the time limit passes.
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

// SetManual is the Manual mode: tracking off and the lens at the saved
// position. A parked lens goes there when it next rises.
func (s *Service) SetManual() error {
	if _, err := s.hw.Mode(); err != nil {
		return err
	}
	s.mu.Lock()
	s.cfg.TrackingOnWake = false
	later := s.machine.Parked() || s.machine.Privacy()
	if later {
		s.trackingPending = true
	}
	hp, ht := s.cfg.Home()
	target := Position{Pan: int32(hp) * ArcsecPerDegree, Tilt: int32(ht) * ArcsecPerDegree}
	s.mu.Unlock()
	if later {
		return nil
	}
	s.spawn(func() {
		s.applyTracking(true) // first, or tracking would pull the lens back
		if pos, err := s.hw.Position(); err == nil && pos == target {
			return
		}
		if err := s.hw.Move(target); err != nil {
			s.log.Warn("could not move to the saved position", "error", err.Error())
			return
		}
		s.log.Info("manual mode: lens moved to the saved position")
	})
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
	s.Post(automation.Event{Kind: automation.EvConnected, Camera: s.cameraState(), Parked: parked, Privacy: held, Hold: s.wantHold(), Down: s.lensDown()})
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
	} else {
		s.dropPreview()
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

// SyncFromCamera notices a framing change made on the camera itself, such as
// a hand gesture that switches tracking on or off, and makes the wish follow
// it. It reads the camera's mode only while an app uses the camera, the one
// time the reading can be trusted (verification tests 27 and 30), and acts
// only on a second matching reading so that the service's own writes are
// not taken for a gesture. It returns whether the wish changed and what it
// is now; the caller saves the setting and moves the lens when it became
// Manual.
func (s *Service) SyncFromCamera() (changed, tracking bool) {
	if !s.modeMu.TryLock() {
		return false, false
	}
	defer s.modeMu.Unlock()
	s.mu.Lock()
	skip := !s.cfg.Automation || !s.machine.Connected() || s.machine.Privacy() || s.machine.Parked() ||
		s.previewPaused || s.state.LensDown || s.state.PrivacyHeld || s.trackingPending
	wish := s.cfg.TrackingOnWake
	s.mu.Unlock()
	if skip {
		return false, wish
	}
	if inUse, known := s.hw.CameraInUse(); !known || !inUse {
		s.syncSeen = 0
		return false, wish
	}
	cur, err := s.hw.Mode()
	if err != nil || (cur != ModeIdle && cur != ModeTracking) || (cur == ModeTracking) == wish {
		s.syncSeen = 0
		return false, wish
	}
	if s.syncSeen++; s.syncSeen < 2 {
		return false, wish
	}
	s.syncSeen = 0
	s.mu.Lock()
	s.cfg.TrackingOnWake = cur == ModeTracking
	s.mu.Unlock()
	s.log.Info("framing mode changed on the camera", "tracking", cur == ModeTracking)
	return true, cur == ModeTracking
}

// guardsMic reports whether the service should release a privacy mode the
// camera entered by itself.
func (s *Service) guardsMic() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Automation && s.cfg.KeepMicOn
}

// GuardMic releases the camera's privacy mode when the camera entered it
// by itself, because that mode mutes the microphone. The caller runs it on
// a slow timer. It reads the mode and writes only when needed.
//
// It leaves alone: a Privacy Mode the user switched on here, a stream in
// progress (the firmware leaves privacy by itself when a stream starts, and
// a write in mid-stream can stop the video), and the quiet time after a
// lens move.
func (s *Service) GuardMic() {
	if !s.guardsMic() {
		return
	}
	s.mu.Lock()
	skip := !s.machine.Connected() || s.machine.Privacy() || s.state.PrivacyHeld ||
		s.machine.State() == automation.Suspended || time.Since(s.lastZone) < s.timing.ModeQuiet
	s.mu.Unlock()
	if skip {
		return
	}
	if inUse, known := s.hw.CameraInUse(); !known || inUse {
		return
	}
	if mode, err := s.hw.Mode(); err != nil || mode != ModePrivacy {
		return
	}
	if err := s.hw.SetMode(ModeIdle); err != nil {
		s.log.Warn("could not release the camera's privacy mode; the microphone may be muted", "error", err.Error())
		return
	}
	s.log.Info("the camera had entered its privacy mode by itself; released so the microphone stays live")
}

func (s *Service) lensDown() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.LensDown
}

// wantHold reports whether the lens should be up although no app uses the
// camera: the user asked for it, or the microphone is in use and the user
// chose to have the lens ready then.
func (s *Service) wantHold() bool {
	s.mu.Lock()
	stay, onMic := s.state.StayUp, s.cfg.RaiseOnMic
	away := s.away && s.cfg.ParkOnLock
	s.mu.Unlock()
	if away { // nobody is at the Mac: nothing keeps the lens up but a real camera session
		return false
	}
	return stay || (onMic && s.hw.MicInUse())
}

// SetAway tells the service that the Mac was locked or its screen went to
// sleep (true), or that the user is back (false). Away, the lens goes down
// at once unless an app is using the camera, and neither "Lens stays up"
// nor microphone use raises it. Back, the usual rules apply again.
func (s *Service) SetAway(on bool) {
	s.mu.Lock()
	changed := s.away != on
	s.away = on
	act := s.cfg.ParkOnLock && s.cfg.Automation
	lower := act && s.machine.Connected() && !s.machine.Parked() && !s.machine.Privacy()
	s.mu.Unlock()
	if !changed || !act {
		return
	}
	if !on {
		s.log.Info("the Mac is in use again; normal lens rules apply")
		s.Post(automation.Event{Kind: automation.EvHold, Hold: s.wantHold()})
		return
	}
	s.Post(automation.Event{Kind: automation.EvHold, Hold: false})
	if inUse, known := s.hw.CameraInUse(); lower && known && !inUse {
		s.log.Info("the Mac was locked or its screen sleeps; lowering the lens")
		s.Post(automation.Event{Kind: automation.EvManualPark})
	}
}

// Away reports whether the Mac is locked or its screen sleeps.
func (s *Service) Away() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.away
}

// MoveToSaved turns the lens to the saved position now. It is for Manual
// mode: in Automatic the camera's tracking would move the lens away again.
func (s *Service) MoveToSaved() error {
	s.mu.Lock()
	blocked := !s.machine.Connected() || s.machine.Parked() || s.machine.Privacy()
	hp, ht := s.cfg.Home()
	target := Position{Pan: int32(hp) * ArcsecPerDegree, Tilt: int32(ht) * ArcsecPerDegree}
	s.mu.Unlock()
	if blocked {
		return ErrLensNotUp
	}
	return s.hw.Move(target)
}

// MoveToPosition turns the lens to an exact position in degrees now.
func (s *Service) MoveToPosition(pan, tilt int) error {
	s.mu.Lock()
	blocked := !s.machine.Connected() || s.machine.Parked() || s.machine.Privacy()
	s.mu.Unlock()
	if blocked {
		return ErrLensNotUp
	}
	return s.hw.Move(Position{Pan: int32(pan) * ArcsecPerDegree, Tilt: int32(tilt) * ArcsecPerDegree})
}

// MicSettle is how long the microphone must stay in use before the lens is
// raised for it. Short uses (a system sound check, a level meter opening)
// should not move the lens.
const MicSettle = 1500 * time.Millisecond

// MicChanged re-reads microphone activity after a macOS notification.
func (s *Service) MicChanged() {
	if s.hw.MicInUse() {
		s.mu.Lock()
		onMic := s.cfg.RaiseOnMic
		s.mu.Unlock()
		if !onMic {
			return
		}
		time.Sleep(s.micSettle())
	}
	s.Post(automation.Event{Kind: automation.EvHold, Hold: s.wantHold()})
}

func (s *Service) micSettle() time.Duration {
	if s.timing.WakeSettle < time.Second { // tests
		return s.timing.WakeSettle
	}
	return MicSettle
}

// SetLensDown switches the Lens down mode: the lens is parked and stays
// parked when an app starts the camera. The choice survives restarts.
func (s *Service) SetLensDown(on bool) {
	s.mu.Lock()
	changed := s.state.LensDown != on
	s.state.LensDown = on
	st := s.state
	s.mu.Unlock()
	if !changed {
		return
	}
	s.persist(st)
	if on {
		s.dropPreview()
		// Tracking would raise the lens again, so it is switched off first.
		if cur, err := s.hw.Mode(); err == nil && cur == ModeTracking {
			if err := s.hw.SetMode(ModeIdle); err != nil {
				s.log.Warn("could not stop tracking before lowering the lens", "error", err.Error())
			}
		}
	}
	s.Post(automation.Event{Kind: automation.EvDown, Down: on})
}

// SetStayUp keeps the lens up until it is switched off again, and remembers
// the choice across restarts.
func (s *Service) SetStayUp(on bool) {
	s.mu.Lock()
	s.state.StayUp = on
	st := s.state
	s.mu.Unlock()
	s.persist(st)
	s.Post(automation.Event{Kind: automation.EvHold, Hold: s.wantHold()})
}

// UpdateConfig applies new settings. The caller validates and stores them.
func (s *Service) UpdateConfig(cfg config.Config) {
	s.mu.Lock()
	lookChanged := s.cfg.Picture != cfg.Picture || (cfg.Automation && !s.cfg.Automation)
	switchedOff := s.cfg.Automation && !cfg.Automation
	parked := s.machine.Parked()
	s.cfg = cfg
	s.mu.Unlock()
	if switchedOff {
		s.dropPreview()
		if parked {
			// Hand the camera back with the lens up: with the service
			// standing back nothing else would raise it.
			s.Post(automation.Event{Kind: automation.EvManualWake})
		}
	}
	if lookChanged {
		if err := s.ApplyPicture(); err != nil {
			s.log.Warn("could not apply picture settings", "error", err.Error())
		}
	}
	s.EndPreview()
	s.Post(automation.Event{Kind: automation.EvSettings, Settings: cfg.Settings()})
	s.Post(automation.Event{Kind: automation.EvHold, Hold: s.wantHold()})
}

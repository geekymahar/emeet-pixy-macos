package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/geekymahar/emeet-pixy-macos/internal/automation"
	"github.com/geekymahar/emeet-pixy-macos/internal/config"
	"github.com/geekymahar/emeet-pixy-macos/internal/picture"
)

// Simulated integration tests: a fake camera stands in for the hardware.

type fakeCamera struct {
	mu        sync.Mutex
	present   bool
	pos       Position
	mode      uint8
	modeErr   error
	moveErrs  int // fail this many moves, then succeed
	inUse     bool
	mic       bool
	known     bool
	moves     []Position
	modeSets  []uint8
	modeTimes []time.Time
	moveTimes []time.Time
	pic       map[int]picture.Range
	picSets   int
}

func (f *fakeCamera) Picture(c int) (picture.Range, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.pic[c]
	if !ok {
		return picture.Range{}, errors.New("not present")
	}
	return r, nil
}

func (f *fakeCamera) SetPicture(c int, v int32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := f.pic[c]
	r.Cur = v
	f.pic[c] = r
	f.picSets++
	return nil
}

func (f *fakeCamera) Present() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.present }
func (f *fakeCamera) Position() (Position, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pos, nil
}
func (f *fakeCamera) Move(p Position) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.moveErrs > 0 {
		f.moveErrs--
		return errors.New("simulated usb failure")
	}
	f.pos = p
	f.moves = append(f.moves, p)
	f.moveTimes = append(f.moveTimes, time.Now())
	return nil
}
func (f *fakeCamera) Mode() (uint8, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mode, f.modeErr
}
func (f *fakeCamera) SetMode(m uint8) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.modeErr != nil {
		return f.modeErr
	}
	f.mode = m
	f.modeSets = append(f.modeSets, m)
	f.modeTimes = append(f.modeTimes, time.Now())
	return nil
}
func (f *fakeCamera) CameraInUse() (bool, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inUse, f.known
}
func (f *fakeCamera) setInUse(v bool) { f.mu.Lock(); f.inUse = v; f.mu.Unlock() }
func (f *fakeCamera) MicInUse() bool  { f.mu.Lock(); defer f.mu.Unlock(); return f.mic }
func (f *fakeCamera) setMic(v bool)   { f.mu.Lock(); f.mic = v; f.mu.Unlock() }
func (f *fakeCamera) lastMove() (Position, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.moves) == 0 {
		return Position{}, 0
	}
	return f.moves[len(f.moves)-1], len(f.moves)
}

type memStore struct {
	mu sync.Mutex
	st config.State
	n  int
}

func (m *memStore) SaveState(s config.State) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.st = s
	m.n++
	return nil
}
func (m *memStore) get() config.State { m.mu.Lock(); defer m.mu.Unlock(); return m.st }

var fast = Timing{ParkSettle: 5 * time.Millisecond, WakeSettle: 5 * time.Millisecond, ModeQuiet: 80 * time.Millisecond}

func start(t *testing.T, cam *fakeCamera, cfg config.Config, st config.State) (*Service, *memStore) {
	t.Helper()
	store := &memStore{st: st}
	s := New(cam, store, cfg, st, fast, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return s, store
}

func waitState(t *testing.T, s *Service, want automation.State) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if s.Status().State == want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("state = %s, want %s", s.Status().State, want)
}

func quickConfig() config.Config {
	c := config.Default()
	c.ParkTimeoutSeconds = 0 // the machine still waits MinParkDelay
	return c
}

func TestParkThenWakeGoesToTheStartupPosition(t *testing.T) {
	framing := Position{Pan: 10 * ArcsecPerDegree, Tilt: 5 * ArcsecPerDegree}
	startup := Position{Pan: 7 * ArcsecPerDegree, Tilt: -3 * ArcsecPerDegree}
	cam := &fakeCamera{present: true, known: true, pos: framing}
	cfg := quickConfig()
	cfg.OperatingPan, cfg.OperatingTilt = 7, -3
	s, store := start(t, cam, cfg, config.State{})

	s.Resync()
	waitState(t, s, automation.ParkPending)
	waitState(t, s, automation.Parked)
	if p, n := cam.lastMove(); n != 1 || p.Tilt != config.DefaultParkTilt*ArcsecPerDegree || p.Pan != framing.Pan {
		t.Fatalf("park move = %+v (%d moves)", p, n)
	}
	if st := store.get(); !st.HasSavedPosition || st.SavedPan != framing.Pan || st.SavedTilt != framing.Tilt {
		t.Fatalf("saved state = %+v", st)
	}

	cam.setInUse(true)
	s.CameraChanged()
	waitState(t, s, automation.Active)
	if p, n := cam.lastMove(); n != 2 || p != startup {
		t.Fatalf("wake move = %+v (%d moves), want the startup position %+v", p, n, startup)
	}
	if len(cam.modeSets) != 0 {
		t.Fatalf("park and wake wrote modes %v; they must not", cam.modeSets)
	}
}

func TestWakeIgnoresThePositionRecordedBeforeParking(t *testing.T) {
	// What the camera reported before parking is not where a tracked lens
	// was, so it is never used as a wake target; restore_position in an old
	// settings file changes nothing.
	saved := config.State{HasSavedPosition: true, SavedPan: 0, SavedTilt: 0}
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: -90 * ArcsecPerDegree}}
	cfg := quickConfig()
	cfg.RestorePosition = true
	cfg.TrackingOnWake = false
	cfg.OperatingPan, cfg.OperatingTilt = -2, 1
	s, _ := start(t, cam, cfg, saved)
	s.Resync()
	waitState(t, s, automation.Parked)
	if _, n := cam.lastMove(); n != 0 {
		t.Fatal("moved although already parked")
	}
	cam.setInUse(true)
	s.CameraChanged()
	waitState(t, s, automation.Active)
	if p, _ := cam.lastMove(); p != (Position{Pan: -7200, Tilt: 3600}) {
		t.Fatalf("woke to %+v, want the startup position", p)
	}
}

func TestWakeUsesOperatingPositionWhenRestoreIsOff(t *testing.T) {
	cfg := quickConfig()
	cfg.RestorePosition = false
	cfg.OperatingTilt = 10
	saved := config.State{HasSavedPosition: true, SavedPan: 999, SavedTilt: 999}
	cam := &fakeCamera{present: true, known: true, inUse: true, pos: Position{Tilt: -90 * ArcsecPerDegree}}
	s, _ := start(t, cam, cfg, saved)
	s.Resync()
	waitState(t, s, automation.Active)
	if p, _ := cam.lastMove(); p != (Position{Tilt: 10 * ArcsecPerDegree}) {
		t.Fatalf("woke to %+v", p)
	}
}

func TestUnknownActivityDoesNotMove(t *testing.T) {
	cam := &fakeCamera{present: true, known: false}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Unknown)
	time.Sleep(automation.MinParkDelay + 100*time.Millisecond)
	if _, n := cam.lastMove(); n != 0 {
		t.Fatal("moved while camera activity was unknown")
	}
}

func TestAbsentCamera(t *testing.T) {
	cam := &fakeCamera{}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	time.Sleep(20 * time.Millisecond)
	waitState(t, s, automation.Disconnected)
}

func TestMoveFailureIsRetried(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, moveErrs: 1, pos: Position{Tilt: -90 * ArcsecPerDegree}}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Waking)
	waitState(t, s, automation.Active) // first retry is after 1 s
	if _, n := cam.lastMove(); n != 1 {
		t.Fatalf("moves = %d, want 1 successful", n)
	}
}

func TestPrivacyIsHeldPersistedAndNotWoken(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, mode: 3}
	cfg := quickConfig()
	cfg.ParkTimeoutSeconds = config.NeverPark
	s, store := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Idle)

	s.Post(automation.Event{Kind: automation.EvPrivacyOn})
	waitState(t, s, automation.HardwarePrivacy)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !store.get().PrivacyHeld {
		time.Sleep(2 * time.Millisecond)
	}
	if !store.get().PrivacyHeld {
		t.Fatal("privacy choice was not persisted")
	}

	cam.setInUse(true)
	s.CameraChanged()
	time.Sleep(50 * time.Millisecond)
	waitState(t, s, automation.HardwarePrivacy)
	if _, n := cam.lastMove(); n != 0 {
		t.Fatal("gimbal moved during hardware privacy")
	}
	cam.mu.Lock()
	sets := append([]uint8(nil), cam.modeSets...)
	cam.mu.Unlock()
	// Privacy once for the request and once more when the app started the camera.
	if len(sets) != 2 || sets[0] != ModePrivacy || sets[1] != ModePrivacy {
		t.Fatalf("mode writes = %v, want [2 2]", sets)
	}
}

func TestPrivacyRestoredAfterPowerCycle(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, mode: 3} // device forgot privacy
	s, _ := start(t, cam, quickConfig(), config.State{PrivacyHeld: true})
	s.Resync()
	waitState(t, s, automation.HardwarePrivacy)
	if m, _ := cam.Mode(); m != ModePrivacy {
		t.Fatalf("mode = %d, want privacy re-asserted", m)
	}
}

func TestPrivacyReadingWithoutUserChoiceIsNotHeld(t *testing.T) {
	// The firmware reports privacy by itself while parked and keeps doing so
	// after the lens is raised. Neither case is the user's choice.
	for _, tilt := range []int32{0, -90 * ArcsecPerDegree} {
		cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModePrivacy, pos: Position{Tilt: tilt}}
		s, _ := start(t, cam, quickConfig(), config.State{})
		s.Resync()
		waitState(t, s, automation.Active)
	}
}

func TestHeldPrivacyIsReappliedWhenAnAppStartsTheCamera(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, mode: ModePrivacy}
	cfg := quickConfig()
	cfg.ParkTimeoutSeconds = config.NeverPark
	s, _ := start(t, cam, cfg, config.State{PrivacyHeld: true})
	s.Resync()
	waitState(t, s, automation.HardwarePrivacy)

	cam.mu.Lock()
	cam.mode = ModeIdle // what the firmware does when a stream starts
	cam.inUse = true
	cam.mu.Unlock()
	s.CameraChanged()
	if got := waitModeSets(cam, 1); len(got) != 1 || got[0] != ModePrivacy {
		t.Fatalf("mode writes = %v, want privacy re-applied", got)
	}
	waitState(t, s, automation.HardwarePrivacy)
	if _, n := cam.lastMove(); n != 0 {
		t.Fatal("gimbal moved")
	}
}

func TestPrivacyOffWritesIdleThenTracking(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, mode: ModePrivacy}
	cfg := quickConfig()
	cfg.ParkTimeoutSeconds = config.NeverPark
	s, store := start(t, cam, cfg, config.State{PrivacyHeld: true})
	s.Resync()
	waitState(t, s, automation.HardwarePrivacy)
	if err := s.SetPrivacy(false); err != nil {
		t.Fatal(err)
	}
	got := waitModeSets(cam, 2)
	if len(got) != 2 || got[0] != ModeIdle || got[1] != ModeTracking {
		t.Fatalf("mode writes = %v, want [0 1]", got)
	}
	cam.mu.Lock()
	gap := cam.modeTimes[1].Sub(cam.modeTimes[0])
	cam.mu.Unlock()
	if gap < fast.ModeQuiet {
		t.Fatalf("tracking written %v after idle; want at least %v", gap, fast.ModeQuiet)
	}
	if store.get().PrivacyHeld {
		t.Fatal("privacy still persisted as held")
	}
}

func TestControlChannelBusyStillParks(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, modeErr: errors.New("busy")}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)
}

func TestModeWriteWaitsAfterZoneMove(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, mode: 3}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)
	s.Post(automation.Event{Kind: automation.EvManualWake})
	waitState(t, s, automation.ManualOverride)
	s.Post(automation.Event{Kind: automation.EvPrivacyOn})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cam.mu.Lock()
		n := len(cam.modeTimes)
		cam.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	cam.mu.Lock()
	defer cam.mu.Unlock()
	if len(cam.modeTimes) != 1 {
		t.Fatalf("mode writes = %d, want 1", len(cam.modeTimes))
	}
	gap := cam.modeTimes[0].Sub(cam.moveTimes[len(cam.moveTimes)-1])
	if gap < fast.ModeQuiet {
		t.Fatalf("mode written %v after a zone move; must wait %v", gap, fast.ModeQuiet)
	}
}

func TestUpdateConfigTakesEffect(t *testing.T) {
	cam := &fakeCamera{present: true, known: true}
	cfg := quickConfig()
	cfg.Automation = false
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Idle)
	cfg.Automation = true
	s.UpdateConfig(cfg)
	waitState(t, s, automation.Parked)
}

func TestSetPrivacyFailsWhenControlChannelIsBusy(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, modeErr: errors.New("busy")}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	if err := s.SetPrivacy(true); err == nil {
		t.Fatal("no error although the camera cannot be told")
	}
	time.Sleep(30 * time.Millisecond)
	waitState(t, s, automation.Active) // must not claim privacy
	if err := s.SetTracking(false); err == nil {
		t.Fatal("tracking change accepted although the channel is busy")
	}
}

func (f *fakeCamera) setMode(m uint8) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mode = m
}

func (f *fakeCamera) modeNow() uint8 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mode
}

func modeSets(cam *fakeCamera) []uint8 {
	cam.mu.Lock()
	defer cam.mu.Unlock()
	return append([]uint8(nil), cam.modeSets...)
}

func waitModeSets(cam *fakeCamera, n int) []uint8 {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && len(modeSets(cam)) < n {
		time.Sleep(2 * time.Millisecond)
	}
	return modeSets(cam)
}

func TestSetTrackingAppliesNowWhenLensIsUp(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: 1}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	if err := s.SetTracking(false); err != nil {
		t.Fatal(err)
	}
	if got := waitModeSets(cam, 1); len(got) != 1 || got[0] != ModeIdle {
		t.Fatalf("mode writes = %v, want [0]", got)
	}
	if s.Config().TrackingOnWake {
		t.Fatal("preference not stored")
	}
}

func TestSetTrackingWhileParkedWaitsForWake(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, mode: 3, pos: Position{Tilt: -90 * ArcsecPerDegree}}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)
	if err := s.SetTracking(false); err != nil {
		t.Fatal(err)
	}
	time.Sleep(fast.ModeQuiet + 40*time.Millisecond)
	if got := modeSets(cam); len(got) != 0 {
		t.Fatalf("mode written while parked: %v", got)
	}
	cam.setInUse(true)
	s.CameraChanged()
	waitState(t, s, automation.Active)
	if got := waitModeSets(cam, 1); len(got) != 1 || got[0] != ModeIdle {
		t.Fatalf("mode writes after wake = %v, want [0]", got)
	}
}

func fullPicture() map[int]picture.Range {
	m := map[int]picture.Range{}
	for _, c := range picture.Controls {
		m[c.ID] = picture.Range{Cur: 128, Min: 0, Max: 255, Def: 128}
	}
	m[picture.Backlight] = picture.Range{Cur: 1, Min: 1, Max: 2, Def: 1}
	return m
}

func TestPictureLookIsAppliedAndRemoved(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: 1, pic: fullPicture()}
	cfg := quickConfig()
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	if cam.picSets != 0 {
		t.Fatalf("%d picture writes although nothing differs from the defaults", cam.picSets)
	}
	cfg.Picture = picture.Look{StudioLight: true, Soften: true}
	s.UpdateConfig(cfg)
	st := s.PictureStatus()
	if len(st) != len(picture.Controls) {
		t.Fatalf("%d controls reported", len(st))
	}
	for _, r := range st {
		if r.Range.Cur != r.Target {
			t.Errorf("%s is %d, look asks for %d", r.Name, r.Range.Cur, r.Target)
		}
	}
	if cam.pic[picture.Brightness].Cur <= 128 || cam.pic[picture.Sharpness].Cur >= 128 || cam.pic[picture.Backlight].Cur != 2 {
		t.Fatalf("look not applied: %+v", cam.pic)
	}
	before := cam.picSets
	_ = s.ApplyPicture()
	if cam.picSets != before {
		t.Fatal("values were written again although they already match")
	}
	cfg.Picture = picture.Look{}
	s.UpdateConfig(cfg)
	for id, r := range cam.pic {
		if r.Cur != r.Def {
			t.Errorf("control %d left at %d after the look was removed", id, r.Cur)
		}
	}
}

func TestCameraWithoutPictureControlsStillWorks(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: 1}
	cfg := quickConfig()
	cfg.Picture = picture.Look{Brighter: true}
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	if len(s.PictureStatus()) != 0 || s.ApplyPicture() != nil {
		t.Fatal("missing controls are not skipped quietly")
	}
}

func TestTrackingIsCorrectedWhenAnAppStartsTheCamera(t *testing.T) {
	// The camera reports idle although automatic framing is chosen.
	cam := &fakeCamera{present: true, known: true, mode: ModeIdle}
	cfg := quickConfig()
	cfg.ParkTimeoutSeconds = config.NeverPark
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Idle)
	cam.setInUse(true)
	s.CameraChanged()
	if got := waitModeSets(cam, 1); len(got) != 1 || got[0] != ModeTracking {
		t.Fatalf("mode writes = %v, want [1]", got)
	}
	// Already right: nothing more is written.
	cam.setInUse(false)
	s.CameraChanged()
	cam.setInUse(true)
	s.CameraChanged()
	time.Sleep(fast.ModeQuiet + 40*time.Millisecond)
	if got := modeSets(cam); len(got) != 1 {
		t.Fatalf("mode written again: %v", got)
	}
}

func TestNudgeMovesInStepsAndStaysInLimits(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: 1}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	if err := s.Nudge(1, -1); err != nil {
		t.Fatal(err)
	}
	if p, _ := cam.Position(); p != (Position{Pan: NudgeStep, Tilt: -NudgeStep}) {
		t.Fatalf("position = %+v", p)
	}
	for i := 0; i < 400; i++ {
		_ = s.Nudge(1, -1)
	}
	p, _ := cam.Position()
	if p.Pan != config.PanLimit*ArcsecPerDegree || p.Tilt != config.OperatingTiltMin*ArcsecPerDegree {
		t.Fatalf("limits not held: %+v", p)
	}
	if p.Tilt <= ParkZoneTilt {
		t.Fatal("nudging reached the parked zone")
	}
	if err := s.Nudge(0, 0); err != nil {
		t.Fatal(err)
	}
	if p, _ := cam.Position(); p != (Position{}) {
		t.Fatalf("centre = %+v", p)
	}
}

func TestNudgeIsRefusedWhenParkedOrPrivate(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, mode: 2, pos: Position{Tilt: -90 * ArcsecPerDegree}}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)
	if err := s.Nudge(1, 0); !errors.Is(err, ErrLensNotUp) {
		t.Fatalf("parked: err = %v", err)
	}
	cam2 := &fakeCamera{present: true, known: true, mode: 2}
	cfg := quickConfig()
	cfg.ParkTimeoutSeconds = config.NeverPark
	s2, _ := start(t, cam2, cfg, config.State{PrivacyHeld: true})
	s2.Resync()
	waitState(t, s2, automation.HardwarePrivacy)
	if err := s2.Nudge(1, 0); !errors.Is(err, ErrLensNotUp) {
		t.Fatalf("privacy: err = %v", err)
	}
	if _, n := cam2.lastMove(); n != 0 {
		t.Fatal("lens moved in Privacy Mode")
	}
}

func TestParkedCameraIsTakenOutOfFirmwarePrivacySoTheMicStaysLive(t *testing.T) {
	// Found parked at start, with the firmware reporting privacy by itself.
	cam := &fakeCamera{present: true, known: true, mode: ModePrivacy, pos: Position{Tilt: -90 * ArcsecPerDegree}}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)
	if got := waitModeSets(cam, 1); len(got) != 1 || got[0] != ModeIdle {
		t.Fatalf("mode writes = %v, want one idle write", got)
	}
	if p, _ := cam.Position(); p.Tilt != -90*ArcsecPerDegree {
		t.Fatal("lens moved")
	}

	// Parked by the service: the firmware enters privacy after the move.
	cam2 := &fakeCamera{present: true, known: true, mode: 3}
	s2, _ := start(t, cam2, quickConfig(), config.State{})
	s2.Resync()
	waitState(t, s2, automation.Parked)
	cam2.mu.Lock()
	cam2.mode = ModePrivacy
	cam2.mu.Unlock()
	if got := waitModeSets(cam2, 1); len(got) != 1 || got[0] != ModeIdle {
		t.Fatalf("after a park: mode writes = %v, want one idle write", got)
	}
}

func TestHeldPrivacyIsNotReleasedForTheMic(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, mode: ModePrivacy}
	cfg := quickConfig()
	cfg.ParkTimeoutSeconds = config.NeverPark
	s, _ := start(t, cam, cfg, config.State{PrivacyHeld: true})
	s.Resync()
	waitState(t, s, automation.HardwarePrivacy)
	time.Sleep(fast.ModeQuiet + fast.ParkSettle + 60*time.Millisecond)
	if got := modeSets(cam); len(got) != 0 {
		t.Fatalf("Privacy Mode the user asked for was changed: %v", got)
	}
}

func TestPreviewPausesTrackingAndSavingRestoresIt(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModeTracking}
	cfg := quickConfig() // tracking preferred
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Active)

	if err := s.Nudge(1, 0); err != nil {
		t.Fatal(err)
	}
	if got := modeSets(cam); len(got) != 1 || got[0] != ModeIdle || !s.PreviewPaused() {
		t.Fatalf("first preview: mode writes %v, paused %v; want one idle write", got, s.PreviewPaused())
	}
	if err := s.Nudge(1, 0); err != nil {
		t.Fatal(err)
	}
	if got := modeSets(cam); len(got) != 1 {
		t.Fatalf("second preview wrote the mode again: %v", got)
	}

	cfg.OperatingPan, cfg.OperatingTilt = 6, 10
	s.UpdateConfig(cfg) // what saving the settings page does
	if got := waitModeSets(cam, 2); len(got) != 2 || got[1] != ModeTracking || s.PreviewPaused() {
		t.Fatalf("after save: mode writes %v, paused %v; want tracking restored", got, s.PreviewPaused())
	}
}

func TestPreviewLeavesManualFramingAlone(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModeIdle}
	cfg := quickConfig()
	cfg.TrackingOnWake = false
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	if err := s.Nudge(1, 0); err != nil {
		t.Fatal(err)
	}
	s.UpdateConfig(cfg)
	time.Sleep(fast.ModeQuiet + 40*time.Millisecond)
	if got := modeSets(cam); len(got) != 0 || s.PreviewPaused() {
		t.Fatalf("manual framing: mode writes %v", got)
	}
}

func TestUnsavedPreviewRestoresTrackingAfterTheTimeLimit(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModeTracking}
	timing := fast
	timing.PreviewHold = 60 * time.Millisecond
	s := New(cam, &memStore{}, quickConfig(), config.State{}, timing, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	s.Resync()
	waitState(t, s, automation.Active)
	if err := s.Nudge(1, 0); err != nil {
		t.Fatal(err)
	}
	if got := waitModeSets(cam, 2); len(got) != 2 || got[0] != ModeIdle || got[1] != ModeTracking {
		t.Fatalf("mode writes = %v, want idle then tracking", got)
	}
}

func TestPauseIsForgottenWhenTheStreamEnds(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModeTracking}
	cfg := quickConfig()
	cfg.SmartParking = false // keep the lens up so the second stream can be nudged at once
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	if err := s.Nudge(1, 0); err != nil || !s.PreviewPaused() {
		t.Fatalf("nudge: %v, paused %v", err, s.PreviewPaused())
	}

	cam.setInUse(false)
	s.CameraChanged()
	if s.PreviewPaused() {
		t.Fatal("pause survived the end of the stream")
	}

	// The next stream tracks again; an arrow press must pause it again.
	cam.mu.Lock()
	cam.mode = ModeTracking
	cam.inUse = true
	cam.mu.Unlock()
	s.CameraChanged()
	before := len(modeSets(cam))
	if err := s.Nudge(1, 0); err != nil {
		t.Fatal(err)
	}
	if got := modeSets(cam); len(got) != before+1 || got[len(got)-1] != ModeIdle || !s.PreviewPaused() {
		t.Fatalf("second stream: mode writes %v, paused %v; want a new idle write", got, s.PreviewPaused())
	}
}

func TestStartOfStreamCheckDoesNotUndoAPause(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModeTracking}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	s.CameraChanged() // starts the check that runs after the quiet time
	if err := s.Nudge(1, 0); err != nil {
		t.Fatal(err)
	}
	time.Sleep(fast.ModeQuiet + 60*time.Millisecond)
	if got := modeSets(cam); len(got) != 1 || got[0] != ModeIdle || !s.PreviewPaused() {
		t.Fatalf("mode writes %v, paused %v; want the single idle write to stand", got, s.PreviewPaused())
	}
}

func TestChoosingAFramingModeEndsAPause(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModeTracking}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	if err := s.Nudge(1, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTracking(true); err != nil {
		t.Fatal(err)
	}
	if got := waitModeSets(cam, 2); len(got) != 2 || got[1] != ModeTracking || s.PreviewPaused() {
		t.Fatalf("mode writes %v, paused %v; want tracking written and the pause ended", got, s.PreviewPaused())
	}
}

func TestMicrophoneUseRaisesTheLensWhenChosen(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: -75 * ArcsecPerDegree}, mode: 3}
	cfg := quickConfig()
	cfg.RaiseOnMic = true
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)

	cam.setMic(true)
	s.MicChanged()
	waitState(t, s, automation.Idle) // lens up, no camera session
	if p, n := cam.lastMove(); n != 1 || p.Tilt != 0 || !s.Status().Hold {
		t.Fatalf("mic in use: move %+v (%d), hold %v", p, n, s.Status().Hold)
	}
	if got := modeSets(cam); len(got) != 0 {
		t.Fatalf("raising for the microphone wrote modes %v", got)
	}

	cam.setMic(false)
	s.MicChanged()
	waitState(t, s, automation.Parked)
}

func TestMicrophoneUseLeavesTheLensParkedByDefault(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: -75 * ArcsecPerDegree}, mode: 3}
	s, _ := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)
	cam.setMic(true)
	s.MicChanged()
	time.Sleep(60 * time.Millisecond)
	if _, n := cam.lastMove(); n != 0 || s.Status().State != automation.Parked {
		t.Fatalf("lens moved for the microphone although the setting is off (%d moves)", n)
	}
}

func TestStayUpKeepsTheLensUpAndIsRemembered(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: -75 * ArcsecPerDegree}, mode: 3}
	s, store := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)

	s.SetStayUp(true)
	waitState(t, s, automation.Idle)
	if !store.get().StayUp || !s.Status().StayUp {
		t.Fatal("stay up not remembered")
	}
	// A camera session ends: the lens must not park.
	cam.setInUse(true)
	s.CameraChanged()
	waitState(t, s, automation.Active)
	cam.setInUse(false)
	s.CameraChanged()
	waitState(t, s, automation.Idle)
	time.Sleep(automation.MinParkDelay + 200*time.Millisecond)
	if s.Status().State != automation.Idle {
		t.Fatalf("parked although stay up is on: %v", s.Status().State)
	}

	s.SetStayUp(false)
	waitState(t, s, automation.Parked)
}

func TestStayUpDoesNotLeavePrivacyMode(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: -75 * ArcsecPerDegree}, mode: ModePrivacy}
	s, _ := start(t, cam, quickConfig(), config.State{PrivacyHeld: true})
	s.Resync()
	waitState(t, s, automation.HardwarePrivacy)
	s.SetStayUp(true)
	time.Sleep(60 * time.Millisecond)
	if _, n := cam.lastMove(); n != 0 || len(modeSets(cam)) != 0 {
		t.Fatal("stay up moved the lens or wrote a mode in Privacy Mode")
	}
}

func TestSwitchedOffSendsNothing(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModeIdle}
	cfg := quickConfig() // tracking preferred, so a stream would get a tracking write
	cfg.Picture.Brighter = true
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	waitModeSets(cam, 1)

	cfg.Automation = false
	s.UpdateConfig(cfg)
	time.Sleep(fast.ModeQuiet + 40*time.Millisecond)
	cam.mu.Lock()
	cam.mode = ModePrivacy // the camera's own doing
	moves, modes, pics := len(cam.moves), len(cam.modeSets), cam.picSets
	cam.mu.Unlock()

	cam.setInUse(false)
	s.CameraChanged()
	cam.setInUse(true)
	s.CameraChanged()
	s.GuardMic()
	cam.setMic(true)
	s.MicChanged()
	time.Sleep(automation.MinParkDelay + fast.ModeQuiet + 100*time.Millisecond)
	cam.mu.Lock()
	defer cam.mu.Unlock()
	if len(cam.moves) != moves || len(cam.modeSets) != modes || cam.picSets != pics {
		t.Fatalf("switched off, but sent: moves %d→%d, modes %d→%d, picture %d→%d",
			moves, len(cam.moves), modes, len(cam.modeSets), pics, cam.picSets)
	}
}

func TestSwitchingOffRaisesAParkedLensOnce(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: -75 * ArcsecPerDegree}, mode: 3}
	cfg := quickConfig()
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)
	cfg.Automation = false
	s.UpdateConfig(cfg)
	waitState(t, s, automation.ManualOverride)
	if p, n := cam.lastMove(); n != 1 || p.Tilt != 0 {
		t.Fatalf("move %+v (%d)", p, n)
	}
}

func TestGuardReleasesPrivacyTheCameraEnteredByItself(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: 0}, mode: ModeIdle}
	cfg := quickConfig()
	cfg.SmartParking = false
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Idle)
	time.Sleep(fast.ModeQuiet + 20*time.Millisecond)

	s.GuardMic()
	if got := modeSets(cam); len(got) != 0 {
		t.Fatalf("guard wrote %v with nothing to release", got)
	}
	cam.mu.Lock()
	cam.mode = ModePrivacy
	cam.mu.Unlock()
	s.GuardMic()
	if got := modeSets(cam); len(got) != 1 || got[0] != ModeIdle {
		t.Fatalf("guard wrote %v, want one idle write", got)
	}

	// Not during a stream, and not when the setting is off.
	cam.mu.Lock()
	cam.mode = ModePrivacy
	cam.inUse = true
	cam.mu.Unlock()
	s.GuardMic()
	cam.setInUse(false)
	cfg.KeepMicOn = false
	s.UpdateConfig(cfg)
	s.GuardMic()
	if got := modeSets(cam); len(got) != 1 {
		t.Fatalf("guard wrote during a stream or with the setting off: %v", got)
	}
}

func TestGuardLeavesPrivacyTheUserChose(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: 0}, mode: ModePrivacy}
	s, _ := start(t, cam, quickConfig(), config.State{PrivacyHeld: true})
	s.Resync()
	waitState(t, s, automation.HardwarePrivacy)
	time.Sleep(fast.ModeQuiet + 20*time.Millisecond)
	s.GuardMic()
	if got := modeSets(cam); len(got) != 0 {
		t.Fatalf("guard ended a Privacy Mode the user chose: %v", got)
	}
}

func TestLensDownStopsTrackingParksAndIsRemembered(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModeTracking}
	s, store := start(t, cam, quickConfig(), config.State{})
	s.Resync()
	waitState(t, s, automation.Active)

	s.SetLensDown(true)
	waitState(t, s, automation.Parked)
	if got := modeSets(cam); len(got) == 0 || got[0] != ModeIdle {
		t.Fatalf("mode writes %v; tracking must be stopped before the lens goes down", got)
	}
	if !store.get().LensDown || !s.Status().Down {
		t.Fatal("lens down not remembered")
	}
	// The stream ends and another starts: the lens stays down.
	cam.setInUse(false)
	s.CameraChanged()
	cam.setInUse(true)
	s.CameraChanged()
	cam.setMode(ModeTracking) // the camera resumes tracking by itself when a stream starts
	s.CameraChanged()
	time.Sleep(200 * time.Millisecond)
	if st := s.Status(); st.State != automation.Parked || !st.Parked {
		t.Fatalf("the lens left the mode: %+v", st)
	}
	if got := modeSets(cam); got[len(got)-1] != ModeIdle || cam.modeNow() != ModeIdle {
		t.Fatalf("mode writes %v; tracking that the camera resumed must be stopped", got)
	}

	s.SetLensDown(false)
	waitState(t, s, automation.Active)
	if store.get().LensDown {
		t.Fatal("lens down still stored")
	}
}

func TestManualModeStopsTrackingThenGoesToTheSavedPosition(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: 1, pos: Position{Pan: 40 * ArcsecPerDegree, Tilt: 12 * ArcsecPerDegree}}
	cfg := quickConfig()
	cfg.OperatingPan, cfg.OperatingTilt = 5, -6
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	if err := s.SetManual(); err != nil {
		t.Fatal(err)
	}
	if got := waitModeSets(cam, 1); len(got) != 1 || got[0] != ModeIdle {
		t.Fatalf("mode writes = %v, want [0]", got)
	}
	want := Position{Pan: 5 * ArcsecPerDegree, Tilt: -6 * ArcsecPerDegree}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if p, _ := cam.Position(); p == want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	p, _ := cam.Position()
	t.Fatalf("lens at %+v, want the saved position %+v", p, want)
}

func TestLockingTheMacLowersTheLensEvenWithStayUp(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: -75 * ArcsecPerDegree}, mode: 3}
	cfg := quickConfig()
	cfg.ParkOnLock = true
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)
	s.SetStayUp(true)
	waitState(t, s, automation.Idle)

	s.SetAway(true)
	waitState(t, s, automation.Parked)
	if !s.Away() {
		t.Fatal("away not reported")
	}
	// Back at the Mac: Lens stays up applies again.
	s.SetAway(false)
	waitState(t, s, automation.Idle)
}

func TestLockingTheMacLeavesACameraSessionAlone(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModeIdle}
	cfg := quickConfig()
	cfg.ParkOnLock = true
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Active)
	_, before := cam.lastMove()
	s.SetAway(true)
	time.Sleep(80 * time.Millisecond)
	if _, n := cam.lastMove(); n != before || s.Status().State != automation.Active {
		t.Fatalf("the lens moved during a camera session: state %v", s.Status().State)
	}
}

func TestLockingTheMacDoesNothingWhenSwitchedOff(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: -75 * ArcsecPerDegree}, mode: 3}
	cfg := quickConfig()
	cfg.ParkOnLock = false
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)
	s.SetStayUp(true)
	waitState(t, s, automation.Idle)
	s.SetAway(true)
	time.Sleep(80 * time.Millisecond)
	if s.Status().State != automation.Idle {
		t.Fatalf("lens lowered although the setting is off: %v", s.Status().State)
	}
}

func TestMoveToSavedNeedsTheLensUp(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, pos: Position{Tilt: -75 * ArcsecPerDegree}, mode: 3}
	cfg := quickConfig()
	cfg.OperatingPan, cfg.OperatingTilt = 20, 5
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Parked)
	if err := s.MoveToSaved(); !errors.Is(err, ErrLensNotUp) {
		t.Fatalf("parked: err = %v, want ErrLensNotUp", err)
	}
	s.SetStayUp(true)
	waitState(t, s, automation.Idle)
	if err := s.MoveToSaved(); err != nil {
		t.Fatal(err)
	}
	if p, _ := cam.Position(); p != (Position{Pan: 20 * ArcsecPerDegree, Tilt: 5 * ArcsecPerDegree}) {
		t.Fatalf("lens at %+v", p)
	}
}

func TestFramingChangedByAGestureOnTheCameraIsFollowed(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: true, mode: ModeTracking}
	cfg := quickConfig()
	cfg.ParkTimeoutSeconds = config.NeverPark
	cfg.TrackingOnWake = true
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Active)

	// Camera and wish agree: nothing changes.
	for i := 0; i < 3; i++ {
		if changed, _ := s.SyncFromCamera(); changed {
			t.Fatal("changed although the camera agrees")
		}
	}
	// A gesture turns tracking off on the camera. One reading is not enough
	// (the service's own write could look the same), the second is.
	cam.mu.Lock()
	cam.mode = ModeIdle
	cam.mu.Unlock()
	if changed, _ := s.SyncFromCamera(); changed {
		t.Fatal("changed on the first reading")
	}
	changed, tracking := s.SyncFromCamera()
	if !changed || tracking || s.Config().TrackingOnWake {
		t.Fatalf("changed=%v tracking=%v wish=%v, want the wish to become Manual", changed, tracking, s.Config().TrackingOnWake)
	}
	if got := modeSets(cam); len(got) != 0 {
		t.Fatalf("the service wrote the mode back: %v", got)
	}
	// And back on.
	cam.mu.Lock()
	cam.mode = ModeTracking
	cam.mu.Unlock()
	s.SyncFromCamera()
	if changed, tracking := s.SyncFromCamera(); !changed || !tracking {
		t.Fatalf("changed=%v tracking=%v, want Automatic", changed, tracking)
	}
}

func TestGestureSyncIgnoresAnIdleCameraAndPrivacy(t *testing.T) {
	cam := &fakeCamera{present: true, known: true, inUse: false, mode: ModeIdle}
	cfg := quickConfig()
	cfg.ParkTimeoutSeconds = config.NeverPark
	cfg.TrackingOnWake = true
	s, _ := start(t, cam, cfg, config.State{})
	s.Resync()
	waitState(t, s, automation.Idle)
	for i := 0; i < 4; i++ {
		if changed, _ := s.SyncFromCamera(); changed {
			t.Fatal("no app uses the camera: its mode reading is not trusted")
		}
	}
	cam.setInUse(true)
	cam.mu.Lock()
	cam.mode = ModePrivacy
	cam.mu.Unlock()
	for i := 0; i < 4; i++ {
		if changed, _ := s.SyncFromCamera(); changed {
			t.Fatal("a privacy reading must never change the framing wish")
		}
	}
}

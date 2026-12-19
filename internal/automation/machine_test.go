package automation

import (
	"errors"
	"testing"
	"time"
)

// These are simulated tests: no camera is involved.

func defaults() Settings {
	return Settings{Automation: true, SmartParking: true, AutoWake: true, ParkDelay: 10 * time.Second}
}

// harness feeds events and collects actions so tests read as a story.
type harness struct {
	t    *testing.T
	m    *Machine
	acts []Action
}

func newHarness(t *testing.T, s Settings) *harness {
	return &harness{t: t, m: New(s)}
}

func (h *harness) send(ev Event) []Action {
	h.acts = h.m.Handle(ev)
	return h.acts
}

func (h *harness) state(want State) {
	h.t.Helper()
	if got := h.m.State(); got != want {
		h.t.Fatalf("state = %s, want %s", got, want)
	}
}

// one asserts exactly one action of the given kind and returns it.
func (h *harness) one(kind ActionKind) Action {
	h.t.Helper()
	if len(h.acts) != 1 || h.acts[0].Kind != kind {
		h.t.Fatalf("actions = %+v, want exactly one of kind %d", h.acts, kind)
	}
	return h.acts[0]
}

func (h *harness) none() {
	h.t.Helper()
	if len(h.acts) != 0 {
		h.t.Fatalf("actions = %+v, want none", h.acts)
	}
}

func (h *harness) connect(cam Camera, parked bool) {
	h.send(Event{Kind: EvConnected, Camera: cam, Parked: parked})
}

func (h *harness) done(a Action, err error) {
	h.send(Event{Kind: EvCommandDone, Gen: a.Gen, Err: err})
}

func (h *harness) fire(a Action) {
	h.send(Event{Kind: EvTimer, Timer: a.Timer, Gen: a.Gen})
}

func TestFullCycle(t *testing.T) {
	h := newHarness(t, defaults())
	h.state(Disconnected)

	h.connect(CameraIdle, false)
	h.state(ParkPending)
	timer := h.one(ActStartTimer)
	if timer.Delay != 10*time.Second || timer.Timer != TimerPark {
		t.Fatalf("timer = %+v", timer)
	}

	h.fire(timer)
	h.state(Parking)
	park := h.one(ActPark)
	h.done(park, nil)
	h.state(Parked)
	h.none()

	h.send(Event{Kind: EvCamera, Camera: CameraInUse})
	h.state(Waking)
	wake := h.one(ActWake)
	h.done(wake, nil)
	h.state(Active)

	h.send(Event{Kind: EvCamera, Camera: CameraIdle})
	h.state(ParkPending)
	h.one(ActStartTimer)
}

func TestCameraRestartCancelsParking(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraInUse, false)
	h.state(Active)
	h.send(Event{Kind: EvCamera, Camera: CameraIdle})
	timer := h.one(ActStartTimer)

	h.send(Event{Kind: EvCamera, Camera: CameraInUse})
	h.state(Active)
	h.fire(timer) // the old timer still fires; it must be ignored
	h.none()
	h.state(Active)
}

func TestDuplicateCameraEventsAreIgnored(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraIdle, false)
	h.send(Event{Kind: EvCamera, Camera: CameraIdle})
	h.none()
	h.state(ParkPending)
}

func TestUnknownActivityNeverMoves(t *testing.T) {
	for _, parked := range []bool{false, true} {
		h := newHarness(t, defaults())
		h.connect(CameraUnknown, parked)
		h.state(Unknown)
		h.none()
	}
	// Activity becomes unknown while a park is pending: the timer must not park.
	h := newHarness(t, defaults())
	h.connect(CameraIdle, false)
	timer := h.one(ActStartTimer)
	h.send(Event{Kind: EvCamera, Camera: CameraUnknown})
	h.state(Unknown)
	h.fire(timer)
	h.none()
}

func TestMinimumDelayAndNever(t *testing.T) {
	s := defaults()
	s.ParkDelay = 0
	h := newHarness(t, s)
	h.connect(CameraIdle, false)
	if d := h.one(ActStartTimer).Delay; d != MinParkDelay {
		t.Fatalf("delay = %v, want %v", d, MinParkDelay)
	}

	s.NeverPark = true
	h = newHarness(t, s)
	h.connect(CameraIdle, false)
	h.state(Idle)
	h.none()
}

func TestAutomationOff(t *testing.T) {
	s := defaults()
	s.Automation = false
	h := newHarness(t, s)
	h.connect(CameraIdle, false)
	h.state(Idle)
	h.none()

	// Parked, camera starts, automation off: stay parked.
	h = newHarness(t, s)
	h.connect(CameraInUse, true)
	h.state(Parked)
	h.none()
}

func TestAutoWakeOff(t *testing.T) {
	s := defaults()
	s.AutoWake = false
	h := newHarness(t, s)
	h.connect(CameraIdle, true)
	h.send(Event{Kind: EvCamera, Camera: CameraInUse})
	h.state(Parked)
	h.none()
}

func TestCameraStartsWhileParking(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraIdle, false)
	h.fire(h.one(ActStartTimer))
	park := h.one(ActPark)

	h.send(Event{Kind: EvCamera, Camera: CameraInUse})
	h.none() // one command at a time
	h.state(Parking)

	h.done(park, nil)
	h.state(Waking) // acted on as soon as the park finished
	h.one(ActWake)
}

func TestCameraStopsWhileWaking(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraInUse, true)
	wake := h.one(ActWake)
	h.send(Event{Kind: EvCamera, Camera: CameraIdle})
	h.none()
	h.done(wake, nil)
	h.state(ParkPending)
	h.one(ActStartTimer)
}

func TestRetryWithBackoffThenError(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraInUse, true)
	wake := h.one(ActWake)
	fail := errors.New("usb error")

	for i, want := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		h.done(wake, fail)
		retry := h.one(ActStartTimer)
		if retry.Timer != TimerRetry || retry.Delay != want {
			t.Fatalf("retry %d = %+v, want delay %v", i+1, retry, want)
		}
		h.state(Waking)
		h.fire(retry)
		wake = h.one(ActWake)
	}
	h.done(wake, fail)
	h.state(Error)
	h.none()

	// The next activity change tries again.
	h.send(Event{Kind: EvCamera, Camera: CameraIdle})
	h.state(Parked)
	h.send(Event{Kind: EvCamera, Camera: CameraInUse})
	h.state(Waking)
}

func TestRetrySucceeds(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraInUse, true)
	wake := h.one(ActWake)
	h.done(wake, errors.New("once"))
	h.fire(h.one(ActStartTimer))
	h.done(h.one(ActWake), nil)
	h.state(Active)
}

func TestStaleCommandResultIgnored(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraInUse, true)
	wake := h.one(ActWake)
	h.send(Event{Kind: EvDisconnected})
	h.state(Disconnected)
	h.connect(CameraIdle, true)
	h.state(Parked)
	h.done(wake, nil) // result from before the unplug
	h.none()
	h.state(Parked)
	if !h.m.Parked() {
		t.Fatal("stale result changed the parked flag")
	}
}

func TestDisconnectIgnoresEverythingElse(t *testing.T) {
	h := newHarness(t, defaults())
	for _, k := range []EventKind{EvCamera, EvManualPark, EvManualWake, EvPrivacyOn, EvTimer, EvCommandDone} {
		h.send(Event{Kind: k, Camera: CameraInUse})
		h.none()
		h.state(Disconnected)
	}
}

func TestHardwarePrivacyIsNeverOverridden(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraIdle, false)
	h.send(Event{Kind: EvPrivacyOn})
	if a := h.one(ActSetPrivacy); !a.On {
		t.Fatal("privacy action should turn it on")
	}
	h.state(HardwarePrivacy)

	// An app starts the camera: the firmware would drop privacy, so it is
	// applied again. The lens is not moved.
	h.send(Event{Kind: EvCamera, Camera: CameraInUse})
	if a := h.one(ActSetPrivacy); !a.On {
		t.Fatal("privacy must be re-applied, not removed")
	}
	h.state(HardwarePrivacy)

	h.send(Event{Kind: EvManualWake})
	h.none()
	h.send(Event{Kind: EvManualPark})
	h.none()
	h.state(HardwarePrivacy)

	h.send(Event{Kind: EvPrivacyOff})
	if len(h.acts) == 0 || h.acts[0].Kind != ActSetPrivacy || h.acts[0].On {
		t.Fatalf("actions = %+v, want privacy off first", h.acts)
	}
	h.state(Active)
}

func TestPrivacyFoundOnConnectIsRespected(t *testing.T) {
	h := newHarness(t, defaults())
	h.send(Event{Kind: EvConnected, Camera: CameraInUse, Privacy: true})
	h.state(HardwarePrivacy)
	h.none()
}

func TestWakeFromPrivacyOptIn(t *testing.T) {
	s := defaults()
	s.WakeFromPrivacy = true
	h := newHarness(t, s)
	h.connect(CameraIdle, false)
	h.send(Event{Kind: EvPrivacyOn})
	h.send(Event{Kind: EvCamera, Camera: CameraInUse})
	if a := h.one(ActSetPrivacy); a.On {
		t.Fatal("opt-in should turn privacy off")
	}
	h.state(Active)
}

func TestPrivacyOldTimerDoesNotPark(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraIdle, false)
	timer := h.one(ActStartTimer)
	h.send(Event{Kind: EvPrivacyOn})
	h.fire(timer)
	h.none()
	h.state(HardwarePrivacy)
}

func TestManualParkDuringCallHoldsUntilCallEnds(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraInUse, false)
	h.send(Event{Kind: EvManualPark})
	h.done(h.one(ActPark), nil)
	h.state(ManualOverride) // parked although the camera is in use

	h.send(Event{Kind: EvCamera, Camera: CameraIdle})
	h.state(Parked)
	h.send(Event{Kind: EvCamera, Camera: CameraInUse})
	h.state(Waking) // the next call wakes normally
}

func TestManualWakeWhileIdleHoldsUntilActivityChanges(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraIdle, true)
	h.send(Event{Kind: EvManualWake})
	h.done(h.one(ActWake), nil)
	h.state(ManualOverride)
	h.none() // no park timer while the user holds it up

	h.send(Event{Kind: EvCamera, Camera: CameraInUse})
	h.state(Active)
	h.send(Event{Kind: EvCamera, Camera: CameraIdle})
	h.state(ParkPending)
}

func TestManualParkWhileIdleIsPlainParked(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraIdle, false)
	h.send(Event{Kind: EvManualPark})
	h.done(h.one(ActPark), nil)
	h.state(Parked)
}

func TestManualCommandsIgnoredWhileMoving(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraInUse, true)
	h.one(ActWake)
	h.send(Event{Kind: EvManualPark})
	h.none()
	h.state(Waking)
}

func TestSleepAndWake(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraIdle, false)
	timer := h.one(ActStartTimer)
	h.send(Event{Kind: EvSleep})
	h.state(Suspended)
	h.fire(timer)
	h.none()
	h.send(Event{Kind: EvCamera, Camera: CameraInUse})
	h.none()
	h.state(Suspended)

	h.send(Event{Kind: EvWake})
	h.one(ActResync)
	h.state(Unknown)

	h.connect(CameraIdle, true)
	h.state(Parked)
}

func TestWakeWithoutSleepDoesNothing(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraInUse, false)
	h.send(Event{Kind: EvWake})
	h.none()
	h.state(Active)
}

func TestSettingsChangeRestartsTimer(t *testing.T) {
	h := newHarness(t, defaults())
	h.connect(CameraIdle, false)
	old := h.one(ActStartTimer)

	s := defaults()
	s.ParkDelay = 30 * time.Second
	h.send(Event{Kind: EvSettings, Settings: s})
	fresh := h.one(ActStartTimer)
	if fresh.Delay != 30*time.Second || fresh.Gen == old.Gen {
		t.Fatalf("fresh timer = %+v, old = %+v", fresh, old)
	}
	h.fire(old)
	h.none()

	s.Automation = false
	h.send(Event{Kind: EvSettings, Settings: s})
	h.state(Idle)
	h.fire(fresh)
	h.none()
}

func TestSettingsWhileDisconnected(t *testing.T) {
	h := newHarness(t, defaults())
	s := defaults()
	s.NeverPark = true
	h.send(Event{Kind: EvSettings, Settings: s})
	h.none()
	h.connect(CameraIdle, false)
	h.state(Idle)
}

func TestStateNames(t *testing.T) {
	for s := Disconnected; s <= Error; s++ {
		if s.String() == "invalid" || s.String() == "" {
			t.Fatalf("state %d has no name", s)
		}
	}
	if State(99).String() != "invalid" {
		t.Fatal("out-of-range state should be invalid")
	}
}

// No sequence of events may produce two hardware commands without a result
// in between, and nothing may move while activity is unknown or privacy is held.
func TestInvariantsUnderRandomEvents(t *testing.T) {
	seed := uint64(0x9E3779B97F4A7C15)
	next := func(n int) int {
		seed ^= seed << 13
		seed ^= seed >> 7
		seed ^= seed << 17
		return int(seed % uint64(n))
	}
	m := New(defaults())
	var inFlight *Action
	var timers []Action
	for i := 0; i < 20000; i++ {
		var ev Event
		switch next(12) {
		case 0:
			ev = Event{Kind: EvConnected, Camera: Camera(next(3)), Parked: next(2) == 0, Privacy: next(5) == 0}
			inFlight = nil
		case 1:
			ev = Event{Kind: EvDisconnected}
			inFlight = nil
		case 2, 3, 4:
			ev = Event{Kind: EvCamera, Camera: Camera(next(3))}
		case 5:
			if len(timers) == 0 {
				continue
			}
			a := timers[next(len(timers))]
			ev = Event{Kind: EvTimer, Timer: a.Timer, Gen: a.Gen}
		case 6, 7:
			if inFlight == nil {
				continue
			}
			ev = Event{Kind: EvCommandDone, Gen: inFlight.Gen}
			if next(4) == 0 {
				ev.Err = errors.New("fail")
			}
			inFlight = nil
		case 8:
			ev = Event{Kind: EvManualPark}
		case 9:
			ev = Event{Kind: EvManualWake}
		case 10:
			ev = Event{Kind: []EventKind{EvPrivacyOn, EvPrivacyOff}[next(2)]}
		case 11:
			ev = Event{Kind: []EventKind{EvSleep, EvWake}[next(2)]}
			if ev.Kind == EvSleep {
				inFlight = nil
			}
		}
		manual := ev.Kind == EvManualPark || ev.Kind == EvManualWake
		before := m.Camera()
		for _, a := range m.Handle(ev) {
			switch a.Kind {
			case ActStartTimer:
				timers = append(timers, a)
			case ActPark, ActWake:
				if inFlight != nil && inFlight.Gen == a.Gen && a.Gen == m.gen && ev.Kind != EvTimer {
					t.Fatalf("step %d: second command while one is in flight", i)
				}
				if m.Privacy() {
					t.Fatalf("step %d: moved while hardware privacy is held", i)
				}
				if !manual && ev.Kind != EvTimer && m.Camera() == CameraUnknown && before == CameraUnknown {
					t.Fatalf("step %d: automatic move while activity unknown", i)
				}
				c := a
				inFlight = &c
			}
		}
	}
}

func TestLensDownStaysDownWhenTheCameraStarts(t *testing.T) {
	m := New(Settings{Automation: true, SmartParking: true, AutoWake: true, ParkDelay: time.Second})
	m.Handle(Event{Kind: EvConnected, Camera: CameraInUse})
	if m.State() != Active {
		t.Fatalf("state %v", m.State())
	}
	acts := m.Handle(Event{Kind: EvDown, Down: true})
	if len(acts) != 1 || acts[0].Kind != ActPark {
		t.Fatalf("lens down during a stream: %+v", acts)
	}
	m.Handle(Event{Kind: EvCommandDone, Gen: acts[0].Gen})
	if m.State() != Parked {
		t.Fatalf("state %v, want parked", m.State())
	}
	for _, c := range []Camera{CameraIdle, CameraInUse} {
		if acts := m.Handle(Event{Kind: EvCamera, Camera: c}); len(acts) != 0 || m.State() != Parked {
			t.Fatalf("camera %v moved the lens: %+v, state %v", c, acts, m.State())
		}
	}
	if acts := m.Handle(Event{Kind: EvManualWake}); len(acts) != 0 {
		t.Fatalf("wake left the mode: %+v", acts)
	}
	if acts := m.Handle(Event{Kind: EvHold, Hold: true}); len(acts) != 0 {
		t.Fatalf("microphone use raised the lens: %+v", acts)
	}
	acts = m.Handle(Event{Kind: EvDown, Down: false})
	if len(acts) != 1 || acts[0].Kind != ActWake {
		t.Fatalf("leaving the mode with the camera in use: %+v", acts)
	}
}

func TestLensDownIsRememberedAcrossAReconnect(t *testing.T) {
	m := New(Settings{Automation: true, SmartParking: true, AutoWake: true, ParkDelay: time.Second})
	acts := m.Handle(Event{Kind: EvConnected, Camera: CameraInUse, Down: true})
	if len(acts) != 1 || acts[0].Kind != ActPark {
		t.Fatalf("connected with the mode on: %+v", acts)
	}
}

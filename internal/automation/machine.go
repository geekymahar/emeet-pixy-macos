// Package automation holds the Smart Parking state machine.
//
// The machine is a pure reducer: Handle takes one event and returns the
// actions to carry out. It owns no clock, no goroutine and no hardware, so
// every transition can be tested without a camera. Timers are modelled as an
// action (start) and an event (fired); a generation number makes stale timer
// and command results harmless.
package automation

import "time"

// State is what the service shows to the user.
type State int

const (
	Disconnected    State = iota // no compatible camera
	Unknown                      // connected, camera activity not known: never move
	Idle                         // lens up, camera not in use, nothing scheduled
	ParkPending                  // camera stopped, waiting for the parking timeout
	Parking                      // park command in flight
	Parked                       // lens down by Smart Parking
	Waking                       // wake command in flight
	Active                       // lens up, an app is using the camera
	HardwarePrivacy              // user chose the firmware's Privacy Mode; automation stands back
	ManualOverride               // user parked or woke against current camera activity
	Suspended                    // system is asleep
	Error                        // a hardware command failed after all retries
)

var stateNames = [...]string{
	"disconnected", "unknown", "idle", "parking-pending", "parking", "parked",
	"waking", "active", "hardware-privacy", "manual-override", "suspended", "error",
}

func (s State) String() string {
	if int(s) < len(stateNames) {
		return stateNames[s]
	}
	return "invalid"
}

// Camera is whether any app is using the physical camera.
type Camera int

const (
	CameraUnknown Camera = iota
	CameraIdle
	CameraInUse
)

// Settings are the automation options the machine needs.
type Settings struct {
	Automation      bool          // master switch
	SmartParking    bool          // park when the camera is not in use
	AutoWake        bool          // raise the lens when an app starts the camera
	WakeFromPrivacy bool          // opt-in: leave hardware Privacy Mode when an app starts the camera
	ParkDelay       time.Duration // wait after the camera stops
	NeverPark       bool          // timeout "Never"
}

// MinParkDelay is the shortest wait before parking. Apps often stop and
// restart the stream within a second (for example when changing resolution),
// and each needless park costs two gimbal moves.
const MinParkDelay = time.Second

// MaxRetries is how often a failed park or wake is repeated.
const MaxRetries = 3

// EventKind names an input to the machine.
type EventKind int

const (
	EvConnected    EventKind = iota // device present; Parked, Privacy and Camera carry what was read
	EvDisconnected                  // device gone
	EvCamera                        // camera activity changed (or was re-read)
	EvTimer                         // a timer started by ActStartTimer fired
	EvCommandDone                   // the in-flight park or wake finished; Err tells how
	EvManualPark                    // user asked to park now
	EvManualWake                    // user asked to raise the lens now
	EvPrivacyOn                     // user asked for hardware Privacy Mode
	EvPrivacyOff                    // user asked to leave hardware Privacy Mode
	EvSleep                         // system will sleep
	EvWake                          // system woke
	EvSettings                      // settings changed
	EvHold                          // Hold changed: the lens is wanted up although no app uses the camera
	EvDown                          // Down changed: the user wants the lens down whatever the camera does
)

// TimerKind tells timers apart.
type TimerKind int

const (
	TimerPark TimerKind = iota
	TimerRetry
)

// Event is one input. Only the fields that belong to Kind are read.
type Event struct {
	Kind     EventKind
	Camera   Camera
	Parked   bool
	Privacy  bool
	Hold     bool // with EvConnected and EvHold
	Down     bool // with EvConnected and EvDown
	Timer    TimerKind
	Gen      uint64
	Err      error
	Settings Settings
}

// ActionKind names something the runner must do.
type ActionKind int

const (
	ActPark       ActionKind = iota // remember the position, tilt down; answer with EvCommandDone
	ActWake                         // return to the remembered position; answer with EvCommandDone
	ActStartTimer                   // send EvTimer{Timer, Gen} after Delay
	ActSetPrivacy                   // set hardware Privacy Mode to On
	ActResync                       // re-read device and camera, answer with EvConnected or EvDisconnected
)

// Action is one output.
type Action struct {
	Kind  ActionKind
	Timer TimerKind
	Gen   uint64
	Delay time.Duration
	On    bool
}

type flight int

const (
	flightNone flight = iota
	flightPark
	flightWake
)

type override int

const (
	overrideNone override = iota
	overrideParked
	overrideAwake
)

// Machine is the state machine. The zero value is not usable; call New.
type Machine struct {
	state     State
	settings  Settings
	connected bool
	suspended bool
	camera    Camera
	parked    bool // lens believed to be in the parked zone
	privacy   bool // hardware Privacy Mode held on the user's behalf
	// hold: the lens is wanted up while no app uses the camera, because
	// the user asked for it or because the microphone is in use.
	hold bool
	// down: the user chose the Lens down mode. The lens is parked and stays
	// parked when an app starts the camera, until the user chooses another mode.
	down     bool
	override override
	flight   flight
	retries  int
	gen      uint64
}

// New returns a machine with no device.
func New(s Settings) *Machine {
	return &Machine{state: Disconnected, settings: s}
}

// State returns the current state.
func (m *Machine) State() State { return m.state }

// Connected reports whether a camera is attached.
func (m *Machine) Connected() bool { return m.connected }

// Parked reports whether the lens is believed to be down.
func (m *Machine) Parked() bool { return m.parked }

// Privacy reports whether hardware Privacy Mode is held.
func (m *Machine) Privacy() bool { return m.privacy }

// Hold reports whether the lens is being kept up without a camera session.
func (m *Machine) Hold() bool { return m.hold }

// Down reports whether the Lens down mode is on.
func (m *Machine) Down() bool { return m.down }

// Camera returns the last known camera activity.
func (m *Machine) Camera() Camera { return m.camera }

// Handle applies one event and returns the actions to run, in order.
func (m *Machine) Handle(ev Event) []Action {
	switch ev.Kind {
	case EvSettings:
		m.settings = ev.Settings
		if !m.connected || m.suspended {
			return nil
		}
		if m.state == ParkPending {
			m.state = Idle // restart the timer with the new delay
		}
		return m.evaluate()

	case EvSleep:
		m.suspended = true
		m.state = Suspended
		m.flight = flightNone
		m.gen++
		return nil

	case EvWake:
		if !m.suspended {
			return nil
		}
		m.suspended = false
		m.connected = false
		m.camera = CameraUnknown
		m.state = Unknown
		m.gen++
		return []Action{{Kind: ActResync}}

	case EvConnected:
		if m.suspended {
			return nil
		}
		m.connected = true
		m.parked = ev.Parked
		m.privacy = ev.Privacy
		m.camera = ev.Camera
		m.hold = ev.Hold
		m.down = ev.Down
		m.override = overrideNone
		m.flight = flightNone
		m.retries = 0
		m.state = Idle
		m.gen++
		return m.evaluate()

	case EvDisconnected:
		m.connected = false
		m.flight = flightNone
		m.override = overrideNone
		m.gen++
		if !m.suspended {
			m.state = Disconnected
		}
		return nil
	}

	if !m.connected || m.suspended {
		switch ev.Kind {
		case EvCamera:
			m.camera = ev.Camera // remember it for the next resync
		case EvHold:
			m.hold = ev.Hold
		case EvDown:
			m.down = ev.Down
		}
		return nil
	}

	switch ev.Kind {
	case EvCamera:
		if ev.Camera == m.camera {
			return nil // duplicate
		}
		m.camera = ev.Camera
		m.override = overrideNone // a manual choice lasts until activity changes
		out := m.evaluate()
		if m.privacy && ev.Camera == CameraInUse && m.settings.Automation {
			// The firmware leaves Privacy Mode by itself when an app starts
			// the camera (docs/hardware/verification.md, test 27). The user
			// chose privacy, so it is applied again.
			out = append(out, Action{Kind: ActSetPrivacy, On: true})
		}
		return out

	case EvHold:
		if ev.Hold == m.hold {
			return nil
		}
		m.hold = ev.Hold
		m.override = overrideNone
		return m.evaluate()

	case EvDown:
		if ev.Down == m.down {
			return nil
		}
		m.down = ev.Down
		m.override = overrideNone
		return m.evaluate()

	case EvTimer:
		if ev.Gen != m.gen {
			return nil // stale
		}
		switch {
		case ev.Timer == TimerPark && m.state == ParkPending:
			return m.start(flightPark)
		case ev.Timer == TimerRetry && m.flight == flightPark:
			return []Action{{Kind: ActPark, Gen: m.gen}}
		case ev.Timer == TimerRetry && m.flight == flightWake:
			return []Action{{Kind: ActWake, Gen: m.gen}}
		}
		return nil

	case EvCommandDone:
		if ev.Gen != m.gen || m.flight == flightNone {
			return nil // result of a command that no longer matters
		}
		if ev.Err != nil {
			m.retries++
			if m.retries > MaxRetries {
				m.flight = flightNone
				m.state = Error
				return nil
			}
			return []Action{{Kind: ActStartTimer, Timer: TimerRetry, Gen: m.gen, Delay: backoff(m.retries)}}
		}
		m.parked = m.flight == flightPark
		m.flight = flightNone
		m.state = Idle
		return m.evaluate()

	case EvManualPark:
		if m.privacy || m.flight != flightNone {
			return nil
		}
		m.override = overrideNone
		if m.camera == CameraInUse || m.hold {
			m.override = overrideParked
		}
		if m.parked {
			return m.evaluate()
		}
		return m.start(flightPark)

	case EvManualWake:
		if m.privacy || m.down || m.flight != flightNone {
			return nil // never leave hardware Privacy Mode or the Lens down mode through a wake
		}
		m.override = overrideNone
		if m.camera != CameraInUse {
			m.override = overrideAwake
		}
		if !m.parked {
			return m.evaluate()
		}
		return m.start(flightWake)

	case EvPrivacyOn:
		if m.privacy {
			return nil
		}
		m.privacy = true
		m.override = overrideNone
		if m.flight == flightNone {
			m.state = HardwarePrivacy
			m.gen++
		}
		return []Action{{Kind: ActSetPrivacy, On: true}}

	case EvPrivacyOff:
		if !m.privacy {
			return nil
		}
		m.privacy = false
		return append([]Action{{Kind: ActSetPrivacy, On: false}}, m.evaluate()...)
	}
	return nil
}

// evaluate decides what the steady situation calls for. It runs after every
// change and after every finished command, so a camera change that arrived
// while the gimbal was moving is acted on as soon as the move ends.
func (m *Machine) evaluate() []Action {
	if m.flight != flightNone {
		return nil
	}
	var out []Action
	if m.privacy {
		if !(m.camera == CameraInUse && m.settings.Automation && m.settings.WakeFromPrivacy) {
			m.state = HardwarePrivacy
			m.gen++
			return nil
		}
		m.privacy = false
		out = append(out, Action{Kind: ActSetPrivacy, On: false})
	}

	if m.down && m.settings.Automation {
		if !m.parked {
			return append(out, m.start(flightPark)...)
		}
		m.state = Parked
		m.gen++
		return out
	}

	switch m.camera {
	case CameraInUse:
		switch {
		case m.override == overrideParked:
			m.state = ManualOverride
			m.gen++
		case m.parked && m.settings.Automation && m.settings.AutoWake:
			return append(out, m.start(flightWake)...)
		case m.parked:
			m.state = Parked
			m.gen++
		default:
			m.state = Active
			m.gen++
		}

	case CameraIdle:
		switch {
		case m.override == overrideAwake, m.override == overrideParked:
			m.state = ManualOverride
			m.gen++
		case m.hold && m.settings.Automation && m.parked:
			return append(out, m.start(flightWake)...)
		case m.hold && m.settings.Automation:
			m.state = Idle // lens kept up; any parking timer is void
			m.gen++
		case m.parked:
			m.state = Parked
			m.gen++
		case !m.settings.Automation || !m.settings.SmartParking || m.settings.NeverPark:
			m.state = Idle
			m.gen++
		case m.state == ParkPending:
			// timer already running
		default:
			m.state = ParkPending
			m.gen++
			delay := m.settings.ParkDelay
			if delay < MinParkDelay {
				delay = MinParkDelay
			}
			out = append(out, Action{Kind: ActStartTimer, Timer: TimerPark, Gen: m.gen, Delay: delay})
		}

	default:
		// Activity unknown: do not move the camera in either direction.
		m.state = Unknown
		m.gen++
	}
	return out
}

func (m *Machine) start(f flight) []Action {
	m.flight = f
	m.retries = 0
	m.gen++
	if f == flightPark {
		m.state = Parking
		return []Action{{Kind: ActPark, Gen: m.gen}}
	}
	m.state = Waking
	return []Action{{Kind: ActWake, Gen: m.gen}}
}

// backoff is 1 s, 2 s, 4 s for retries 1, 2, 3.
func backoff(retry int) time.Duration {
	return time.Second << (retry - 1)
}

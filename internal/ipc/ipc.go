// Package ipc is the local control channel between pixyctl and pixyd: one
// JSON request and one JSON response per connection on a Unix socket.
//
// The socket lives in the user's data directory (mode 0700) and is itself
// mode 0600, so only the same user can connect. The command set is fixed;
// there is no way to send raw device bytes through it.
package ipc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"
)

// SocketName is the socket's file name inside the data directory.
const SocketName = "pixyd.sock"

// Commands understood by the service.
const (
	CmdStatus     = "status"
	CmdPark       = "park"
	CmdWake       = "wake"
	CmdPrivacy    = "privacy"    // needs On
	CmdTracking   = "tracking"   // needs On
	CmdAutomation = "automation" // needs On
	CmdDashboard  = "dashboard"  // answers with a one-time sign-in URL
	CmdMove       = "move"       // Arg: left, right, up, down, center
	CmdSavePos    = "save-position"
	CmdLook       = "look"    // Arg: brighter, studio, soft; needs On
	CmdPicture    = "picture" // answers with the picture controls
	// CmdPictureSet sets one picture control by hand. Arg: the control's
	// name, or "all" with no Value. Value: the number; without it the
	// control goes back to automatic (the looks, else the camera default).
	CmdPictureSet = "picture-set"
	CmdStayUp     = "stay-up"         // needs On: keep the lens up until switched off
	CmdMode       = "mode"            // Arg: auto, manual, down, privacy or off
	CmdPosSave    = "position-save"   // Arg: a name. Keeps the current lens position under it
	CmdPosGo      = "position-go"     // Arg: a name. Makes it the saved position and moves there in Manual mode
	CmdPosDelete  = "position-delete" // Arg: a name
	CmdPosManual  = "position-manual" // Arg: a name, or empty for the saved position. Where Manual mode goes
	CmdExtra      = "extra"           // Arg: a name from Extras, Value: one of its values
	CmdGesture    = "gesture"         // On: the camera's own hand gesture control
	CmdAudio      = "audio"           // Arg: noise-cancelling, live or original
	CmdHotkey     = "hotkey"          // Arg: a combination such as ctrl+opt+cmd+U, or empty for none
)

// Request is one command.
type Request struct {
	Cmd string `json:"cmd"`
	On  *bool  `json:"on,omitempty"`
	Arg string `json:"arg,omitempty"`
	// Value is a whole number for commands that take one.
	Value *int `json:"value,omitempty"`
}

// PictureControl is one camera picture control, in the camera's units.
type PictureControl struct {
	Name    string `json:"name"`
	Current int32  `json:"current"`
	Min     int32  `json:"min"`
	Max     int32  `json:"max"`
	Default int32  `json:"default"`
	Target  int32  `json:"target"`
	Manual  bool   `json:"manual"` // set by hand, not by a look
}

// ExtraDef describes one further camera setting: a switch, or a short list.
type ExtraDef struct {
	Name   string
	Label  string
	Help   string
	Values []ExtraValue
}

// ExtraValue is one value an extra setting can have.
type ExtraValue struct {
	V     int
	Name  string // on the command line
	Label string // on the page
}

var onOff = []ExtraValue{{1, "on", "On"}, {0, "off", "Off"}}

// Extras lists the further camera settings, found on real hardware in
// verification session 19. What some of them do to the picture is not
// yet confirmed by a person; the help text says so.
var Extras = []ExtraDef{
	{"tracking-target", "Follow", "What the camera frames in Automatic mode.", []ExtraValue{{1, "face", "Face"}, {2, "half-body", "Half body"}}},
	{"focus-lock", "Focus lock", "Keeps the focus where it is.", onOff},
	{"exposure-lock", "Exposure lock", "Keeps the brightness the camera chose.", onOff},
	{"white-balance-lock", "White balance lock", "Keeps the colour balance the camera chose.", onOff},
	{"on-screen-display", "On-screen display", "The camera's own overlay on the picture. Not yet seen what it shows.", onOff},
	{"gesture-1", "Gesture 1", "One of the camera's hand gestures. Which one is not yet identified.", onOff},
	{"gesture-3", "Gesture 3", "One of the camera's hand gestures. Which one is not yet identified.", onOff},
	{"gesture-0", "Gesture 0", "One of the camera's hand gestures. Which one is not yet identified.", onOff},
}

// Position is a named lens position in whole degrees.
type Position struct {
	Name   string `json:"name"`
	Pan    int    `json:"pan"`
	Tilt   int    `json:"tilt"`
	Active bool   `json:"active,omitempty"`
	Manual bool   `json:"manual,omitempty"` // where Manual mode goes
}

// Status describes the service and the camera. It holds no serial number
// or other unique device identifier.
type Status struct {
	Version            string `json:"version"`
	State              string `json:"state"`
	DeviceConnected    bool   `json:"device_connected"`
	Model              string `json:"model,omitempty"`
	USBID              string `json:"usb_id,omitempty"`
	Camera             string `json:"camera"` // in-use, idle, unknown
	Parked             bool   `json:"parked"`
	HardwarePrivacy    bool   `json:"hardware_privacy"`
	MicPresent         bool   `json:"microphone_present"`
	MicInUse           bool   `json:"microphone_in_use"`
	ControlChannel     string `json:"control_channel"` // ok, busy, unavailable
	Automation         bool   `json:"automation"`
	SmartParking       bool   `json:"smart_parking"`
	Tracking           bool   `json:"tracking_preferred"`
	ParkTimeoutSeconds int    `json:"park_timeout_seconds"`
	// Lens position in whole degrees, when it could be read.
	PositionKnown bool `json:"position_known"`
	PanDegrees    int  `json:"pan_degrees"`
	TiltDegrees   int  `json:"tilt_degrees"`
	// Picture looks that are switched on.
	Brighter    bool `json:"look_brighter"`
	StudioLight bool `json:"look_studio_light"`
	Soften      bool `json:"look_soften"`
	// TrackingPaused: tracking is switched off for a short time because
	// the lens is being positioned by hand.
	TrackingPaused bool `json:"tracking_paused"`
	Vivid          bool `json:"look_vivid"`
	LowLight       bool `json:"look_low_light"`
	// StayUp: the user asked to keep the lens up. LensHeld: the lens is
	// being kept up without a camera session, for that reason or because
	// the microphone is in use and RaiseOnMic is on.
	StayUp     bool `json:"stay_up"`
	LensHeld   bool `json:"lens_held"`
	RaiseOnMic bool `json:"raise_on_microphone"`
	KeepMicOn  bool `json:"keep_microphone_on"`
	// Mode is the one choice the user makes: auto, manual, down, privacy or off.
	Mode string `json:"mode"`
	// Positions are the named lens positions. Active marks the one that is
	// the saved position now.
	Positions []Position `json:"positions,omitempty"`
	// ManualPosition is the name of the position Manual mode goes to, or empty
	// for the saved position.
	ManualPosition string `json:"manual_position,omitempty"`
	// Away: the Mac is locked or its screen sleeps, and the lens is kept
	// down for that reason.
	Away bool `json:"away,omitempty"`
	// Gesture is "on", "off" or empty when it could not be read. AudioMode
	// is "noise-cancelling", "live", "original" or empty.
	Gesture   string `json:"gesture,omitempty"`
	// Extras are the further camera settings that could be read, by name.
	Extras map[string]int `json:"extras,omitempty"`
	AudioMode string `json:"audio_mode,omitempty"`
	// Hotkey is the keyboard shortcut as macOS writes it, or empty.
	Hotkey string `json:"hotkey,omitempty"`
}

// Response answers one request.
type Response struct {
	OK      bool             `json:"ok"`
	Error   string           `json:"error,omitempty"`
	Status  *Status          `json:"status,omitempty"`
	URL     string           `json:"url,omitempty"`
	Picture []PictureControl `json:"picture,omitempty"`
}

// Handler executes a request.
type Handler func(Request) Response

const (
	maxRequestBytes = 4096
	ioTimeout       = 15 * time.Second // privacy and tracking wait for the camera
)

// ErrAlreadyRunning means another service owns the socket.
var ErrAlreadyRunning = errors.New("pixyd is already running")

// Listen claims the socket. A socket left by a crashed service is replaced;
// a live one is left alone and ErrAlreadyRunning is returned.
func Listen(path string) (net.Listener, error) {
	if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
		c.Close()
		return nil, ErrAlreadyRunning
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Serve answers requests until ctx ends, then removes the socket.
func Serve(ctx context.Context, l net.Listener, h Handler, log *slog.Logger) {
	go func() {
		<-ctx.Done()
		l.Close()
	}()
	for {
		conn, err := l.Accept()
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("control socket stopped", "error", err.Error())
			}
			return
		}
		go serveOne(conn, h)
	}
}

func serveOne(conn net.Conn, h Handler) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(ioTimeout))
	resp := Response{Error: "bad request"}
	if req, err := readRequest(conn); err == nil {
		resp = h(req)
	}
	data, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_, _ = conn.Write(append(data, '\n'))
}

func readRequest(conn net.Conn) (Request, error) {
	var req Request
	r := bufio.NewReaderSize(conn, maxRequestBytes)
	line, err := r.ReadSlice('\n')
	if err != nil {
		return req, err // includes requests longer than the buffer
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, err
	}
	return req, nil
}

// ErrNotRunning means no service answered on the socket.
var ErrNotRunning = errors.New("pixyd is not running")

// Call sends one request and returns the answer.
func Call(path string, req Request) (Response, error) {
	var resp Response
	conn, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return resp, ErrNotRunning
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(ioTimeout + 5*time.Second))
	data, err := json.Marshal(req)
	if err != nil {
		return resp, err
	}
	if _, err := conn.Write(append(data, '\n')); err != nil {
		return resp, err
	}
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&resp); err != nil {
		return resp, fmt.Errorf("no valid answer from pixyd: %w", err)
	}
	return resp, nil
}

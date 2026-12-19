//go:build darwin

// Package darwin is the macOS implementation of the hardware interfaces.
// All framework calls live in bridge.m; this file only converts types.
package darwin

/*
#cgo CFLAGS: -fobjc-arc -Wall
#cgo LDFLAGS: -framework Foundation -framework IOKit -framework CoreMediaIO -framework CoreAudio -framework AppKit -framework Carbon
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"unsafe"
)

// Errors returned by hardware calls.
var (
	ErrNotFound = errors.New("no compatible camera found")
	ErrBusy     = errors.New("another app (usually EMEET STUDIO) holds the camera's control channel")
	ErrIO       = errors.New("the camera did not accept the command")
	ErrTimeout  = errors.New("the camera did not answer")
	ErrArgument = errors.New("value not allowed")
)

func toErr(rc C.int) error {
	switch rc {
	case C.PIXY_OK:
		return nil
	case C.PIXY_ERR_NOT_FOUND:
		return ErrNotFound
	case C.PIXY_ERR_BUSY:
		return ErrBusy
	case C.PIXY_ERR_TIMEOUT:
		return ErrTimeout
	case C.PIXY_ERR_ARG:
		return ErrArgument
	default:
		return ErrIO
	}
}

// EventKind is a change reported by macOS.
type EventKind int

const (
	DeviceArrived EventKind = iota + 1
	DeviceRemoved
	CameraChanged
	AudioChanged
	WillSleep
	DidWake
	HotkeyPressed
	Away // the Mac was locked or its screen went to sleep
	Back // unlocked, or the screen woke
)

// PTZ is the gimbal position and limits in arc-seconds (3600 per degree).
type PTZ struct {
	Pan, Tilt        int32
	PanMin, PanMax   int32
	TiltMin, TiltMax int32
}

// Camera is the connected webcam. One command runs at a time.
type Camera struct {
	mu sync.Mutex
}

// Present reports whether a compatible camera is attached, and its USB product ID.
func (c *Camera) Present() (bool, int) {
	var pid C.int
	if C.pixy_present(&pid) != C.PIXY_OK {
		return false, 0
	}
	return true, int(pid)
}

// PTZ reads the gimbal position and limits.
func (c *Camera) PTZ() (PTZ, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var p C.pixy_ptz
	if err := toErr(C.pixy_ptz_get(&p)); err != nil {
		return PTZ{}, err
	}
	return PTZ{
		Pan: int32(p.pan), Tilt: int32(p.tilt),
		PanMin: int32(p.pan_min), PanMax: int32(p.pan_max),
		TiltMin: int32(p.tilt_min), TiltMax: int32(p.tilt_max),
	}, nil
}

// Move sets pan and tilt. Values are clamped to the device limits.
func (c *Camera) Move(pan, tilt int32) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return toErr(C.pixy_ptz_set(C.int32_t(pan), C.int32_t(tilt)))
}

// Range is one picture control: current value, limits and factory default,
// in the device's own units.
type Range struct{ Cur, Min, Max, Def int32 }

// Picture control numbers, matching bridge.h.
const (
	PicBrightness = int(C.PIXY_PIC_BRIGHTNESS)
	PicContrast   = int(C.PIXY_PIC_CONTRAST)
	PicSaturation = int(C.PIXY_PIC_SATURATION)
	PicSharpness  = int(C.PIXY_PIC_SHARPNESS)
	PicBacklight  = int(C.PIXY_PIC_BACKLIGHT)
)

// Picture reads one picture control. ErrNotFound means the camera lacks it.
func (c *Camera) Picture(control int) (Range, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var r C.pixy_range
	if err := toErr(C.pixy_picture_get(C.int(control), &r)); err != nil {
		return Range{}, err
	}
	return Range{Cur: int32(r.cur), Min: int32(r.min), Max: int32(r.max), Def: int32(r.def)}, nil
}

// SetPicture writes one picture control, clamped to the device range.
func (c *Camera) SetPicture(control int, value int32) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return toErr(C.pixy_picture_set(C.int(control), C.int32_t(value)))
}

// Mode reads the camera mode: 0 idle, 1 tracking, 2 privacy, 3 standby.
func (c *Camera) Mode() (uint8, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// The bridge runs a CFRunLoop on the calling thread while it waits.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var m C.uint8_t
	if err := toErr(C.pixy_mode_get(&m)); err != nil {
		return 0, err
	}
	return uint8(m), nil
}

// SetMode writes the camera mode: 0 idle, 1 tracking, 2 privacy.
func (c *Camera) SetMode(mode uint8) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return toErr(C.pixy_mode_set(C.uint8_t(mode)))
}

// Settings on the vendor channel besides the camera mode.
const (
	FeatGesture = int(C.PIXY_FEAT_GESTURE) // 0 off, 1 on
	FeatAudio   = int(C.PIXY_FEAT_AUDIO)   // 1 noise cancelling, 2 live, 3 original

	FeatFocusLock    = int(C.PIXY_FEAT_FOCUS_LOCK)
	FeatExposureLock = int(C.PIXY_FEAT_EXPOSURE_LOCK)
	FeatWhiteLock    = int(C.PIXY_FEAT_WHITE_LOCK)
	FeatOSD          = int(C.PIXY_FEAT_OSD)
	FeatTrackTarget  = int(C.PIXY_FEAT_TRACK_TARGET) // 1 face, 2 half body
	FeatGesture0     = int(C.PIXY_FEAT_GESTURE_0)
	FeatGesture1     = int(C.PIXY_FEAT_GESTURE_1)
	FeatGesture3     = int(C.PIXY_FEAT_GESTURE_3)
)

// Feature reads the gesture switch or the audio mode.
func (c *Camera) Feature(feature int) (uint8, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var v C.uint8_t
	if err := toErr(C.pixy_feature_get(C.int(feature), &v)); err != nil {
		return 0, err
	}
	return uint8(v), nil
}

// SetFeature writes the gesture switch or the audio mode. Values outside
// the documented list are refused.
func (c *Camera) SetFeature(feature int, value uint8) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return toErr(C.pixy_feature_set(C.int(feature), C.uint8_t(value)))
}

// InUse reports whether any app is using the camera. known is false when
// the camera is absent or macOS gave no answer.
func (c *Camera) InUse() (inUse, known bool) {
	switch C.pixy_camera_in_use() {
	case 1:
		return true, true
	case 0:
		return false, true
	default:
		return false, false
	}
}

// Mic reports whether the camera's microphone is present and whether some
// app is recording from it. It never opens the microphone.
func (c *Camera) Mic() (present, inUse bool) {
	var p, u C.int
	C.pixy_mic_state(&p, &u)
	return p != 0, u != 0
}

var (
	sinkMu sync.Mutex
	sink   func(EventKind)
)

// Events starts the macOS listeners and delivers changes to fn. fn is called
// on a system thread and must not block.
func Events(fn func(EventKind)) {
	sinkMu.Lock()
	sink = fn
	sinkMu.Unlock()
	C.pixy_start_events()
}

//export pixyGoEvent
func pixyGoEvent(kind C.int) {
	sinkMu.Lock()
	fn := sink
	sinkMu.Unlock()
	if fn != nil {
		fn(EventKind(kind))
	}
}

// SetHotkey registers the keyboard shortcut, replacing the one before. A
// negative code removes it. It waits for RunMain to be running.
func SetHotkey(code, mods int) error {
	return toErr(C.pixy_hotkey_set(C.int(code), C.int(mods)))
}

// HotkeyTaken reports whether a combination is already in use: 0 free, 1 by
// a macOS system shortcut, 2 by another app. A shortcut that only exists in
// one app's menus cannot be seen from here.
func HotkeyTaken(code, mods int) int { return int(C.pixy_hotkey_taken(C.int(code), C.int(mods))) }

var (
	menuMu   sync.Mutex
	menuSink func(tag int)
)

// MenuItem is one line of the menu bar menu.
type MenuItem struct {
	Tag                         int
	Title                       string
	Checked, Disabled           bool
	Separator, Submenu, EndMenu bool
}

// SetMenu shows the menu bar icon with these items, or removes it when
// items is nil. symbol is an SF Symbols name. onPick is called with the
// tag of a chosen item.
func SetMenu(symbol, tip string, items []MenuItem, onPick func(tag int)) {
	menuMu.Lock()
	menuSink = onPick
	menuMu.Unlock()
	if items == nil {
		C.pixy_menu_set(nil, nil, nil)
		return
	}
	var b strings.Builder
	clean := strings.NewReplacer("\t", " ", "\n", " ")
	for _, it := range items {
		flags := "-"
		for _, f := range []struct {
			on   bool
			flag string
		}{{it.Checked, "c"}, {it.Disabled, "d"}, {it.Separator, "s"}, {it.Submenu, "m"}, {it.EndMenu, "e"}} {
			if f.on {
				flags += f.flag
			}
		}
		fmt.Fprintf(&b, "%d\t%s\t%s\n", it.Tag, flags, clean.Replace(it.Title))
	}
	cs, ct, cm := C.CString(symbol), C.CString(tip), C.CString(b.String())
	defer C.free(unsafe.Pointer(cs))
	defer C.free(unsafe.Pointer(ct))
	defer C.free(unsafe.Pointer(cm))
	C.pixy_menu_set(cs, ct, cm)
}

//export pixyGoMenu
func pixyGoMenu(tag C.int) {
	menuMu.Lock()
	fn := menuSink
	menuMu.Unlock()
	if fn != nil {
		go fn(int(tag))
	}
}

// RunMain runs the macOS event loop. It must be called on the main thread
// and does not return.
func RunMain() { C.pixy_run_main() }

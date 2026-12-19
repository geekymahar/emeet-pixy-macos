// Package picture turns the user's "look" choices into values for the
// camera's own picture controls (brightness, contrast, saturation,
// sharpness, backlight compensation).
//
// These are settings inside the camera, so every app sees the same picture.
// Nothing here processes video: there is no face detection and no real
// retouching. "Soften" only lowers the camera's sharpening.
package picture

// Control numbers match the bridge (internal/platform/darwin/bridge.h).
const (
	Brightness = 1
	Contrast   = 2
	Saturation = 3
	Sharpness  = 4
	Backlight  = 5

	Zoom         = 6
	FocusAuto    = 7 // 0 by hand, 1 automatic
	Focus        = 8
	ExposureAuto = 9 // 0 by hand, 1 automatic
	Exposure     = 10
	Gain         = 11
	WhiteAuto    = 12 // 0 by hand, 1 automatic
	White        = 13
	Hue          = 14
	Gamma        = 15
	Flicker      = 16 // 0 off, 1 50 Hz, 2 60 Hz
)

// Controls lists every control with its name, in display order.
var Controls = []struct {
	ID   int
	Name string
}{
	{Brightness, "brightness"}, {Contrast, "contrast"}, {Saturation, "saturation"},
	{Sharpness, "sharpness"}, {Backlight, "backlight"},
	{Zoom, "zoom"},
	// A switch comes before the value it governs, so that the camera is in
	// the right state when the value is written.
	{FocusAuto, "focus-auto"}, {Focus, "focus"},
	{ExposureAuto, "exposure-auto"}, {Exposure, "exposure"}, {Gain, "gain"},
	{WhiteAuto, "white-balance-auto"}, {White, "white-balance"},
	{Hue, "hue"}, {Gamma, "gamma"}, {Flicker, "flicker"},
}

// Governor returns the automatic switch that must be off (0) before a
// control can be set by hand, or 0 when there is none.
func Governor(control int) int {
	switch control {
	case Focus:
		return FocusAuto
	case Exposure, Gain:
		return ExposureAuto
	case White:
		return WhiteAuto
	}
	return 0
}

// Range is one control as the camera reports it, in the camera's units.
type Range struct{ Cur, Min, Max, Def int32 }

// Look is what the user switched on. With everything off, every control
// returns to the camera's factory default.
type Look struct {
	Brighter    bool `json:"brighter"`
	StudioLight bool `json:"studio_light"`
	Soften      bool `json:"soften"`
	Vivid       bool `json:"vivid"`
	LowLight    bool `json:"low_light"`
	// Manual holds values the user set by hand. A control set by hand
	// ignores the looks above; the others still follow them.
	Manual Manual `json:"manual"`
}

// Override is one control set by hand, in the camera's units.
type Override struct {
	On    bool  `json:"on"`
	Value int32 `json:"value"`
}

// Manual is the set of hand-set controls.
type Manual struct {
	Brightness Override `json:"brightness"`
	Contrast   Override `json:"contrast"`
	Saturation Override `json:"saturation"`
	Sharpness  Override `json:"sharpness"`
	Backlight  Override `json:"backlight"`

	Zoom         Override `json:"zoom"`
	FocusAuto    Override `json:"focus_auto"`
	Focus        Override `json:"focus"`
	ExposureAuto Override `json:"exposure_auto"`
	Exposure     Override `json:"exposure"`
	Gain         Override `json:"gain"`
	WhiteAuto    Override `json:"white_balance_auto"`
	White        Override `json:"white_balance"`
	Hue          Override `json:"hue"`
	Gamma        Override `json:"gamma"`
	Flicker      Override `json:"flicker"`
}

// Of returns the hand-set value of a control.
func (m *Manual) Of(control int) *Override {
	switch control {
	case Brightness:
		return &m.Brightness
	case Contrast:
		return &m.Contrast
	case Saturation:
		return &m.Saturation
	case Sharpness:
		return &m.Sharpness
	case Backlight:
		return &m.Backlight
	case Zoom:
		return &m.Zoom
	case FocusAuto:
		return &m.FocusAuto
	case Focus:
		return &m.Focus
	case ExposureAuto:
		return &m.ExposureAuto
	case Exposure:
		return &m.Exposure
	case Gain:
		return &m.Gain
	case WhiteAuto:
		return &m.WhiteAuto
	case White:
		return &m.White
	case Hue:
		return &m.Hue
	case Gamma:
		return &m.Gamma
	case Flicker:
		return &m.Flicker
	}
	return nil
}

// Set stores a value set by hand. Setting a governed value (focus,
// exposure, gain, white balance) also switches its automatic switch off;
// switching an automatic switch on releases the values it governs.
func (m *Manual) Set(control int, value int32) {
	o := m.Of(control)
	if o == nil {
		return
	}
	*o = Override{On: true, Value: value}
	if g := Governor(control); g != 0 {
		*m.Of(g) = Override{On: true, Value: 0}
	}
	if value != 0 {
		m.release(control)
	}
}

// Clear hands a control back. For a governed value or its switch, the
// switch and everything it governs are handed back together. It returns
// the controls that should now be written back to the camera's default.
func (m *Manual) Clear(control int) []int {
	if m.Of(control) == nil {
		return nil
	}
	if control <= Backlight {
		*m.Of(control) = Override{}
		return nil // the looks decide again
	}
	if g := Governor(control); g != 0 {
		control = g
	}
	*m.Of(control) = Override{}
	m.release(control)
	return []int{control}
}

// release clears the values an automatic switch governs.
func (m *Manual) release(governor int) {
	for _, c := range Controls {
		if Governor(c.ID) == governor {
			*m.Of(c.ID) = Override{}
		}
	}
}

// ID returns the control number for a name, or 0.
func ID(name string) int {
	for _, c := range Controls {
		if c.Name == name {
			return c.ID
		}
	}
	return 0
}

// shift moves from the default towards max (frac > 0) or min (frac < 0) by
// that fraction of the available room.
func shift(r Range, frac float64) float64 {
	if frac >= 0 {
		return frac * float64(r.Max-r.Def)
	}
	return frac * float64(r.Def-r.Min)
}

// Target is the value a control should have for a look. It always lies
// inside the range the camera reported.
func Target(control int, r Range, l Look) int32 {
	if r.Min > r.Max {
		return r.Cur // nonsense range: change nothing
	}
	if o := l.Manual.Of(control); o != nil && o.On {
		return min(max(o.Value, r.Min), r.Max)
	}
	if control > Backlight {
		// Zoom, focus, exposure, white balance and the like are left as
		// the camera has them unless the user set them by hand.
		return min(max(r.Cur, r.Min), r.Max)
	}
	v := float64(r.Def)
	switch control {
	case Brightness:
		if l.Brighter {
			v += shift(r, 0.22)
		}
		if l.LowLight {
			v += shift(r, 0.30)
		}
		if l.StudioLight {
			v += shift(r, 0.12)
		}
	case Contrast:
		if l.StudioLight {
			v += shift(r, 0.10)
		}
		if l.Soften {
			v += shift(r, -0.06)
		}
		if l.Vivid {
			v += shift(r, 0.12)
		}
		if l.LowLight {
			v += shift(r, -0.08)
		}
	case Saturation:
		if l.StudioLight {
			v += shift(r, 0.06)
		}
		if l.Vivid {
			v += shift(r, 0.25)
		}
	case Sharpness:
		if l.Soften {
			v += shift(r, -0.75)
		}
	case Backlight:
		if l.StudioLight || l.LowLight {
			v = float64(r.Max)
		}
	}
	out := int32(v + 0.5)
	if v < 0 {
		out = int32(v - 0.5)
	}
	return min(max(out, r.Min), r.Max)
}

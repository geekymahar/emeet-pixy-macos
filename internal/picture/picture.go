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
)

// Controls lists every control with its name, in display order.
var Controls = []struct {
	ID   int
	Name string
}{
	{Brightness, "brightness"}, {Contrast, "contrast"}, {Saturation, "saturation"},
	{Sharpness, "sharpness"}, {Backlight, "backlight"},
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
	}
	return nil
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

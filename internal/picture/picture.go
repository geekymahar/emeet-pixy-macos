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
	v := float64(r.Def)
	switch control {
	case Brightness:
		if l.Brighter {
			v += shift(r, 0.22)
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
	case Saturation:
		if l.StudioLight {
			v += shift(r, 0.06)
		}
	case Sharpness:
		if l.Soften {
			v += shift(r, -0.75)
		}
	case Backlight:
		if l.StudioLight {
			v = float64(r.Max)
		}
	}
	out := int32(v + 0.5)
	if v < 0 {
		out = int32(v - 0.5)
	}
	return min(max(out, r.Min), r.Max)
}

package picture

import "testing"

var (
	byte255   = Range{Cur: 128, Min: 0, Max: 255, Def: 128}
	backlight = Range{Cur: 1, Min: 1, Max: 2, Def: 1}
)

func rangeOf(c int) Range {
	if c == Backlight {
		return backlight
	}
	return byte255
}

func TestEverythingOffIsTheFactoryDefault(t *testing.T) {
	for _, c := range Controls {
		if got := Target(c.ID, rangeOf(c.ID), Look{}); got != rangeOf(c.ID).Def {
			t.Errorf("%s = %d, want default", c.Name, got)
		}
	}
}

func TestLooksMoveTheRightControlsTheRightWay(t *testing.T) {
	if Target(Brightness, byte255, Look{Brighter: true}) <= 128 {
		t.Error("brighter does not raise brightness")
	}
	studio := Look{StudioLight: true}
	if Target(Brightness, byte255, studio) <= 128 || Target(Contrast, byte255, studio) <= 128 || Target(Backlight, backlight, studio) != 2 {
		t.Error("studio light does not raise brightness, contrast and backlight compensation")
	}
	if Target(Sharpness, byte255, Look{Soften: true}) >= 64 {
		t.Error("soften does not lower sharpness clearly")
	}
	if Target(Sharpness, byte255, studio) != 128 || Target(Saturation, byte255, Look{Soften: true}) != 128 {
		t.Error("a look changes a control it should leave alone")
	}
	both := Target(Brightness, byte255, Look{Brighter: true, StudioLight: true})
	if both <= Target(Brightness, byte255, Look{Brighter: true}) {
		t.Error("looks do not add up")
	}
}

func TestTargetStaysInsideAnyRange(t *testing.T) {
	ranges := []Range{
		byte255, backlight,
		{Min: -64, Max: 64, Def: 0}, {Min: 0, Max: 0, Def: 0}, {Min: 10, Max: 20, Def: 20}, {Min: 10, Max: 20, Def: 10},
		{Min: -32768, Max: 32767, Def: 0},
	}
	looks := []Look{{}, {Brighter: true}, {StudioLight: true}, {Soften: true}, {Brighter: true, StudioLight: true, Soften: true}}
	for _, r := range ranges {
		for _, l := range looks {
			for _, c := range Controls {
				if got := Target(c.ID, r, l); got < r.Min || got > r.Max {
					t.Errorf("control %s range %+v look %+v: %d is outside", c.Name, r, l, got)
				}
			}
		}
	}
	odd := Range{Cur: 7, Min: 50, Max: 10, Def: 30}
	if got := Target(Brightness, odd, Look{Brighter: true}); got != 7 {
		t.Errorf("nonsense range changed the value to %d", got)
	}
}

func TestHandSetValueWinsOverLooksAndIsClamped(t *testing.T) {
	r := Range{Cur: 128, Min: 0, Max: 255, Def: 128}
	l := Look{Brighter: true, StudioLight: true}
	l.Manual.Brightness = Override{On: true, Value: 90}
	if got := Target(Brightness, r, l); got != 90 {
		t.Fatalf("brightness = %d, want the hand-set 90", got)
	}
	if got, auto := Target(Contrast, r, l), Target(Contrast, r, Look{StudioLight: true}); got != auto {
		t.Fatalf("contrast = %d, want it to keep following the looks (%d)", got, auto)
	}
	l.Manual.Brightness.Value = 9000
	if got := Target(Brightness, r, l); got != 255 {
		t.Fatalf("out-of-range hand value gave %d, want 255", got)
	}
	l.Manual.Brightness = Override{}
	if got, auto := Target(Brightness, r, l), Target(Brightness, r, Look{Brighter: true, StudioLight: true}); got != auto {
		t.Fatalf("back to auto gave %d, want %d", got, auto)
	}
}

func TestNewLooksStayInsideTheRange(t *testing.T) {
	for _, c := range Controls {
		for _, r := range []Range{{128, 0, 255, 128}, {1, 1, 2, 1}, {250, 0, 255, 250}} {
			if got := Target(c.ID, r, Look{Vivid: true, LowLight: true, Brighter: true, StudioLight: true}); got < r.Min || got > r.Max {
				t.Errorf("%s in %+v = %d", c.Name, r, got)
			}
		}
	}
}

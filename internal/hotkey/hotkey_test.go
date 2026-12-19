package hotkey

import "testing"

func TestParseAcceptsTheFixedSetOnly(t *testing.T) {
	k, err := Parse(" Control+option+CMD+u ")
	if err != nil || k.Code != 32 || k.Mods != Ctrl|Opt|Cmd || k.String() != "ctrl+opt+cmd+U" || k.Symbols() != "\u2303\u2325\u2318U" {
		t.Fatalf("got %+v, %v", k, err)
	}
	if k, err := Parse("shift+cmd+F5"); err != nil || k.Code != 96 {
		t.Fatalf("F-key: %+v, %v", k, err)
	}
	for _, bad := range []string{"", "U", "cmd+U", "cmd+cmd+U", "ctrl+opt", "ctrl+opt+space", "ctrl+opt+UU", "ctrl+opt+53", "hyper+opt+U", "ctrl+opt+shift+cmd+fn+U", "ctrl+opt+\u00e9"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

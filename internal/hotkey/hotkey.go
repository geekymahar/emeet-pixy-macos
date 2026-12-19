// Package hotkey reads and writes a keyboard shortcut such as
// "ctrl+opt+cmd+U". It only knows a fixed set of keys, so a settings file
// cannot register an arbitrary key code.
package hotkey

import (
	"errors"
	"fmt"
	"strings"
)

// Modifier bits, as the macOS bridge expects them.
const (
	Ctrl = 1 << iota
	Opt
	Shift
	Cmd
)

// Key is a parsed shortcut. Code is the macOS virtual key code of the key's
// position on a US keyboard.
type Key struct {
	Code int
	Mods int
	Name string // the key: A to Z, 0 to 9, F1 to F12
}

var codes = map[string]int{
	"A": 0, "S": 1, "D": 2, "F": 3, "H": 4, "G": 5, "Z": 6, "X": 7, "C": 8, "V": 9, "B": 11, "Q": 12, "W": 13,
	"E": 14, "R": 15, "Y": 16, "T": 17, "1": 18, "2": 19, "3": 20, "4": 21, "6": 22, "5": 23, "9": 25, "7": 26,
	"8": 28, "0": 29, "O": 31, "U": 32, "I": 34, "P": 35, "L": 37, "J": 38, "K": 40, "N": 45, "M": 46,
	"F1": 122, "F2": 120, "F3": 99, "F4": 118, "F5": 96, "F6": 97, "F7": 98, "F8": 100, "F9": 101, "F10": 109, "F11": 103, "F12": 111,
}

var mods = []struct {
	word   string
	bit    int
	symbol string
}{{"ctrl", Ctrl, "\u2303"}, {"opt", Opt, "\u2325"}, {"shift", Shift, "\u21e7"}, {"cmd", Cmd, "\u2318"}}

// ErrFormat explains what a shortcut must look like.
var ErrFormat = errors.New("a shortcut needs at least two of Control, Option, Shift and Command, plus one letter, digit or F-key")

// Parse reads a shortcut. The empty string is not a shortcut; callers treat
// it as "none" before calling Parse.
func Parse(s string) (Key, error) {
	var k Key
	parts := strings.Split(strings.ToLower(strings.TrimSpace(s)), "+")
	if len(parts) < 3 || len(parts) > 5 {
		return Key{}, ErrFormat
	}
	for _, p := range parts[:len(parts)-1] {
		bit := 0
		for _, m := range mods {
			if p == m.word || (p == "control" && m.bit == Ctrl) || (p == "option" && m.bit == Opt) || (p == "alt" && m.bit == Opt) || (p == "command" && m.bit == Cmd) {
				bit = m.bit
			}
		}
		if bit == 0 || k.Mods&bit != 0 {
			return Key{}, ErrFormat
		}
		k.Mods |= bit
	}
	k.Name = strings.ToUpper(parts[len(parts)-1])
	code, ok := codes[k.Name]
	if !ok {
		return Key{}, fmt.Errorf("%q is not a key this shortcut can use: %w", parts[len(parts)-1], ErrFormat)
	}
	k.Code = code
	return k, nil
}

// String is the form kept in the settings file, for example "ctrl+opt+cmd+U".
func (k Key) String() string {
	var b strings.Builder
	for _, m := range mods {
		if k.Mods&m.bit != 0 {
			b.WriteString(m.word + "+")
		}
	}
	return b.String() + k.Name
}

// Symbols is the form macOS menus use, for example "⌃⌥⌘U".
func (k Key) Symbols() string {
	var b strings.Builder
	for _, m := range mods {
		if k.Mods&m.bit != 0 {
			b.WriteString(m.symbol)
		}
	}
	return b.String() + k.Name
}

// Package keys turns computer-use key names ("ctrl+shift+t", "Return", "pagedown") and typed text into X11 keysyms,
// and finds the keycode and shift level that produce a keysym in a keyboard mapping. It has no X dependency, so the
// guest's input code and its tests share it.
package keys

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Keysyms the parser and Type use.
const (
	Return    = 0xff0d
	Tab       = 0xff09
	ShiftL    = 0xffe1
	ControlL  = 0xffe3
	AltL      = 0xffe9
	SuperL    = 0xffeb
	NoSymbol  = 0
	unicodeKS = 0x01000000
)

var named = map[string]uint32{
	"return": Return, "enter": Return, "kp_enter": 0xff8d,
	"tab": Tab, "escape": 0xff1b, "esc": 0xff1b,
	"backspace": 0xff08, "delete": 0xffff, "del": 0xffff, "insert": 0xff63,
	"home": 0xff50, "end": 0xff57,
	"left": 0xff51, "up": 0xff52, "right": 0xff53, "down": 0xff54,
	"arrowleft": 0xff51, "arrowup": 0xff52, "arrowright": 0xff53, "arrowdown": 0xff54,
	"page_up": 0xff55, "pageup": 0xff55, "prior": 0xff55,
	"page_down": 0xff56, "pagedown": 0xff56, "next": 0xff56,
	"space": 0x20, "menu": 0xff67, "print": 0xff61, "caps_lock": 0xffe5,
	"shift": ShiftL, "shift_l": ShiftL, "shift_r": 0xffe2,
	"ctrl": ControlL, "control": ControlL, "control_l": ControlL, "control_r": 0xffe4,
	"alt": AltL, "alt_l": AltL, "alt_r": 0xffea, "meta": 0xffe7,
	"super": SuperL, "super_l": SuperL, "cmd": SuperL, "win": SuperL,
	"minus": '-', "plus": '+', "equal": '=', "comma": ',', "period": '.', "slash": '/',
}

func init() {
	for i := 1; i <= 12; i++ {
		named[fmt.Sprintf("f%d", i)] = uint32(0xffbe + i - 1)
	}
}

// IsModifier is whether ks is a modifier keysym.
func IsModifier(ks uint32) bool { return ks >= 0xffe1 && ks <= 0xffee }

// Rune is the keysym for one character of typed text.
func Rune(r rune) uint32 {
	switch {
	case r == '\n' || r == '\r':
		return Return
	case r == '\t':
		return Tab
	case r >= 0x20 && r <= 0x7e, r >= 0xa0 && r <= 0xff:
		return uint32(r)
	}
	return unicodeKS | uint32(r)
}

// Parse reads one xdotool-style chord like "ctrl+shift+t" or "Return" into keysyms, modifiers first in the order
// given. Names are case-insensitive except single characters, which are typed as is ("A" is shift+a).
func Parse(chord string) ([]uint32, error) {
	if chord == "" {
		return nil, fmt.Errorf("keys: empty chord")
	}
	var parts []string
	if chord == "+" {
		parts = []string{"+"}
	} else {
		parts = strings.Split(chord, "+")
		// "ctrl++" means ctrl and the plus key.
		if strings.HasSuffix(chord, "++") {
			parts = append(parts[:len(parts)-2], "+")
		}
	}
	out := make([]uint32, 0, len(parts))
	for i, p := range parts {
		if p == "" {
			return nil, fmt.Errorf("keys: empty key in %q", chord)
		}
		ks, err := one(p)
		if err != nil {
			return nil, err
		}
		if i < len(parts)-1 && !IsModifier(ks) {
			return nil, fmt.Errorf("keys: %q in %q is not a modifier", p, chord)
		}
		out = append(out, ks)
	}
	return out, nil
}

func one(name string) (uint32, error) {
	if utf8.RuneCountInString(name) == 1 {
		r, _ := utf8.DecodeRuneInString(name)
		return Rune(r), nil
	}
	if ks, ok := named[strings.ToLower(name)]; ok {
		return ks, nil
	}
	return 0, fmt.Errorf("keys: unknown key %q", name)
}

// Map is a keyboard mapping as X's GetKeyboardMapping returns it: PerCode keysyms for each keycode from Min.
type Map struct {
	Min     int
	PerCode int
	Syms    []uint32
}

// Lookup is the keycode that makes ks and whether it needs shift: level 0 is unshifted, level 1 shifted. Lower
// keycodes win, so the main keyboard beats the keypad.
func (m Map) Lookup(ks uint32) (code int, shift, ok bool) {
	if m.PerCode <= 0 {
		return 0, false, false
	}
	for level := 0; level < 2 && level < m.PerCode; level++ {
		for i := 0; i+level < len(m.Syms); i += m.PerCode {
			if m.Syms[i+level] == ks {
				return m.Min + i/m.PerCode, level == 1, true
			}
		}
	}
	return 0, false, false
}

// Spare is a keycode with no keysym at all, for binding a keysym the map lacks. Highest first, away from real keys.
func (m Map) Spare() (int, bool) {
	if m.PerCode <= 0 {
		return 0, false
	}
	for i := len(m.Syms)/m.PerCode - 1; i >= 0; i-- {
		empty := true
		for _, s := range m.Syms[i*m.PerCode : (i+1)*m.PerCode] {
			if s != NoSymbol {
				empty = false
				break
			}
		}
		if empty {
			return m.Min + i, true
		}
	}
	return 0, false
}

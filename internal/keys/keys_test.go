package keys

import (
	"slices"
	"testing"
)

func TestParse(t *testing.T) {
	cases := map[string][]uint32{
		"Return":       {Return},
		"enter":        {Return},
		"ctrl+a":       {ControlL, 'a'},
		"ctrl+shift+T": {ControlL, ShiftL, 'T'},
		"super":        {SuperL},
		"F5":           {0xffc2},
		"ctrl++":       {ControlL, '+'},
		"+":            {'+'},
		"alt+Tab":      {AltL, Tab},
		"Page_Down":    {0xff56},
		"é":            {0xe9},
		"ctrl+€":       {ControlL, unicodeKS | 0x20ac},
	}
	for in, want := range cases {
		got, err := Parse(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: got %#x want %#x", in, got, want)
		}
	}
	for _, bad := range []string{"", "ctrl+", "a+b", "nosuchkey", "ctrl++a"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestRune(t *testing.T) {
	if Rune('\n') != Return || Rune('\t') != Tab || Rune('a') != 'a' || Rune('ü') != 0xfc || Rune('日') != unicodeKS|0x65e5 {
		t.Fatal("rune mapping")
	}
}

func TestLookup(t *testing.T) {
	// Keycodes 8..11, two levels each: 8 a/A, 9 1/!, 10 empty, 11 Return.
	m := Map{Min: 8, PerCode: 2, Syms: []uint32{'a', 'A', '1', '!', 0, 0, Return, 0}}
	check := func(ks uint32, code int, shift, ok bool) {
		t.Helper()
		c, s, o := m.Lookup(ks)
		if c != code || s != shift || o != ok {
			t.Errorf("%#x: got %d %v %v", ks, c, s, o)
		}
	}
	check('a', 8, false, true)
	check('A', 8, true, true)
	check('!', 9, true, true)
	check(Return, 11, false, true)
	check('z', 0, false, false)
	if c, ok := m.Spare(); !ok || c != 10 {
		t.Errorf("spare %d %v", c, ok)
	}
	if _, ok := (Map{Min: 8, PerCode: 1, Syms: []uint32{'a'}}).Spare(); ok {
		t.Error("no spare expected")
	}
	if _, _, ok := (Map{}).Lookup('a'); ok {
		t.Error("empty map")
	}
}

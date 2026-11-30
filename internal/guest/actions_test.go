package guest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"deskbox/internal/proto"
)

type fake struct{ log []string }

func (f *fake) add(s string, a ...any) error   { f.log = append(f.log, fmt.Sprintf(s, a...)); return nil }
func (f *fake) Move(x, y int) error            { return f.add("move %d,%d", x, y) }
func (f *fake) Button(b byte, down bool) error { return f.add("button %d %v", b, down) }
func (f *fake) Click(b byte, n int) error      { return f.add("click %d x%d", b, n) }
func (f *fake) Chord(s []uint32) error         { return f.add("chord %#x", s) }
func (f *fake) Hold(s []uint32, d time.Duration) error {
	return f.add("hold %#x %v", s, d)
}
func (f *fake) Type(t string, _ time.Duration) error { return f.add("type %q", t) }
func (f *fake) Screenshot() ([]byte, error)          { f.add("shot"); return []byte("png"), nil }
func (f *fake) Cursor() (int, int, error)            { return 3, 4, nil }
func (f *fake) Key(s uint32, down bool) error        { return f.add("key %#x %v", s, down) }

func run(t *testing.T, a proto.Action) (*fake, proto.Response, error) {
	t.Helper()
	f := &fake{}
	var slept time.Duration
	r, err := Run(f, a, func(d time.Duration) { slept += d })
	if slept > 0 {
		f.add("slept %v", slept)
	}
	return f, r, err
}

func TestActions(t *testing.T) {
	cases := []struct {
		a    proto.Action
		want string
	}{
		{proto.Action{Action: "screenshot"}, "shot"},
		{proto.Action{Action: "mouse_move", Coordinate: []int{5, 6}}, "move 5,6"},
		{proto.Action{Action: "left_click", Coordinate: []int{1, 2}}, "move 1,2|click 1 x1"},
		{proto.Action{Action: "left_click"}, "click 1 x1"},
		{proto.Action{Action: "right_click"}, "click 3 x1"},
		{proto.Action{Action: "middle_click"}, "click 2 x1"},
		{proto.Action{Action: "double_click"}, "click 1 x2"},
		{proto.Action{Action: "triple_click"}, "click 1 x3"},
		{proto.Action{Action: "left_click", Text: "shift"}, "key 0xffe1 true|click 1 x1|key 0xffe1 false"},
		{proto.Action{Action: "left_mouse_down"}, "button 1 true"},
		{proto.Action{Action: "left_mouse_up", Coordinate: []int{9, 9}}, "move 9,9|button 1 false"},
		{proto.Action{Action: "key", Text: "ctrl+a Delete"}, "chord [0xffe3 0x61]|chord [0xffff]"},
		{proto.Action{Action: "hold_key", Text: "shift", Duration: 0.5}, "hold [0xffe1] 500ms"},
		{proto.Action{Action: "type", Text: "hi"}, `type "hi"`},
		{proto.Action{Action: "scroll", ScrollDirection: "down"}, "click 5 x3"},
		{proto.Action{Action: "scroll", ScrollDirection: "left", ScrollAmount: 2, Coordinate: []int{1, 1}}, "move 1,1|click 6 x2"},
		{proto.Action{Action: "wait", Duration: 99}, "slept 10s"},
		{proto.Action{Action: "navigate", URL: "http://a.test/"}, `chord [0xffe3 0x6c]|type "http://a.test/"|chord [0xff0d]|slept 100ms`},
	}
	for _, c := range cases {
		f, _, err := run(t, c.a)
		if err != nil {
			t.Errorf("%s: %v", c.a.Action, err)
			continue
		}
		if got := strings.Join(f.log, "|"); got != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.a, got, c.want)
		}
	}
}

func TestDrag(t *testing.T) {
	f, _, err := run(t, proto.Action{Action: "left_click_drag", StartCoordinate: []int{0, 0}, Coordinate: []int{100, 50}})
	if err != nil {
		t.Fatal(err)
	}
	if f.log[0] != "move 0,0" || f.log[1] != "button 1 true" || f.log[len(f.log)-2] != "move 100,50" || f.log[len(f.log)-1] != "button 1 false" {
		t.Fatalf("drag log %v", f.log)
	}
}

func TestResults(t *testing.T) {
	_, r, err := run(t, proto.Action{Action: "screenshot"})
	if err != nil || string(r.Image) != "png" {
		t.Fatalf("screenshot %v %v", r, err)
	}
	_, r, err = run(t, proto.Action{Action: "cursor_position"})
	if err != nil || r.Cursor[0] != 3 || r.Cursor[1] != 4 {
		t.Fatalf("cursor %v %v", r, err)
	}
}

func TestErrors(t *testing.T) {
	bad := []proto.Action{
		{Action: "nope"},
		{Action: "mouse_move"},
		{Action: "mouse_move", Coordinate: []int{1}},
		{Action: "left_click_drag", Coordinate: []int{1, 1}},
		{Action: "key"},
		{Action: "key", Text: "ctrl+nosuch"},
		{Action: "scroll", ScrollDirection: "sideways"},
		{Action: "scroll", ScrollDirection: "up", ScrollAmount: 1000},
		{Action: "left_click", Text: "a"},
		{Action: "navigate"},
		{Action: "navigate", URL: "http://x\nevil"},
		{Action: "type", Text: strings.Repeat("x", MaxText+1)},
	}
	for _, a := range bad {
		if _, _, err := run(t, a); err == nil {
			t.Errorf("%+v: want error", a)
		}
	}
}

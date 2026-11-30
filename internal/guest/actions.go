// Package guest runs computer-use actions inside the sandbox. Run maps one proto.Action onto a Desktop; the guest
// binary backs Desktop with the sandbox's X server.
package guest

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"deskbox/internal/keys"
	"deskbox/internal/proto"
)

// Limits on one action, so a single call can't pin the guest.
const (
	MaxWait   = 10 * time.Second
	MaxText   = 10000 // also caps a navigate URL, which the keyboard path types at TypeDelay a key
	MaxScroll = 50
	TypeDelay = 2 * time.Millisecond
	// NavigateFocus is the pause after ctrl+L. Chromium drops keys that arrive while the omnibox is still taking
	// focus: with 20 ms and no per-key delay, gVisor runs lost "http:" (results/runsc/demo, 2026-11-29).
	NavigateFocus = 100 * time.Millisecond
	// DevToolsWait bounds one navigate over DevTools. The browser answers once the page's response starts; past this
	// the page is slow or a beforeunload dialog is up, and navigate returns without waiting for the page, as the
	// keyboard path always did.
	DevToolsWait = 2 * time.Second
	// DevToolsStart bounds the guest's first DevTools exchange, right after the browser window maps, when the browser
	// is at its busiest. If that exchange fails, the browser gets URLs typed for the rest of its life.
	DevToolsStart = 5 * time.Second
	dragSteps     = 10
	defaultCount  = 3
)

// Desktop is what actions drive.
type Desktop interface {
	Move(x, y int) error
	Button(button byte, down bool) error
	Click(button byte, n int) error
	Chord(syms []uint32) error
	Hold(syms []uint32, d time.Duration) error
	Type(text string, delay time.Duration) error
	Screenshot() ([]byte, error)
	Cursor() (int, int, error)
}

// Browser is a Desktop that can open a page without the keyboard: deskbox-guest drives chromium over DevTools. An
// error means the browser did not take the URL, and navigate types it instead.
type Browser interface {
	Navigate(url string) error
}

// Run runs a on d. Screenshot fills Image, cursor_position fills Cursor.
func Run(d Desktop, a proto.Action, sleep func(time.Duration)) (resp proto.Response, err error) {
	if len(a.Text) > MaxText {
		return resp, fmt.Errorf("text over %d bytes", MaxText)
	}
	if len(a.URL) > MaxText {
		return resp, fmt.Errorf("url over %d bytes", MaxText)
	}
	switch a.Action {
	case "screenshot":
		resp.Image, err = d.Screenshot()
	case "cursor_position":
		var x, y int
		if x, y, err = d.Cursor(); err == nil {
			resp.Cursor = []int{x, y}
		}
	case "mouse_move":
		err = moveTo(d, a.Coordinate, true)
	case "left_click", "right_click", "middle_click", "double_click", "triple_click":
		err = click(d, a)
	case "left_mouse_down", "left_mouse_up":
		if err = moveTo(d, a.Coordinate, false); err == nil {
			err = d.Button(1, a.Action == "left_mouse_down")
		}
	case "left_click_drag":
		err = drag(d, a)
	case "key":
		err = key(d, a.Text)
	case "hold_key":
		var syms []uint32
		if syms, err = keys.Parse(a.Text); err == nil {
			err = d.Hold(syms, duration(a.Duration))
		}
	case "type":
		err = d.Type(a.Text, TypeDelay)
	case "scroll":
		err = scroll(d, a)
	case "wait":
		sleep(duration(a.Duration))
	case "navigate":
		resp.DevTools, err = navigate(d, a.URL, sleep)
	default:
		err = fmt.Errorf("unknown action %q", a.Action)
	}
	return resp, err
}

func duration(sec float64) time.Duration {
	d := time.Duration(sec * float64(time.Second))
	if d < 0 {
		return 0
	}
	return min(d, MaxWait)
}

// moveTo moves to c if given; need makes c required.
func moveTo(d Desktop, c []int, need bool) error {
	if len(c) == 0 && !need {
		return nil
	}
	if len(c) != 2 {
		return fmt.Errorf("coordinate must be [x, y]")
	}
	return d.Move(c[0], c[1])
}

// withMods holds the modifiers named in text (e.g. "shift", "ctrl+alt") around f.
func withMods(d Desktop, text string, f func() error) error {
	if text == "" {
		return f()
	}
	syms, err := keys.Parse(text)
	if err != nil {
		return err
	}
	for _, s := range syms {
		if !keys.IsModifier(s) {
			return fmt.Errorf("%q is not a modifier", text)
		}
	}
	// The modifiers stay down across f, so press and release them as separate steps.
	if err := pressMods(d, syms, true); err != nil {
		return err
	}
	ferr := f()
	if err := pressMods(d, syms, false); err != nil && ferr == nil {
		ferr = err
	}
	return ferr
}

// ModPresser is a Desktop that can hold keys down across other input.
type ModPresser interface {
	Key(sym uint32, down bool) error
}

func pressMods(d Desktop, syms []uint32, down bool) error {
	mp, ok := d.(ModPresser)
	if !ok {
		return fmt.Errorf("modifier clicks not supported")
	}
	if down {
		for _, s := range syms {
			if err := mp.Key(s, true); err != nil {
				return err
			}
		}
		return nil
	}
	var first error
	for i := len(syms) - 1; i >= 0; i-- {
		if err := mp.Key(syms[i], false); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func click(d Desktop, a proto.Action) error {
	if err := moveTo(d, a.Coordinate, false); err != nil {
		return err
	}
	button, n := byte(1), 1
	switch a.Action {
	case "right_click":
		button = 3
	case "middle_click":
		button = 2
	case "double_click":
		n = 2
	case "triple_click":
		n = 3
	}
	return withMods(d, a.Text, func() error { return d.Click(button, n) })
}

func drag(d Desktop, a proto.Action) error {
	if len(a.StartCoordinate) != 2 || len(a.Coordinate) != 2 {
		return fmt.Errorf("left_click_drag needs start_coordinate and coordinate")
	}
	x0, y0, x1, y1 := a.StartCoordinate[0], a.StartCoordinate[1], a.Coordinate[0], a.Coordinate[1]
	if err := d.Move(x0, y0); err != nil {
		return err
	}
	if err := d.Button(1, true); err != nil {
		return err
	}
	for i := 1; i <= dragSteps; i++ {
		if err := d.Move(x0+(x1-x0)*i/dragSteps, y0+(y1-y0)*i/dragSteps); err != nil {
			d.Button(1, false)
			return err
		}
	}
	return d.Button(1, false)
}

// key presses each space-separated chord in turn, as xdotool does: "ctrl+a Delete".
func key(d Desktop, text string) error {
	chords := strings.Fields(text)
	if len(chords) == 0 {
		return fmt.Errorf("key needs text")
	}
	for _, c := range chords {
		syms, err := keys.Parse(c)
		if err != nil {
			return err
		}
		if err := d.Chord(syms); err != nil {
			return err
		}
	}
	return nil
}

func scroll(d Desktop, a proto.Action) error {
	if err := moveTo(d, a.Coordinate, false); err != nil {
		return err
	}
	var b byte
	switch a.ScrollDirection {
	case "up":
		b = 4
	case "down":
		b = 5
	case "left":
		b = 6
	case "right":
		b = 7
	default:
		return fmt.Errorf("scroll_direction must be up, down, left or right")
	}
	n := a.ScrollAmount
	if n == 0 {
		n = defaultCount
	}
	if n < 0 || n > MaxScroll {
		return fmt.Errorf("scroll_amount must be 0..%d", MaxScroll)
	}
	return withMods(d, a.Text, func() error { return d.Click(b, n) })
}

// navigate opens u in the browser and says whether it went over the Browser channel. A web URL goes over it when the
// Desktop has one; anything else, and a web URL the browser did not take, is typed into the address bar.
func navigate(d Desktop, u string, sleep func(time.Duration)) (devtools bool, err error) {
	if u == "" || strings.ContainsAny(u, "\n\r") {
		return false, fmt.Errorf("navigate needs a one-line url")
	}
	if b, ok := d.(Browser); ok && webURL(u) && b.Navigate(u) == nil {
		return true, nil
	}
	if err := d.Chord([]uint32{keys.ControlL, 'l'}); err != nil {
		return false, err
	}
	sleep(NavigateFocus) // let the omnibox take focus
	if err := d.Type(u, TypeDelay); err != nil {
		return false, err
	}
	return false, d.Chord([]uint32{keys.Return})
}

// webURL is whether s is an absolute http or https URL. Only those skip the address bar: what anything else means (a
// bare host name, a search, an about: or chrome: page) is whatever the omnibox makes of it, so it is still typed.
func webURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

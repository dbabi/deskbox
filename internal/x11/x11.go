// Package x11 runs computer-use actions against an X server: screenshots with GetImage, input with the XTEST
// extension. The guest uses it against the Xvfb inside the sandbox.
package x11

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/png"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"

	"deskbox/internal/keys"
)

// X event types XTEST's FakeInput takes.
const (
	keyPress      = 2
	keyRelease    = 3
	buttonPress   = 4
	buttonRelease = 5
	motionNotify  = 6
)

// Display is one connection to an X server with XTEST.
type Display struct {
	c      *xgb.Conn
	root   xproto.Window
	W, H   int
	lsb    bool
	mu     sync.Mutex // input and keymap edits
	km     keys.Map
	spare  map[uint32]int // keysyms bound to spare keycodes
	spares []int
}

// Open connects to display (":0") and checks for XTEST.
func Open(display string) (*Display, error) {
	c, err := xgb.NewConnDisplay(display)
	if err != nil {
		return nil, err
	}
	if err := xtest.Init(c); err != nil {
		c.Close()
		return nil, fmt.Errorf("xtest: %w", err)
	}
	s := xproto.Setup(c)
	scr := s.DefaultScreen(c)
	d := &Display{c: c, root: scr.Root, W: int(scr.WidthInPixels), H: int(scr.HeightInPixels),
		lsb: s.ImageByteOrder == xproto.ImageOrderLSBFirst, spare: map[uint32]int{}}
	if err := d.loadMap(); err != nil {
		c.Close()
		return nil, err
	}
	return d, nil
}

// Close closes the connection.
func (d *Display) Close() { d.c.Close() }

func (d *Display) loadMap() error {
	s := xproto.Setup(d.c)
	n := int(s.MaxKeycode) - int(s.MinKeycode) + 1
	r, err := xproto.GetKeyboardMapping(d.c, s.MinKeycode, byte(n)).Reply()
	if err != nil {
		return fmt.Errorf("keyboard mapping: %w", err)
	}
	syms := make([]uint32, len(r.Keysyms))
	for i, k := range r.Keysyms {
		syms[i] = uint32(k)
	}
	d.km = keys.Map{Min: int(s.MinKeycode), PerCode: int(r.KeysymsPerKeycode), Syms: syms}
	return nil
}

// Screenshot is the whole screen as a PNG.
func (d *Display) Screenshot() ([]byte, error) {
	r, err := xproto.GetImage(d.c, xproto.ImageFormatZPixmap, xproto.Drawable(d.root), 0, 0,
		uint16(d.W), uint16(d.H), 0xffffffff).Reply()
	if err != nil {
		return nil, err
	}
	img, err := ToRGBA(r.Data, d.W, d.H, d.lsb)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ToRGBA converts a 32-bit-per-pixel ZPixmap (depth 24) to an opaque RGBA image. lsb is the server's image byte
// order: LSBFirst stores each pixel as B, G, R, X.
func ToRGBA(data []byte, w, h int, lsb bool) (*image.RGBA, error) {
	if len(data) < w*h*4 {
		return nil, fmt.Errorf("x11: image data %d bytes, want %d", len(data), w*h*4)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	p := img.Pix
	for i := 0; i < w*h; i++ {
		s := data[i*4 : i*4+4]
		if lsb {
			p[i*4], p[i*4+1], p[i*4+2] = s[2], s[1], s[0]
		} else {
			p[i*4], p[i*4+1], p[i*4+2] = s[1], s[2], s[3]
		}
		p[i*4+3] = 0xff
	}
	return img, nil
}

func (d *Display) fake(typ, detail byte, x, y int) error {
	return xtest.FakeInputChecked(d.c, typ, detail, 0, d.root, int16(x), int16(y), 0).Check()
}

// Move moves the pointer to x, y.
func (d *Display) Move(x, y int) error {
	if x < 0 || y < 0 || x >= d.W || y >= d.H {
		return fmt.Errorf("x11: coordinate %d,%d outside %dx%d", x, y, d.W, d.H)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fake(motionNotify, 0, x, y)
}

// Button presses (down) or releases button (1 left, 2 middle, 3 right, 4-7 scroll).
func (d *Display) Button(button byte, down bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	t := byte(buttonRelease)
	if down {
		t = buttonPress
	}
	return d.fake(t, button, 0, 0)
}

// Click clicks button n times.
func (d *Display) Click(button byte, n int) error {
	for i := 0; i < n; i++ {
		if err := d.Button(button, true); err != nil {
			return err
		}
		if err := d.Button(button, false); err != nil {
			return err
		}
	}
	return nil
}

// Cursor is the pointer position.
func (d *Display) Cursor() (int, int, error) {
	r, err := xproto.QueryPointer(d.c, d.root).Reply()
	if err != nil {
		return 0, 0, err
	}
	return int(r.RootX), int(r.RootY), nil
}

// code finds or binds a keycode for ks. Caller holds mu.
func (d *Display) code(ks uint32) (int, bool, error) {
	if c, ok := d.spare[ks]; ok {
		return c, false, nil
	}
	if c, shift, ok := d.km.Lookup(ks); ok {
		return c, shift, nil
	}
	// Bind ks to a spare keycode, reusing spares round-robin once all are taken.
	var c int
	if sp, ok := d.km.Spare(); ok {
		c = sp
	} else if len(d.spares) > 0 {
		c = d.spares[0]
		d.spares = d.spares[1:]
		for k, v := range d.spare {
			if v == c {
				delete(d.spare, k)
			}
		}
	} else {
		return 0, false, fmt.Errorf("x11: no keycode for keysym %#x", ks)
	}
	row := make([]xproto.Keysym, d.km.PerCode)
	row[0] = xproto.Keysym(ks)
	if len(row) > 1 {
		row[1] = xproto.Keysym(ks)
	}
	if err := xproto.ChangeKeyboardMappingChecked(d.c, 1, xproto.Keycode(c), byte(d.km.PerCode), row).Check(); err != nil {
		return 0, false, err
	}
	i := (c - d.km.Min) * d.km.PerCode
	copy(d.km.Syms[i:], []uint32{ks, ks})
	d.spare[ks] = c
	d.spares = append(d.spares, c)
	// The server tells clients the mapping changed; give them a moment to reload it before the key arrives.
	time.Sleep(5 * time.Millisecond)
	return c, false, nil
}

var shiftCode = func(d *Display) (int, error) {
	c, _, ok := d.km.Lookup(keys.ShiftL)
	if !ok {
		return 0, errors.New("x11: no Shift_L keycode")
	}
	return c, nil
}

// Chord presses keysyms in order, then releases them in reverse. A keysym that needs shift gets it.
func (d *Display) Chord(syms []uint32) error {
	return d.chord(syms, 0)
}

func (d *Display) chord(syms []uint32, hold time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var down []int
	release := func() error {
		var first error
		for i := len(down) - 1; i >= 0; i-- {
			if err := d.fake(keyRelease, byte(down[i]), 0, 0); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
	for _, ks := range syms {
		c, shift, err := d.code(ks)
		if err != nil {
			release()
			return err
		}
		if shift {
			sc, err := shiftCode(d)
			if err != nil {
				release()
				return err
			}
			if err := d.fake(keyPress, byte(sc), 0, 0); err != nil {
				release()
				return err
			}
			down = append(down, sc)
		}
		if err := d.fake(keyPress, byte(c), 0, 0); err != nil {
			release()
			return err
		}
		down = append(down, c)
	}
	if hold > 0 {
		d.mu.Unlock()
		time.Sleep(hold)
		d.mu.Lock()
	}
	return release()
}

// Key presses or releases the key for one keysym, for modifiers held across other input.
func (d *Display) Key(ks uint32, down bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, _, err := d.code(ks)
	if err != nil {
		return err
	}
	t := byte(keyRelease)
	if down {
		t = keyPress
	}
	return d.fake(t, byte(c), 0, 0)
}

// Hold presses a chord, waits, and releases it.
func (d *Display) Hold(syms []uint32, dur time.Duration) error { return d.chord(syms, dur) }

// Type types text one character at a time.
func (d *Display) Type(text string, delay time.Duration) error {
	for _, r := range text {
		if err := d.Chord([]uint32{keys.Rune(r)}); err != nil {
			return err
		}
		if delay > 0 {
			time.Sleep(delay)
		}
	}
	return nil
}

// Window is a mapped top-level window.
type Window struct {
	ID   uint32
	W, H int
}

// TopLevels lists the root's mapped children.
func (d *Display) TopLevels() ([]Window, error) {
	r, err := xproto.QueryTree(d.c, d.root).Reply()
	if err != nil {
		return nil, err
	}
	var out []Window
	for _, w := range r.Children {
		a, err := xproto.GetWindowAttributes(d.c, w).Reply()
		if err != nil || a.MapState != xproto.MapStateViewable {
			continue
		}
		g, err := xproto.GetGeometry(d.c, xproto.Drawable(w)).Reply()
		if err != nil {
			continue
		}
		out = append(out, Window{ID: uint32(w), W: int(g.Width), H: int(g.Height)})
	}
	return out, nil
}

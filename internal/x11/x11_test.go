package x11

import "testing"

func TestToRGBA(t *testing.T) {
	// Two pixels: pure red and pure blue, as B,G,R,X (LSBFirst) and X,R,G,B (MSBFirst).
	lsb := []byte{0, 0, 255, 0, 255, 0, 0, 0}
	msb := []byte{0, 255, 0, 0, 0, 0, 0, 255}
	for name, c := range map[string]struct {
		data []byte
		lsb  bool
	}{"lsb": {lsb, true}, "msb": {msb, false}} {
		img, err := ToRGBA(c.data, 2, 1, c.lsb)
		if err != nil {
			t.Fatal(err)
		}
		r := img.RGBAAt(0, 0)
		b := img.RGBAAt(1, 0)
		if r.R != 255 || r.G != 0 || r.B != 0 || r.A != 255 || b.B != 255 || b.R != 0 {
			t.Errorf("%s: got %v %v", name, r, b)
		}
	}
	if _, err := ToRGBA(lsb, 3, 1, true); err == nil {
		t.Error("short data: want error")
	}
}

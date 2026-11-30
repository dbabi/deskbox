package firecracker

import (
	"bytes"
	"strconv"
	"testing"
)

type parsed struct {
	name       string
	mode       uint64
	rmaj, rmin uint64
	data       []byte
}

// readNewc parses a newc cpio archive as the kernel's initramfs unpacker does, and fails on anything it would not take.
func readNewc(t *testing.T, b []byte) []parsed {
	t.Helper()
	var out []parsed
	field := func(h []byte, i int) uint64 {
		v, err := strconv.ParseUint(string(h[6+8*i:14+8*i]), 16, 32)
		if err != nil {
			t.Fatalf("field %d: %v", i, err)
		}
		return v
	}
	for off := 0; ; {
		if off%4 != 0 || len(b)-off < 110 {
			t.Fatalf("header at %d of %d bytes", off, len(b))
		}
		h := b[off : off+110]
		if string(h[:6]) != "070701" {
			t.Fatalf("magic %q at %d", h[:6], off)
		}
		size, nsize := int(field(h, 6)), int(field(h, 11))
		name := b[off+110 : off+110+nsize]
		if name[nsize-1] != 0 {
			t.Fatalf("name %q not NUL-terminated", name)
		}
		data := off + 110 + nsize
		data += (4 - data%4) % 4
		p := parsed{name: string(name[:nsize-1]), mode: field(h, 1), rmaj: field(h, 9), rmin: field(h, 10),
			data: b[data : data+size]}
		if p.name == "TRAILER!!!" {
			if end := data + size; end != len(b) {
				t.Fatalf("%d bytes after the trailer", len(b)-end)
			}
			return out
		}
		out = append(out, p)
		off = data + size
		off += (4 - off%4) % 4
	}
}

func TestInitrd(t *testing.T) {
	var b bytes.Buffer
	guest := []byte("\x7fELF a guest of odd length")
	if err := writeInitrd(&b, guest); err != nil {
		t.Fatal(err)
	}
	got := map[string]parsed{}
	for _, p := range readNewc(t, b.Bytes()) {
		got[p.name] = p
	}
	if p := got["init"]; p.mode != modeFile|0o755 || !bytes.Equal(p.data, guest) {
		t.Errorf("init: mode %o, %d bytes", p.mode, len(p.data))
	}
	if p := got["dev/console"]; p.mode != modeChar|0o600 || p.rmaj != 5 || p.rmin != 1 {
		t.Errorf("dev/console: mode %o, %d:%d", p.mode, p.rmaj, p.rmin)
	}
	for _, d := range []string{"dev", "newroot"} {
		if got[d].mode != modeDir|0o755 {
			t.Errorf("%s: mode %o", d, got[d].mode)
		}
	}
	// The same guest gives the same archive.
	var again bytes.Buffer
	writeInitrd(&again, guest)
	if !bytes.Equal(b.Bytes(), again.Bytes()) {
		t.Error("two archives of one guest differ")
	}
}

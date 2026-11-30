package proto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"runtime"
	"testing"
	"testing/iotest"
)

// meter hands ReadMsg its input and records how many bytes it took and the largest buffer it read into. ReadMsg
// reads a body straight into the buffer it allocated for it, so that buffer's size is the body allocation.
type meter struct {
	r      io.Reader
	n      int
	maxBuf int
}

func (m *meter) Read(p []byte) (int, error) {
	m.maxBuf = max(m.maxBuf, len(p))
	n, err := m.r.Read(p)
	m.n += n
	return n, err
}

// FuzzReadMsg reads arbitrary bytes as each message type deskbox decodes: Hello and Response come from the
// untrusted guest, Request from the host. limit is the reader's cap.
func FuzzReadMsg(f *testing.F) {
	f.Fuzz(func(t *testing.T, data []byte, limit uint16) {
		readAs[Hello](t, data, int(limit))
		readAs[Response](t, data, int(limit))
		readAs[Request](t, data, int(limit))
	})
}

func readAs[T any](t *testing.T, data []byte, limit int) {
	t.Helper()
	m := &meter{r: bytes.NewReader(data)}
	var v T
	err := ReadMsg(m, &v, limit)
	if len(data) < 4 {
		if err == nil {
			t.Fatalf("%T: read a message from %d bytes", v, len(data))
		}
		return
	}
	n := int(binary.BigEndian.Uint32(data))
	if n > limit {
		if !errors.Is(err, ErrTooBig) || m.n != 4 {
			t.Fatalf("%T: length %d over cap %d: err %v after reading %d bytes, want ErrTooBig after 4", v, n, limit, err, m.n)
		}
		return
	}
	if m.maxBuf > max(n, 4) {
		t.Fatalf("%T: read into a %d-byte buffer for a %d-byte body", v, m.maxBuf, n)
	}
	if m.n > 4+n || err == nil && m.n != 4+n {
		t.Fatalf("%T: read %d bytes of a %d-byte frame (err %v): the next frame starts right after it", v, m.n, 4+n, err)
	}
	// The stream can arrive in any pieces: a byte at a time must give the same answer.
	var w T
	err2 := ReadMsg(iotest.OneByteReader(bytes.NewReader(data)), &w, limit)
	if fmt.Sprint(err) != fmt.Sprint(err2) || !reflect.DeepEqual(v, w) {
		t.Fatalf("%T: one-byte reads gave %+v, %v; whole reads %+v, %v", v, w, err2, v, err)
	}
	if err != nil {
		return
	}
	// What ReadMsg accepted, WriteMsg writes as a frame that reads back the same.
	var buf bytes.Buffer
	if err := WriteMsg(&buf, v); err != nil {
		t.Fatalf("%T: writing back %+v: %v", v, v, err)
	}
	var u T
	if err := ReadMsg(&buf, &u, MaxMsg); err != nil || !reflect.DeepEqual(dropEmpty(v), dropEmpty(u)) {
		t.Fatalf("%T: %+v came back as %+v, %v", v, v, u, err)
	}
}

// dropEmpty makes empty slices nil: omitempty leaves them out, so they read back as nil.
func dropEmpty(v any) any {
	nilIfEmpty := func(s []int) []int {
		if len(s) == 0 {
			return nil
		}
		return s
	}
	switch m := v.(type) {
	case Response:
		if len(m.Image) == 0 {
			m.Image = nil
		}
		m.Cursor = nilIfEmpty(m.Cursor)
		return m
	case Request:
		m.Action.Coordinate = nilIfEmpty(m.Action.Coordinate)
		m.Action.StartCoordinate = nilIfEmpty(m.Action.StartCoordinate)
		return m
	}
	return v
}

// FuzzRoundTrip writes messages built from arbitrary fields to one stream and reads them back in order, as the two
// ends of ctl.sock do.
func FuzzRoundTrip(f *testing.F) {
	f.Fuzz(func(t *testing.T, id uint64, action, text, url string, x, y int, dur float64, image []byte, errText string) {
		req := Request{ID: id, Action: Action{Action: action, Coordinate: []int{x, y}, StartCoordinate: []int{y, x},
			Text: text, ScrollAmount: x, Duration: dur, URL: url}}
		resp := Response{ID: id, Error: errText, Image: image, Cursor: []int{x, y}}
		hello := Hello{Width: x, Height: y, XReadyMS: int64(id), BrowserMS: -int64(id)}
		var buf bytes.Buffer
		if err := WriteMsg(&buf, req); math.IsNaN(dur) || math.IsInf(dur, 0) {
			if err == nil {
				t.Fatalf("wrote duration %v, which JSON cannot carry", dur)
			}
			return
		} else if err != nil {
			t.Fatal(err)
		}
		for _, m := range []any{resp, hello} {
			if err := WriteMsg(&buf, m); err != nil {
				t.Fatalf("write %T: %v", m, err)
			}
		}
		// JSON carries text as UTF-8: each invalid byte arrives as U+FFFD, which is what []rune makes of it.
		utf := func(s string) string { return string([]rune(s)) }
		req.Action.Action, req.Action.Text, req.Action.URL = utf(action), utf(text), utf(url)
		resp.Error = utf(errText)
		if len(image) == 0 {
			resp.Image = nil
		}
		var gotReq Request
		var gotResp Response
		var gotHello Hello
		for _, c := range []struct{ got, want any }{{&gotReq, &req}, {&gotResp, &resp}, {&gotHello, &hello}} {
			if err := ReadMsg(&buf, c.got, MaxMsg); err != nil || !reflect.DeepEqual(c.got, c.want) {
				t.Fatalf("read %+v, %v; want %+v", c.got, err, c.want)
			}
		}
		if err := ReadMsg(&buf, &gotHello, MaxMsg); !errors.Is(err, io.EOF) {
			t.Fatalf("after three frames: %v, want EOF", err)
		}
	})
}

// TestTooBigAllocatesNothing measures what a refused length costs: the cap is checked before any body buffer exists,
// so a guest's 4-byte claim of 4 GiB allocates no more than a claim of 1 KiB.
func TestTooBigAllocatesNothing(t *testing.T) {
	for _, n := range []uint32{1025, 1 << 20, 1 << 31, math.MaxUint32} {
		var h [4]byte
		binary.BigEndian.PutUint32(h[:], n)
		const runs = 100
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		for range runs {
			var v Response
			if err := ReadMsg(bytes.NewReader(h[:]), &v, 1024); !errors.Is(err, ErrTooBig) {
				t.Fatalf("length %d: %v", n, err)
			}
		}
		runtime.ReadMemStats(&after)
		if per := (after.TotalAlloc - before.TotalAlloc) / runs; per > 1024 {
			t.Errorf("length %d over a 1 KiB cap: %d bytes allocated per read", n, per)
		}
	}
}

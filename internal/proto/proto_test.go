package proto

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	in := Request{ID: 7, Action: Action{Action: "left_click", Coordinate: []int{10, 20}}}
	if err := WriteMsg(&buf, in); err != nil {
		t.Fatal(err)
	}
	if err := WriteMsg(&buf, Response{ID: 7, Image: []byte{1, 2, 3}}); err != nil {
		t.Fatal(err)
	}
	var out Request
	if err := ReadMsg(&buf, &out, MaxMsg); err != nil {
		t.Fatal(err)
	}
	if out.ID != 7 || out.Action.Action != "left_click" || out.Action.Coordinate[1] != 20 {
		t.Fatalf("got %+v", out)
	}
	var resp Response
	if err := ReadMsg(&buf, &resp, MaxMsg); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(resp.Image, []byte{1, 2, 3}) {
		t.Fatalf("image %v", resp.Image)
	}
	if err := ReadMsg(&buf, &resp, MaxMsg); !errors.Is(err, io.EOF) {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestTooBig(t *testing.T) {
	var buf bytes.Buffer
	var h [4]byte
	binary.BigEndian.PutUint32(h[:], 1<<30)
	buf.Write(h[:])
	var v Response
	if err := ReadMsg(&buf, &v, 1024); !errors.Is(err, ErrTooBig) {
		t.Fatalf("want ErrTooBig, got %v", err)
	}
}

func TestTruncated(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteMsg(&buf, Hello{Width: 1}); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()[:buf.Len()-2]
	var v Hello
	if err := ReadMsg(bytes.NewReader(b), &v, MaxMsg); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("want ErrUnexpectedEOF, got %v", err)
	}
}

package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestSummarize(t *testing.T) {
	s := summarize([]float64{5, 1, 3, 2, 4})
	if s.N != 5 || s.Min != 1 || s.Max != 5 || s.P50 != 3 || s.P95 != 5 || s.Runs[0] != 5 {
		t.Fatalf("%+v", s)
	}
	if s := summarize(nil); s.N != 0 || s.Runs != nil {
		t.Fatal("empty")
	}
}

func TestDark(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	img.Set(1, 2, color.Black)
	var buf bytes.Buffer
	png.Encode(&buf, img)
	if !dark(buf.Bytes(), 1, 2) || dark(buf.Bytes(), 0, 0) || dark([]byte("nope"), 0, 0) {
		t.Fatal("dark")
	}
}

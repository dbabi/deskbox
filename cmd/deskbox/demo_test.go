package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"deskbox/internal/api"
	"deskbox/internal/client"
	"deskbox/internal/fakert"
	"deskbox/internal/record"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

// demoDeskboxd is an in-process deskboxd whose guests answer every screenshot with screen().
func demoDeskboxd(t *testing.T, screen func() []byte) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "deskbox-demo-") // short: a Unix socket path has a length limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := fakert.New()
	f.Shot = func(string) []byte { return screen() }
	m, err := session.New(session.Config{Runtime: f, Rootfs: "/r", GuestBin: "/g", StateDir: dir, PoolSize: 1,
		MaxSessions: 2, ReadyWait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	srv := httptest.NewServer((&api.Server{M: m, S: standin.New(m.Whose)}).Handler())
	t.Cleanup(srv.Close)
	return client.New(srv.URL)
}

// page is a white screen w pixels wide with a black dot at (2*mark, 0), so pages with different marks differ, and,
// if border, the text box's left border where demo looks for it.
func page(t *testing.T, w int, border bool, mark int) []byte {
	t.Helper()
	m := image.NewRGBA(image.Rect(0, 0, w, inputBox[1]+10))
	draw.Draw(m, m.Rect, image.White, image.Point{}, draw.Src)
	m.Set(2*mark, 0, color.Black)
	if border {
		m.Set(41, inputBox[1], color.Black)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// recDetail is the detail of demo.json's "session recorded" check.
type recDetail struct {
	record.Stats
	Error string `json:"error"`
}

// recorded reads out/demo.json: whether the recording check and the rate check passed, and the recording's detail.
func recorded(t *testing.T, out string) (pass, rate bool, d recDetail) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(out, "demo.json"))
	if err != nil {
		t.Fatal(err)
	}
	var r struct {
		Checks []struct {
			Name   string
			Pass   bool
			Detail json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("demo.json: %v\n%s", err, b)
	}
	found := 0
	for _, c := range r.Checks {
		switch c.Name {
		case "session recorded: recording.gif, trace.jsonl":
			found++
			pass = c.Pass
			if err := json.Unmarshal(c.Detail, &d); err != nil {
				t.Fatal(err)
			}
		case "recording held its rate: no gap over 1000 ms": // gapIntervals at the default 4 fps
			found++
			rate = c.Pass
		}
	}
	if found != 2 {
		t.Fatalf("demo.json lacks the recording checks:\n%s", b)
	}
	return pass, rate, d
}

// The demo with --record against a fake guest. There is no browser, so the browser checks fail by design; what is
// checked is that the recording is made, judged and written on every way out.
func TestDemoRecord(t *testing.T) {
	defer func(p float64) { patience = p }(patience)
	patience = 0.01 // the polls for a browser can only time out
	ctx := context.Background()

	t.Run("recorded", func(t *testing.T) {
		var pages [][]byte
		for i := range 16 {
			pages = append(pages, page(t, 64, true, i))
		}
		var n atomic.Int64
		c := demoDeskboxd(t, func() []byte { return pages[n.Add(1)%16] }) // every screenshot differs from the last
		out := t.TempDir()
		if err := demo(ctx, c, out, record.DefaultFPS); err == nil || !strings.Contains(err.Error(), "checks failed") {
			t.Fatalf("want the browser checks to fail, got %v", err)
		}
		pass, rate, st := recorded(t, out)
		if !pass || !rate || st.Error != "" || st.Frames < 2 || st.Steps != 16 || st.Truncated || st.StepsCut != 0 {
			t.Fatalf("recording checks: pass %v, rate %v, %+v", pass, rate, st)
		}
		// The trace is the demo's own actions in order; the recorder's screenshots stay out of it.
		b, err := os.ReadFile(filepath.Join(out, "trace.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var acts []string
		for line := range bytes.Lines(b) {
			var s record.Step
			if err := json.Unmarshal(line, &s); err != nil {
				t.Fatal(err)
			}
			acts = append(acts, s.Action.Action)
		}
		want := "screenshot type mouse_move left_click key type cursor_position screenshot key screenshot navigate " +
			"screenshot reset screenshot navigate screenshot"
		if got := strings.Join(acts, " "); got != want {
			t.Fatalf("trace:\n%s\nwant:\n%s", got, want)
		}
		f, err := os.Open(filepath.Join(out, "recording.gif"))
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		g, err := gif.DecodeAll(f)
		if err != nil {
			t.Fatal(err)
		}
		if len(g.Image) != st.Frames {
			t.Fatalf("recording.gif has %d frames, stats say %d", len(g.Image), st.Frames)
		}
	})

	t.Run("stop fails", func(t *testing.T) {
		// demo's own check decodes any width, the recorder refuses each of these: no frames, so Stop fails.
		wide := page(t, 4097, true, 0)
		c := demoDeskboxd(t, func() []byte { return wide })
		out := t.TempDir()
		if err := os.WriteFile(filepath.Join(out, "demo.json"), []byte("an older run's report\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := demo(ctx, c, out, record.DefaultFPS); err == nil || !strings.Contains(err.Error(), "checks failed") {
			t.Fatalf("want failed checks, got %v", err)
		}
		// demo.json is this run's, with the failed recording check and Stop's error in it. Without one good screenshot
		// the whole run, over a second of fixed sleeps, is one gap.
		pass, rate, st := recorded(t, out)
		if pass || rate || !strings.Contains(st.Error, "no frames") || st.Shots != 0 || st.Dropped == 0 {
			t.Fatalf("recording checks: pass %v, rate %v, %+v", pass, rate, st)
		}
		if _, err := os.Stat(filepath.Join(out, "trace.jsonl")); err != nil {
			t.Fatal("the trace is written even without frames:", err)
		}
	})

	t.Run("fails part way", func(t *testing.T) {
		blank := page(t, 64, false, 0) // the text box never paints
		c := demoDeskboxd(t, func() []byte { return blank })
		out := t.TempDir()
		if err := demo(ctx, c, out, record.DefaultFPS); err == nil || !strings.Contains(err.Error(), "never painted") {
			t.Fatalf("want the demo to stop at the text box, got %v", err)
		}
		// The deferred Stop kept the recording of how it failed: the screenshots the demo took while it looked.
		b, err := os.ReadFile(filepath.Join(out, "trace.jsonl"))
		if err != nil || !bytes.Contains(b, []byte(`"action":"screenshot"`)) {
			t.Fatalf("trace %q, %v", b, err)
		}
		if _, err := os.Stat(filepath.Join(out, "recording.gif")); err != nil {
			t.Fatal(err)
		}
	})
}

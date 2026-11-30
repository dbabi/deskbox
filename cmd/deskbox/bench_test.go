package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deskbox/internal/api"
	"deskbox/internal/client"
	"deskbox/internal/fakert"
	"deskbox/internal/session"
	"deskbox/internal/standin"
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

// bench --trace against deskboxd's own API, session manager, proxy and stand-in, with the fake runtime as the
// sandbox: every run's trace has its create and its reset, each with its first page request, and hack/trace-svg.py
// draws the file bench wrote.
func TestBenchTrace(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "deskbox-bench-") // unix socket paths must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var m *session.Manager
	si := standin.New(func(c string) (string, bool) { return m.Whose(c) })
	up := httptest.NewServer(si)
	t.Cleanup(up.Close)
	f := fakert.New()
	f.Browse = true
	static := map[string]string{"app.deskbox.test": up.Listener.Addr().String()} // the URL bench opens
	m, err = session.New(session.Config{Runtime: f, Rootfs: "/r", GuestBin: "/g", StateDir: dir, PoolSize: 1,
		MaxSessions: 2, ReadyWait: 5 * time.Second, Static: static})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	srv := httptest.NewServer((&api.Server{M: m, S: si}).Handler())
	t.Cleanup(srv.Close)

	out := t.TempDir()
	if err := bench(context.Background(), client.New(srv.URL), out, 3, "pool1", true, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(out, labeled("trace", "pool1"))
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var tf traceFile
	if err := json.Unmarshal(b, &tf); err != nil || tf.Label != "pool1" || len(tf.Runs) != 3 {
		t.Fatalf("trace file (%v): %s", err, b)
	}
	for i, tr := range tf.Runs {
		gens := tr.Generations
		if len(gens) != 2 || gens[0].Op != session.SpanCreate || gens[1].Op != session.SpanReset {
			t.Fatalf("run %d: %+v", i, tr)
		}
		for _, g := range gens {
			if !slices.ContainsFunc(g.Spans, func(s session.Span) bool { return s.Name == session.SpanFirstPage }) {
				t.Errorf("run %d generation %d: no first page request in %+v", i, g.Number, g.Spans)
			}
		}
	}

	// A page that never comes fails the run once --page-wait has passed, not before.
	f.Mu.Lock()
	f.Browse = false
	f.Mu.Unlock()
	t0 := time.Now()
	err = bench(context.Background(), client.New(srv.URL), t.TempDir(), 1, "", false, 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "page never loaded in 300ms") || time.Since(t0) < 300*time.Millisecond {
		t.Errorf("a page that never loads: %v after %v", err, time.Since(t0))
	}

	py, err := exec.LookPath("python3")
	if err != nil {
		t.Log("no python3: the file is not drawn")
		return
	}
	svg := filepath.Join(out, "trace-pool1.svg")
	if b, err := exec.Command(py, "-I", "../../hack/trace-svg.py", path, "-o", svg).CombinedOutput(); err != nil {
		t.Fatalf("trace-svg.py: %v: %s", err, b)
	}
	d := readSVG(t, svg)
	if !slices.Contains(d.points, session.SpanFirstPage) || !strings.Contains(d.text, "the median of 3") {
		t.Errorf("drew %+v", d)
	}
}

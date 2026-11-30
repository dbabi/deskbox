package main

import (
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deskbox/internal/session"
)

func TestLabeled(t *testing.T) {
	if labeled("bench", "") != "bench.json" || labeled("trace", "pool1") != "trace-pool1.json" {
		t.Fatal(labeled("bench", ""), labeled("trace", "pool1"))
	}
}

// sampleTrace is a bench run as deskboxd would trace it: a warm create (booted in the pool, so its boot is before
// the call) and a cold reset whose page request came page ms after the call began.
func sampleTrace(id string, page float64) session.Trace {
	when := time.Date(2026, 11, 30, 5, 0, 0, 0, time.UTC)
	host, guest, standin := session.SourceHost, session.SourceGuest, session.SourceStandin
	return session.Trace{Session: id, Generations: []session.Generation{
		{Number: 1, Op: session.SpanCreate, Sandbox: "dbx-1", Warm: true, Start: when, Spans: []session.Span{
			{Name: session.SpanBoot, Source: host, StartMS: -9000, DurationMS: 210},
			{Name: session.SpanPrepare, Source: host, StartMS: -9000, DurationMS: 4},
			{Name: session.SpanRuntimeStart, Source: host, StartMS: -8996, DurationMS: 40},
			{Name: session.SpanXReady, Source: guest, StartMS: -8958, DurationMS: 20},
			{Name: session.SpanGuestHello, Source: host, StartMS: -8956, DurationMS: 166},
			{Name: session.SpanBrowser, Source: guest, StartMS: -8938, DurationMS: 148},
			{Name: session.SpanCreate, Source: host, DurationMS: 180},
			{Name: session.SpanClaim, Source: host, StartMS: 0.001}, // too short to measure: a point
			{Name: session.SpanNavigate, Source: host, StartMS: 0.01, DurationMS: 179},
			{Name: session.SpanFirstPage, Source: standin, StartMS: 230},
		}},
		{Number: 2, Op: session.SpanReset, Sandbox: "dbx-2", Start: when.Add(time.Minute), Spans: []session.Span{
			{Name: session.SpanReset, Source: host, DurationMS: 390},
			{Name: session.SpanClaim, Source: host, StartMS: 0.001, DurationMS: 205},
			{Name: session.SpanBoot, Source: host, StartMS: 0.002, DurationMS: 204},
			{Name: session.SpanNavigate, Source: host, StartMS: 206, DurationMS: 180},
			{Name: session.SpanFirstPage, Source: standin, StartMS: page},
		}},
	}}
}

// drawing is what a test reads back from the SVG: the spans drawn as bars and as points, and all the text.
type drawing struct {
	bars, points []string
	text         string
}

func readSVG(t *testing.T, path string) drawing {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var d drawing
	var text strings.Builder
	dec := xml.NewDecoder(f)
	for first := true; ; first = false {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("%s is not well-formed: %v", path, err)
		}
		switch tok := tok.(type) {
		case xml.StartElement:
			if first && tok.Name.Local != "svg" {
				t.Fatalf("root element %s", tok.Name.Local)
			}
			for _, a := range tok.Attr {
				if a.Name.Local == "data-span" && tok.Name.Local == "rect" {
					d.bars = append(d.bars, a.Value)
				} else if a.Name.Local == "data-span" && tok.Name.Local == "circle" {
					d.points = append(d.points, a.Value)
				}
			}
		case xml.CharData:
			text.Write(tok)
			text.WriteByte(' ')
		}
	}
	d.text = text.String()
	return d
}

// hack/trace-svg.py draws what bench --trace writes, so this runs the real script on a file written the way bench
// writes it: a JSON field renamed on either side fails here.
func TestTraceSVG(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	dir := t.TempDir()
	bench := filepath.Join(dir, labeled("trace", "pool1"))
	runs := []session.Trace{sampleTrace("s-slow", 500), sampleTrace("s-fast", 300), sampleTrace("s-mid", 400)}
	if err := writeJSON(bench, traceFile{Label: "pool1", When: time.Now().UTC(), Runs: runs}); err != nil {
		t.Fatal(err)
	}
	one := filepath.Join(dir, "one.json") // GET /v1/sessions/{id}/trace, saved as is
	if err := writeJSON(one, runs[1]); err != nil {
		t.Fatal(err)
	}
	draw := func(in string, args ...string) (drawing, error) {
		out := filepath.Join(dir, "out.svg")
		os.Remove(out)
		b, err := exec.Command(py, append([]string{"-I", "../../hack/trace-svg.py", in, "-o", out}, args...)...).CombinedOutput()
		if err != nil {
			return drawing{}, fmt.Errorf("trace-svg.py %v: %v: %s", args, err, b)
		}
		return readSVG(t, out), nil
	}

	d, err := draw(bench)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.text, "session s-mid") || !strings.Contains(d.text, "the median of 3") {
		t.Errorf("default run is not the median by reset to first page request: %q", d.text)
	}
	var bars, points []string
	for _, g := range runs[2].Generations {
		for _, s := range g.Spans {
			if s.DurationMS > 0 {
				bars = append(bars, s.Name)
			} else {
				points = append(points, s.Name)
			}
		}
	}
	slices.Sort(bars)
	slices.Sort(points)
	slices.Sort(d.bars)
	slices.Sort(d.points)
	if !slices.Equal(d.bars, bars) || !slices.Equal(d.points, points) {
		t.Errorf("drew bars %v and points %v, want %v and %v", d.bars, d.points, bars, points)
	}
	for _, want := range []string{"Generation 1: create", "Generation 2: reset", "sandbox boot, in the pool",
		"ready 8.79 s before the call", "first page request at 400 ms", "ms after the boot began"} {
		if !strings.Contains(d.text, want) {
			t.Errorf("no %q in the drawing: %q", want, d.text)
		}
	}

	if d, err := draw(bench, "--run", "0"); err != nil || !strings.Contains(d.text, "session s-slow") {
		t.Errorf("--run 0: %v %q", err, d.text)
	}
	if d, err := draw(one); err != nil || !strings.Contains(d.text, "session s-fast") || len(d.bars) != len(bars) ||
		strings.Contains(d.text, "(failed)") {
		t.Errorf("single trace: %v %q", err, d.text)
	}
	failed := sampleTrace("s-failed", 400)
	failed.Generations[1].Error = "sandbox exited: i/o timeout"
	if err := writeJSON(one, failed); err != nil {
		t.Fatal(err)
	}
	if d, err := draw(one); err != nil || !strings.Contains(d.text, "Generation 2: reset (failed)") ||
		strings.Contains(d.text, "create (failed)") {
		t.Errorf("failed reset: %v %q", err, d.text)
	}
	if _, err := draw(bench, "--run", "3"); err == nil {
		t.Error("--run past the last run: no error")
	}
}

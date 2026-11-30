package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"deskbox/internal/client"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

type stats struct {
	N    int       `json:"n"`
	Min  float64   `json:"min_ms"`
	P50  float64   `json:"p50_ms"`
	P95  float64   `json:"p95_ms"`
	Max  float64   `json:"max_ms"`
	Runs []float64 `json:"runs_ms"`
}

func summarize(xs []float64) stats {
	s := slices.Clone(xs)
	slices.Sort(s)
	if len(s) == 0 {
		return stats{}
	}
	q := func(p float64) float64 { return s[min(len(s)-1, int(p*float64(len(s))))] }
	return stats{N: len(s), Min: s[0], P50: q(0.5), P95: q(0.95), Max: s[len(s)-1], Runs: xs}
}

// traceFile is what bench --trace writes: one session trace per run, each with its create and its reset.
type traceFile struct {
	Label string          `json:"label"`
	When  time.Time       `json:"when"`
	Runs  []session.Trace `json:"runs"`
}

// labeled is the evidence file name for kind ("bench", "trace") and a bench label.
func labeled(kind, label string) string {
	if label == "" {
		return kind + ".json"
	}
	return kind + "-" + label + ".json"
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// bench times, n times each: create (API call), create until the page's first request reaches the stand-in, the
// first screenshot, reset (API call) and reset until the fresh browser's first page request, which may take up to
// pageWait. Before each create and reset it waits for the pool to be warm again, if the daemon keeps one. With trace it
// also keeps every run's session timeline, fetched once the reset's page request is in, so the stand-in's side of it
// is there too.
func bench(ctx context.Context, c *client.Client, out string, n int, label string, trace bool, pageWait time.Duration) error {
	if _, err := c.Health(ctx); err != nil {
		return err
	}
	// A daemon with a pool is warm within a few seconds; one with --pool 0 never is.
	pooled := c.WaitWarm(ctx, 1, 15*time.Second) == nil
	var create, createPage, shot, reset, resetPage, claim, nav []float64
	var traces []session.Trace
	warm, devtools := map[string]int{}, map[string]int{}
	waitPage := func(id string, after int, t0 time.Time) (float64, error) {
		var rec standin.Record
		if !poll(pageWait, func() bool { rec, _ = c.Standin(ctx, id); return rec.FirstVisits > after }) {
			return 0, fmt.Errorf("page never loaded in %v", pageWait)
		}
		return float64(time.Since(t0).Microseconds()) / 1000, nil
	}
	spec := session.Spec{Allow: []string{"app.deskbox.test"}, Credentials: []session.CredSpec{{Host: "app.deskbox.test"}}, URL: appURL}
	for i := 0; i < n; i++ {
		if pooled {
			c.WaitWarm(ctx, 1, 90*time.Second)
		}
		t0 := time.Now()
		cr, err := c.Create(ctx, spec)
		if err != nil {
			return err
		}
		create = append(create, cr.Timing.TotalMS)
		warm[fmt.Sprintf("create_warm_%v", cr.Timing.Warm)]++
		devtools[fmt.Sprintf("create_devtools_%v", cr.Timing.DevTools)]++
		p, err := waitPage(cr.Session.ID, 0, t0)
		if err != nil {
			return err
		}
		createPage = append(createPage, p)
		s, err := c.Screenshot(ctx, cr.Session.ID)
		if err != nil {
			return err
		}
		shot = append(shot, s.MS)
		if pooled {
			c.WaitWarm(ctx, 1, 90*time.Second)
		}
		t0 = time.Now()
		rs, err := c.Reset(ctx, cr.Session.ID)
		if err != nil {
			return err
		}
		reset = append(reset, rs.Timing.TotalMS)
		claim = append(claim, rs.Timing.ClaimMS)
		nav = append(nav, rs.Timing.NavigateMS)
		warm[fmt.Sprintf("reset_warm_%v", rs.Timing.Warm)]++
		devtools[fmt.Sprintf("reset_devtools_%v", rs.Timing.DevTools)]++
		p, err = waitPage(cr.Session.ID, 1, t0)
		if err != nil {
			return err
		}
		resetPage = append(resetPage, p)
		if trace {
			tr, err := c.Trace(ctx, cr.Session.ID)
			if err != nil {
				return err
			}
			traces = append(traces, tr)
		}
		c.Delete(ctx, cr.Session.ID)
		log.Printf("run %d: create %.1fms (page %.0fms) reset %.1fms (page %.0fms)", i, cr.Timing.TotalMS, createPage[i], rs.Timing.TotalMS, p)
	}
	when := time.Now().UTC()
	res := map[string]any{
		"label":                  label,
		"when":                   when,
		"warm_counts":            warm,
		"devtools_counts":        devtools, // false: navigate typed the URL, so its timings are the keyboard's
		"create_api":             summarize(create),
		"create_to_page_request": summarize(createPage),
		"screenshot":             summarize(shot),
		"reset_api":              summarize(reset),
		"reset_claim":            summarize(claim),
		"reset_navigate":         summarize(nav),
		"reset_to_page_request":  summarize(resetPage),
	}
	if err := writeJSON(filepath.Join(out, labeled("bench", label)), res); err != nil {
		return err
	}
	if !trace {
		return nil
	}
	return writeJSON(filepath.Join(out, labeled("trace", label)), traceFile{Label: label, When: when, Runs: traces})
}

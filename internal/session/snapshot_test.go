package session

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deskbox/internal/fakert"
)

// snapRT is the fake runtime as a Snapshotter. It records its templates, what it snapshotted, and which starts would
// have restored from a snapshot rather than booted.
type snapRT struct {
	*fakert.Runtime
	mu        sync.Mutex
	snap      string   // the sandbox the current snapshot is of; "" for none
	snaps     []string // every sandbox snapshotted
	weights   []string // the cpu.weight of each when it was snapshotted
	templates []string // sandboxes StartTemplate booted
	restored  []string // sandboxes Start started while there was a snapshot
	booted    []string // sandboxes Start booted in full
	failNext  int      // how many Snapshot calls fail from now
	// block, if set, holds every template from the blockFrom'th (0 is the first) until it is closed.
	block     chan struct{}
	blockFrom int
}

func (r *snapRT) Start(ctx context.Context, id, bundle string, log io.Writer) error {
	r.mu.Lock()
	if r.snap != "" {
		r.restored = append(r.restored, id)
	} else {
		r.booted = append(r.booted, id)
	}
	r.mu.Unlock()
	return r.Runtime.Start(ctx, id, bundle, log)
}

func (r *snapRT) StartTemplate(ctx context.Context, id, bundle string, log io.Writer) error {
	r.mu.Lock()
	r.templates = append(r.templates, id)
	block := r.block
	if len(r.templates) <= r.blockFrom {
		block = nil
	}
	r.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.Runtime.Start(ctx, id, bundle, log)
}

func (r *snapRT) Snapshot(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failNext > 0 {
		r.failNext--
		return errors.New("boom")
	}
	r.snap = id
	r.snaps = append(r.snaps, id)
	r.weights = append(r.weights, r.Runtime.Weight(id))
	return nil
}

// state is a copy of what r recorded.
func (r *snapRT) state() (templates, snaps, restored, booted []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.templates), slices.Clone(r.snaps), slices.Clone(r.restored), slices.Clone(r.booted)
}

// waitFor polls cond for up to 10 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no %s after 10 s", what)
		}
	}
}

func newSnapManager(t *testing.T, cfg Config, r *snapRT) *Manager {
	t.Helper()
	if r.Runtime == nil {
		r.Runtime = fakert.New()
	}
	r.Runtime.CgroupRoot = cfg.CgroupRoot
	cfg.Runtime, cfg.Snapshot = r, true
	return startManager(t, cfg)
}

func killed(f *fakert.Runtime, id string) bool {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return slices.Contains(f.Killed, id)
}

// The first sandbox is a template: booted in full, snapshotted at a live session's CPU weight, destroyed, never a
// session's. Every other sandbox, the pool's and a reset's, starts from the snapshot, and one snapshot serves them all.
func TestSnapshotTemplate(t *testing.T) {
	r := &snapRT{}
	m := newSnapManager(t, Config{PoolSize: 1, CgroupRoot: t.TempDir()}, r)
	waitPool(t, m, 1)
	s, tm, err := m.Create(context.Background(), Spec{URL: "http://app.test/"})
	if err != nil || !tm.Warm {
		t.Fatalf("create: %+v %v", tm, err)
	}
	waitPool(t, m, 1)
	if _, err := m.Reset(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	in, _ := m.Info(s.ID)
	templates, snaps, restored, booted := r.state()
	if len(snaps) != 1 || !slices.Equal(templates, snaps) || !killed(r.Runtime, snaps[0]) || len(booted) != 0 {
		t.Fatalf("templates %v, snapshots %v, booted in full %v: want one template, snapshotted and destroyed",
			templates, snaps, booted)
	}
	if r.weights[0] != "100" {
		t.Errorf("the template was snapshotted at cpu.weight %q, want a live session's 100", r.weights[0])
	}
	if !slices.Contains(restored, in.Sandbox) || slices.Contains(restored, snaps[0]) || len(restored) < 2 {
		t.Errorf("restored %v: want the pool's sandboxes, the session's %s among them", restored, in.Sandbox)
	}
	r.Runtime.Mu.Lock()
	navs := r.Runtime.Navs[snaps[0]]
	r.Runtime.Mu.Unlock()
	if len(navs) != 0 {
		t.Errorf("the template navigated to %v: a session used it", navs)
	}
}

// Without a pool, a create restores on demand. Its timing has no browser time: the hello's is its template's.
func TestSnapshotColdClaim(t *testing.T) {
	r := &snapRT{}
	m := newSnapManager(t, Config{}, r)
	_, tm, err := m.Create(context.Background(), Spec{URL: "http://app.test/"})
	if err != nil {
		t.Fatal(err)
	}
	if tm.Warm || tm.BrowserMS != 0 || tm.BootMS <= 0 {
		t.Errorf("timing %+v", tm)
	}
	if _, snaps, restored, _ := r.state(); len(snaps) != 1 || len(restored) != 1 {
		t.Errorf("snapshots %v, restored %v", snaps, restored)
	}
}

// The snapshot is retaken each time it is half SnapshotAge old, from a template booted in full, while sandboxes go on
// restoring: a clone's clock starts at its snapshot's time.
func TestSnapshotRetake(t *testing.T) {
	r := &snapRT{}
	m := newSnapManager(t, Config{SnapshotAge: 400 * time.Millisecond}, r)
	s, _, err := m.Create(context.Background(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "third snapshot", func() bool { _, snaps, _, _ := r.state(); return len(snaps) >= 3 })
	if _, err := m.Reset(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	templates, snaps, restored, booted := r.state()
	if len(booted) != 0 || len(restored) != 2 || !slices.Equal(templates[:len(snaps)], snaps) {
		t.Errorf("templates %v, snapshots %v, restored %v, booted in full %v", templates, snaps, restored, booted)
	}
	for _, id := range snaps {
		if !killed(r.Runtime, id) {
			t.Errorf("template %s still runs", id)
		}
	}
}

// No boot waits for a retake while the snapshot before is under SnapshotAge old; once it is older, boots wait for the
// retake, and go on once it is in.
func TestSnapshotRetakeNoWait(t *testing.T) {
	r := &snapRT{block: make(chan struct{}), blockFrom: 1}
	const age = 2 * time.Second
	m := newSnapManager(t, Config{SnapshotAge: age}, r)
	waitFor(t, "first snapshot", func() bool { _, snaps, _, _ := r.state(); return len(snaps) == 1 })
	first := time.Now()
	waitFor(t, "retake", func() bool { templates, _, _, _ := r.state(); return len(templates) == 2 })
	t0 := time.Now()
	s, _, err := m.Create(context.Background(), Spec{})
	if err == nil {
		_, err = m.Reset(context.Background(), s.ID)
	}
	if err != nil || time.Since(t0) > age/4 {
		t.Fatalf("create and reset during a retake: %v after %v", err, time.Since(t0))
	}
	time.Sleep(time.Until(first.Add(age + 100*time.Millisecond)))
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := m.Reset(ctx, s.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("reset from a snapshot SnapshotAge old: %v, want it to wait for the retake", err)
	}
	close(r.block)
	if _, err := m.Reset(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	if _, snaps, restored, booted := r.state(); len(snaps) < 2 || len(restored) != 3 || len(booted) != 0 {
		t.Errorf("snapshots %v, restored %v, booted in full %v", snaps, restored, booted)
	}
}

// A failed snapshot is retried, and boots meanwhile fail with its error rather than boot in full.
func TestSnapshotFailure(t *testing.T) {
	r := &snapRT{failNext: 1 << 30}
	m := newSnapManager(t, Config{}, r)
	if _, _, err := m.Create(context.Background(), Spec{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("create with a runtime that never snapshots: %v", err)
	}
	if _, _, _, booted := r.state(); len(booted) != 0 {
		t.Errorf("booted in full: %v", booted)
	}
	r = &snapRT{failNext: 1}
	m = newSnapManager(t, Config{}, r)
	waitFor(t, "create", func() bool { _, _, err := m.Create(context.Background(), Spec{}); return err == nil })
	templates, snaps, restored, booted := r.state()
	if len(templates) != 2 || len(snaps) != 1 || len(restored) != 1 || len(booted) != 0 ||
		!killed(r.Runtime, templates[0]) {
		t.Errorf("templates %v, snapshots %v, restored %v, booted in full %v", templates, snaps, restored, booted)
	}
}

// Close does not wait out a template boot in flight, nor the pool's boot that waits for its snapshot.
func TestSnapshotClose(t *testing.T) {
	r := &snapRT{block: make(chan struct{})}
	m := newSnapManager(t, Config{PoolSize: 1}, r)
	waitFor(t, "template", func() bool { templates, _, _, _ := r.state(); return len(templates) == 1 })
	done := make(chan struct{})
	go func() { m.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited for a template boot")
	}
}

func TestSnapshotNeedsSnapshotter(t *testing.T) {
	if _, err := New(Config{Runtime: fakert.New(), Snapshot: true, StateDir: t.TempDir()}); err == nil {
		t.Error("Snapshot with a runtime that takes no snapshots")
	}
}

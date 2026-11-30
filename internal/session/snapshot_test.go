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

// snapRT is the fake runtime as a Snapshotter. It records what it snapshotted and dropped, and which starts would have
// restored from a snapshot rather than booted.
type snapRT struct {
	*fakert.Runtime
	mu       sync.Mutex
	snap     string   // the sandbox the current snapshot is of; "" for none
	snaps    []string // every sandbox snapshotted
	drops    int
	restored []string // sandboxes started while there was a snapshot
	booted   []string // sandboxes started in full
	failNext int      // how many Snapshot calls fail from now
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

func (r *snapRT) Snapshot(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failNext > 0 {
		r.failNext--
		return errors.New("boom")
	}
	r.snap = id
	r.snaps = append(r.snaps, id)
	return nil
}

func (r *snapRT) DropSnapshot() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.snap = ""
	r.drops++
}

// state is a copy of what r recorded.
func (r *snapRT) state() (snaps, restored, booted []string, drops int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.snaps), slices.Clone(r.restored), slices.Clone(r.booted), r.drops
}

func newSnapManager(t *testing.T, cfg Config, failNext int) (*Manager, *snapRT) {
	t.Helper()
	r := &snapRT{Runtime: fakert.New(), failNext: failNext}
	cfg.Runtime, cfg.Snapshot = r, true
	return startManager(t, cfg), r
}

func killed(f *fakert.Runtime, id string) bool {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	return slices.Contains(f.Killed, id)
}

// The first sandbox is a template: booted in full, snapshotted, destroyed, never a session's. Every other sandbox, the
// pool's and a reset's, starts from the snapshot, and one snapshot serves them all.
func TestSnapshotTemplate(t *testing.T) {
	m, r := newSnapManager(t, Config{PoolSize: 1}, 0)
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
	snaps, restored, booted, _ := r.state()
	if len(snaps) != 1 || !slices.Equal(booted, snaps) || !killed(r.Runtime, snaps[0]) {
		t.Fatalf("snapshots %v, booted in full %v: want one template, booted, snapshotted and destroyed", snaps, booted)
	}
	if !slices.Contains(restored, in.Sandbox) || slices.Contains(restored, snaps[0]) || len(restored) < 2 {
		t.Errorf("restored %v: want the pool's sandboxes, the session's %s among them", restored, in.Sandbox)
	}
	f := r.Runtime
	f.Mu.Lock()
	navs := f.Navs[snaps[0]]
	f.Mu.Unlock()
	if len(navs) != 0 {
		t.Errorf("the template navigated to %v: a session used it", navs)
	}
}

// Without a pool, a create restores on demand. Its timing has no browser time: the hello's is its template's.
func TestSnapshotColdClaim(t *testing.T) {
	m, r := newSnapManager(t, Config{}, 0)
	_, tm, err := m.Create(context.Background(), Spec{URL: "http://app.test/"})
	if err != nil {
		t.Fatal(err)
	}
	if tm.Warm || tm.BrowserMS != 0 || tm.BootMS <= 0 {
		t.Errorf("timing %+v", tm)
	}
	if snaps, restored, _, _ := r.state(); len(snaps) != 1 || len(restored) != 1 {
		t.Errorf("snapshots %v, restored %v", snaps, restored)
	}
}

// A snapshot SnapshotAge old is retaken by the next boot, from a template booted in full: a clone's clock starts at
// its snapshot's time.
func TestSnapshotRetake(t *testing.T) {
	m, r := newSnapManager(t, Config{SnapshotAge: time.Second}, 0)
	s, _, err := m.Create(context.Background(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Reset(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	if snaps, _, _, _ := r.state(); len(snaps) != 1 {
		t.Fatalf("snapshots %v before the snapshot is old", snaps)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err := m.Reset(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	snaps, restored, booted, drops := r.state()
	if len(snaps) != 2 || !slices.Equal(booted, snaps) || drops != 2 || len(restored) != 3 {
		t.Errorf("snapshots %v, booted in full %v, drops %d, restored %v", snaps, booted, drops, restored)
	}
}

// A failed snapshot leaves none: the next boot makes a template again, and a runtime that never snapshots fails every
// boot rather than boot in full.
func TestSnapshotFailure(t *testing.T) {
	m, r := newSnapManager(t, Config{}, 1)
	// The manager's first attempt, as it starts, is the one that fails.
	for i := 0; i < 500; i++ {
		if _, _, booted, _ := r.state(); len(booted) == 1 && killed(r.Runtime, booted[0]) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, _, err := m.Create(context.Background(), Spec{}); err != nil {
		t.Fatal(err)
	}
	snaps, restored, booted, _ := r.state()
	if len(snaps) != 1 || len(booted) != 2 || len(restored) != 1 || !killed(r.Runtime, booted[0]) {
		t.Errorf("snapshots %v, booted in full %v, restored %v", snaps, booted, restored)
	}
	m, _ = newSnapManager(t, Config{}, 1<<30)
	if _, _, err := m.Create(context.Background(), Spec{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("create with a runtime that never snapshots: %v", err)
	}
}

func TestSnapshotNeedsSnapshotter(t *testing.T) {
	if _, err := New(Config{Runtime: fakert.New(), Snapshot: true, StateDir: t.TempDir()}); err == nil {
		t.Error("Snapshot with a runtime that takes no snapshots")
	}
}

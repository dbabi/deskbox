package session

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deskbox/internal/fakert"
	"deskbox/internal/proto"
)

func newManager(t *testing.T, pool int, static map[string]string) (*Manager, *fakert.Runtime) {
	t.Helper()
	return newManagerCfg(t, Config{PoolSize: pool, Static: static})
}

// newManagerCfg starts a manager on the fake runtime with cfg's pool, stand-in hosts, refill delay and cgroup root;
// the fake makes its stand-in cgroups under that root.
func newManagerCfg(t *testing.T, cfg Config) (*Manager, *fakert.Runtime) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "deskbox-test-") // unix socket paths must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	f := fakert.New()
	f.CgroupRoot = cfg.CgroupRoot
	cfg.Runtime, cfg.Rootfs, cfg.GuestBin, cfg.StateDir = f, "/r", "/g", dir
	cfg.MaxSessions, cfg.MemoryBytes, cfg.Pids, cfg.ReadyWait, cfg.AllowExec = 3, 1<<30, 100, 5*time.Second, true
	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m, f
}

// onlySandbox is the id of the one sandbox the fake runtime runs.
func onlySandbox(t *testing.T, f *fakert.Runtime) string {
	t.Helper()
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if len(f.Conns) != 1 {
		t.Fatalf("%d sandboxes running, want 1", len(f.Conns))
	}
	for id := range f.Conns {
		return id
	}
	return ""
}

func waitPool(t *testing.T, m *Manager, n int) {
	t.Helper()
	for i := 0; i < 200 && m.PoolSize() < n; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if m.PoolSize() < n {
		t.Fatalf("pool %d, want %d", m.PoolSize(), n)
	}
}

func TestColdCreateActDelete(t *testing.T) {
	m, f := newManager(t, 0, nil)
	s, tm, err := m.Create(context.Background(), Spec{URL: "http://app.test/"})
	if err != nil {
		t.Fatal(err)
	}
	if tm.Warm || tm.TotalMS <= 0 {
		t.Errorf("timing %+v", tm)
	}
	in, _ := m.Info(s.ID)
	f.Mu.Lock()
	if navs := f.Navs[in.Sandbox]; len(navs) != 1 || navs[0] != "http://app.test/" {
		t.Errorf("navs %v", f.Navs)
	}
	f.Mu.Unlock()
	r, err := m.Act(context.Background(), s.ID, proto.Action{Action: "screenshot"})
	if err != nil || string(r.Image) != "png:"+in.Sandbox {
		t.Fatalf("screenshot %q %v", r.Image, err)
	}
	if _, err := m.Act(context.Background(), s.ID, proto.Action{Action: "bad"}); !errors.Is(err, ErrBadReq) {
		t.Errorf("bad action: %v", err)
	}
	if out, err := m.Exec(context.Background(), s.ID, []string{"id"}); err != nil || string(out) != in.Sandbox+":id" {
		t.Errorf("exec %q %v", out, err)
	}
	if err := m.Delete(s.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Info(s.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("after delete: %v", err)
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if len(f.Killed) != 1 || f.Killed[0] != in.Sandbox {
		t.Errorf("killed %v", f.Killed)
	}
}

func TestWarmPoolAndReset(t *testing.T) {
	m, f := newManager(t, 1, nil)
	waitPool(t, m, 1)
	s, tm, err := m.Create(context.Background(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	if !tm.Warm {
		t.Errorf("create not warm: %+v", tm)
	}
	before, _ := m.Info(s.ID)
	waitPool(t, m, 1)
	rt, err := m.Reset(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !rt.Warm {
		t.Errorf("reset not warm: %+v", rt)
	}
	after, _ := m.Info(s.ID)
	if after.Sandbox == before.Sandbox || after.Generation != before.Generation+1 || after.Resets != 1 {
		t.Errorf("before %+v after %+v", before, after)
	}
	r, err := m.Act(context.Background(), s.ID, proto.Action{Action: "screenshot"})
	if err != nil || string(r.Image) != "png:"+after.Sandbox {
		t.Fatalf("screenshot after reset %q %v", r.Image, err)
	}
	// The old sandbox is torn down in the background.
	for i := 0; i < 100; i++ {
		f.Mu.Lock()
		n := len(f.Killed)
		f.Mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if len(f.Killed) != 1 || f.Killed[0] != before.Sandbox {
		t.Errorf("killed %v, want %s", f.Killed, before.Sandbox)
	}
}

func TestRefillWaitsBehindClaims(t *testing.T) {
	const delay = 300 * time.Millisecond
	root := t.TempDir()
	m, f := newManagerCfg(t, Config{PoolSize: 1, CgroupRoot: root, RefillDelay: delay})
	waitPool(t, m, 1) // the first fill has no claim to wait behind
	// A warm claim, then one that cannot raise its warm sandbox, drops it and boots its own. The refill waits behind
	// each from the claim's start: the take that wakes it must not find the claim unrecorded.
	for _, drop := range []bool{false, true} {
		if drop {
			os.Remove(filepath.Join(root, onlySandbox(t, f), "cpu.weight"))
		}
		t0 := time.Now()
		s, tm, err := m.Create(context.Background(), Spec{})
		if err != nil || tm.Warm == drop {
			t.Fatalf("create %+v %v, want warm %v", tm, err, !drop)
		}
		waitPool(t, m, 1)
		if d := time.Since(t0); d < delay {
			t.Fatalf("pool refilled %v after the claim (dropped %v), want at least %v", d, drop, delay)
		}
		m.Delete(s.ID)
	}
}

// Claims that keep coming faster than RefillDelay do not keep the pool empty: a claim during the wait does not start
// it over, so the pool is warm again one delay after the claim that emptied it.
func TestSteadyClaimsDoNotStarveRefill(t *testing.T) {
	const delay = 300 * time.Millisecond
	m, _ := newManagerCfg(t, Config{PoolSize: 1, RefillDelay: delay})
	waitPool(t, m, 1)
	t0 := time.Now()
	s, tm, err := m.Create(context.Background(), Spec{})
	if err != nil || !tm.Warm {
		t.Fatalf("create %+v %v", tm, err)
	}
	for {
		time.Sleep(delay / 5)
		tm, err := m.Reset(context.Background(), s.ID)
		if err != nil {
			t.Fatal(err)
		}
		if tm.Warm {
			return
		}
		if d := time.Since(t0); d > 4*delay {
			t.Fatalf("no warm claim %v after the pool emptied, with a claim every %v", d, delay/5)
		}
	}
}

func TestCloseDuringRefillDelay(t *testing.T) {
	m, _ := newManagerCfg(t, Config{PoolSize: 1, RefillDelay: time.Hour})
	waitPool(t, m, 1)
	if _, _, err := m.Create(context.Background(), Spec{}); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { m.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited out the refill delay")
	}
}

func TestPoolCPUWeight(t *testing.T) {
	root := t.TempDir()
	m, f := newManagerCfg(t, Config{PoolSize: 1, CgroupRoot: root, RefillDelay: time.Hour})
	waitPool(t, m, 1)
	warm := onlySandbox(t, f)
	if w := f.Weight(warm); w != "1" {
		t.Fatalf("pool sandbox at cpu.weight %q, want 1", w)
	}
	s, tm, err := m.Create(context.Background(), Spec{})
	if err != nil || !tm.Warm {
		t.Fatalf("create %+v %v", tm, err)
	}
	if in, _ := m.Info(s.ID); in.Sandbox != warm || f.Weight(warm) != "100" {
		t.Fatalf("session got %s at cpu.weight %q, want %s raised to 100", in.Sandbox, f.Weight(in.Sandbox), warm)
	}
	// The refill waits an hour, so this session's sandbox boots for it, and never runs at the pool's weight.
	s, tm, err = m.Create(context.Background(), Spec{})
	if err != nil || tm.Warm {
		t.Fatalf("create %+v %v, want a cold boot", tm, err)
	}
	if in, _ := m.Info(s.ID); f.Weight(in.Sandbox) != "100" {
		t.Fatalf("cold sandbox at cpu.weight %q, want 100", f.Weight(in.Sandbox))
	}
}

func TestClaimDropsSandboxItCannotRaise(t *testing.T) {
	root := t.TempDir()
	m, f := newManagerCfg(t, Config{PoolSize: 1, CgroupRoot: root, RefillDelay: time.Hour})
	waitPool(t, m, 1)
	warm := onlySandbox(t, f)
	os.Remove(filepath.Join(root, warm, "cpu.weight")) // as if its cgroup had no cpu controller
	s, tm, err := m.Create(context.Background(), Spec{})
	if err != nil || tm.Warm {
		t.Fatalf("create %+v %v, want a cold boot in place of the warm sandbox", tm, err)
	}
	in, _ := m.Info(s.ID)
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if in.Sandbox == warm || len(f.Killed) != 1 || f.Killed[0] != warm {
		t.Fatalf("session got %s, killed %v; want %s dropped", in.Sandbox, f.Killed, warm)
	}
}

// Without a cgroup root nothing could raise a pool sandbox's weight, so it boots at the default.
func TestPoolWeightNeedsCgroupRoot(t *testing.T) {
	m, f := newManager(t, 1, nil)
	waitPool(t, m, 1)
	spec, err := os.ReadFile(filepath.Join(m.cfg.StateDir, onlySandbox(t, f), "bundle", "config.json"))
	if err != nil || strings.Contains(string(spec), `"shares"`) {
		t.Fatalf("pool sandbox sets cpu.shares with no cgroup root to raise it (%v)", err)
	}
}

func TestPolicyAndCredentials(t *testing.T) {
	var seen []string
	var mu sync.Mutex
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		fmt.Fprint(w, "ok")
	}))
	defer up.Close()
	static := map[string]string{"app.test": up.Listener.Addr().String(), "other.test": up.Listener.Addr().String()}
	m, f := newManager(t, 1, static)
	waitPool(t, m, 1)
	// A warm sandbox nobody has claimed gets nothing out.
	var warm string
	f.Mu.Lock()
	for id := range f.Conns {
		warm = id
	}
	f.Mu.Unlock()
	if code, _ := f.Get(t, warm, "http://app.test/"); code != 403 {
		t.Fatalf("unclaimed sandbox egress %d", code)
	}
	s, _, err := m.Create(context.Background(), Spec{Allow: []string{"app.test"},
		Credentials: []CredSpec{{Host: "app.test"}}})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := m.Info(s.ID)
	if code, body := f.Get(t, in.Sandbox, "http://app.test/"); code != 200 || body != "ok" {
		t.Fatalf("allowed %d %q", code, body)
	}
	if code, _ := f.Get(t, in.Sandbox, "http://other.test/"); code != 403 {
		t.Fatalf("other.test %d", code)
	}
	mu.Lock()
	tok := strings.TrimPrefix(seen[0], "Bearer ")
	mu.Unlock()
	if id, ok := m.Whose(tok); !ok || id != s.ID {
		t.Fatalf("token %q -> %q %v", tok, id, ok)
	}
	ev, _ := m.Events(s.ID)
	if len(ev) != 2 || !ev[0].Allowed || ev[0].Injected != "Authorization" || ev[1].Allowed || ev[1].Host != "other.test" {
		t.Fatalf("events %+v", ev)
	}
	waitPool(t, m, 1)
	if _, err := m.Reset(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.Whose(tok); ok {
		t.Fatal("old credential still live after reset")
	}
	in2, _ := m.Info(s.ID)
	f.Get(t, in2.Sandbox, "http://app.test/")
	mu.Lock()
	tok2 := strings.TrimPrefix(seen[len(seen)-1], "Bearer ")
	mu.Unlock()
	if tok2 == tok {
		t.Fatal("credential not rotated")
	}
	if id, ok := m.Whose(tok2); !ok || id != s.ID {
		t.Fatal("new credential not live")
	}
	m.Delete(s.ID)
	if _, ok := m.Whose(tok2); ok {
		t.Fatal("credential live after delete")
	}
}

func TestBadSpecs(t *testing.T) {
	m, _ := newManager(t, 0, nil)
	for _, sp := range []Spec{
		{Allow: []string{"1.2.3.4"}},
		{Allow: []string{"a.test"}, Credentials: []CredSpec{{Host: "b.test"}}},
		{Allow: []string{"*.a.test"}, Credentials: []CredSpec{{Host: "x.a.test"}}},
		{Allow: []string{"a.test"}, Credentials: []CredSpec{{Host: "a.test", Header: "X Bad"}}},
		{URL: strings.Repeat("x", 3000)},
	} {
		if _, _, err := m.Create(context.Background(), sp); !errors.Is(err, ErrBadReq) {
			t.Errorf("%+v: %v", sp, err)
		}
	}
}

func TestLimitAndBootFailure(t *testing.T) {
	m, f := newManager(t, 0, nil)
	f.FailNext = true
	if _, _, err := m.Create(context.Background(), Spec{}); err == nil {
		t.Fatal("want boot error")
	}
	if len(m.List()) != 0 {
		t.Fatal("failed create left a session")
	}
	for i := 0; i < 3; i++ {
		if _, _, err := m.Create(context.Background(), Spec{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := m.Create(context.Background(), Spec{}); !errors.Is(err, ErrFull) {
		t.Fatalf("4th session: %v", err)
	}
}

func TestCgroupRemoved(t *testing.T) {
	m, _ := newManager(t, 0, nil)
	root := t.TempDir()
	m.cfg.CgroupRoot = root
	s, _, err := m.Create(context.Background(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := m.Info(s.ID)
	if err := os.Mkdir(filepath.Join(root, in.Sandbox), 0o755); err != nil { // as the runtime would
		t.Fatal(err)
	}
	m.Delete(s.ID)
	if _, err := os.Stat(filepath.Join(root, in.Sandbox)); !os.IsNotExist(err) {
		t.Fatalf("cgroup left behind: %v", err)
	}
}

func TestDeadSandbox(t *testing.T) {
	m, f := newManager(t, 0, nil)
	s, _, err := m.Create(context.Background(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := m.Info(s.ID)
	f.Kill(in.Sandbox) // the guest goes away under the session
	if _, err := m.Act(context.Background(), s.ID, proto.Action{Action: "screenshot"}); !errors.Is(err, ErrGone) {
		t.Fatalf("want ErrGone, got %v", err)
	}
	if _, err := m.Reset(context.Background(), s.ID); err != nil {
		t.Fatalf("reset recovers a dead session: %v", err)
	}
	if _, err := m.Act(context.Background(), s.ID, proto.Action{Action: "screenshot"}); err != nil {
		t.Fatal(err)
	}
}

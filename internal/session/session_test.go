package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"deskbox/internal/egress"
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
	f := fakert.New()
	f.CgroupRoot = cfg.CgroupRoot
	cfg.Runtime = f
	return startManager(t, cfg), f
}

// startManager starts a manager on cfg's runtime, with a state dir of its own and the tests' limits.
func startManager(t *testing.T, cfg Config) *Manager {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "deskbox-test-") // unix socket paths must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfg.Rootfs, cfg.GuestBin, cfg.StateDir = "/r", "/g", dir
	cfg.MaxSessions, cfg.MemoryBytes, cfg.Pids, cfg.ReadyWait, cfg.AllowExec = 3, 1<<30, 100, 5*time.Second, true
	m, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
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
	if tm.Warm || tm.TotalMS <= 0 || !tm.DevTools {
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
	s, tm, err := m.Create(context.Background(), Spec{URL: "http://app.test/"})
	if err != nil {
		t.Fatal(err)
	}
	// DevTools passes on what the guest said about the navigate that opened the URL.
	if !tm.Warm || !tm.DevTools {
		t.Errorf("create not warm, or not over devtools: %+v", tm)
	}
	before, _ := m.Info(s.ID)
	waitPool(t, m, 1)
	rt, err := m.Reset(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !rt.Warm || !rt.DevTools {
		t.Errorf("reset not warm, or not over devtools: %+v", rt)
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
	ev, _, _ := m.Events(s.ID)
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

func TestEventCaps(t *testing.T) {
	m, _ := newManager(t, 0, nil)
	s, _, err := m.Create(context.Background(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	logPorts := func(allowed bool, from, to int) {
		for i := from; i < to; i++ {
			s.logEvent(egress.Event{Port: uint16(i), Allowed: allowed}, 1)
		}
	}
	// One allowed decision, then a flood of refusals, which push out only each other.
	logPorts(true, 0, 1)
	logPorts(false, 1, 1+maxEvents)
	if ev, dropped, _ := m.Events(s.ID); len(ev) != 1+maxEvents || dropped != (Dropped{}) {
		t.Fatalf("at the cap: %d events, %+v dropped", len(ev), dropped)
	}
	logPorts(false, 1+maxEvents, 6+maxEvents)
	ev, dropped, err := m.Events(s.ID)
	if err != nil || len(ev) != 1+maxEvents || dropped != (Dropped{Refused: 5}) {
		t.Fatalf("past the refusal cap: %d events, %+v dropped, %v", len(ev), dropped, err)
	}
	// Oldest first across both logs; the five oldest refusals went.
	if !ev[0].Allowed || ev[0].Port != 0 || ev[0].Generation != 1 || ev[1].Port != 6 || ev[len(ev)-1].Port != 5+maxEvents {
		t.Fatalf("kept %+v, %+v .. %+v", ev[0], ev[1], ev[len(ev)-1])
	}
	// Allowed decisions push out only allowed ones.
	logPorts(true, 10000, 10000+maxEvents)
	ev, dropped, _ = m.Events(s.ID)
	if len(ev) != 2*maxEvents || dropped != (Dropped{Allowed: 1, Refused: 5}) || ev[0].Port != 6 ||
		!ev[maxEvents].Allowed || ev[maxEvents].Port != 10000 || ev[len(ev)-1].Port != 9999+maxEvents {
		t.Fatalf("past both caps: %d events, %+v dropped, %+v .. %+v", len(ev), dropped, ev[0], ev[len(ev)-1])
	}
	if _, _, err := m.Events("s-nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown session: %v", err)
	}
}

// The sandbox picks a request's host and method. The log keeps at most maxHost and maxMethod bytes of them, as
// copies, so an event does not keep the request line it came from alive.
func TestEventSizeCap(t *testing.T) {
	m, _ := newManager(t, 0, nil)
	s, _, err := m.Create(context.Background(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	host, method := strings.Repeat("a", 1<<20)+".example.test", strings.Repeat("M", 1<<20)
	s.logEvent(egress.Event{Host: host, Method: method}, 1)
	ev, _, _ := m.Events(s.ID)
	h, mt := ev[0].Host, ev[0].Method
	hostCopied := unsafe.StringData(h) != unsafe.StringData(host[len(host)-maxHost:])
	methodCopied := unsafe.StringData(mt) != unsafe.StringData(method)
	if len(h) != maxHost || !strings.HasSuffix(h, ".example.test") || !hostCopied ||
		len(mt) != maxMethod || !methodCopied {
		t.Fatalf("host %d bytes ending %q, copied %v; method %d bytes, copied %v",
			len(h), h[max(0, len(h)-20):], hostCopied, len(mt), methodCopied)
	}
}

// namedSockets is the fake runtime with its guest dialing the host's sockets under names of its own, as Firecracker's
// guest reaches them through <uds_path>_<port>.
type namedSockets struct{ *fakert.Runtime }

func (namedSockets) SocketNames() (ctl, egress string) { return "v.sock_1024", "v.sock_1025" }

// A runtime that names its sockets gets the manager's listeners there, and only there; the state dir and the sandbox
// dir let a runtime running as the sandbox's uid pass to them, under a umask that would keep it out.
func TestSocketNames(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "page") }))
	defer up.Close()
	dir, err := os.MkdirTemp("/tmp", "deskbox-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	f := fakert.New()
	f.CtlSock, f.EgressSock = namedSockets{}.SocketNames()
	m, err := New(Config{Runtime: namedSockets{f}, Rootfs: "/r", GuestBin: "/g", StateDir: dir, MaxSessions: 1,
		MemoryBytes: 1 << 30, Pids: 100, ReadyWait: 5 * time.Second,
		Static: map[string]string{"app.test": strings.TrimPrefix(up.URL, "http://")}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	s, _, err := m.Create(context.Background(), Spec{Allow: []string{"app.test"}})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := m.Info(s.ID)
	sock := filepath.Join(dir, in.Sandbox, "sock")
	for name, want := range map[string]bool{"v.sock_1024": true, "v.sock_1025": true, "ctl.sock": false, "egress.sock": false} {
		if _, err := os.Stat(filepath.Join(sock, name)); (err == nil) != want {
			t.Errorf("%s: exists %v, want %v", name, err == nil, want)
		}
	}
	if code, body := f.Get(t, in.Sandbox, "http://app.test/"); code != 200 || body != "page" {
		t.Errorf("egress through v.sock_1025: %d %q", code, body)
	}
	for _, d := range []string{dir, filepath.Join(dir, in.Sandbox)} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o711 {
			t.Errorf("%s: %v %v", d, fi.Mode(), err)
		}
	}
	if m.Runtime() != "fake" {
		t.Errorf("runtime %q", m.Runtime())
	}
}

// heldKill holds every Kill until release is closed.
type heldKill struct {
	*fakert.Runtime
	release chan struct{}
}

func (h heldKill) Kill(id string) error {
	<-h.release
	return h.Runtime.Kill(id)
}

// A decision the old sandbox's proxy finishes after a reset still reaches the log, under the old generation, and the
// old sandbox's new requests meet the deny-all policy.
func TestEventsAcrossReset(t *testing.T) {
	arrived, answer := make(chan struct{}, 2), make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-answer
		fmt.Fprint(w, "ok")
	}))
	defer up.Close()
	m, f := newManager(t, 0, map[string]string{"slow.test": up.Listener.Addr().String()})
	// Teardown closes the old sandbox's proxy only after Kill (and the cgroup drain). Hold Kill, as a slow runtime
	// would, so the proxy outlives the reset.
	release := make(chan struct{})
	m.cfg.Runtime = heldKill{f, release}
	t.Cleanup(func() { close(release) })
	s, _, err := m.Create(context.Background(), Spec{Allow: []string{"slow.test"},
		Credentials: []CredSpec{{Host: "slow.test"}}})
	if err != nil {
		t.Fatal(err)
	}
	old, _ := m.Info(s.ID)
	reset := make(chan error, 1)
	go func() {
		<-arrived // the old sandbox's request is at the upstream, with its credential
		_, err := m.Reset(context.Background(), s.ID)
		close(answer)
		reset <- err
	}()
	if code, body := f.Get(t, old.Sandbox, "http://slow.test/"); code != 200 || body != "ok" {
		t.Fatalf("request in flight at the reset: %d %q", code, body)
	}
	if err := <-reset; err != nil {
		t.Fatal(err)
	}
	if code, _ := f.Get(t, old.Sandbox, "http://slow.test/"); code != 403 {
		t.Fatalf("old sandbox after the reset: %d", code)
	}
	ev, dropped, _ := m.Events(s.ID)
	if len(ev) != 2 || dropped != (Dropped{}) ||
		!ev[0].Allowed || ev[0].Injected != "Authorization" || ev[0].Generation != 1 ||
		ev[1].Allowed || ev[1].Reason != egress.NotAllowed || ev[1].Generation != 1 {
		t.Fatalf("events %+v, dropped %+v", ev, dropped)
	}
}

// The manager's egress caps reach each sandbox's proxy, and its refusals reach the session's log. The byte budget is
// the session's: a reset brings a fresh sandbox, not a fresh budget.
func TestEgressCaps(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer up.Close()
	m, f := newManager(t, 0, map[string]string{"app.test": up.Listener.Addr().String()})
	// Room for one small request with its connection's charge, and not for a second connection's charge.
	m.cfg.EgressConns, m.cfg.EgressBytes = 2, 1000
	s, _, err := m.Create(context.Background(), Spec{Allow: []string{"app.test"}})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := m.Info(s.ID)
	for i, want := range []int{200, 403} {
		if code, _ := f.Get(t, in.Sandbox, "http://app.test/"); code != want {
			t.Fatalf("request %d: %d, want %d", i+1, code, want)
		}
	}
	if _, err := m.Reset(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	in, _ = m.Info(s.ID)
	if code, _ := f.Get(t, in.Sandbox, "http://app.test/"); code != 403 {
		t.Fatalf("after a reset: %d, want the spent budget to hold", code)
	}
	ev, _, _ := m.Events(s.ID)
	if len(ev) != 3 || !ev[0].Allowed || ev[1].Reason != egress.ByteLimit || ev[1].Generation != 1 ||
		ev[2].Reason != egress.ByteLimit || ev[2].Generation != 2 {
		t.Fatalf("events %+v", ev)
	}
	s.mu.Lock()
	p := s.sb.proxy
	s.mu.Unlock()
	if p.MaxConns != 2 {
		t.Fatalf("proxy conn cap %d", p.MaxConns)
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

func TestCPUCap(t *testing.T) {
	m, _ := newManager(t, 0, nil)
	m.cfg.CPUs = 1.5 // no pool, so nothing has booted with the old value
	s, _, err := m.Create(context.Background(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := m.Info(s.ID)
	b, err := os.ReadFile(filepath.Join(m.cfg.StateDir, in.Sandbox, "bundle", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Linux struct {
			Resources struct {
				CPU struct {
					Quota  int64
					Period uint64
				}
			}
		}
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	if cpu := spec.Linux.Resources.CPU; cpu.Quota != 150000 || cpu.Period != 100000 {
		t.Fatalf("sandbox spec cpu %+v, want 150000 per 100000", cpu)
	}
	for _, bad := range []float64{-1, 0.001} {
		if _, err := New(Config{Runtime: fakert.New(), StateDir: t.TempDir(), CPUs: bad}); err == nil {
			t.Errorf("cap %v accepted", bad)
		}
	}
}

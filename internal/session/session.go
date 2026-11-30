// Package session runs deskbox sessions. A session is an API-level handle with its own egress policy, credential and
// event log; underneath it is one sandbox (an OCI container with Xvfb, a browser and deskbox-guest). Sandboxes start
// from one read-only rootfs with fresh tmpfs, so every new sandbox is clean. A warm pool keeps sandboxes booted with
// no session and a deny-all policy; creating or resetting a session claims one, so neither waits for a browser to
// start. The pool refills behind the sessions: it waits RefillDelay after a claim, and boots at the lowest CPU weight,
// which the claim raises. Reset throws the old sandbox away and revokes the old credential.
package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"deskbox/internal/egress"
	"deskbox/internal/oci"
	"deskbox/internal/proto"
	"deskbox/internal/seccomp"
)

// Errors the API maps to status codes.
var (
	ErrNotFound = errors.New("session not found")
	ErrFull     = errors.New("session limit reached")
	ErrBadReq   = errors.New("bad request")
	ErrGone     = errors.New("sandbox exited")
)

// Config is the manager's fixed settings.
type Config struct {
	Runtime     Runtime
	Rootfs      string
	GuestBin    string
	StateDir    string // per-sandbox dirs go under it
	Width       int
	Height      int
	PoolSize    int
	MaxSessions int
	MemoryBytes int64
	Pids        int64
	UIDBase     uint32            // first host uid of slot 0's range
	Static      map[string]string // stand-in hosts: name -> loopback addr
	AllowExec   bool              // tests only: run commands in a sandbox
	ReadyWait   time.Duration     // how long a sandbox may take to say hello
	CgroupRoot  string            // host dir of sandbox cgroups, for removal and pool CPU weights ("" skips both)
	RefillDelay time.Duration     // after a claim, how long the pool waits to boot a replacement (0: no wait)
	Logf        func(format string, a ...any)
}

// Timing is how long a lifecycle step took, in milliseconds. Warm says the sandbox came from the pool.
type Timing struct {
	TotalMS    float64 `json:"total_ms"`
	Warm       bool    `json:"warm"`
	ClaimMS    float64 `json:"claim_ms"`              // getting a ready sandbox: pool take, or a full boot
	NavigateMS float64 `json:"navigate_ms,omitempty"` // sending the browser to the session's URL
	BootMS     float64 `json:"boot_ms,omitempty"`     // sandbox start to guest hello (cold only)
	BrowserMS  int64   `json:"browser_ms,omitempty"`  // guest's own start to browser window (cold only)
}

// CredSpec asks for a per-session credential added to plain-HTTP requests for Host.
type CredSpec struct {
	Host   string `json:"host"`
	Header string `json:"header"`
}

// Spec is what a session is created with.
type Spec struct {
	Allow       []string   `json:"allow"`
	Credentials []CredSpec `json:"credentials"`
	URL         string     `json:"url"`
}

// Session is one live session.
type Session struct {
	ID      string
	Spec    Spec
	Created time.Time

	mu     sync.Mutex
	sb     *sandbox
	gen    int
	token  string
	policy atomic.Pointer[egress.Policy]
	events []Event
	resets int
}

// Event is one egress decision tagged with the sandbox generation it came from.
type Event struct {
	egress.Event
	Generation int `json:"generation"`
}

const maxEvents = 1000

// Info is the session as the API shows it.
type Info struct {
	ID         string    `json:"id"`
	Created    time.Time `json:"created"`
	Generation int       `json:"generation"`
	Sandbox    string    `json:"sandbox"`
	Width      int       `json:"width"`
	Height     int       `json:"height"`
	Allow      []string  `json:"allow"`
	Creds      []string  `json:"credential_hosts"`
	Resets     int       `json:"resets"`
}

type sandbox struct {
	id      string
	slot    int
	dir     string
	ctl     net.Listener
	egressL net.Listener
	proxy   *egress.Proxy
	conn    net.Conn
	hello   proto.Hello
	mu      sync.Mutex // one request at a time
	next    uint64
	owner   atomic.Pointer[Session]
	dead    atomic.Bool
	started time.Time
	lowCPU  bool // booted at the pool's CPU weight; a claim must raise it
}

// Manager owns every session and the warm pool.
type Manager struct {
	cfg  Config
	sc   *seccomp.Seccomp
	deny *egress.Policy

	mu        sync.Mutex
	sessions  map[string]*Session
	tokens    map[string]string // live credential -> session id
	slots     []bool
	lastClaim time.Time // when a session last got a sandbox; refills wait RefillDelay from here
	pool      chan *sandbox
	closed    bool
	wg        sync.WaitGroup
	stop      chan struct{}
	refill    chan struct{}
}

// New starts a manager and begins filling its pool.
func New(cfg Config) (*Manager, error) {
	if cfg.Width == 0 {
		cfg.Width, cfg.Height = 1280, 800
	}
	if cfg.MaxSessions == 0 {
		cfg.MaxSessions = 8
	}
	if cfg.ReadyWait == 0 {
		cfg.ReadyWait = 60 * time.Second
	}
	if cfg.Logf == nil {
		cfg.Logf = func(string, ...any) {}
	}
	if cfg.UIDBase == 0 {
		cfg.UIDBase = 1 << 20
	}
	sc, err := seccomp.Native()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.StateDir, 0o711); err != nil {
		return nil, err
	}
	m := &Manager{cfg: cfg, sc: sc, deny: &egress.Policy{}, sessions: map[string]*Session{}, tokens: map[string]string{},
		slots: make([]bool, cfg.MaxSessions+cfg.PoolSize+cfg.MaxSessions), pool: make(chan *sandbox, max(cfg.PoolSize, 1)),
		stop: make(chan struct{}), refill: make(chan struct{}, 1)}
	if cfg.PoolSize > 0 {
		m.wg.Add(1)
		go m.filler()
		m.kick()
	}
	return m, nil
}

func randID(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (m *Manager) kick() {
	select {
	case m.refill <- struct{}{}:
	default:
	}
}

// filler keeps the pool full, one sandbox at a time.
func (m *Manager) filler() {
	defer m.wg.Done()
	for {
		select {
		case <-m.stop:
			return
		case <-m.refill:
		}
		for len(m.pool) < m.cfg.PoolSize {
			if !m.pace() {
				return
			}
			sb, err := m.boot(context.Background(), true)
			if err != nil {
				m.cfg.Logf("pool: boot: %v", err)
				select {
				case <-m.stop:
					return
				case <-time.After(2 * time.Second):
				}
				continue
			}
			select {
			case m.pool <- sb:
			case <-m.stop:
				m.destroy(sb)
				return
			}
		}
	}
}

// pace holds a refill until RefillDelay has passed since the last claim, so a booting browser does not compete with
// the page a new session is loading (under gVisor that contention made the warm p95 4-7 s). A claim during the wait
// starts it over. It reports false if the manager is closing.
func (m *Manager) pace() bool {
	for {
		m.mu.Lock()
		wait := time.Until(m.lastClaim.Add(m.cfg.RefillDelay))
		m.mu.Unlock()
		if wait <= 0 {
			return true
		}
		select {
		case <-m.stop:
			return false
		case <-time.After(wait):
		}
	}
}

func (m *Manager) slot() (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, used := range m.slots {
		if !used {
			m.slots[i] = true
			return i, nil
		}
	}
	return 0, ErrFull
}

func (m *Manager) freeSlot(i int) {
	m.mu.Lock()
	m.slots[i] = false
	m.mu.Unlock()
}

// CPU weights. A pool sandbox boots at the lowest weight, so a refill runs on CPU that live sessions leave idle; the
// claim raises it to the kernel's default. The weight goes in through the spec, so it holds from the moment the
// runtime makes the cgroup, before the guest runs. The spec takes cgroup v1 shares: runc 1.1, crun 1.21 and runsc
// convert them as 1 + (shares-2)*9999/262142 and newer runc maps 2 or less to 1, so 2 shares is cpu.weight 1 on all of
// them (Kubernetes' BestEffort pods use the same 2). A sandbox booted for a waiting session sets no shares and starts
// at the default; 1024 shares would give it 39 on these runtimes.
const (
	poolCPUShares    = 2
	claimedCPUWeight = 100
)

// boot starts one sandbox and waits for its guest's hello. A pool sandbox starts at the pool's CPU weight if deskboxd
// manages the cgroups, since only then can a claim raise it.
func (m *Manager) boot(ctx context.Context, pool bool) (*sandbox, error) {
	slot, err := m.slot()
	if err != nil {
		return nil, err
	}
	sb := &sandbox{id: "dbx-" + randID(6), slot: slot, started: time.Now(), lowCPU: pool && m.cfg.CgroupRoot != ""}
	var shares uint64
	if sb.lowCPU {
		shares = poolCPUShares
	}
	sb.dir = filepath.Join(m.cfg.StateDir, sb.id)
	fail := func(err error) (*sandbox, error) {
		m.destroy(sb)
		return nil, err
	}
	sock := filepath.Join(sb.dir, "sock")
	bundle := filepath.Join(sb.dir, "bundle")
	for _, d := range []string{sock, bundle} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fail(err)
		}
	}
	hostUID := m.cfg.UIDBase + uint32(slot)*65536
	guestUID := int(hostUID) + oci.UID
	if sb.ctl, err = listenUnix(filepath.Join(sock, "ctl.sock"), guestUID); err != nil {
		return fail(err)
	}
	if sb.egressL, err = listenUnix(filepath.Join(sock, "egress.sock"), guestUID); err != nil {
		return fail(err)
	}
	// Only this sandbox's session user (and root) may reach its sockets.
	if err := os.Chown(sock, guestUID, guestUID); err != nil && os.Geteuid() == 0 {
		return fail(err)
	}
	sb.proxy = &egress.Proxy{
		Policy: func() *egress.Policy {
			if s := sb.owner.Load(); s != nil {
				return s.policy.Load()
			}
			return m.deny
		},
		Log: func(e egress.Event) {
			if s := sb.owner.Load(); s != nil {
				s.logEvent(e)
			}
		},
	}
	go sb.proxy.Serve(sb.egressL)
	spec, err := oci.Spec(oci.Options{
		Rootfs: m.cfg.Rootfs, SockDir: sock, GuestBin: m.cfg.GuestBin, HostUID: hostUID,
		Args:        []string{fmt.Sprintf("--width=%d", m.cfg.Width), fmt.Sprintf("--height=%d", m.cfg.Height)},
		CgroupsPath: "/deskbox/" + sb.id, MemoryBytes: m.cfg.MemoryBytes, Pids: m.cfg.Pids, CPUShares: shares,
		Seccomp: m.sc,
	})
	if err != nil {
		return fail(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "config.json"), spec, 0o600); err != nil {
		return fail(err)
	}
	logf, err := os.OpenFile(filepath.Join(sb.dir, "guest.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fail(err)
	}
	defer logf.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := sb.ctl.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	if err := m.cfg.Runtime.Start(ctx, sb.id, bundle, logf); err != nil {
		return fail(fmt.Errorf("%w: %s", err, tail(filepath.Join(sb.dir, "guest.log"), 600)))
	}
	select {
	case sb.conn = <-accepted:
	case <-time.After(m.cfg.ReadyWait):
		return fail(fmt.Errorf("sandbox %s: no guest after %v", sb.id, m.cfg.ReadyWait))
	case <-ctx.Done():
		return fail(ctx.Err())
	}
	sb.conn.SetDeadline(time.Now().Add(m.cfg.ReadyWait))
	if err := proto.ReadMsg(sb.conn, &sb.hello, 4096); err != nil {
		return fail(fmt.Errorf("sandbox %s: hello: %w", sb.id, err))
	}
	sb.conn.SetDeadline(time.Time{})
	if sb.hello.Width != m.cfg.Width || sb.hello.Height != m.cfg.Height {
		return fail(fmt.Errorf("sandbox %s: guest screen %dx%d", sb.id, sb.hello.Width, sb.hello.Height))
	}
	return sb, nil
}

// tail is the last n bytes of a log, for error messages.
func tail(path string, n int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > n {
		f.Seek(-n, io.SeekEnd)
	}
	b, _ := io.ReadAll(f)
	return strings.TrimSpace(string(b))
}

func listenUnix(path string, uid int) (net.Listener, error) {
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(path, uid, uid); err != nil {
			l.Close()
			return nil, err
		}
	}
	return l, os.Chmod(path, 0o600)
}

// destroy tears a sandbox down: runtime state, sockets, dir, slot.
func (m *Manager) destroy(sb *sandbox) {
	sb.dead.Store(true)
	if sb.conn != nil {
		sb.conn.Close()
	}
	if err := m.cfg.Runtime.Kill(sb.id); err != nil {
		m.cfg.Logf("kill %s: %v", sb.id, err)
	}
	if m.cfg.CgroupRoot != "" {
		if err := removeCgroup(filepath.Join(m.cfg.CgroupRoot, sb.id), 5*time.Second); err != nil {
			m.cfg.Logf("cgroup %s: %v", sb.id, err)
		}
	}
	if sb.ctl != nil {
		sb.ctl.Close()
	}
	if sb.proxy != nil {
		sb.proxy.Close()
	}
	if sb.egressL != nil {
		sb.egressL.Close()
	}
	os.RemoveAll(sb.dir)
	m.freeSlot(sb.slot)
}

// claim takes a warm sandbox, or boots one.
func (m *Manager) claim(ctx context.Context) (*sandbox, Timing, error) {
	t0 := time.Now()
	for {
		select {
		case sb := <-m.pool:
			if err := m.ready(sb); err != nil {
				m.cfg.Logf("claim %s: %v", sb.id, err)
				m.kick()
				m.destroy(sb)
				continue
			}
			m.claimed()
			return sb, Timing{Warm: true, ClaimMS: ms(time.Since(t0))}, nil
		default:
		}
		break
	}
	sb, err := m.boot(ctx, false)
	if err != nil {
		return nil, Timing{}, err
	}
	m.claimed()
	return sb, Timing{ClaimMS: ms(time.Since(t0)), BootMS: ms(time.Since(sb.started)), BrowserMS: sb.hello.BrowserMS}, nil
}

// ready gets a sandbox from the pool ready for a session: alive, and at a live session's CPU weight. One whose weight
// can't be raised is not handed out, since it may still run at the pool's. CgroupRoot/<id> is the sandbox's cgroup
// under runc, crun and runsc alike: runsc runs its Sentry, gofer and systrap stubs there (results/runsc/host-uids.txt),
// and a weight on that dir also covers anything a runtime nests below it.
func (m *Manager) ready(sb *sandbox) error {
	if sb.dead.Load() {
		return ErrGone
	}
	if !sb.lowCPU {
		return nil
	}
	return setCPUWeight(filepath.Join(m.cfg.CgroupRoot, sb.id), claimedCPUWeight)
}

// claimed notes that a session just got a sandbox, then wakes the filler, which waits RefillDelay from now. In that
// order: a filler woken first would see the previous claim and boot at once.
func (m *Manager) claimed() {
	m.mu.Lock()
	m.lastClaim = time.Now()
	m.mu.Unlock()
	m.kick()
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// policy builds a session's egress policy and validates its spec.
func (m *Manager) policy(spec Spec, token string) (*egress.Policy, error) {
	p := &egress.Policy{Static: m.cfg.Static}
	if len(spec.Allow) > 64 {
		return nil, fmt.Errorf("%w: at most 64 allow entries", ErrBadReq)
	}
	for _, a := range spec.Allow {
		r, err := egress.ParseRule(a)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrBadReq, err)
		}
		p.Allow = append(p.Allow, r)
	}
	for _, c := range spec.Credentials {
		if c.Header == "" {
			c.Header = "Authorization"
		}
		if !validHeader(c.Header) {
			return nil, fmt.Errorf("%w: bad header %q", ErrBadReq, c.Header)
		}
		allowed := false
		for _, r := range p.Allow {
			if r.Host == c.Host {
				allowed = true
			}
		}
		if !allowed {
			return nil, fmt.Errorf("%w: credential host %q is not an exact allow entry", ErrBadReq, c.Host)
		}
		p.Creds = append(p.Creds, egress.Cred{Host: c.Host, Header: c.Header, Value: "Bearer " + token})
	}
	return p, nil
}

func validHeader(h string) bool {
	if h == "" || len(h) > 64 {
		return false
	}
	for _, c := range h {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// Create starts a session.
func (m *Manager) Create(ctx context.Context, spec Spec) (*Session, Timing, error) {
	if len(spec.URL) > 2048 {
		return nil, Timing{}, fmt.Errorf("%w: url too long", ErrBadReq)
	}
	token := "dbx_fake_" + randID(16)
	pol, err := m.policy(spec, token)
	if err != nil {
		return nil, Timing{}, err
	}
	m.mu.Lock()
	if m.closed || len(m.sessions) >= m.cfg.MaxSessions {
		m.mu.Unlock()
		return nil, Timing{}, ErrFull
	}
	s := &Session{ID: "s-" + randID(8), Spec: spec, Created: time.Now().UTC(), token: token}
	m.sessions[s.ID] = s // reserve the slot under the limit
	m.mu.Unlock()
	s.policy.Store(pol)
	t0 := time.Now()
	sb, tm, err := m.claim(ctx)
	if err != nil {
		m.mu.Lock()
		delete(m.sessions, s.ID)
		m.mu.Unlock()
		return nil, Timing{}, err
	}
	m.attach(s, sb, token)
	t1 := time.Now()
	if err := m.open(ctx, s); err != nil {
		m.Delete(s.ID)
		return nil, Timing{}, err
	}
	tm.NavigateMS = ms(time.Since(t1))
	tm.TotalMS = ms(time.Since(t0))
	return s, tm, nil
}

// attach makes sb s's sandbox and registers s's credential.
func (m *Manager) attach(s *Session, sb *sandbox, token string) {
	s.mu.Lock()
	s.sb, s.token = sb, token
	s.gen++
	s.mu.Unlock()
	sb.owner.Store(s)
	m.mu.Lock()
	m.tokens[token] = s.ID
	m.mu.Unlock()
}

// open sends the browser to the session's start page.
func (m *Manager) open(ctx context.Context, s *Session) error {
	if s.Spec.URL == "" {
		return nil
	}
	_, err := m.Act(ctx, s.ID, proto.Action{Action: "navigate", URL: s.Spec.URL})
	return err
}

func (m *Manager) get(id string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sessions[id]
	if !ok {
		return nil, ErrNotFound
	}
	return s, nil
}

// Info describes session id.
func (m *Manager) Info(id string) (Info, error) {
	s, err := m.get(id)
	if err != nil {
		return Info{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	in := Info{ID: s.ID, Created: s.Created, Generation: s.gen, Width: m.cfg.Width, Height: m.cfg.Height,
		Allow: s.Spec.Allow, Resets: s.resets}
	if s.sb != nil {
		in.Sandbox = s.sb.id
	}
	for _, c := range s.Spec.Credentials {
		in.Creds = append(in.Creds, c.Host)
	}
	return in, nil
}

// List is every session id.
func (m *Manager) List() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		out = append(out, id)
	}
	return out
}

// Act runs one action in session id's sandbox.
func (m *Manager) Act(ctx context.Context, id string, a proto.Action) (proto.Response, error) {
	s, err := m.get(id)
	if err != nil {
		return proto.Response{}, err
	}
	s.mu.Lock()
	sb := s.sb
	s.mu.Unlock()
	return sb.do(ctx, a)
}

func (sb *sandbox) do(ctx context.Context, a proto.Action) (proto.Response, error) {
	sb.mu.Lock()
	defer sb.mu.Unlock()
	if sb.dead.Load() {
		return proto.Response{}, ErrGone
	}
	sb.next++
	req := proto.Request{ID: sb.next, Action: a}
	dl := time.Now().Add(30 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(dl) {
		dl = d
	}
	sb.conn.SetDeadline(dl)
	defer sb.conn.SetDeadline(time.Time{})
	if err := proto.WriteMsg(sb.conn, req); err != nil {
		sb.dead.Store(true)
		return proto.Response{}, fmt.Errorf("%w: %v", ErrGone, err)
	}
	var resp proto.Response
	if err := proto.ReadMsg(sb.conn, &resp, proto.MaxMsg); err != nil {
		sb.dead.Store(true) // a stream we can't read in step can't be trusted for the next answer
		return proto.Response{}, fmt.Errorf("%w: %v", ErrGone, err)
	}
	if resp.ID != req.ID {
		sb.dead.Store(true)
		return proto.Response{}, fmt.Errorf("%w: answer %d to request %d", ErrGone, resp.ID, req.ID)
	}
	if resp.Error != "" {
		return resp, fmt.Errorf("%w: %s", ErrBadReq, resp.Error)
	}
	return resp, nil
}

// Reset gives session id a fresh sandbox and a fresh credential. The old sandbox is torn down after the new one is
// live; Teardown in the result is not part of TotalMS.
func (m *Manager) Reset(ctx context.Context, id string) (Timing, error) {
	s, err := m.get(id)
	if err != nil {
		return Timing{}, err
	}
	t0 := time.Now()
	token := "dbx_fake_" + randID(16)
	pol, err := m.policy(s.Spec, token)
	if err != nil {
		return Timing{}, err
	}
	sb, tm, err := m.claim(ctx)
	if err != nil {
		return Timing{}, err
	}
	s.mu.Lock()
	old, oldToken := s.sb, s.token
	s.resets++
	s.mu.Unlock()
	old.owner.Store(nil) // the old sandbox's last requests now meet the deny-all policy
	m.mu.Lock()
	delete(m.tokens, oldToken)
	m.mu.Unlock()
	s.policy.Store(pol)
	m.attach(s, sb, token)
	t1 := time.Now()
	if err := m.open(ctx, s); err != nil {
		return Timing{}, err
	}
	tm.NavigateMS = ms(time.Since(t1))
	tm.TotalMS = ms(time.Since(t0))
	m.wg.Add(1)
	go func() { defer m.wg.Done(); m.destroy(old) }()
	return tm, nil
}

// Delete ends session id.
func (m *Manager) Delete(id string) error {
	m.mu.Lock()
	s, ok := m.sessions[id]
	if ok {
		delete(m.sessions, id)
		delete(m.tokens, s.token)
	}
	m.mu.Unlock()
	if !ok {
		return ErrNotFound
	}
	s.mu.Lock()
	sb := s.sb
	s.mu.Unlock()
	if sb != nil {
		sb.owner.Store(nil)
		m.destroy(sb)
	}
	return nil
}

// Events is session id's egress log.
func (m *Manager) Events(id string) ([]Event, error) {
	s, err := m.get(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Event(nil), s.events...), nil
}

func (s *Session) logEvent(e egress.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.events) >= maxEvents {
		s.events = s.events[1:]
	}
	s.events = append(s.events, Event{Event: e, Generation: s.gen})
}

// Whose is the session a live credential belongs to. Stand-in upstreams use it to check what the proxy injected.
func (m *Manager) Whose(cred string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.tokens[cred]
	return id, ok
}

// Exec runs argv in session id's sandbox. Only when Config.AllowExec is set: it exists for the isolation tests.
func (m *Manager) Exec(ctx context.Context, id string, argv []string) ([]byte, error) {
	if !m.cfg.AllowExec {
		return nil, fmt.Errorf("%w: exec is disabled", ErrBadReq)
	}
	s, err := m.get(id)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	sbid := s.sb.id
	s.mu.Unlock()
	return m.cfg.Runtime.Exec(ctx, sbid, argv)
}

// PoolSize is how many warm sandboxes are ready now.
func (m *Manager) PoolSize() int { return len(m.pool) }

// Close ends every session and drains the pool.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	close(m.stop)
	for _, id := range ids {
		m.Delete(id)
	}
	m.wg.Wait()
	for {
		select {
		case sb := <-m.pool:
			m.destroy(sb)
		default:
			return
		}
	}
}

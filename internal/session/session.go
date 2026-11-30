// Package session runs deskbox sessions. A session is an API-level handle with its own egress policy, credential and
// event log; underneath it is one sandbox (an OCI container with Xvfb, a browser and deskbox-guest). Sandboxes start
// from one read-only rootfs with fresh tmpfs, so every new sandbox is clean. A warm pool keeps sandboxes booted with
// no session and a deny-all policy; creating or resetting a session claims one, so neither waits for a browser to
// start. The pool refills behind the sessions: it waits RefillDelay after a claim, and boots at the lowest CPU weight,
// which the claim raises. Reset throws the old sandbox away and revokes the old credential. With Config.Snapshot, a
// runtime that can snapshot boots one template in full and starts every sandbox from its snapshot instead.
package session

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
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
	CPUs        float64           // CPU time cap per sandbox, in CPUs; 0 is no cap
	UIDBase     uint32            // first host uid of slot 0's range
	Static      map[string]string // stand-in hosts: "name" or "name:port" -> loopback addr
	StaticRoots *x509.CertPool    // the only roots the proxy trusts for TLS to a stand-in
	AllowExec   bool              // tests only: run commands in a sandbox
	ReadyWait   time.Duration     // how long a sandbox may take to say hello
	CgroupRoot  string            // host dir of sandbox cgroups, for removal and pool CPU weights ("" skips both)
	RefillDelay time.Duration     // after a claim, how long the pool waits to boot a replacement (0: no wait)
	EgressConns int               // requests and tunnels a sandbox may have in flight through its proxy (0: no cap)
	EgressBytes int64             // bytes a session's egress may carry, both ways, across resets (0: no cap)
	// Snapshot starts every sandbox from a snapshot (Runtime must be a Snapshotter). The snapshot is of a template: a
	// sandbox booted in full, under the pool's deny-all policy, snapshotted once its guest has said hello and then
	// destroyed, so no session ever used it and its CA's key goes with it. It is retaken in the background once half
	// SnapshotAge old, so boots go on restoring from the one before meanwhile, and none restores from one older.
	Snapshot    bool
	SnapshotAge time.Duration // 0: 30 minutes
	Logf        func(format string, a ...any)
}

// defaultSnapshotAge bounds how long the clones of one snapshot share what its template's processes made before it:
// their memory layouts, stack canaries and the random state they keep of their own, chromium's among them. At a
// restore the clone's kernel reseeds its random number generator and its guest sets the clock to the host's (#6), but
// those it can't make again.
const defaultSnapshotAge = 30 * time.Minute

// Timing is how long a lifecycle step took, in milliseconds. Warm says the sandbox came from the pool. DevTools says
// the guest reported opening the session's URL over the browser's DevTools pipe rather than the keyboard.
type Timing struct {
	TotalMS    float64 `json:"total_ms"`
	Warm       bool    `json:"warm"`
	ClaimMS    float64 `json:"claim_ms"`              // getting a ready sandbox: pool take, or a full boot
	NavigateMS float64 `json:"navigate_ms,omitempty"` // sending the browser to the session's URL
	DevTools   bool    `json:"devtools,omitempty"`
	BootMS     float64 `json:"boot_ms,omitempty"`    // sandbox start to guest hello (cold only)
	BrowserMS  int64   `json:"browser_ms,omitempty"` // guest's own start to browser window (cold only)
}

// CredSpec asks for a per-session credential added to requests for Host, plain HTTP and HTTPS: the proxy terminates
// the sandbox's TLS to Host with a certificate from the sandbox's own CA.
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
	// Allowed and refused decisions have a cap each: a refusal costs a sandbox nothing, so a flood of them must not
	// push out the requests that did get through.
	allowed eventLog
	refused eventLog
	seq     uint64 // events logged so far; it puts the two logs back in one order
	resets  int
	traces  []Generation
}

// eventLog is one kind of a session's egress decisions, the newest maxEvents of them.
type eventLog struct {
	events  []Event
	dropped int // events the cap has pushed out, so a reader knows the log is not whole
}

// Event is one egress decision tagged with the sandbox generation it came from.
type Event struct {
	egress.Event
	Generation int `json:"generation"`
	seq        uint64
}

// Dropped is how many of a session's oldest allowed and refused events its caps have dropped.
type Dropped struct {
	Allowed int
	Refused int
}

// Caps on a session's egress log: events of each kind, and the bytes kept of the two fields a sandbox chooses. 253
// bytes is the longest DNS name, so only a host that is no real name gets cut.
const (
	maxEvents = 1000
	maxHost   = 253
	maxMethod = 32
)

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
	owner   atomic.Pointer[Session] // whose policy the proxy applies; reset and delete clear it
	logTo   atomic.Pointer[binding] // whose log the proxy's decisions go to; set once by attach, never cleared
	dead    atomic.Bool
	started time.Time
	lowCPU  bool   // booted at the pool's CPU weight; a claim must raise it
	marks   []mark // boot and claim steps, for the trace of the session that claims it
}

// binding is the session and generation a sandbox's egress decisions are logged under. A reset does not clear it: the
// proxy logs a decision when it ends, after a dial or an upstream's answer, so one still in flight when its sandbox is
// replaced must still reach the log, with its own sandbox's generation.
type binding struct {
	s   *Session
	gen int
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
	lastClaim time.Time // when the latest claim began; a refill waits RefillDelay from here
	pool      chan *sandbox
	closed    bool
	wg        sync.WaitGroup
	stop      chan struct{}
	refill    chan struct{}
	// ctx is for the boots no caller waits on, the pool's and the templates': Close cancels it, so it need not wait
	// out a boot in flight.
	ctx    context.Context
	cancel context.CancelFunc

	snapMu   sync.Mutex
	snapAt   time.Time     // when the runtime's snapshot was taken; zero for none yet
	snapErr  error         // why the latest attempt to take one failed, until the next begins
	snapDone chan struct{} // closed, and replaced, as each attempt ends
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
	// A bad cap would fail every boot; refuse it before the pool starts booting.
	if _, err := oci.CPUQuota(cfg.CPUs); err != nil {
		return nil, err
	}
	if _, ok := cfg.Runtime.(Snapshotter); cfg.Snapshot && !ok {
		return nil, fmt.Errorf("session: runtime %s takes no snapshots", cfg.Runtime.Name())
	}
	if cfg.SnapshotAge == 0 {
		cfg.SnapshotAge = defaultSnapshotAge
	}
	sc, err := seccomp.Native()
	if err != nil {
		return nil, err
	}
	// 0711 whatever the umask, as each sandbox dir under it: a runtime running as a sandbox's uid passes through.
	if err := os.MkdirAll(cfg.StateDir, 0o711); err != nil {
		return nil, err
	}
	if err := os.Chmod(cfg.StateDir, 0o711); err != nil {
		return nil, err
	}
	m := &Manager{cfg: cfg, sc: sc, deny: &egress.Policy{}, sessions: map[string]*Session{}, tokens: map[string]string{},
		slots: make([]bool, cfg.MaxSessions+cfg.PoolSize+cfg.MaxSessions), pool: make(chan *sandbox, max(cfg.PoolSize, 1)),
		stop: make(chan struct{}), refill: make(chan struct{}, 1), snapDone: make(chan struct{})}
	m.ctx, m.cancel = context.WithCancel(context.Background())
	if cfg.PoolSize > 0 {
		m.wg.Add(1)
		go m.filler()
		m.kick()
	}
	if cfg.Snapshot {
		m.wg.Add(1)
		go m.snapshotter()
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
			sb, err := m.boot(m.ctx, true)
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

// pace holds a refill until RefillDelay has passed since the latest claim began, so a booting browser does not compete
// with the page a new session is loading (under gVisor that contention made the warm p95 4-7 s). The wait is fixed
// when it starts: claims that begin during it do not extend it, or claims that keep coming would keep the pool empty.
// It reports false if the manager is closing.
func (m *Manager) pace() bool {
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
		return true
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

// boot starts one sandbox and waits for its guest's hello: from the snapshot, if the manager takes snapshots.
func (m *Manager) boot(ctx context.Context, pool bool) (*sandbox, error) {
	if err := m.snapshotReady(ctx); err != nil {
		return nil, err
	}
	return m.start(ctx, pool, m.cfg.Runtime.Start)
}

// snapshotReady waits, if the manager takes snapshots, until the runtime has one younger than SnapshotAge: while the
// first is taken, or if retakes have failed for half of SnapshotAge. It fails with the latest attempt's error until
// the next attempt begins.
func (m *Manager) snapshotReady(ctx context.Context) error {
	if !m.cfg.Snapshot {
		return nil
	}
	for {
		m.snapMu.Lock()
		fresh := !m.snapAt.IsZero() && time.Since(m.snapAt) < m.cfg.SnapshotAge
		err, done := m.snapErr, m.snapDone
		m.snapMu.Unlock()
		if fresh {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// snapshotRetry is how long the snapshotter waits to try again after a failure.
const snapshotRetry = 2 * time.Second

// snapshotter keeps the runtime's snapshot fresh: it takes one at once, then again each time the one it took is half
// SnapshotAge old, so no boot waits for a retake. A failed attempt leaves the snapshot before, and is retried.
func (m *Manager) snapshotter() {
	defer m.wg.Done()
	for {
		wait := m.cfg.SnapshotAge / 2
		if err := m.takeSnapshot(m.ctx); err != nil {
			m.cfg.Logf("%v", err)
			wait = snapshotRetry
		}
		select {
		case <-m.stop:
			return
		case <-time.After(wait):
		}
	}
}

// takeSnapshot has the runtime snapshot a new template, and tells the boots waiting for a snapshot how it went.
func (m *Manager) takeSnapshot(ctx context.Context) error {
	m.snapMu.Lock()
	m.snapErr = nil // a boot that finds no fresh snapshot now waits for this attempt
	m.snapMu.Unlock()
	at, err := m.template(ctx)
	m.snapMu.Lock()
	defer m.snapMu.Unlock()
	if err == nil {
		m.snapAt = at
	}
	m.snapErr = err
	close(m.snapDone)
	m.snapDone = make(chan struct{})
	return err
}

// template boots a template in full, as a pool sandbox (the deny-all policy, the pool's CPU weight), has the runtime
// snapshot it once its guest has said hello, and destroys it. It returns when the snapshot was taken.
func (m *Manager) template(ctx context.Context) (time.Time, error) {
	rt := m.cfg.Runtime.(Snapshotter)
	t0 := time.Now()
	sb, err := m.start(ctx, true, rt.StartTemplate)
	if err != nil {
		return time.Time{}, fmt.Errorf("snapshot: template: %w", err)
	}
	defer m.destroy(sb)
	booted := time.Now()
	// At the pool's weight a template gets the CPU live sessions leave it, not what it wants: starved, one whose
	// browser is still starting would pass the runtime's check that it is idle. So it waits at a session's weight.
	if err := m.ready(sb); err != nil {
		return time.Time{}, fmt.Errorf("snapshot: template %s: %w", sb.id, err)
	}
	if err := rt.Snapshot(ctx, sb.id); err != nil {
		return time.Time{}, fmt.Errorf("snapshot of %s: %w", sb.id, err)
	}
	at := time.Now()
	m.cfg.Logf("snapshot: template %s booted in %v, snapshotted in %v", sb.id, booted.Sub(t0).Round(time.Millisecond),
		at.Sub(booted).Round(time.Millisecond))
	return at, nil
}

// start starts one sandbox with run, the runtime's Start or a Snapshotter's StartTemplate, and waits for its guest's
// hello. A pool sandbox starts at the pool's CPU weight if deskboxd manages the cgroups, since only then can a claim
// raise it.
func (m *Manager) start(ctx context.Context, pool bool,
	run func(ctx context.Context, id, bundle string, log io.Writer) error) (*sandbox, error) {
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
	// 0711: a runtime that runs as the sandbox's uid, as Firecracker does, must pass it to reach the sock dir. Its
	// entries are each the sandbox's or root's own. Set again after the umask has had its say.
	if err := os.Mkdir(sb.dir, 0o711); err != nil {
		return fail(err)
	}
	if err := os.Chmod(sb.dir, 0o711); err != nil {
		return fail(err)
	}
	for _, d := range []string{sock, bundle} {
		if err := os.Mkdir(d, 0o700); err != nil {
			return fail(err)
		}
	}
	hostUID := m.cfg.UIDBase + uint32(slot)*65536
	guestUID := int(hostUID) + oci.UID
	ctlName, egressName := "ctl.sock", "egress.sock"
	if n, ok := m.cfg.Runtime.(SocketNamer); ok {
		ctlName, egressName = n.SocketNames()
	}
	if sb.ctl, err = listenUnix(filepath.Join(sock, ctlName), guestUID); err != nil {
		return fail(err)
	}
	if sb.egressL, err = listenUnix(filepath.Join(sock, egressName), guestUID); err != nil {
		return fail(err)
	}
	// Only this sandbox's session user (and root) may reach its sockets.
	if err := os.Chown(sock, guestUID, guestUID); err != nil && os.Geteuid() == 0 {
		return fail(err)
	}
	// A CA of the sandbox's own, made before any session claims it: the proxy signs a certificate with it for each
	// credential host the sandbox opens TLS to, and the guest gets only its certificate to trust. The key stays in
	// this process and goes with the sandbox, so reset rotates it with the credential.
	ca, err := egress.NewCA("deskbox " + sb.id)
	if err != nil {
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
			if b := sb.logTo.Load(); b != nil {
				b.s.logEvent(e, b.gen)
			}
		},
		MaxConns: m.cfg.EgressConns,
		CA:       ca,
	}
	go sb.proxy.Serve(sb.egressL)
	spec, err := oci.Spec(oci.Options{
		Rootfs: m.cfg.Rootfs, SockDir: sock, GuestBin: m.cfg.GuestBin, HostUID: hostUID,
		Args: []string{fmt.Sprintf("--width=%d", m.cfg.Width), fmt.Sprintf("--height=%d", m.cfg.Height),
			"--ca=" + base64.StdEncoding.EncodeToString(ca.Cert.Raw)},
		CgroupsPath: "/deskbox/" + sb.id, MemoryBytes: m.cfg.MemoryBytes, Pids: m.cfg.Pids, CPUShares: shares,
		CPUs: m.cfg.CPUs, Seccomp: m.sc,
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
	rtStart := time.Now()
	if err := run(ctx, sb.id, bundle, logf); err != nil {
		return fail(fmt.Errorf("%w: %s", err, tail(filepath.Join(sb.dir, "guest.log"), 600)))
	}
	rtEnd := time.Now()
	select {
	case sb.conn = <-accepted:
	case <-time.After(m.cfg.ReadyWait):
		// The guest's own last words, if it died: they go with the sandbox's dir.
		return fail(fmt.Errorf("sandbox %s: no guest after %v: %s", sb.id, m.cfg.ReadyWait, tail(filepath.Join(sb.dir, "guest.log"), 600)))
	case <-ctx.Done():
		return fail(ctx.Err())
	}
	sb.conn.SetDeadline(time.Now().Add(m.cfg.ReadyWait))
	if err := proto.ReadMsg(sb.conn, &sb.hello, 4096); err != nil {
		return fail(fmt.Errorf("sandbox %s: hello: %w", sb.id, err))
	}
	helloAt := time.Now()
	sb.conn.SetDeadline(time.Time{})
	if sb.hello.Width != m.cfg.Width || sb.hello.Height != m.cfg.Height {
		return fail(fmt.Errorf("sandbox %s: guest screen %dx%d", sb.id, sb.hello.Width, sb.hello.Height))
	}
	sb.marks = bootMarks(sb.hello, sb.started, rtStart, rtEnd, helloAt)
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

// claim takes a warm sandbox, or boots one. It notes its start before it takes from the pool, so the refill that take
// wakes waits behind this claim, also when the claim drops the sandbox and boots its own.
func (m *Manager) claim(ctx context.Context) (*sandbox, Timing, error) {
	t0 := time.Now()
	m.mu.Lock()
	m.lastClaim = t0
	m.mu.Unlock()
	for {
		select {
		case sb := <-m.pool:
			m.kick()
			if err := m.ready(sb); err != nil {
				m.cfg.Logf("claim %s: %v", sb.id, err)
				m.destroy(sb)
				continue
			}
			return sb, Timing{Warm: true, ClaimMS: sb.claimed(t0)}, nil
		default:
		}
		break
	}
	sb, err := m.boot(ctx, false)
	if err != nil {
		return nil, Timing{}, err
	}
	m.kick()
	tm := Timing{ClaimMS: sb.claimed(t0), BootMS: ms(time.Since(sb.started)), BrowserMS: sb.hello.BrowserMS}
	if m.cfg.Snapshot {
		tm.BrowserMS = 0 // the hello's times are its template's: a clone's browser was up before it started
	}
	return sb, tm, nil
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

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// policy builds a session's egress policy and validates its spec.
func (m *Manager) policy(spec Spec, token string, budget *egress.Budget) (*egress.Policy, error) {
	p := &egress.Policy{Static: m.cfg.Static, StaticRoots: m.cfg.StaticRoots, Budget: budget}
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
	pol, err := m.policy(spec, token, &egress.Budget{Max: m.cfg.EgressBytes})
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
	gen := m.attach(s, sb, token)
	t1 := time.Now()
	if tm.DevTools, err = m.open(ctx, s); err != nil {
		m.Delete(s.ID)
		return nil, Timing{}, err
	}
	t2 := time.Now()
	tm.NavigateMS = ms(t2.Sub(t1))
	tm.TotalMS = ms(t2.Sub(t0))
	s.record(SpanCreate, gen, sb, tm.Warm, t0, t1, t2, nil)
	return s, tm, nil
}

// attach makes sb s's sandbox and registers s's credential. It returns the generation sb is.
func (m *Manager) attach(s *Session, sb *sandbox, token string) int {
	s.mu.Lock()
	s.sb, s.token = sb, token
	s.gen++
	gen := s.gen
	sb.logTo.Store(&binding{s, gen}) // before owner, so every decision under s's policy has a log to go to
	s.mu.Unlock()
	sb.owner.Store(s)
	m.mu.Lock()
	m.tokens[token] = s.ID
	m.mu.Unlock()
	return gen
}

// open sends the browser to the session's start page, and says whether the guest reported doing it over DevTools.
func (m *Manager) open(ctx context.Context, s *Session) (devtools bool, err error) {
	if s.Spec.URL == "" {
		return false, nil
	}
	resp, err := m.Act(ctx, s.ID, proto.Action{Action: "navigate", URL: s.Spec.URL})
	return resp.DevTools, err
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
	pol, err := m.policy(s.Spec, token, s.policy.Load().Budget) // a fresh sandbox, not a fresh byte budget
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
	gen := m.attach(s, sb, token)
	t1 := time.Now()
	tm.DevTools, err = m.open(ctx, s)
	t2 := time.Now()
	// Recorded even if navigate failed: sb is the session's now, and the trace credits page requests by generation.
	s.record(SpanReset, gen, sb, tm.Warm, t0, t1, t2, err)
	if err != nil {
		return Timing{}, err
	}
	tm.NavigateMS = ms(t2.Sub(t1))
	tm.TotalMS = ms(t2.Sub(t0))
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

// Events is session id's egress log, oldest first, and how many older events of each kind the caps have dropped.
// Both come from one snapshot, so the counts match the events returned.
func (m *Manager) Events(id string) ([]Event, Dropped, error) {
	s, err := m.get(id)
	if err != nil {
		return nil, Dropped{}, err
	}
	s.mu.Lock()
	ev := slices.Concat(s.allowed.events, s.refused.events)
	d := Dropped{Allowed: s.allowed.dropped, Refused: s.refused.dropped}
	s.mu.Unlock()
	slices.SortFunc(ev, func(a, b Event) int { return cmp.Compare(a.seq, b.seq) })
	return ev, d, nil
}

// logEvent logs one decision of sandbox generation gen. The sandbox picks the host and method, so both are cut and
// copied: an event stays a few hundred bytes and does not keep its request line alive.
func (s *Session) logEvent(e egress.Event, gen int) {
	e.Host = strings.Clone(e.Host[max(0, len(e.Host)-maxHost):]) // the end of a name is its domain
	e.Method = strings.Clone(e.Method[:min(len(e.Method), maxMethod)])
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	l := &s.refused
	if e.Allowed {
		l = &s.allowed
	}
	if len(l.events) >= maxEvents {
		l.events = l.events[1:]
		l.dropped++
	}
	l.events = append(l.events, Event{Event: e, Generation: gen, seq: s.seq})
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

// Runtime names the runtime sandboxes run on.
func (m *Manager) Runtime() string { return m.cfg.Runtime.Name() }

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
	m.cancel()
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

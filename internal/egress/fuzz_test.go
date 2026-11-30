package egress

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// hostName is the test's own reading of a name an allow rule may hold: dot-separated labels of 1-63 lower-case
// letters, digits and inner hyphens, at most 253 bytes, and a last label that is not all digits (RFC 3696, section
// 2: no top-level domain is), which also keeps every IPv4 address from being a name.
func hostName(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	labels := strings.Split(h, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := range len(l) {
			if c := l[i]; !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

// matches is what r.Match(host, port) should be, from what a rule means: an exact name or any name under
// "*.suffix", on its port, or on 80 and 443 when it names none.
func matches(r Rule, host string, port uint16) bool {
	portOK := port == r.Port
	if r.Port == 0 {
		portOK = port == 80 || port == 443
	}
	if !portOK || !hostName(host) {
		return false
	}
	if suffix, ok := strings.CutPrefix(r.Host, "*."); ok {
		return strings.HasSuffix(host, "."+suffix)
	}
	return host == r.Host
}

// acceptable is whether ParseRule should take s: "host", "*.host" or either with ":port", where host, lower-cased
// and without one trailing dot, is a name, and port is 1-65535.
func acceptable(s string) bool {
	h, p := s, ""
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		h, p = s[:i], s[i+1:]
	}
	if p != "" {
		if n, err := strconv.ParseUint(p, 10, 16); err != nil || n == 0 {
			return false
		}
	}
	return hostName(strings.TrimPrefix(strings.ToLower(strings.TrimSuffix(h, ".")), "*."))
}

// FuzzParseRule parses arbitrary allow entries and holds each accepted rule to what it means, on its own name and
// on an arbitrary host and port.
func FuzzParseRule(f *testing.F) {
	f.Fuzz(func(t *testing.T, s, host string, port uint16) {
		r, err := ParseRule(s)
		if want := acceptable(s); (err == nil) != want {
			t.Fatalf("ParseRule(%q) = %+v, %v; want accepted %v", s, r, err, want)
		}
		if err != nil {
			return
		}
		text := r.Host
		if r.Port != 0 {
			text += ":" + strconv.Itoa(int(r.Port))
		}
		if back, err := ParseRule(text); err != nil || back != r {
			t.Fatalf("%q parsed to %+v, whose own text %q parses to %+v, %v", s, r, text, back, err)
		}
		name, wild := strings.CutPrefix(r.Host, "*.")
		own := name
		if wild {
			own = "a." + name
		}
		for _, p := range []uint16{80, 443, 8080, r.Port, port} {
			if got, want := r.Match(own, p), matches(r, own, p); got != want {
				t.Fatalf("%+v.Match(%q, %d) = %v, want %v", r, own, p, got, want)
			}
			if wild && r.Match(name, p) {
				t.Fatalf("%+v matches %q: a wildcard is for subdomains only", r, name)
			}
		}
		if got, want := r.Match(host, port), matches(r, host, port); got != want {
			t.Fatalf("%+v.Match(%q, %d) = %v, want %v", r, host, port, got, want)
		}
	})
}

const fuzzAuth = "Bearer dbx_fake_fuzzcredential" // app.test's Authorization

// fuzzStatic are FuzzProxy's stand-ins. off.test has an address but no allow rule, so a dial to it is a bypass.
var fuzzStatic = map[string]string{"app.test": "app.static.invalid:80", "off.test": "off.static.invalid:80"}

// fuzzPolicy is a narrow policy: a stand-in that gets a credential, a wildcard, and a host on one port.
func fuzzPolicy(t *testing.T) *Policy {
	pol := &Policy{Static: fuzzStatic, Creds: []Cred{{Host: "app.test", Header: "Authorization", Value: fuzzAuth}}}
	for _, s := range []string{"app.test", "*.wild.test", "pinned.test:8080"} {
		r, err := ParseRule(s)
		if err != nil {
			t.Fatal(err)
		}
		pol.Allow = append(pol.Allow, r)
	}
	return pol
}

// fuzzAllowed is fuzzPolicy written out by hand: the oracle for the proxy's decisions.
func fuzzAllowed(host string, port uint16) bool {
	web := port == 80 || port == 443
	switch host {
	case "app.test":
		return web
	case "pinned.test":
		return port == 8080
	}
	return web && hostName(host) && strings.HasSuffix(host, ".wild.test")
}

// answerAddr is the i-th lookup's answer. It is public, so the proxy may dial it; only the test's Dial ever sees it.
func answerAddr(i int) netip.Addr {
	b := netip.MustParseAddr("2606:2800:21f::").As16()
	binary.BigEndian.PutUint32(b[12:], uint32(i)+1)
	return netip.AddrFrom16(b)
}

var errRefused = errors.New("refused by the test")

// proxyCase is one FuzzProxy input in flight, and the oracle's record of what the proxy may dial.
type proxyCase struct {
	t     *testing.T
	req   []byte // what the sandbox sends
	reply []byte // what every upstream answers

	mu        sync.Mutex
	dialing   bool                  // false once the handlers are done: a late lookup or dial is refused
	reporting bool                  // false once the case is over: t must not be used after it returns
	answers   map[netip.Addr]string // a lookup's answer -> the name it answered
	upstreams sync.WaitGroup
	forged    atomic.Bool // some request the proxy got carried fuzzAuth itself
}

func (pc *proxyCase) errorf(format string, a ...any) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.reporting {
		pc.t.Errorf(format, a...)
	}
}

func (pc *proxyCase) resolve(_ context.Context, host string) ([]netip.Addr, error) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if !pc.dialing {
		return nil, errRefused
	}
	if _, static := fuzzStatic[host]; static || !fuzzAllowed(host, 80) && !fuzzAllowed(host, 443) && !fuzzAllowed(host, 8080) {
		pc.t.Errorf("looked up %q: the policy allows it on no port, or it is a stand-in", host)
		return nil, errRefused
	}
	switch label, _, _ := strings.Cut(host, "."); label {
	case "private":
		return []netip.Addr{netip.MustParseAddr("10.0.0.7")}, nil
	case "mixed":
		return []netip.Addr{netip.MustParseAddr("93.184.215.14"), netip.MustParseAddr("127.0.0.1")}, nil
	case "gone":
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	a := answerAddr(len(pc.answers))
	pc.answers[a] = host
	return []netip.Addr{a}, nil
}

func (pc *proxyCase) dial(_ context.Context, network, addr string) (net.Conn, error) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if !pc.dialing {
		return nil, errRefused
	}
	host := ""
	if addr == fuzzStatic["app.test"] {
		host = "app.test" // a stand-in is dialed by name; its port was checked first, which log sees
	} else if ap, err := netip.ParseAddrPort(addr); err == nil && fuzzAllowed(pc.answers[ap.Addr()], ap.Port()) {
		host = pc.answers[ap.Addr()]
	}
	if network != "tcp" || host == "" {
		pc.t.Errorf("dialed %s %s, which the policy does not allow", network, addr)
		return nil, errRefused
	}
	return pc.upstream(host), nil
}

func (pc *proxyCase) log(e Event) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if !pc.reporting {
		return
	}
	allowed := fuzzAllowed(e.Host, e.Port)
	switch e.Reason {
	case NotAllowed:
		if allowed {
			pc.t.Errorf("refused %s:%d, which the policy allows", e.Host, e.Port)
		}
	case OK, NonPublic, NoSuchName, DialFailed, BadResponse:
		if !allowed {
			pc.t.Errorf("%s for %s:%d: the proxy went past the allowlist", e.Reason, e.Host, e.Port)
		}
	case BadRequest, HTTPSAbsolute:
	default:
		pc.t.Errorf("event %+v: unknown reason", e)
	}
	// The proxy adds the credential to each request it sends app.test, and to nothing else. bad_response comes after
	// the request went out, so it names the header too.
	sent := e.Method != http.MethodConnect && (e.Reason == OK || e.Reason == BadResponse)
	if e.Allowed != (e.Reason == OK) || (e.Injected != "") != (sent && e.Host == "app.test") {
		pc.t.Errorf("event %+v", e)
	}
}

// upstream is the far end of a dial to host. It waits for the proxy to send or hang up first (http.Transport drops
// an answer that comes before its request), answers with the case's reply, and keeps what it got, so it can tell
// whether app.test's credential went anywhere else.
func (pc *proxyCase) upstream(host string) net.Conn {
	near, far := pipePair()
	pc.upstreams.Add(1)
	go func() {
		defer pc.upstreams.Done()
		defer far.Close()
		var got bytes.Buffer
		first := make([]byte, 1)
		n, _ := far.Read(first)
		got.Write(first[:n])
		drained := make(chan struct{})
		go func() { io.Copy(&got, far); close(drained) }()
		far.Write(pc.reply)
		far.CloseWrite()
		<-drained
		// Not a byte search: net/http rewrites header names and chunks, which can spell the credential out of bytes
		// that never held it. A sandbox may send fuzzAuth itself, in a request or inside a tunnel, where the
		// upstream gets the sandbox's own bytes.
		if host == "app.test" || bytes.Contains(pc.req, got.Bytes()) || pc.forged.Load() {
			return
		}
		r, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(got.Bytes())))
		if err == nil && slices.Contains(r.Header.Values("Authorization"), fuzzAuth) {
			pc.errorf("%s got app.test's credential: %q", host, got.Bytes())
		}
	}()
	return near
}

// run serves the case's bytes through the proxy, the way Proxy.Serve does, and waits for everything it started.
func (pc *proxyCase) run() {
	pol := fuzzPolicy(pc.t)
	p := &Proxy{Policy: func() *Policy { return pol }, Log: pc.log, Resolve: pc.resolve, Dial: pc.dial}
	c := newSandboxConn(pc.req)
	var handlers sync.WaitGroup
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handlers.Add(1)
			defer handlers.Done()
			// Per case, not per request: a leak this hides in a mixed case still shows when its request comes alone.
			if slices.Contains(r.Header.Values("Authorization"), fuzzAuth) {
				pc.forged.Store(true)
			}
			// net/http recovers a handler's panic and only logs it; here it fails the case. Except ErrAbortHandler:
			// that is how the proxy drops a connection whose body was cut short, so it goes on to net/http as in
			// Proxy.Serve, which closes the connection without finishing the response.
			defer func() {
				if v := recover(); v == http.ErrAbortHandler {
					panic(v)
				} else if v != nil {
					pc.errorf("proxy panicked: %v\n%s", v, debug.Stack())
				}
			}()
			hw := &hijackWatch{ResponseWriter: w}
			p.ServeHTTP(hw, r)
			if !hw.hijacked {
				// The server reads what is left of a body under 256 KiB itself. Past that it hangs up and sleeps
				// 500 ms first, which would stall the fuzzer on every input that declares a big body.
				io.Copy(io.Discard, r.Body)
			}
		}),
		ReadHeaderTimeout: 10 * time.Second, // as Proxy.Serve
		ErrorLog:          log.New(serverLog{pc}, "", 0),
	}
	l := &oneListener{conns: make(chan net.Conn, 1), done: make(chan struct{})}
	l.conns <- c
	served := make(chan struct{})
	go func() { srv.Serve(l); close(served) }()
	pc.wait(c.done, "the server to close the connection")
	pc.wait(waitChan(&handlers), "the handlers to return")
	pc.mu.Lock()
	pc.dialing = false
	pc.mu.Unlock()
	pc.wait(waitChan(&pc.upstreams), "the upstreams to finish")
	srv.Close()
	<-served
	pc.mu.Lock()
	pc.reporting = false
	pc.mu.Unlock()
}

func (pc *proxyCase) wait(done <-chan struct{}, what string) {
	pc.t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		pc.mu.Lock()
		pc.dialing, pc.reporting = false, false
		pc.mu.Unlock()
		pc.t.Fatalf("waited 10s for %s on request %q, reply %q", what, pc.req, pc.reply)
	}
}

func waitChan(wg *sync.WaitGroup) <-chan struct{} {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	return done
}

// FuzzProxy sends arbitrary bytes to the proxy as one sandbox connection, under a narrow policy, and answers every
// dial with arbitrary bytes. The resolver and dialer are the test's own: they fail the case on any lookup or dial
// the policy does not allow, and nothing touches the network.
func FuzzProxy(f *testing.F) {
	f.Fuzz(func(t *testing.T, req, reply []byte) {
		pc := &proxyCase{t: t, req: req, reply: reply, dialing: true, reporting: true, answers: map[netip.Addr]string{}}
		pc.run()
	})
}

// serverLog fails the case on what net/http logs when a handler misuses its connection.
type serverLog struct{ pc *proxyCase }

func (l serverLog) Write(p []byte) (int, error) {
	if s := string(p); strings.Contains(s, "panic") || strings.Contains(s, "superfluous") || strings.Contains(s, "hijacked") {
		l.pc.errorf("server log: %s", s)
	}
	return len(p), nil
}

// hijackWatch notes a hijack: the request's body is the tunnel's from then on.
type hijackWatch struct {
	http.ResponseWriter
	hijacked bool
}

func (h *hijackWatch) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h.hijacked = true
	return h.ResponseWriter.(http.Hijacker).Hijack()
}

var sockAddr = &net.UnixAddr{Name: "egress.sock", Net: "unix"}

// sandboxConn is the sandbox's end of one case as the server sees it: the input, then EOF, as from a sandbox that
// sent everything and hung up. Except one read: while a handler runs, net/http reads a byte in the background only
// to notice a hang-up, and an EOF there cancels the request before it can reach a dial. That read waits until the
// server calls it off (a deadline in the past) or closes the connection.
type sandboxConn struct {
	mu       sync.Mutex
	cond     sync.Cond
	in       []byte
	deadline time.Time
	timer    *time.Timer
	closed   bool
	done     chan struct{}
}

func newSandboxConn(in []byte) *sandboxConn {
	c := &sandboxConn{in: in, done: make(chan struct{})}
	c.cond.L = &c.mu
	return c
}

func (c *sandboxConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		switch {
		case c.closed:
			return 0, net.ErrClosed
		case !c.deadline.IsZero() && !time.Now().Before(c.deadline):
			return 0, os.ErrDeadlineExceeded
		case len(c.in) > 0:
			n := copy(p, c.in)
			c.in = c.in[n:]
			return n, nil
		case !inBackgroundRead():
			return 0, io.EOF
		}
		c.cond.Wait()
	}
}

// inBackgroundRead is whether net/http's background read is the caller. If net/http renames it, every read gets
// EOF: cases then stop at the policy check more often, and none fails for it.
func inBackgroundRead() bool {
	var pcs [8]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		f, more := frames.Next()
		if f.Function == "net/http.(*connReader).backgroundRead" {
			return true
		}
		if !more {
			return false
		}
	}
}

func (c *sandboxConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, net.ErrClosed
	}
	return len(p), nil
}

func (c *sandboxConn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadline = t
	if c.timer != nil {
		c.timer.Stop()
	}
	if !t.IsZero() {
		c.timer = time.AfterFunc(time.Until(t), c.cond.Broadcast)
	}
	c.cond.Broadcast()
	return nil
}

func (c *sandboxConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		close(c.done)
		if c.timer != nil {
			c.timer.Stop()
		}
		c.cond.Broadcast()
	}
	return nil
}

func (c *sandboxConn) SetDeadline(t time.Time) error    { return c.SetReadDeadline(t) }
func (c *sandboxConn) SetWriteDeadline(time.Time) error { return nil }
func (c *sandboxConn) LocalAddr() net.Addr              { return sockAddr }
func (c *sandboxConn) RemoteAddr() net.Addr             { return sockAddr }

// oneListener hands the server one connection, then waits to be closed.
type oneListener struct {
	conns chan net.Conn
	once  sync.Once
	done  chan struct{}
}

func (l *oneListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *oneListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *oneListener) Addr() net.Addr { return sockAddr }

// pipeConn is one end of an in-memory connection. Unlike net.Pipe it can half-close, which is how the tunnel tells
// the upstream the sandbox is done.
type pipeConn struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func pipePair() (*pipeConn, *pipeConn) {
	ar, bw := io.Pipe()
	br, aw := io.Pipe()
	return &pipeConn{ar, aw}, &pipeConn{br, bw}
}

var upstreamAddr = &net.UnixAddr{Name: "upstream", Net: "unix"}

func (c *pipeConn) Read(p []byte) (int, error)       { return c.r.Read(p) }
func (c *pipeConn) Write(p []byte) (int, error)      { return c.w.Write(p) }
func (c *pipeConn) CloseWrite() error                { return c.w.Close() }
func (c *pipeConn) Close() error                     { c.w.Close(); return c.r.Close() }
func (c *pipeConn) LocalAddr() net.Addr              { return upstreamAddr }
func (c *pipeConn) RemoteAddr() net.Addr             { return upstreamAddr }
func (c *pipeConn) SetDeadline(time.Time) error      { return nil }
func (c *pipeConn) SetReadDeadline(time.Time) error  { return nil }
func (c *pipeConn) SetWriteDeadline(time.Time) error { return nil }

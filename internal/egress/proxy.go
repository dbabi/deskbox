package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Decision reasons in Event.Reason.
const (
	OK            = "ok"
	NotAllowed    = "not_allowlisted"
	NonPublic     = "non_public"
	NoSuchName    = "no_such_name"
	DialFailed    = "dial_failed"
	BadRequest    = "bad_request"
	HTTPSAbsolute = "https_needs_connect"
	BadResponse   = "bad_response"
	ConnLimit     = "conn_limit"            // MaxConns requests and tunnels already in flight
	ByteLimit     = "byte_limit"            // the Budget is spent: new requests are refused, live ones cut at their next byte
	TLSFailed     = "tls_handshake_failed"  // the sandbox did not finish TLS with the proxy's certificate
	Misdirected   = "misdirected"           // a request in an intercepted tunnel named another host than the tunnel's
	UpstreamCert  = "upstream_cert_invalid" // the real host's certificate did not verify
)

// DialBudget is the time one connection's addresses share.
const DialBudget = 10 * time.Second

// handshakeTimeout bounds a TLS handshake on either side of an intercepted tunnel.
const handshakeTimeout = 10 * time.Second

// connCost is what each upstream connection costs a Budget besides the bytes it carries: about what a DNS lookup and
// a TCP open and close put on the wire, both ways. Without it an empty tunnel or a refused lookup is free, so a
// sandbox could open connections to an allowed host without end, or send data out in the names it looks up.
const connCost = 512

// errByteLimit is what a metered connection returns once its Budget is spent.
var errByteLimit = &refused{ByteLimit}

// Event is one proxy decision.
type Event struct {
	Time        time.Time `json:"time"`
	Method      string    `json:"method"`
	Host        string    `json:"host"`
	Port        uint16    `json:"port"`
	Allowed     bool      `json:"allowed"`
	Reason      string    `json:"reason"`
	Injected    string    `json:"injected,omitempty"`    // header name the proxy added
	Intercepted bool      `json:"intercepted,omitempty"` // in a TLS tunnel the proxy terminated
}

// Proxy serves one session's egress socket.
type Proxy struct {
	Policy  func() *Policy // read per request: a warm sandbox gets its policy when a session claims it
	Log     func(Event)
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error) // nil: the system resolver
	Dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	// MaxConns caps the requests and tunnels in flight at once, 0 for none. It is the proxy's own, so one sandbox's
	// leftovers never hold the next one's slots; the byte cap is the session's, in its policy's Budget.
	MaxConns int
	// CA signs the certificates the proxy shows the sandbox for credential hosts, so the credential reaches HTTPS
	// requests too. nil: every CONNECT is an opaque tunnel and credentials go on plain HTTP only.
	CA    *CA
	srv   *http.Server
	once  sync.Once
	conns atomic.Int64

	mu      sync.Mutex
	tunnels map[net.Conn]struct{} // both ends of every tunnel, which the server no longer tracks once hijacked
	closed  bool
}

func (p *Proxy) init() {
	p.once.Do(func() {
		if p.Resolve == nil {
			p.Resolve = func(ctx context.Context, h string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip", h)
			}
		}
		if p.Dial == nil {
			p.Dial = new(net.Dialer).DialContext
		}
		if p.Log == nil {
			p.Log = func(Event) {}
		}
		p.srv = &http.Server{Handler: p, ReadHeaderTimeout: 10 * time.Second}
		p.tunnels = map[net.Conn]struct{}{}
	})
}

// Serve serves l until Close.
func (p *Proxy) Serve(l net.Listener) error {
	p.init()
	err := p.srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Close stops the proxy and ends its tunnels.
func (p *Proxy) Close() error {
	p.init()
	err := p.srv.Close()
	p.mu.Lock()
	p.closed = true
	for c := range p.tunnels {
		c.Close()
	}
	p.mu.Unlock()
	return err
}

// track adds c to the connections Close ends. False: the proxy is closed, and c is closed too.
func (p *Proxy) track(c net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		c.Close()
		return false
	}
	p.tunnels[c] = struct{}{}
	return true
}

// release closes c and forgets it.
func (p *Proxy) release(c net.Conn) {
	p.mu.Lock()
	delete(p.tunnels, c)
	p.mu.Unlock()
	c.Close()
}

type refused struct{ reason string }

func (r *refused) Error() string { return "egress refused: " + r.reason }

// dial checks host:port against the policy, charges the connection to its budget, resolves the name, checks every
// answer and dials them in order.
func (p *Proxy) dial(ctx context.Context, pol *Policy, host string, port uint16) (net.Conn, error) {
	if !pol.Allowed(host, port) {
		return nil, &refused{NotAllowed}
	}
	if !pol.Budget.charge(connCost + len(host)) { // before the lookup: the name is data the sandbox chose
		return nil, errByteLimit
	}
	ctx, cancel := context.WithTimeout(ctx, DialBudget)
	defer cancel()
	if addr, ok := pol.static(host, port); ok {
		c, err := p.Dial(ctx, "tcp", addr)
		if err != nil {
			return nil, &refused{DialFailed}
		}
		return pol.Budget.meter(c), nil
	}
	addrs, err := p.Resolve(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, &refused{NoSuchName}
	}
	for _, a := range addrs {
		if !Public(a) {
			return nil, &refused{NonPublic} // one bad answer refuses the name: no picking around a rebinding answer
		}
	}
	for _, a := range addrs {
		c, err := p.Dial(ctx, "tcp", netip.AddrPortFrom(a.Unmap(), port).String())
		if err == nil {
			return pol.Budget.meter(c), nil
		}
	}
	return nil, &refused{DialFailed}
}

// admit takes a connection slot for e's host:port if the policy allows it and the caps have room, and denies it
// otherwise. The allowlist comes first, so an off-list name is refused as such, before any lookup.
func (p *Proxy) admit(w http.ResponseWriter, pol *Policy, e Event) bool {
	code := http.StatusForbidden
	if !pol.Allowed(e.Host, e.Port) {
		e.Reason = NotAllowed
	} else if pol.Budget.spent() {
		e.Reason = ByteLimit
	} else if n := p.conns.Add(1); p.MaxConns > 0 && n > int64(p.MaxConns) {
		p.conns.Add(-1)
		e.Reason, code = ConnLimit, http.StatusTooManyRequests
	} else {
		return true
	}
	p.deny(w, e, code)
	return false
}

// Budget caps the bytes upstream connections carry, both ways, plus connCost and the host name per connection. One
// Budget serves every connection given it, and a session's policies share one, so it lasts the session's life,
// across resets. A nil Budget, or a Max of 0, caps nothing.
type Budget struct {
	Max   int64
	moved atomic.Int64
}

func (b *Budget) capped() bool { return b != nil && b.Max > 0 }

// spent is whether nothing is left.
func (b *Budget) spent() bool { return b.capped() && b.moved.Load() >= b.Max }

// charge spends n bytes the meter can't see, and reports whether they fit. A charge that doesn't fit spends the rest.
func (b *Budget) charge(n int) bool { return !b.capped() || b.moved.Add(int64(n)) <= b.Max }

// meter counts c's traffic against b.
func (b *Budget) meter(c net.Conn) net.Conn {
	if !b.capped() {
		return c
	}
	return &metered{Conn: c, budget: b}
}

// metered is an upstream connection whose bytes, both ways, count against a Budget other connections share. A read
// or write that crosses the cap is cut at it and fails, and so does everything after, so the proxy never carries more
// than the cap; what a read took past the cap is dropped.
type metered struct {
	net.Conn
	budget *Budget
}

// spend counts n bytes and returns how many of them fit under the cap.
func (c *metered) spend(n int) int {
	over := c.budget.moved.Add(int64(n)) - c.budget.Max
	return n - int(min(max(over, 0), int64(n)))
}

func (c *metered) Read(b []byte) (int, error) {
	left := c.budget.Max - c.budget.moved.Load()
	if left <= 0 {
		return 0, errByteLimit
	}
	n, err := c.Conn.Read(b[:min(int64(len(b)), left)])
	if k := c.spend(n); k < n {
		return k, errByteLimit // the budget shrank while this read waited
	}
	return n, err
}

func (c *metered) Write(b []byte) (int, error) {
	if k := c.spend(len(b)); k < len(b) {
		n, _ := c.Conn.Write(b[:k])
		return n, errByteLimit
	}
	return c.Conn.Write(b)
}

// CloseWrite keeps half-close working through tunnels.
func (c *metered) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return nil
}

// cut logs that the byte cap ended e's connection.
func (p *Proxy) cut(e Event) {
	e.Time, e.Allowed, e.Reason, e.Injected = time.Now().UTC(), false, ByteLimit, ""
	p.Log(e)
}

func reason(err error) string {
	var r *refused
	if errors.As(err, &r) {
		return r.reason
	}
	var bad *tls.CertificateVerificationError
	if errors.As(err, &bad) {
		return UpstreamCert
	}
	return DialFailed
}

// splitHost lower-cases host and parses the port, defaulting to def.
func splitHost(hostport string, def uint16) (string, uint16, error) {
	h, ps, err := net.SplitHostPort(hostport)
	if err != nil {
		if def == 0 {
			return "", 0, err
		}
		h, ps = hostport, strconv.Itoa(int(def))
	}
	n, err := strconv.ParseUint(ps, 10, 16)
	if err != nil || n == 0 || h == "" {
		return "", 0, fmt.Errorf("bad host:port %q", hostport)
	}
	return strings.ToLower(strings.TrimSuffix(h, ".")), uint16(n), nil
}

func (p *Proxy) deny(w http.ResponseWriter, e Event, code int) {
	p.Log(e)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	// The page is served as the requested origin, a credential host's included: nothing from the request goes in raw.
	fmt.Fprintf(w, "<!doctype html><title>deskbox: blocked</title><h1>Blocked by deskbox egress policy</h1><p>%s:%d: %s</p>",
		html.EscapeString(e.Host), e.Port, e.Reason)
}

// ServeHTTP handles CONNECT tunnels and absolute-form plain-HTTP requests.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.init()
	pol := p.Policy()
	e := Event{Time: time.Now().UTC(), Method: r.Method}
	if r.Method == http.MethodConnect {
		host, port, err := splitHost(r.Host, 0)
		if err != nil {
			e.Reason = BadRequest
			p.deny(w, e, http.StatusBadRequest)
			return
		}
		e.Host, e.Port = host, port
		if !p.admit(w, pol, e) {
			return
		}
		defer p.conns.Add(-1)
		// TLS to a credential host is the proxy's to terminate, so the credential can go in; every other tunnel stays
		// opaque.
		if _, ok := pol.CredFor(host); ok && p.CA != nil {
			p.intercept(r.Context(), w, e)
			return
		}
		up, err := p.dial(r.Context(), pol, host, port)
		if err != nil {
			e.Reason = reason(err)
			p.deny(w, e, http.StatusForbidden)
			return
		}
		e.Allowed, e.Reason = true, OK
		p.Log(e)
		if p.tunnel(w, up) {
			p.cut(e)
		}
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		e.Reason = BadRequest
		if r.URL.Scheme == "https" {
			e.Reason = HTTPSAbsolute
		}
		p.deny(w, e, http.StatusBadRequest)
		return
	}
	host, port, err := splitHost(r.URL.Host, 80)
	if err != nil {
		e.Reason = BadRequest
		p.deny(w, e, http.StatusBadRequest)
		return
	}
	e.Host, e.Port = host, port
	if !p.admit(w, pol, e) {
		return
	}
	defer p.conns.Add(-1)
	t := &http.Transport{
		Proxy:                 nil,
		DialContext:           func(ctx context.Context, _, _ string) (net.Conn, error) { return p.dial(ctx, pol, host, port) },
		DisableKeepAlives:     true,
		DisableCompression:    true, // an unzipped body would reach the sandbox far bigger than the meter counted it
		ResponseHeaderTimeout: 30 * time.Second,
	}
	defer t.CloseIdleConnections()
	p.forward(w, r, e, pol, t, "http")
}

// hopByHop are headers that belong to one connection, not to the request.
var hopByHop = []string{"Proxy-Connection", "Proxy-Authorization", "Connection", "Keep-Alive", "Te", "Trailer", "Upgrade"}

// forward sends r on to e.Host:e.Port over t, with the session's credential for that host in place of anything the
// sandbox sent, and copies the answer back.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, e Event, pol *Policy, t *http.Transport, scheme string) {
	c, cred := pol.CredFor(e.Host)
	// An upstream that answers TRACE sends the request back, credential included: Apache does by default, IIS did for
	// TRACK, and some servers fold the method's case.
	if cred && (strings.EqualFold(r.Method, http.MethodTrace) || strings.EqualFold(r.Method, "TRACK")) {
		e.Reason = BadRequest
		p.deny(w, e, http.StatusMethodNotAllowed)
		return
	}
	// From GotConn on, the upstream may have the request, credential and all. GotConn runs in RoundTrip's goroutine.
	sent := false
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { sent = true }}
	out := r.Clone(httptrace.WithClientTrace(r.Context(), trace))
	out.RequestURI = ""
	out.URL.Scheme, out.URL.Host = scheme, net.JoinHostPort(e.Host, strconv.Itoa(int(e.Port)))
	for _, h := range hopByHop {
		out.Header.Del(h)
	}
	if cred {
		out.Header.Set(c.Header, c.Value)
		e.Injected = c.Header
	}
	resp, err := t.RoundTrip(out)
	if err != nil {
		e.Reason = reason(err)
		if !sent {
			e.Injected = "" // refused or failed at the dial: nothing went out
		} else if e.Reason != ByteLimit {
			e.Reason = BadResponse // the request went out and no usable answer came back
		}
		code := http.StatusForbidden // refused by policy or cap, as on CONNECT
		if e.Reason == DialFailed || e.Reason == BadResponse || e.Reason == UpstreamCert {
			code = http.StatusBadGateway
		}
		p.deny(w, e, code)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 100 {
		// net/http reads any three digits as a status, and WriteHeader panics on one under 100.
		e.Reason = BadResponse
		p.deny(w, e, http.StatusBadGateway)
		return
	}
	e.Allowed, e.Reason = true, OK
	p.Log(e)
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		if reason(err) == ByteLimit {
			p.cut(e)
		}
		panic(http.ErrAbortHandler) // drop the connection: a cut-short chunked body must not look complete
	}
}

// hijack takes the sandbox's connection over for a tunnel, tracked so Close ends it. The reader drains what the
// server had already buffered before it reads the connection.
func (p *Proxy) hijack(w http.ResponseWriter) (net.Conn, io.Reader, bool) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return nil, nil, false
	}
	c, rw, err := hj.Hijack()
	if err != nil || !p.track(c) {
		return nil, nil, false
	}
	return c, bufReader(rw.Reader, c), true
}

// tunnel pipes the sandbox's connection and up together until both are done. It reports whether the byte cap cut it.
func (p *Proxy) tunnel(w http.ResponseWriter, up net.Conn) bool {
	if !p.track(up) {
		http.Error(w, "egress proxy closed", http.StatusServiceUnavailable)
		return false
	}
	defer p.release(up)
	c, br, ok := p.hijack(w)
	if !ok {
		return false
	}
	defer p.release(c)
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return false
	}
	return pipe(c, br, up)
}

// pipe copies between the sandbox's connection c, read through r, and up, until both directions are done. It reports
// whether the byte cap cut it.
func pipe(c net.Conn, r io.Reader, up net.Conn) bool {
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(up, r)
		if errors.Is(err, errByteLimit) {
			up.Close() // wakes the other direction, which reads up
		} else if cw, ok := up.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		}
		done <- err
	}()
	_, err := io.Copy(c, up)
	if errors.Is(err, errByteLimit) {
		c.Close() // wakes the other direction, which reads c
	} else if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}
	return errors.Is(<-done, errByteLimit) || errors.Is(err, errByteLimit)
}

// intercept takes a CONNECT to a credential host: it answers the sandbox's TLS itself, with a certificate for the
// host from the sandbox's CA, and sends each request inside on to the real host over TLS of its own, with the
// credential. e is the CONNECT's event, logged once the sandbox's handshake has finished or failed, or by opaque if
// the sandbox does not start TLS.
func (p *Proxy) intercept(ctx context.Context, w http.ResponseWriter, e Event) {
	e.Allowed, e.Intercepted = true, true
	leaf, err := p.CA.Leaf(e.Host)
	if err != nil {
		e.Allowed, e.Reason = false, TLSFailed
		p.deny(w, e, http.StatusBadGateway)
		return
	}
	c, br, ok := p.hijack(w)
	if !ok {
		return
	}
	defer p.release(c)
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	c.SetDeadline(time.Now().Add(handshakeTimeout))
	// Only TLS is the proxy's to terminate. Anything else, such as ws://, which browsers send as CONNECT to port 80
	// and then plain HTTP (RFC 6455 4.1), is an opaque tunnel as to any other host, without the credential.
	bc := bufio.NewReader(br)
	first, err := bc.Peek(1)
	if err != nil {
		e.Reason = TLSFailed
		p.Log(e)
		return
	}
	if first[0] != 0x16 { // every TLS connection opens with a handshake record
		c.SetDeadline(time.Time{})
		p.opaque(ctx, c, bc, e)
		return
	}
	tc := tls.Server(&readConn{Conn: c, r: bc}, &tls.Config{
		Certificates: []tls.Certificate{*leaf},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   []string{"http/1.1"},
	})
	if err := tc.Handshake(); err != nil {
		e.Reason = TLSFailed
		p.Log(e)
		return
	}
	tc.SetDeadline(time.Time{})
	e.Reason = OK
	p.Log(e)

	host, port := e.Host, e.Port
	// One transport per tunnel: the requests in it reuse one upstream connection, which ends with the tunnel. Every
	// new upstream connection reads the policy again.
	t := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return p.dial(ctx, p.Policy(), host, port)
		},
		TLSClientConfig:       p.Policy().upstreamTLS(host, port),
		TLSHandshakeTimeout:   handshakeTimeout,
		DisableCompression:    true, // as on plain HTTP: the meter counts what the upstream sent
		ResponseHeaderTimeout: 30 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	defer t.CloseIdleConnections()
	l := &oneConn{c: tc, done: make(chan struct{})}
	srv := &http.Server{
		Handler:           p.inside(host, port, t),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		ConnState: func(_ net.Conn, s http.ConnState) {
			if s == http.StateClosed {
				l.Close()
			}
		},
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){}, // HTTP/1.1 only, as offered
		ErrorLog:     log.New(io.Discard, "", 0),
	}
	srv.Serve(l)
}

// opaque carries on a tunnel to a credential host in which the sandbox did not start TLS: the bytes pass as they are,
// so the credential stays out. The sandbox already has its 200, so a refused dial just closes the tunnel.
func (p *Proxy) opaque(ctx context.Context, c net.Conn, r io.Reader, e Event) {
	e.Intercepted = false
	up, err := p.dial(ctx, p.Policy(), e.Host, e.Port)
	if err != nil {
		e.Allowed, e.Reason = false, reason(err)
		p.Log(e)
		return
	}
	if !p.track(up) {
		return
	}
	defer p.release(up)
	e.Reason = OK
	p.Log(e)
	if pipe(c, r, up) {
		p.cut(e)
	}
}

// inside serves the requests in an intercepted tunnel to host:port. The tunnel holds the connection slot its CONNECT
// took; the requests in it come one at a time.
func (p *Proxy) inside(host string, port uint16, t *http.Transport) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pol := p.Policy()
		e := Event{Time: time.Now().UTC(), Method: r.Method, Host: host, Port: port, Intercepted: true}
		if r.Method == http.MethodConnect {
			e.Reason = BadRequest
			p.deny(w, e, http.StatusBadRequest)
			return
		}
		// A request may only name the host the tunnel was opened to: another name could reach a different site behind
		// the same address, with this host's credential.
		if h, hp, err := splitHost(r.Host, port); err != nil || h != host || hp != port {
			e.Reason = Misdirected
			p.deny(w, e, http.StatusMisdirectedRequest)
			return
		}
		if !pol.Allowed(host, port) {
			e.Reason = NotAllowed
			p.deny(w, e, http.StatusForbidden)
			return
		}
		if pol.Budget.spent() {
			e.Reason = ByteLimit
			p.deny(w, e, http.StatusForbidden)
			return
		}
		p.forward(w, r, e, pol, t, "https")
	}
}

// readConn is a connection whose reads come from r.
type readConn struct {
	net.Conn
	r io.Reader
}

func (c *readConn) Read(b []byte) (int, error) { return c.r.Read(b) }

// oneConn is a listener with one connection: Accept hands it out once, then waits for Close.
type oneConn struct {
	c    net.Conn
	used atomic.Bool
	done chan struct{}
	stop sync.Once
}

func (l *oneConn) Accept() (net.Conn, error) {
	if l.used.CompareAndSwap(false, true) {
		return l.c, nil
	}
	<-l.done
	return nil, net.ErrClosed
}

func (l *oneConn) Close() error {
	l.stop.Do(func() { close(l.done) })
	return nil
}

func (l *oneConn) Addr() net.Addr { return l.c.LocalAddr() }

// bufReader drains what the server already buffered before reading c.
func bufReader(br *bufio.Reader, c net.Conn) io.Reader {
	if br.Buffered() == 0 {
		return c
	}
	b, _ := br.Peek(br.Buffered())
	return io.MultiReader(strings.NewReader(string(b)), c)
}

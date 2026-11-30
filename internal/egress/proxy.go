package egress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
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
	ConnLimit     = "conn_limit" // MaxConns requests and tunnels already in flight
	ByteLimit     = "byte_limit" // MaxBytes moved: new requests are refused, live ones cut at their next byte
)

// DialBudget is the time one connection's addresses share.
const DialBudget = 10 * time.Second

// errByteLimit is what a metered connection returns once the proxy has moved MaxBytes.
var errByteLimit = &refused{ByteLimit}

// Event is one proxy decision.
type Event struct {
	Time     time.Time `json:"time"`
	Method   string    `json:"method"`
	Host     string    `json:"host"`
	Port     uint16    `json:"port"`
	Allowed  bool      `json:"allowed"`
	Reason   string    `json:"reason"`
	Injected string    `json:"injected,omitempty"` // header name the proxy added
}

// Proxy serves one session's egress socket.
type Proxy struct {
	Policy  func() *Policy // read per request: a warm sandbox gets its policy when a session claims it
	Log     func(Event)
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error) // nil: the system resolver
	Dial    func(ctx context.Context, network, addr string) (net.Conn, error)
	// Caps, 0 for none. They are the proxy's own, and a proxy serves one sandbox, so a reset starts fresh ones.
	MaxConns int   // requests and tunnels in flight at once
	MaxBytes int64 // bytes to and from upstreams, both directions, over the proxy's life
	srv      *http.Server
	once     sync.Once
	conns    atomic.Int64
	moved    atomic.Int64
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

// Close stops the proxy and its tunnels' listener.
func (p *Proxy) Close() error {
	p.init()
	return p.srv.Close()
}

type refused struct{ reason string }

func (r *refused) Error() string { return "egress refused: " + r.reason }

// dial checks host:port against the policy, resolves it, checks every answer and dials them in order.
func (p *Proxy) dial(ctx context.Context, pol *Policy, host string, port uint16) (net.Conn, error) {
	if !pol.Allowed(host, port) {
		return nil, &refused{NotAllowed}
	}
	ctx, cancel := context.WithTimeout(ctx, DialBudget)
	defer cancel()
	if addr, ok := pol.Static[host]; ok {
		c, err := p.Dial(ctx, "tcp", addr)
		if err != nil {
			return nil, &refused{DialFailed}
		}
		return p.meter(c), nil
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
			return p.meter(c), nil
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
	} else if p.MaxBytes > 0 && p.moved.Load() >= p.MaxBytes {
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

// meter counts c's traffic against MaxBytes.
func (p *Proxy) meter(c net.Conn) net.Conn {
	if p.MaxBytes <= 0 {
		return c
	}
	return &metered{Conn: c, p: p}
}

// metered is an upstream connection whose bytes, both ways, count against its proxy's MaxBytes. Every connection
// shares the one counter. A read or write that crosses the cap is cut at it and fails, and so does everything after,
// so the proxy never carries more than MaxBytes; what a read took past the cap is dropped.
type metered struct {
	net.Conn
	p *Proxy
}

// spend counts n bytes and returns how many of them fit under the cap.
func (c *metered) spend(n int) int {
	over := c.p.moved.Add(int64(n)) - c.p.MaxBytes
	return n - int(min(max(over, 0), int64(n)))
}

func (c *metered) Read(b []byte) (int, error) {
	left := c.p.MaxBytes - c.p.moved.Load()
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
	fmt.Fprintf(w, "<!doctype html><title>deskbox: blocked</title><h1>Blocked by deskbox egress policy</h1><p>%s:%d: %s</p>",
		e.Host, e.Port, e.Reason)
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
	out := r.Clone(r.Context())
	out.RequestURI = ""
	for _, h := range []string{"Proxy-Connection", "Proxy-Authorization", "Connection", "Keep-Alive", "Te", "Trailer", "Upgrade"} {
		out.Header.Del(h)
	}
	if c, ok := pol.CredFor(host); ok {
		out.Header.Set(c.Header, c.Value)
		e.Injected = c.Header
	}
	t := &http.Transport{
		Proxy:                 nil,
		DialContext:           func(ctx context.Context, _, _ string) (net.Conn, error) { return p.dial(ctx, pol, host, port) },
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	defer t.CloseIdleConnections()
	resp, err := t.RoundTrip(out)
	if err != nil {
		e.Reason, e.Injected = reason(err), ""
		code := http.StatusForbidden // refused by policy or cap, as on CONNECT
		if e.Reason == DialFailed {
			code = http.StatusBadGateway
		}
		p.deny(w, e, code)
		return
	}
	defer resp.Body.Close()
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

// tunnel pipes the sandbox's connection and up together until both are done. It reports whether the byte cap cut it.
func (p *Proxy) tunnel(w http.ResponseWriter, up net.Conn) bool {
	defer up.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return false
	}
	c, rw, err := hj.Hijack()
	if err != nil {
		return false
	}
	defer c.Close()
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return false
	}
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(up, bufReader(rw.Reader, c))
		if errors.Is(err, errByteLimit) {
			up.Close() // wakes the other direction, which reads up
		} else if cw, ok := up.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		}
		done <- err
	}()
	_, err = io.Copy(c, up)
	if errors.Is(err, errByteLimit) {
		c.Close() // wakes the other direction, which reads c
	} else if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}
	return errors.Is(<-done, errByteLimit) || errors.Is(err, errByteLimit)
}

// bufReader drains what the server already buffered before reading c.
func bufReader(br *bufio.Reader, c net.Conn) io.Reader {
	if br.Buffered() == 0 {
		return c
	}
	b, _ := br.Peek(br.Buffered())
	return io.MultiReader(strings.NewReader(string(b)), c)
}

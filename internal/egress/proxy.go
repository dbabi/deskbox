package egress

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"strconv"
	"strings"
	"sync"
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
)

// DialBudget is the time one connection's addresses share.
const DialBudget = 10 * time.Second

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
	srv     *http.Server
	once    sync.Once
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
		return c, nil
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
			return c, nil
		}
	}
	return nil, &refused{DialFailed}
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
		up, err := p.dial(r.Context(), pol, host, port)
		if err != nil {
			e.Reason = reason(err)
			p.deny(w, e, http.StatusForbidden)
			return
		}
		e.Allowed, e.Reason = true, OK
		p.Log(e)
		p.tunnel(w, up)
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
	if !pol.Allowed(host, port) {
		e.Reason = NotAllowed
		p.deny(w, e, http.StatusForbidden)
		return
	}
	// From GotConn on, the upstream may have the request, credential and all. GotConn runs in RoundTrip's goroutine.
	sent := false
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { sent = true }}
	out := r.Clone(httptrace.WithClientTrace(r.Context(), trace))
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
		e.Reason = BadResponse // the request went out and no usable answer came back
		if !sent {
			e.Reason, e.Injected = reason(err), ""
		}
		p.deny(w, e, http.StatusBadGateway)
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
	io.Copy(w, resp.Body)
}

func (p *Proxy) tunnel(w http.ResponseWriter, up net.Conn) {
	defer up.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return
	}
	c, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer c.Close()
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		io.Copy(up, bufReader(rw.Reader, c))
		if cw, ok := up.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		}
		close(done)
	}()
	io.Copy(c, up)
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}
	<-done
}

// bufReader drains what the server already buffered before reading c.
func bufReader(br *bufio.Reader, c net.Conn) io.Reader {
	if br.Buffered() == 0 {
		return c
	}
	b, _ := br.Peek(br.Buffered())
	return io.MultiReader(strings.NewReader(string(b)), c)
}

package egress

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// upstream is an HTTPS server for name with a certificate from a CA of its own. It records what it saw, and answers
// TRACE with the headers it got, as Apache does by default (TraceEnable On); also TRACK, IIS's name for it, and
// either in lower case, as servers that fold the method's case see them.
type upstream struct {
	*httptest.Server
	roots *x509.CertPool // trusts its CA, and nothing else

	mu        sync.Mutex
	auth      []string
	proxyAuth []string
	bodies    []string
	hosts     []string
	sawTLS    bool
	accepted  int // TCP connections
}

func newUpstream(t *testing.T, name string) *upstream {
	t.Helper()
	ca, err := NewCA("upstream")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Leaf(name)
	if err != nil {
		t.Fatal(err)
	}
	u := &upstream{roots: pool(ca.Cert)}
	u.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.auth = append(u.auth, r.Header.Get("Authorization"))
		u.proxyAuth = append(u.proxyAuth, r.Header.Get("Proxy-Authorization"))
		u.bodies = append(u.bodies, string(b))
		u.hosts = append(u.hosts, r.Host)
		u.sawTLS = r.TLS != nil
		u.mu.Unlock()
		if m := strings.ToUpper(r.Method); m == "TRACE" || m == "TRACK" {
			r.Header.Write(w)
			return
		}
		fmt.Fprint(w, "hello")
	}))
	u.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			u.mu.Lock()
			u.accepted++
			u.mu.Unlock()
		}
	}
	u.Config.ErrorLog = log.New(io.Discard, "", 0) // refused handshakes are what some tests are about
	u.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}}
	u.StartTLS()
	t.Cleanup(u.Close)
	return u
}

func (u *upstream) seen() (auth []string, accepted int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.auth...), u.accepted
}

// newTLSHarness is newHarness with a CA on the proxy and a resolver no test should reach.
func newTLSHarness(t *testing.T, pol func() *Policy, opts ...func(*Proxy)) (*harness, *Proxy) {
	t.Helper()
	ca, err := NewCA("sandbox")
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{}
	p := &Proxy{
		Policy: pol,
		Log:    func(e Event) { h.mu.Lock(); h.events = append(h.events, e); h.mu.Unlock() },
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			t.Errorf("resolver called for %s", host)
			return nil, errors.New("no DNS in tests")
		},
		CA: ca,
	}
	for _, o := range opts {
		o(p)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(l)
	t.Cleanup(func() { p.Close() })
	h.proxyURL, _ = url.Parse("http://" + l.Addr().String())
	return h, p
}

// tlsClient goes through the proxy and trusts roots for HTTPS.
func (h *harness) tlsClient(t *testing.T, roots *x509.CertPool) *http.Client {
	tr := &http.Transport{Proxy: http.ProxyURL(h.proxyURL), TLSClientConfig: &tls.Config{RootCAs: roots}}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr, Timeout: 10 * time.Second}
}

func (h *harness) all() []Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Event(nil), h.events...)
}

// waitEvent waits for an event matching f.
func (h *harness) waitEvent(t *testing.T, f func(Event) bool) Event {
	t.Helper()
	for i := 0; i < 200; i++ {
		for _, e := range h.all() {
			if f(e) {
				return e
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no such event in %+v", h.all())
	return Event{}
}

func get(t *testing.T, c *http.Client, req *http.Request) (int, string) {
	t.Helper()
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func credPolicy(u *upstream) *Policy {
	return &Policy{
		Allow:       []Rule{{"app.test", 0}},
		Static:      map[string]string{"app.test:443": u.Listener.Addr().String()},
		StaticRoots: u.roots,
		Creds:       []Cred{{Host: "app.test", Header: "Authorization", Value: "Bearer s3"}},
	}
}

func TestHTTPSIntercepted(t *testing.T) {
	u := newUpstream(t, "app.test")
	pol := credPolicy(u)
	h, p := newTLSHarness(t, func() *Policy { return pol })
	c := h.tlsClient(t, pool(p.CA.Cert))

	req, _ := http.NewRequest("GET", "https://app.test/x", nil)
	req.Header.Set("Authorization", "Bearer forged") // the sandbox can't choose the credential
	req.Header.Set("Proxy-Authorization", "x")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "hello" {
		t.Fatalf("got %d %q", resp.StatusCode, b)
	}
	chain := resp.TLS.VerifiedChains[0]
	if !chain[len(chain)-1].Equal(p.CA.Cert) || chain[0].Subject.CommonName != "app.test" {
		t.Fatalf("the sandbox saw %v, want a leaf from its own CA", chain[0].Issuer)
	}
	// A second request rides the same tunnel and the same upstream connection.
	req, _ = http.NewRequest("POST", "https://app.test/typed", strings.NewReader("1\nhi"))
	if code, _ := get(t, c, req); code != 200 {
		t.Fatalf("POST %d", code)
	}

	auth, accepted := u.seen()
	u.mu.Lock()
	bodies, hosts, sawTLS, proxyAuth := u.bodies, u.hosts, u.sawTLS, u.proxyAuth
	u.mu.Unlock()
	if len(auth) != 2 || auth[0] != "Bearer s3" || auth[1] != "Bearer s3" || proxyAuth[0] != "" {
		t.Errorf("upstream saw auth %q proxy-auth %q", auth, proxyAuth)
	}
	if bodies[1] != "1\nhi" || hosts[0] != "app.test" || !sawTLS || accepted != 1 {
		t.Errorf("upstream saw bodies %q hosts %q tls %v over %d connections", bodies, hosts, sawTLS, accepted)
	}
	var connects, requests int
	for _, e := range h.all() {
		if !e.Allowed || !e.Intercepted || e.Host != "app.test" || e.Port != 443 || e.Reason != OK {
			t.Errorf("event %+v", e)
		}
		if e.Method == "CONNECT" {
			connects++
		} else if e.Injected == "Authorization" {
			requests++
		}
	}
	if connects != 1 || requests != 2 {
		t.Errorf("%d CONNECT, %d requests with the credential: %+v", connects, requests, h.all())
	}
}

// An upstream that answers TRACE sends the request back, so the proxy never sends one with the credential in it.
func TestTraceRefused(t *testing.T) {
	u := newUpstream(t, "app.test")
	plain := httptest.NewServer(u.Config.Handler) // the same upstream on plain HTTP
	t.Cleanup(plain.Close)
	pol := credPolicy(u)
	pol.Allow = append(pol.Allow, Rule{"other.test", 80})
	pol.Static["app.test"] = plain.Listener.Addr().String()
	pol.Static["other.test"] = plain.Listener.Addr().String()
	h, p := newTLSHarness(t, func() *Policy { return pol })
	c := h.tlsClient(t, pool(p.CA.Cert))
	for _, m := range []string{"TRACE", "TRACK", "trace"} {
		for _, target := range []string{"http://app.test/", "https://app.test/"} {
			code, body := get(t, c, mustReq(m, target))
			if code != http.StatusMethodNotAllowed || strings.Contains(body, "Bearer s3") {
				t.Errorf("%s %s: %d %q", m, target, code, body)
			}
			if e := h.last(t); e.Method != m || e.Reason != BadRequest || e.Allowed || e.Injected != "" {
				t.Errorf("%s %s: event %+v", m, target, e)
			}
		}
	}
	if auth, _ := u.seen(); len(auth) != 0 {
		t.Fatalf("TRACE reached the credential host: %q", auth)
	}
	// With no credential to give away, TRACE passes as it always did.
	req := mustReq("TRACE", "http://other.test/")
	req.Header.Set("Authorization", "Bearer sandbox-own")
	if code, body := get(t, c, req); code != 200 || !strings.Contains(body, "Bearer sandbox-own") {
		t.Errorf("TRACE to a host without a credential: %d %q", code, body)
	}
}

// Browsers send ws:// through an HTTP proxy as CONNECT to port 80, then speak plain HTTP in the tunnel (RFC 6455
// 4.1). A tunnel to a credential host that does not start with TLS is opaque, as to any other host, and the
// credential stays out of it.
func TestCredentialHostPlainTunnel(t *testing.T) {
	var mu sync.Mutex
	var auth []string
	ws := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth = append(auth, r.Header.Get("Authorization"))
		mu.Unlock()
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		fmt.Fprint(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
		io.Copy(c, rw.Reader)
	}))
	t.Cleanup(ws.Close)
	var cur atomic.Pointer[Policy]
	cur.Store(&Policy{
		Allow:  []Rule{{"app.test", 0}},
		Static: map[string]string{"app.test": ws.Listener.Addr().String()},
		Creds:  []Cred{{Host: "app.test", Header: "Authorization", Value: "Bearer s3"}},
	})
	h, _ := newTLSHarness(t, cur.Load)

	code, c := connect(t, h, "app.test:80")
	if code != 200 {
		t.Fatalf("connect %d", code)
	}
	defer c.Close()
	fmt.Fprint(c, "GET /chat HTTP/1.1\r\nHost: app.test\r\nAuthorization: Bearer sandbox-own\r\n"+
		"Upgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade: %v %v", resp, err)
	}
	fmt.Fprint(c, "ping")
	buf := make([]byte, 4)
	if _, err := io.ReadFull(br, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q %v", buf, err)
	}
	mu.Lock()
	if len(auth) != 1 || auth[0] != "Bearer sandbox-own" {
		t.Errorf("upstream saw %q: the proxy touched a plain tunnel", auth)
	}
	mu.Unlock()
	if e := h.last(t); e.Method != "CONNECT" || e.Port != 80 || !e.Allowed || e.Reason != OK || e.Intercepted || e.Injected != "" {
		t.Errorf("event %+v", e)
	}

	// The upstream is dialled once the sandbox has spoken, under the policy of that moment.
	code, c = connect(t, h, "app.test:80")
	if code != 200 {
		t.Fatalf("second connect %d", code)
	}
	defer c.Close()
	cur.Store(&Policy{})
	fmt.Fprint(c, "GET / HTTP/1.1\r\nHost: app.test\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = c.Read(make([]byte, 1))
	if ne, ok := err.(net.Error); err == nil || ok && ne.Timeout() {
		t.Errorf("tunnel still open after the policy changed: %v", err)
	}
	if e := h.last(t); e.Port != 80 || e.Allowed || e.Reason != NotAllowed || e.Intercepted {
		t.Errorf("event %+v", e)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(auth) != 1 {
		t.Errorf("a refused tunnel reached the upstream: %q", auth)
	}
}

func TestHTTPSOpaqueWithoutCredential(t *testing.T) {
	u := newUpstream(t, "plain.test")
	pol := &Policy{
		Allow:       []Rule{{"plain.test", 443}, {"app.test", 0}},
		Static:      map[string]string{"plain.test:443": u.Listener.Addr().String()},
		StaticRoots: u.roots,
		Creds:       []Cred{{Host: "app.test", Header: "Authorization", Value: "Bearer s3"}},
	}
	h, p := newTLSHarness(t, func() *Policy { return pol })
	// Trusting only the sandbox's CA fails: the proxy did not make a certificate for this host.
	if _, err := h.tlsClient(t, pool(p.CA.Cert)).Get("https://plain.test/"); err == nil {
		t.Fatal("the proxy terminated TLS to a host without a credential")
	}
	req, _ := http.NewRequest("GET", "https://plain.test/", nil)
	req.Header.Set("Authorization", "Bearer sandbox-own")
	if code, body := get(t, h.tlsClient(t, u.roots), req); code != 200 || body != "hello" {
		t.Fatalf("tunnel %d %q", code, body)
	}
	if auth, _ := u.seen(); len(auth) != 1 || auth[0] != "Bearer sandbox-own" {
		t.Errorf("upstream saw %q: the proxy touched an opaque tunnel", auth)
	}
	for _, e := range h.all() {
		if e.Method != "CONNECT" || e.Intercepted || e.Injected != "" || !e.Allowed {
			t.Errorf("event %+v", e)
		}
	}
}

func TestHTTPSWithoutCAIsOpaque(t *testing.T) {
	u := newUpstream(t, "app.test")
	h := newHarness(t, credPolicy(u), func(context.Context, string) ([]netip.Addr, error) {
		t.Error("resolver called")
		return nil, errors.New("no DNS in tests")
	})
	if code, _ := get(t, h.tlsClient(t, u.roots), mustReq("GET", "https://app.test/")); code != 200 {
		t.Fatalf("tunnel %d", code)
	}
	if auth, _ := u.seen(); len(auth) != 1 || auth[0] != "" {
		t.Errorf("upstream saw %q", auth)
	}
	if e := h.last(t); e.Method != "CONNECT" || e.Intercepted || !e.Allowed {
		t.Errorf("event %+v", e)
	}
}

func mustReq(method, u string) *http.Request {
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		panic(err)
	}
	return req
}

func TestHTTPSMisdirected(t *testing.T) {
	u := newUpstream(t, "app.test")
	pol := credPolicy(u)
	pol.Allow = append(pol.Allow, Rule{"other.test", 0})
	h, p := newTLSHarness(t, func() *Policy { return pol })
	c := h.tlsClient(t, pool(p.CA.Cert))
	// The tunnel and the TLS name are app.test; the request inside names another host or port.
	for _, host := range []string{"other.test", "app.test:8443"} {
		req := mustReq("GET", "https://app.test/")
		req.Host = host
		if code, _ := get(t, c, req); code != http.StatusMisdirectedRequest {
			t.Errorf("Host %s: %d", host, code)
		}
		if e := h.last(t); e.Reason != Misdirected || e.Allowed || e.Injected != "" {
			t.Errorf("Host %s: event %+v", host, e)
		}
	}
	// A CONNECT inside the tunnel is not passed on either.
	code, raw := connect(t, h, "app.test:443")
	if code != 200 {
		t.Fatalf("connect %d", code)
	}
	defer raw.Close()
	tc := tls.Client(raw, &tls.Config{ServerName: "app.test", RootCAs: pool(p.CA.Cert)})
	fmt.Fprint(tc, "CONNECT app.test:443 HTTP/1.1\r\nHost: app.test:443\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 400 || h.last(t).Reason != BadRequest {
		t.Errorf("CONNECT inside: %d %+v", resp.StatusCode, h.last(t))
	}
	if auth, _ := u.seen(); len(auth) != 0 {
		t.Errorf("a misdirected request reached the upstream: %q", auth)
	}
}

func TestHTTPSUpstreamUntrusted(t *testing.T) {
	u := newUpstream(t, "app.test")
	other, err := NewCA("other")
	if err != nil {
		t.Fatal(err)
	}
	for name, roots := range map[string]*x509.CertPool{"no roots": nil, "another CA": pool(other.Cert)} {
		pol := credPolicy(u)
		pol.StaticRoots = roots
		h, p := newTLSHarness(t, func() *Policy { return pol })
		if code, _ := get(t, h.tlsClient(t, pool(p.CA.Cert)), mustReq("GET", "https://app.test/")); code != http.StatusBadGateway {
			t.Errorf("%s: %d", name, code)
		}
		if e := h.last(t); e.Reason != UpstreamCert || e.Allowed || e.Injected != "" {
			t.Errorf("%s: event %+v", name, e)
		}
	}
	if auth, _ := u.seen(); len(auth) != 0 {
		t.Errorf("the credential went to an upstream the proxy could not verify: %q", auth)
	}
}

// After a reset the old sandbox's policy is deny-all, also inside a tunnel it opened before.
func TestHTTPSPolicyChange(t *testing.T) {
	u := newUpstream(t, "app.test")
	var cur atomic.Pointer[Policy]
	cur.Store(credPolicy(u))
	h, p := newTLSHarness(t, cur.Load)
	c := h.tlsClient(t, pool(p.CA.Cert))
	if code, _ := get(t, c, mustReq("GET", "https://app.test/")); code != 200 {
		t.Fatalf("first %d", code)
	}
	cur.Store(&Policy{})
	if code, _ := get(t, c, mustReq("GET", "https://app.test/")); code != 403 {
		t.Fatalf("after the policy changed %d", code)
	}
	if e := h.last(t); e.Reason != NotAllowed || !e.Intercepted {
		t.Errorf("event %+v", e)
	}
	connects := 0
	for _, e := range h.all() {
		if e.Method == "CONNECT" {
			connects++
		}
	}
	if connects != 1 {
		t.Errorf("the second request opened a new tunnel: %+v", h.all())
	}
	if auth, _ := u.seen(); len(auth) != 1 {
		t.Errorf("upstream saw %q", auth)
	}
}

func TestHTTPSHandshakeRefused(t *testing.T) {
	u := newUpstream(t, "app.test")
	pol := credPolicy(u)
	h, _ := newTLSHarness(t, func() *Policy { return pol })
	// A client that doesn't trust the sandbox's CA refuses the proxy's certificate.
	if _, err := h.tlsClient(t, x509.NewCertPool()).Get("https://app.test/"); err == nil {
		t.Fatal("handshake succeeded")
	}
	h.waitEvent(t, func(e Event) bool { return e.Method == "CONNECT" && e.Reason == TLSFailed && e.Intercepted })
	// Nor does a sandbox that closes the tunnel before it sends anything.
	h2, _ := newTLSHarness(t, func() *Policy { return pol })
	_, c := connect(t, h2, "app.test:443")
	c.Close()
	h2.waitEvent(t, func(e Event) bool { return e.Method == "CONNECT" && e.Reason == TLSFailed && e.Intercepted })
	if auth, _ := u.seen(); len(auth) != 0 {
		t.Errorf("upstream saw %q", auth)
	}
}

func TestCloseEndsTunnels(t *testing.T) {
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	u := newUpstream(t, "app.test")
	pol := credPolicy(u)
	pol.Allow = append(pol.Allow, Rule{"echo.test", 443})
	pol.Static["echo.test"] = echo.Addr().String()
	h, p := newTLSHarness(t, func() *Policy { return pol })

	code, opaque := connect(t, h, "echo.test:443")
	if code != 200 {
		t.Fatalf("opaque connect %d", code)
	}
	code, raw := connect(t, h, "app.test:443")
	if code != 200 {
		t.Fatalf("intercepted connect %d", code)
	}
	tc := tls.Client(raw, &tls.Config{ServerName: "app.test", RootCAs: pool(p.CA.Cert)})
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
	p.Close()
	for name, c := range map[string]net.Conn{"opaque": opaque, "intercepted": tc} {
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err := c.Read(make([]byte, 1))
		if ne, ok := err.(net.Error); err == nil || ok && ne.Timeout() {
			t.Errorf("%s tunnel still open after Close: %v", name, err)
		}
		c.Close()
	}
}

// The block page is served as the origin the sandbox asked for, so the name it asked for goes in escaped.
func TestDenyPageEscapes(t *testing.T) {
	h := newHarness(t, &Policy{}, func(context.Context, string) ([]netip.Addr, error) {
		t.Error("resolver called")
		return nil, errors.New("no DNS in tests")
	})
	c, err := net.Dial("tcp", h.proxyURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprint(c, "CONNECT <b>x.test:443 HTTP/1.0\r\n\r\n") // HTTP/1.0: no Host header for the server to refuse first
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 403 || strings.Contains(string(b), "<b>") || !strings.Contains(string(b), "&lt;b&gt;x.test") {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestStaticEntries(t *testing.T) {
	p := &Policy{Static: map[string]string{"a.test": "x", "a.test:443": "y"}, StaticRoots: pool()}
	for _, c := range []struct {
		host string
		port uint16
		want string
	}{{"a.test", 443, "y"}, {"a.test", 80, "x"}, {"a.test", 8443, "x"}, {"b.test", 443, ""}} {
		if got, _ := p.static(c.host, c.port); got != c.want {
			t.Errorf("%s:%d: %q, want %q", c.host, c.port, got, c.want)
		}
	}
	if c := p.upstreamTLS("a.test", 443); c.RootCAs != p.StaticRoots || c.ServerName != "a.test" {
		t.Error("a stand-in is not checked against the stand-in roots")
	}
	if c := p.upstreamTLS("b.test", 443); c.RootCAs != nil || c.ServerName != "b.test" {
		t.Error("a real host is not checked against the system roots")
	}
	p.StaticRoots = nil
	if c := p.upstreamTLS("a.test", 443); c.RootCAs == nil {
		t.Error("no stand-in roots fell back to the system roots")
	}
}

// tlsServer is an HTTPS server for name with h behind it, and the only roots that trust it.
func tlsServer(t *testing.T, name string, h http.Handler) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	ca, err := NewCA("upstream")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Leaf(name)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(h)
	s.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}}
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	return s, pool(ca.Cert)
}

// An intercepted tunnel meets the caps as any tunnel does: it holds a connection slot for its life, and its upstream
// connection counts against the session's budget. A response the cap cuts ends its tunnel, and once the budget is
// spent a request in a tunnel still open is refused before the credential goes in.
func TestHTTPSCaps(t *testing.T) {
	const limit = 16 << 10
	var hits atomic.Int64
	up, roots := tlsServer(t, "app.test", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/big" {
			w.Write(make([]byte, 4*limit))
			return
		}
		fmt.Fprint(w, "hello")
	}))
	pol := &Policy{
		Allow:       []Rule{{"app.test", 0}},
		Static:      map[string]string{"app.test:443": up.Listener.Addr().String()},
		StaticRoots: roots,
		Creds:       []Cred{{Host: "app.test", Header: "Authorization", Value: "Bearer s3"}},
		Budget:      &Budget{Max: limit},
	}
	h, p := newTLSHarness(t, func() *Policy { return pol }, func(p *Proxy) { p.MaxConns = 2 })
	// Each client keeps its tunnel open between requests.
	a, b := h.tlsClient(t, pool(p.CA.Cert)), h.tlsClient(t, pool(p.CA.Cert))
	for _, c := range []*http.Client{a, b} {
		if code, body := get(t, c, mustReq("GET", "https://app.test/")); code != 200 || body != "hello" {
			t.Fatalf("GET %d %q", code, body)
		}
	}
	code, c := connect(t, h, "app.test:443")
	c.Close()
	if e := h.last(t); code != 429 || e.Reason != ConnLimit {
		t.Fatalf("a third tunnel with two intercepted ones open: %d %+v", code, e)
	}

	resp, err := b.Get("https://app.test/big")
	if err == nil {
		n, rerr := io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if rerr == nil || n >= limit {
			t.Errorf("the cap let %d bytes through, %v", n, rerr)
		}
	}
	cut := h.waitEvent(t, func(e Event) bool { return e.Reason == ByteLimit })
	if cut.Method != "GET" || !cut.Intercepted || cut.Allowed || cut.Injected != "" {
		t.Errorf("cut event %+v", cut)
	}
	waitFor(t, "the cut tunnel's slot", func() bool { return p.conns.Load() == 1 })

	// a's tunnel is still open; the budget is not.
	seen := hits.Load()
	if code, _ := get(t, a, mustReq("GET", "https://app.test/")); code != http.StatusForbidden {
		t.Errorf("GET in an open tunnel after the cap: %d", code)
	}
	if e := h.last(t); e.Reason != ByteLimit || !e.Intercepted || e.Injected != "" || hits.Load() != seen {
		t.Errorf("after the cap: %+v, upstream hit %d times more", e, hits.Load()-seen)
	}
	code, c = connect(t, h, "app.test:443")
	c.Close()
	if e := h.last(t); code != http.StatusForbidden || e.Reason != ByteLimit || e.Method != "CONNECT" {
		t.Errorf("CONNECT after the cap: %d %+v", code, e)
	}
}

// As on plain HTTP, the proxy's own TLS asks the upstream for no encoding on the sandbox's behalf and unzips nothing,
// so the sandbox gets the bytes the budget counted.
func TestHTTPSEncodingPassesThrough(t *testing.T) {
	asked := make(chan string, 1)
	up, roots := tlsServer(t, "app.test", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Encoding", "gzip") // whatever was asked for, as some servers do
		fmt.Fprint(w, "zipped")
	}))
	pol := &Policy{
		Allow:       []Rule{{"app.test", 0}},
		Static:      map[string]string{"app.test:443": up.Listener.Addr().String()},
		StaticRoots: roots,
		Creds:       []Cred{{Host: "app.test", Header: "Authorization", Value: "Bearer s3"}},
	}
	h, p := newTLSHarness(t, func() *Policy { return pol })
	c := h.tlsClient(t, pool(p.CA.Cert))
	c.Transport.(*http.Transport).DisableCompression = true // asks for nothing and unzips nothing, like curl
	resp, err := c.Get("https://app.test/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if got := <-asked; got != "" || resp.Header.Get("Content-Encoding") != "gzip" || string(b) != "zipped" {
		t.Errorf("upstream was asked for %q; the sandbox got %q, Content-Encoding %q", got, b, resp.Header.Get("Content-Encoding"))
	}
}

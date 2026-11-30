package egress

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseRule(t *testing.T) {
	good := map[string]Rule{
		"example.com":     {"example.com", 0},
		"Example.COM.":    {"example.com", 0},
		"*.example.com":   {"*.example.com", 0},
		"api.test:8080":   {"api.test", 8080},
		"a-b.c1.test:443": {"a-b.c1.test", 443},
	}
	for in, want := range good {
		got, err := ParseRule(in)
		if err != nil || got != want {
			t.Errorf("%q: got %+v %v", in, got, err)
		}
	}
	// "0", "a.123" and "*.3.4" end in an all-digit label, which no host name does; found by FuzzParseRule.
	for _, bad := range []string{"", "*", "1.2.3.4", "a..b", "-a.b", "a.b:0", "a.b:99999", "a.b:x", "a_b.c", "*.1.2.3.4",
		"0", "a.123", "*.4", "*.3.4", "[::1]:443"} {
		if _, err := ParseRule(bad); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestMatch(t *testing.T) {
	r := Rule{"*.example.com", 0}
	for h, want := range map[string]bool{"a.example.com": true, "a.b.example.com": true, "example.com": false, "badexample.com": false} {
		if r.Match(h, 443) != want {
			t.Errorf("%s: want %v", h, want)
		}
	}
	if r.Match("a.example.com", 8443) {
		t.Error("port 8443 matched a default-port rule")
	}
	p := Rule{"api.test", 8080}
	if !p.Match("api.test", 8080) || p.Match("api.test", 80) {
		t.Error("explicit port")
	}
	// Names that are no subdomain of example.com, though they end in ".example.com"; found by FuzzParseRule and
	// FuzzProxy. 1.2.3.4.example.com is a name, and stays one.
	for h, want := range map[string]bool{".example.com": false, "a..example.com": false, "a_b.example.com": false,
		"a b.example.com": false, "A.example.com": false, "1.2.3.4.example.com": true} {
		if r.Match(h, 443) != want {
			t.Errorf("%q: want %v", h, want)
		}
	}
	// A rule ParseRule now refuses must still not match an address.
	if (Rule{"*.4", 0}).Match("1.2.3.4", 443) {
		t.Error("*.4 matched 1.2.3.4")
	}
}

func TestMalformedHostRefusedBeforeLookup(t *testing.T) {
	h := newHarness(t, &Policy{Allow: []Rule{{"*.test", 0}}}, func(_ context.Context, host string) ([]netip.Addr, error) {
		t.Errorf("looked up %q", host)
		return nil, nil
	})
	for _, target := range []string{".test:443", "a..test:443", "a_b.test:443"} {
		code, c := connect(t, h, target)
		c.Close()
		if code != 403 || h.last(t).Reason != NotAllowed {
			t.Errorf("CONNECT %s: %d %+v", target, code, h.last(t))
		}
	}
	resp, err := h.client().Get("http://a_b.test/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 || h.last(t).Reason != NotAllowed {
		t.Errorf("GET http://a_b.test/: %d %+v", resp.StatusCode, h.last(t))
	}
}

func TestBadResponse(t *testing.T) {
	// The upstream answers status 000, which net/http reads as 0 and the proxy used to pass to WriteHeader, which
	// panics (found by FuzzProxy), or nothing at all. Either way it got the credential first, and the log says so.
	creds := []Cred{{Host: "app.test", Header: "Authorization", Value: "Bearer dbx_fake_test"}}
	for _, answer := range []string{"HTTP/1.1 000 Zero\r\nContent-Length: 0\r\n\r\n", ""} {
		up, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { up.Close() })
		got := make(chan string, 1)
		go func() {
			defer close(got)
			c, err := up.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			if r, err := http.ReadRequest(bufio.NewReader(c)); err == nil {
				got <- r.Header.Get("Authorization")
			}
			io.WriteString(c, answer)
		}()
		h := newHarness(t, &Policy{Allow: []Rule{{"app.test", 0}}, Static: map[string]string{"app.test": up.Addr().String()}, Creds: creds}, nil)
		resp, err := h.client().Get("http://app.test/")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if e := h.last(t); resp.StatusCode != 502 || e.Allowed || e.Reason != BadResponse || e.Injected != "Authorization" {
			t.Fatalf("answer %q: %d %+v", answer, resp.StatusCode, e)
		}
		if auth := <-got; auth != creds[0].Value {
			t.Errorf("answer %q: upstream got Authorization %q", answer, auth)
		}
	}
	// A request that never reached an upstream took no credential anywhere. A refusal at the dial is 403, as on CONNECT.
	h := newHarness(t, &Policy{Allow: []Rule{{"app.test", 0}}, Creds: creds}, func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
	})
	resp, err := h.client().Get("http://app.test/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if e := h.last(t); resp.StatusCode != 403 || e.Allowed || e.Reason != NonPublic || e.Injected != "" {
		t.Errorf("non-public answer: %d %+v", resp.StatusCode, e)
	}
}

func TestPublic(t *testing.T) {
	for s, want := range map[string]bool{
		"93.184.215.14": true, "2606:2800:21f:cb07:6820:80da:af6b:8b2c": true,
		"127.0.0.1": false, "10.1.2.3": false, "169.254.169.254": false, "100.100.1.1": false, "192.168.5.2": false,
		"::1": false, "fd00::1": false, "fe80::1": false, "::ffff:10.0.0.1": false, "::ffff:8.8.8.8": true, "64:ff9b::a00:1": false,
	} {
		if Public(netip.MustParseAddr(s)) != want {
			t.Errorf("%s: want %v", s, want)
		}
	}
}

type harness struct {
	proxyURL *url.URL
	p        *Proxy
	events   []Event
	mu       sync.Mutex
	dialed   []string
	route    map[string]string // dialed address -> the local listener that plays it
	sent     atomic.Int64      // bytes the proxy wrote to upstreams
}

func newHarness(t *testing.T, pol *Policy, resolve func(context.Context, string) ([]netip.Addr, error), opts ...func(*Proxy)) *harness {
	t.Helper()
	h := &harness{}
	p := &Proxy{
		Policy:  func() *Policy { return pol },
		Log:     func(e Event) { h.mu.Lock(); h.events = append(h.events, e); h.mu.Unlock() },
		Resolve: resolve,
	}
	real := new(net.Dialer).DialContext
	p.Dial = func(ctx context.Context, n, a string) (net.Conn, error) {
		h.mu.Lock()
		h.dialed = append(h.dialed, a)
		if to, ok := h.route[a]; ok {
			a = to
		}
		h.mu.Unlock()
		if ap, err := netip.ParseAddrPort(a); err != nil || !ap.Addr().IsLoopback() {
			return nil, fmt.Errorf("test dialer: %s is off this machine", a)
		}
		c, err := real(ctx, n, a)
		if err != nil {
			return nil, err
		}
		return counted{c, &h.sent}, nil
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
	h.p = p
	h.proxyURL, _ = url.Parse("http://" + l.Addr().String())
	return h
}

// counted counts what the proxy writes to an upstream, as the upstream gets it.
type counted struct {
	net.Conn
	n *atomic.Int64
}

func (c counted) Write(b []byte) (int, error) {
	c.n.Add(int64(len(b))) // count first: the upstream may answer, and a check run, before this goroutine passes the write
	n, err := c.Conn.Write(b)
	c.n.Add(int64(n - len(b)))
	return n, err
}
func (c counted) CloseWrite() error { return c.Conn.(*net.TCPConn).CloseWrite() }

func (h *harness) dials() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.dialed...)
}

// waitFor polls until ok, for what the proxy does after the sandbox's side of a connection has closed.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 200 && !ok(); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if !ok() {
		t.Fatalf("timed out waiting for %s", what)
	}
}

func (h *harness) logged(reason string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, e := range h.events {
		if e.Reason == reason {
			return true
		}
	}
	return false
}

func (h *harness) client() *http.Client {
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(h.proxyURL)}}
}

func (h *harness) last(t *testing.T) Event {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.events) == 0 {
		t.Fatal("no event")
	}
	return h.events[len(h.events)-1]
}

func TestHTTPAllowedWithCred(t *testing.T) {
	var gotAuth, gotProxyAuth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotProxyAuth = r.Header.Get("Authorization"), r.Header.Get("Proxy-Authorization")
		fmt.Fprint(w, "hello")
	}))
	defer up.Close()
	pol := &Policy{
		Allow:  []Rule{{"app.test", 0}},
		Static: map[string]string{"app.test": up.Listener.Addr().String()},
		Creds:  []Cred{{Host: "app.test", Header: "Authorization", Value: "Bearer s3"}},
	}
	h := newHarness(t, pol, nil)
	req, _ := http.NewRequest("GET", "http://app.test/x", nil)
	req.Header.Set("Authorization", "Bearer forged") // the sandbox can't choose the credential
	req.Header.Set("Proxy-Authorization", "x")
	resp, err := h.client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "hello" {
		t.Fatalf("got %d %q", resp.StatusCode, b)
	}
	if gotAuth != "Bearer s3" || gotProxyAuth != "" {
		t.Fatalf("upstream saw auth %q proxy-auth %q", gotAuth, gotProxyAuth)
	}
	if e := h.last(t); !e.Allowed || e.Injected != "Authorization" || e.Host != "app.test" || e.Port != 80 {
		t.Fatalf("event %+v", e)
	}
}

func TestHTTPDenied(t *testing.T) {
	h := newHarness(t, &Policy{Allow: []Rule{{"app.test", 0}}}, func(context.Context, string) ([]netip.Addr, error) {
		t.Error("resolver called for a name off the allowlist")
		return nil, nil
	})
	for _, u := range []string{"http://other.test/", "http://app.test:8080/", "http://sub.app.test/"} {
		resp, err := h.client().Get(u)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 403 || !strings.Contains(string(b), NotAllowed) {
			t.Errorf("%s: %d %s", u, resp.StatusCode, b)
		}
		if e := h.last(t); e.Allowed || e.Reason != NotAllowed {
			t.Errorf("%s: event %+v", u, e)
		}
	}
	if len(h.dialed) != 0 {
		t.Errorf("dialed %v", h.dialed)
	}
}

func connect(t *testing.T, h *harness, target string) (int, net.Conn) {
	t.Helper()
	c, err := net.Dial("tcp", h.proxyURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, c
}

// echoServer is a local upstream that sends back what it gets.
func echoServer(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	return l.Addr().String()
}

func TestConnect(t *testing.T) {
	pol := &Policy{Allow: []Rule{{"tls.test", 443}}, Static: map[string]string{"tls.test": echoServer(t)}}
	h := newHarness(t, pol, nil)
	code, c := connect(t, h, "tls.test:443")
	if code != 200 {
		t.Fatalf("connect %d", code)
	}
	fmt.Fprint(c, "ping")
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q %v", buf, err)
	}
	c.Close()
	code, c = connect(t, h, "evil.test:443")
	c.Close()
	if code != 403 || h.last(t).Reason != NotAllowed {
		t.Fatalf("denied connect %d %+v", code, h.last(t))
	}
}

func TestNonPublicRefused(t *testing.T) {
	answers := map[string][]netip.Addr{
		"private.test": {netip.MustParseAddr("10.0.0.5")},
		"mixed.test":   {netip.MustParseAddr("93.184.215.14"), netip.MustParseAddr("127.0.0.1")},
		"meta.test":    {netip.MustParseAddr("169.254.169.254")},
	}
	pol := &Policy{Allow: []Rule{{"*.test", 0}}}
	h := newHarness(t, pol, func(_ context.Context, host string) ([]netip.Addr, error) {
		if a, ok := answers[host]; ok {
			return a, nil
		}
		return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
	})
	for host, want := range map[string]string{"private.test": NonPublic, "mixed.test": NonPublic, "meta.test": NonPublic, "gone.test": NoSuchName} {
		code, c := connect(t, h, host+":443")
		c.Close()
		if code != 403 || h.last(t).Reason != want {
			t.Errorf("%s: %d %+v", host, code, h.last(t))
		}
	}
	if len(h.dialed) != 0 {
		t.Errorf("dialed %v", h.dialed)
	}
}

func TestPinnedDial(t *testing.T) {
	// The proxy dials the resolver's answer, never the name.
	pol := &Policy{Allow: []Rule{{"pub.test", 0}}}
	p := &Proxy{Policy: func() *Policy { return pol }, Resolve: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.88.99.1")}, nil
	}}
	var got string
	p.Dial = func(_ context.Context, _, a string) (net.Conn, error) { got = a; return nil, fmt.Errorf("no") }
	p.init()
	if _, err := p.dial(context.Background(), pol, "pub.test", 443); err == nil || reason(err) != DialFailed {
		t.Fatalf("err %v", err)
	}
	if got != "192.88.99.1:443" {
		t.Fatalf("dialed %q", got)
	}
}

func TestHTTPDialFailed(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l.Close() // nothing listens there now
	h := newHarness(t, &Policy{Allow: []Rule{{"app.test", 0}}, Static: map[string]string{"app.test": l.Addr().String()}}, nil)
	resp, err := h.client().Get("http://app.test/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 502 || h.last(t).Reason != DialFailed {
		t.Fatalf("%d %+v", resp.StatusCode, h.last(t))
	}
}

// fake is an upstream that takes every write and fills every read.
type fake struct{ net.Conn }

func (fake) Read(b []byte) (int, error)  { return len(b), nil }
func (fake) Write(b []byte) (int, error) { return len(b), nil }

// One budget serves every connection, and it is exact under any interleaving: reads and writes on eight connections
// at once get exactly MaxBytes through, and then nothing.
func TestMeterShared(t *testing.T) {
	const limit = 100_000
	budget := &Budget{Max: limit}
	var through atomic.Int64
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, b := budget.meter(fake{}), make([]byte, 1+i*97) // sizes that straddle the cap
			op := c.Write
			if i%2 == 0 {
				op = c.Read
			}
			for {
				n, err := op(b)
				through.Add(int64(n))
				if err != nil {
					if !errors.Is(err, errByteLimit) {
						t.Error(err)
					}
					return
				}
			}
		}()
	}
	wg.Wait()
	if n := through.Load(); n != limit {
		t.Fatalf("%d bytes through, cap %d", n, limit)
	}
	if n, err := budget.meter(fake{}).Read(make([]byte, 8)); n != 0 || !errors.Is(err, errByteLimit) {
		t.Fatalf("read after the cap: %d %v", n, err)
	}
}

func TestHTTPSAbsoluteRefused(t *testing.T) {
	h := newHarness(t, &Policy{Allow: []Rule{{"app.test", 0}}}, nil)
	c, err := net.Dial("tcp", h.proxyURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprint(c, "GET https://app.test/ HTTP/1.1\r\nHost: app.test\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 400 || h.last(t).Reason != HTTPSAbsolute {
		t.Fatalf("%d %+v", resp.StatusCode, h.last(t))
	}
}

// A rebinding name answers the check with public addresses and every later lookup with a private one. The proxy looks
// a name up once per connection and dials only the answers it checked, falling back through them without a second
// lookup, so the private answer can refuse a later connection but is never dialed.
func TestRebinding(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "hello") }))
	defer up.Close()
	var mu sync.Mutex
	lookups := map[string]int{}
	h := newHarness(t, &Policy{Allow: []Rule{{"*.rebind.test", 0}}}, func(_ context.Context, host string) ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		if lookups[host]++; lookups[host] > 1 {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("192.88.99.1"), netip.MustParseAddr("192.88.99.2")}, nil
	})
	// The first answer is off this machine, so its dial fails and the proxy moves on to the second.
	h.mu.Lock()
	h.route = map[string]string{"192.88.99.2:443": echoServer(t), "192.88.99.2:80": up.Listener.Addr().String()}
	h.mu.Unlock()

	code, c := connect(t, h, "tls.rebind.test:443")
	if code != 200 {
		t.Fatalf("first connect %d", code)
	}
	fmt.Fprint(c, "ping")
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ping" {
		t.Fatalf("echo %q %v", buf, err)
	}
	c.Close()
	code, c = connect(t, h, "tls.rebind.test:443")
	c.Close()
	if code != 403 || h.last(t).Reason != NonPublic {
		t.Fatalf("second connect %d %+v", code, h.last(t))
	}
	for i, want := range []int{200, 403} {
		resp, err := h.client().Get("http://web.rebind.test/")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want || want == 403 && h.last(t).Reason != NonPublic {
			t.Fatalf("GET %d: %d %+v", i+1, resp.StatusCode, h.last(t))
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if lookups["tls.rebind.test"] != 2 || lookups["web.rebind.test"] != 2 {
		t.Errorf("lookups %v, want one per connection", lookups)
	}
	want := []string{"192.88.99.1:443", "192.88.99.2:443", "192.88.99.1:80", "192.88.99.2:80"}
	if d := h.dials(); !slices.Equal(d, want) {
		t.Errorf("dialed %v, want %v", d, want)
	}
}

// The proxy hands a redirect back as it came. The browser's request to where it points meets the allowlist like any
// other, so an off-list target is refused before any lookup. Over HTTPS the redirect is inside the tunnel and the
// follow-up is a CONNECT, refused the same way (TestConnect).
func TestRedirect(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Redirect(w, r, "http://evil.test/steal", http.StatusFound)
	}))
	defer up.Close()
	pol := &Policy{Allow: []Rule{{"app.test", 0}}, Static: map[string]string{"app.test": up.Listener.Addr().String()}}
	h := newHarness(t, pol, func(context.Context, string) ([]netip.Addr, error) {
		t.Error("resolver called for a name off the allowlist")
		return nil, nil
	})
	c := h.client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Get("http://app.test/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 302 || resp.Header.Get("Location") != "http://evil.test/steal" || hits.Load() != 1 {
		t.Fatalf("got %d %q, upstream hit %d times", resp.StatusCode, resp.Header.Get("Location"), hits.Load())
	}
	resp, err = h.client().Get("http://app.test/") // a client that follows, as the browser does
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if e := h.last(t); resp.StatusCode != 403 || resp.Request.URL.Host != "evil.test" || e.Host != "evil.test" || e.Reason != NotAllowed {
		t.Fatalf("follow-up %d %s %+v", resp.StatusCode, resp.Request.URL, e)
	}
	if d := h.dials(); len(d) != 2 || hits.Load() != 2 {
		t.Fatalf("dialed %v, upstream hit %d times", d, hits.Load())
	}
}

func TestConnLimit(t *testing.T) {
	echo := echoServer(t)
	pol := &Policy{Allow: []Rule{{"tls.test", 443}, {"app.test", 0}}, Static: map[string]string{"tls.test": echo, "app.test": echo}}
	h := newHarness(t, pol, nil, func(p *Proxy) { p.MaxConns = 2 })
	var open []net.Conn
	defer func() {
		for _, c := range open {
			c.Close()
		}
	}()
	for range 2 {
		code, c := connect(t, h, "tls.test:443")
		open = append(open, c)
		if code != 200 {
			t.Fatalf("connect %d", code)
		}
	}
	code, c := connect(t, h, "tls.test:443")
	c.Close()
	if code != 429 || h.last(t).Reason != ConnLimit {
		t.Fatalf("third tunnel %d %+v", code, h.last(t))
	}
	resp, err := h.client().Get("http://app.test/") // plain HTTP counts against the same cap
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 429 || h.last(t).Reason != ConnLimit {
		t.Fatalf("GET at the cap %d %+v", resp.StatusCode, h.last(t))
	}
	code, c = connect(t, h, "evil.example:443") // the allowlist still comes first
	c.Close()
	if code != 403 || h.last(t).Reason != NotAllowed {
		t.Fatalf("off-list at the cap %d %+v", code, h.last(t))
	}
	open[0].Close()
	waitFor(t, "the closed tunnel's slot", func() bool { return h.p.conns.Load() < 2 })
	code, c = connect(t, h, "tls.test:443")
	c.Close()
	if code != 200 {
		t.Fatalf("connect after a slot freed %d", code)
	}
	if d := h.dials(); len(d) != 3 {
		t.Errorf("dialed %v: a refused request must dial nothing", d)
	}
}

// The byte cap holds in both directions, through tunnels and plain HTTP: what the upstreams get plus what the sandbox
// gets never passes the cap, a live connection is cut where it would, and once the budget is spent new requests are
// refused before any dial.
func TestByteLimit(t *testing.T) {
	const limit = 1024
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Write(make([]byte, 4*limit))
	}))
	defer up.Close()
	body := strings.Repeat("x", 4*limit)
	tunnel := func(t *testing.T, h *harness, req string) int64 {
		code, c := connect(t, h, "app.test:443")
		defer c.Close()
		if code != 200 {
			t.Fatalf("connect %d", code)
		}
		c.SetDeadline(time.Now().Add(time.Second))
		io.WriteString(c, req)
		n, err := io.Copy(io.Discard, c) // until the proxy cuts the tunnel
		if err != nil {
			t.Errorf("the sandbox never saw the cut tunnel end: %v", err)
		}
		return n
	}
	// Each case returns how many upstream bytes reached the sandbox.
	for name, use := range map[string]func(*testing.T, *harness) int64{
		"connect download": func(t *testing.T, h *harness) int64 { return tunnel(t, h, "GET / HTTP/1.1\r\nHost: app.test\r\n\r\n") },
		"connect upload": func(t *testing.T, h *harness) int64 {
			return tunnel(t, h, fmt.Sprintf("POST / HTTP/1.1\r\nHost: app.test\r\nContent-Length: %d\r\n\r\n%s", len(body), body))
		},
		"http download": func(t *testing.T, h *harness) int64 {
			resp, err := h.client().Get("http://app.test/")
			if err != nil {
				return 0
			}
			defer resp.Body.Close()
			n, err := io.Copy(io.Discard, resp.Body)
			if err == nil {
				t.Errorf("a body the cap cut short read as complete: %d, %d bytes", resp.StatusCode, n)
			}
			return n
		},
		"http upload": func(t *testing.T, h *harness) int64 {
			resp, err := h.client().Post("http://app.test/", "text/plain", strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			// The cap cut the request on its way out, so the upstream may have the credential, and the event says so.
			if e := h.last(t); resp.StatusCode != 403 || e.Reason != ByteLimit || e.Injected != "Authorization" {
				t.Errorf("upload %d %+v", resp.StatusCode, e)
			}
			return 0 // the 403 is the proxy's own page
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, &Policy{Allow: []Rule{{"app.test", 0}}, Static: map[string]string{"app.test": up.Listener.Addr().String()},
				Creds: []Cred{{Host: "app.test", Header: "Authorization", Value: "Bearer dbx_fake_test"}}, Budget: &Budget{Max: limit}}, nil)
			got := use(t, h)
			waitFor(t, "a byte_limit event", func() bool { return h.logged(ByteLimit) })
			if sent := h.sent.Load(); sent+got > limit || got == 0 && sent == 0 {
				t.Errorf("upstreams got %d bytes and the sandbox %d, cap %d", sent, got, limit)
			}
			dialed := len(h.dials())
			code, c := connect(t, h, "app.test:443")
			c.Close()
			resp, err := h.client().Get("http://app.test/")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if code != 403 || resp.StatusCode != 403 || h.last(t).Reason != ByteLimit || len(h.dials()) != dialed {
				t.Errorf("after the cap: connect %d, GET %d, %+v, dialed %v", code, resp.StatusCode, h.last(t), h.dials())
			}
		})
	}
}

// An empty tunnel and a refused lookup carry no payload, but each still costs connCost and its name. So a loop of
// either ends at the byte cap: a sandbox can't open connections to an allowed host without end, or send data out in
// the names it looks up under a wildcard rule.
func TestConnCost(t *testing.T) {
	const limit = 2100 // four tunnels to tls.test, but three lookups of the longer names: the name is charged too
	for name, target := range map[string]func(int) string{
		"empty tunnels":    func(int) string { return "tls.test:443" },
		"nxdomain lookups": func(i int) string { return fmt.Sprintf("%040x.exfil.test:443", i) },
	} {
		t.Run(name, func(t *testing.T) {
			var lookups atomic.Int64
			pol := &Policy{Allow: []Rule{{"tls.test", 443}, {"*.exfil.test", 0}}, Static: map[string]string{"tls.test": echoServer(t)},
				Budget: &Budget{Max: limit}}
			h := newHarness(t, pol, func(context.Context, string) ([]netip.Addr, error) {
				lookups.Add(1)
				return nil, &net.DNSError{Err: "no such host", IsNotFound: true}
			})
			for i := range 1000 {
				code, c := connect(t, h, target(i))
				c.Close()
				if code == 403 && h.last(t).Reason == ByteLimit {
					host, _, _ := net.SplitHostPort(target(i))
					if n, want := int64(len(h.dials()))+lookups.Load(), limit/(connCost+int64(len(host))); n != want {
						t.Errorf("%d dials and lookups before the cap, want %d", n, want)
					}
					return
				}
			}
			t.Fatal("1000 connections and the cap refused none")
		})
	}
}

// The proxy passes encodings through as they come. Go's transport would otherwise ask for gzip on a sandbox's behalf
// and unzip the answer, so the sandbox would get many times what the budget counted, and deskboxd would do the work.
func TestEncodingPassesThrough(t *testing.T) {
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	zw.Write(make([]byte, 1<<20)) // about 1 KiB zipped
	zw.Close()
	asked := make(chan string, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- r.Header.Get("Accept-Encoding")
		w.Header().Set("Content-Encoding", "gzip") // whatever was asked for, as some servers do
		w.Write(zipped.Bytes())
	}))
	defer up.Close()
	const limit = 64 << 10
	h := newHarness(t, &Policy{Allow: []Rule{{"app.test", 0}}, Static: map[string]string{"app.test": up.Listener.Addr().String()},
		Budget: &Budget{Max: limit}}, nil)
	// A client that neither asks for gzip nor unzips, like curl without --compressed, then one that asks.
	c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(h.proxyURL), DisableCompression: true}}
	for _, ae := range []string{"", "gzip, br"} {
		req, _ := http.NewRequest("GET", "http://app.test/", nil)
		if ae != "" {
			req.Header.Set("Accept-Encoding", ae)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 { // the upstream never answered, so it never said what it was asked
			t.Fatalf("GET %d", resp.StatusCode)
		}
		n, err := io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if got := <-asked; err != nil || n > limit || resp.Header.Get("Content-Encoding") != "gzip" || got != ae {
			t.Errorf("sent Accept-Encoding %q, upstream got %q; the sandbox got %d bytes (cap %d), Content-Encoding %q, %v",
				ae, got, n, limit, resp.Header.Get("Content-Encoding"), err)
		}
	}
}

// A sandbox's half-close reaches the upstream through a tunnel, metered or not: the echo upstream ends the connection
// only once it reads EOF, so without the half-close the sandbox waits for an end that never comes.
func TestTunnelHalfClose(t *testing.T) {
	echo := echoServer(t)
	for _, budget := range []*Budget{nil, {Max: 1 << 20}} {
		h := newHarness(t, &Policy{Allow: []Rule{{"tls.test", 443}}, Static: map[string]string{"tls.test": echo}, Budget: budget}, nil)
		code, c := connect(t, h, "tls.test:443")
		if code != 200 {
			t.Fatalf("connect %d", code)
		}
		c.SetDeadline(time.Now().Add(time.Second))
		io.WriteString(c, "ping")
		c.(*net.TCPConn).CloseWrite()
		got, err := io.ReadAll(c)
		c.Close()
		if err != nil || string(got) != "ping" {
			t.Errorf("metered %v: read %q, %v: the half-close never reached the upstream", budget != nil, got, err)
		}
	}
}

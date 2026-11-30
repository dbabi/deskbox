package egress

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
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
	// A request that never reached an upstream took no credential anywhere.
	h := newHarness(t, &Policy{Allow: []Rule{{"app.test", 0}}, Creds: creds}, func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.0.0.5")}, nil
	})
	resp, err := h.client().Get("http://app.test/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if e := h.last(t); resp.StatusCode != 502 || e.Allowed || e.Reason != NonPublic || e.Injected != "" {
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
	events   []Event
	mu       sync.Mutex
	dialed   []string
}

func newHarness(t *testing.T, pol *Policy, resolve func(context.Context, string) ([]netip.Addr, error)) *harness {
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
		h.mu.Unlock()
		return real(ctx, n, a)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go p.Serve(l)
	t.Cleanup(func() { p.Close() })
	h.proxyURL, _ = url.Parse("http://" + l.Addr().String())
	return h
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

func TestConnect(t *testing.T) {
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
	pol := &Policy{Allow: []Rule{{"tls.test", 443}}, Static: map[string]string{"tls.test": echo.Addr().String()}}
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

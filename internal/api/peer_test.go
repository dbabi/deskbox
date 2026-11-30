package api

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// logs records log lines from server goroutines.
type logs struct {
	mu sync.Mutex
	l  []string
}

func (g *logs) logf(format string, a ...any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.l = append(g.l, fmt.Sprintf(format, a...))
}

func (g *logs) take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	l := g.l
	g.l = nil
	return l
}

func TestAllows(t *testing.T) {
	staff := Allow{UIDs: []uint32{0, 1000}, GIDs: []uint32{2000}}
	for _, c := range []struct {
		name string
		a    Allow
		p    Peer
		want bool
	}{
		{"no one by default, not even root", Allow{}, Peer{UID: 0, GID: 0, Groups: []uint32{0}}, false},
		{"listed uid", staff, Peer{UID: 1000, GID: 1000}, true},
		{"listed root", staff, Peer{UID: 0, GID: 0}, true},
		{"effective group", staff, Peer{UID: 1001, GID: 2000}, true},
		{"supplementary group", staff, Peer{UID: 1001, GID: 1001, Groups: []uint32{27, 2000}}, true},
		{"anyone else", staff, Peer{UID: 1001, GID: 1001, Groups: []uint32{27, 100}}, false},
		{"a uid entry is no gid", Allow{UIDs: []uint32{1000}}, Peer{UID: 1001, GID: 1000, Groups: []uint32{1000}}, false},
		{"a gid entry is no uid", Allow{GIDs: []uint32{2000}}, Peer{UID: 2000, GID: 1001}, false},
	} {
		if got := c.a.Allows(c.p); got != c.want {
			t.Errorf("%s: %+v allows %+v: %v", c.name, c.a, c.p, got)
		}
	}
}

func TestPeerAuth(t *testing.T) {
	var g logs
	served := 0
	h := peerAuth(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { served++ }), Allow{UIDs: []uint32{1000}},
		g.logf)
	as := func(pc peerConn) context.Context { return context.WithValue(context.Background(), peerKey{}, pc) }
	do := func(ctx context.Context, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", path, nil))
		return w
	}
	if w := do(as(peerConn{p: Peer{UID: 1000, GID: 1000}}), "/v1/sessions"); w.Code != 200 || served != 1 {
		t.Fatalf("allowed caller: %d, served %d", w.Code, served)
	}
	if l := g.take(); len(l) != 0 {
		t.Errorf("allowed caller logged %q", l)
	}
	for name, ctx := range map[string]context.Context{
		"another uid":             as(peerConn{p: Peer{PID: 42, UID: 1001, GID: 1001}}),
		"kernel named no one":     as(peerConn{err: errors.New("not a Unix socket")}),
		"served without the hook": context.Background(),
	} {
		w := do(ctx, "/v1/sessions")
		if w.Code != http.StatusForbidden || served != 1 || w.Header().Get("Connection") != "close" ||
			!strings.Contains(w.Body.String(), `"error":"forbidden: `) {
			t.Errorf("%s: %d, served %d, %v %s", name, w.Code, served, w.Header(), w.Body)
		}
		if l := g.take(); len(l) != 1 || !strings.Contains(l[0], `POST "/v1/sessions"`) {
			t.Errorf("%s: logged %q", name, l)
		}
	}
	do(as(peerConn{p: Peer{PID: 42, UID: 1001, GID: 1001, Groups: []uint32{27}}}), "/x")
	if l := g.take(); len(l) != 1 || !strings.Contains(l[0], "uid=1001 gid=1001 groups=[27] pid=42") {
		t.Errorf("refusal log %q", l)
	}
	// A caller the kernel did not name must not read as uid 0 in the log.
	do(as(peerConn{err: errors.New("not a Unix socket")}), "/x")
	if l := g.take(); len(l) != 1 || strings.Contains(l[0], "uid=") || !strings.Contains(l[0], "not a Unix socket") {
		t.Errorf("unnamed caller log %q", l)
	}
	// The path is the caller's: a newline in it must not start a log line of its own.
	do(context.Background(), "/a%0Aapi:%20allowed%20uid=0")
	if l := g.take(); len(l) != 1 || strings.Contains(l[0], "\n") {
		t.Errorf("forged log line %q", l)
	}
}

// PeerServer on a TCP listener refuses every caller: the kernel names no one there, and an allowlist of our own
// uid and group must not change that.
func TestPeerServerRefusesTCP(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var g logs
	srv := PeerServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}),
		Allow{UIDs: []uint32{uint32(os.Geteuid())}, GIDs: []uint32{uint32(os.Getegid())}}, g.logf)
	go srv.Serve(l)
	defer srv.Close()
	// OPTIONS * is the one request net/http answers on its own unless told not to.
	for _, req := range []string{`GET /healthz`, `OPTIONS *`} {
		c, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(c, "%s HTTP/1.1\r\nHost: deskbox\r\n\r\n", req)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		c.Close()
		if err != nil {
			t.Fatalf("%s: %v", req, err)
		}
		resp.Body.Close()
		if lines := g.take(); resp.StatusCode != http.StatusForbidden || !resp.Close || len(lines) != 1 ||
			!strings.Contains(lines[0], "did not name") {
			t.Errorf("TCP caller, %s: %d, close %v, logged %q", req, resp.StatusCode, resp.Close, lines)
		}
	}
}

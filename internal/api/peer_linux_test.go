package api

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deskbox/internal/fakert"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "deskbox-peer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// myGroups is this process's supplementary groups, sorted.
func myGroups(t *testing.T) []uint32 {
	t.Helper()
	gs, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	var out []uint32
	for _, g := range gs {
		out = append(out, uint32(g))
	}
	slices.Sort(out)
	return out
}

func TestPeerCred(t *testing.T) {
	path := filepath.Join(shortDir(t), "s.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := peerCred(s)
	if err != nil {
		t.Fatal(err)
	}
	if p.UID != uint32(os.Geteuid()) || p.GID != uint32(os.Getegid()) || p.PID != int32(os.Getpid()) {
		t.Errorf("peer %+v; this process is uid %d gid %d pid %d", p, os.Geteuid(), os.Getegid(), os.Getpid())
	}
	got := slices.Clone(p.Groups)
	slices.Sort(got)
	if want := myGroups(t); !slices.Equal(got, want) {
		t.Errorf("SO_PEERGROUPS %v, getgroups %v", got, want)
	}

	tl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer tl.Close()
	tc, err := net.Dial("tcp", tl.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	ts, err := tl.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer ts.Close()
	if _, err := peerCred(ts); err == nil {
		t.Error("peer credentials from a TCP connection")
	}
}

// The real API behind PeerServer on a Unix socket: the kernel names this process, so an allowlist with its uid or
// one of its groups lets it create a session, and one without them gets 403 and no session.
func TestPeerServerSocket(t *testing.T) {
	dir := shortDir(t)
	m, err := session.New(session.Config{Runtime: fakert.New(), Rootfs: "/r", GuestBin: "/g", StateDir: dir,
		MaxSessions: 2, ReadyWait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	h := (&Server{M: m, S: standin.New(m.Whose)}).Handler()
	uid, gid, groups := uint32(os.Geteuid()), uint32(os.Getegid()), myGroups(t)
	// A gid this process is not in, effective or supplementary.
	other := uint32(4242)
	for other == gid || slices.Contains(groups, other) {
		other++
	}
	type socketCase struct {
		name string
		a    Allow
		ok   bool
	}
	cases := []socketCase{
		{"own uid", Allow{UIDs: []uint32{uid}}, true},
		{"own effective group", Allow{GIDs: []uint32{gid}}, true},
		{"someone else", Allow{UIDs: []uint32{uid + 1}, GIDs: []uint32{other}}, false},
		{"no one", Allow{}, false},
	}
	if i := slices.IndexFunc(groups, func(g uint32) bool { return g != gid }); i >= 0 {
		cases = append(cases, socketCase{"own supplementary group", Allow{GIDs: []uint32{groups[i]}}, true})
	} else {
		t.Log("this process has no supplementary group but its own: SO_PEERGROUPS admission not exercised")
	}
	for i, c := range cases {
		path := filepath.Join(dir, fmt.Sprintf("api%d.sock", i))
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		var g logs
		srv := PeerServer(h, c.a, g.logf)
		go srv.Serve(l)
		hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "unix", path)
			},
		}}
		resp, err := hc.Post("http://deskbox/v1/sessions", "application/json", bytes.NewBufferString(`{}`))
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var body bytes.Buffer
		body.ReadFrom(resp.Body)
		resp.Body.Close()
		lines := g.take()
		if c.ok {
			if resp.StatusCode != http.StatusCreated || len(lines) != 0 {
				t.Errorf("%s: %d %s, logged %q", c.name, resp.StatusCode, &body, lines)
			}
			for _, id := range m.List() {
				m.Delete(id)
			}
		} else {
			mine := fmt.Sprintf("uid=%d gid=%d", uid, gid)
			if resp.StatusCode != http.StatusForbidden || len(lines) != 1 || !strings.Contains(lines[0], mine) {
				t.Errorf("%s: %d %s, logged %q", c.name, resp.StatusCode, &body, lines)
			}
			if ids := m.List(); len(ids) != 0 {
				t.Errorf("%s: a refused caller made sessions %v", c.name, ids)
			}
		}
		hc.CloseIdleConnections()
		srv.Close()
	}
}

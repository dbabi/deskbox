package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"deskbox/internal/api"
)

func TestLoopback(t *testing.T) {
	for a, ok := range map[string]bool{"127.0.0.1:1": true, "[::1]:1": true, "0.0.0.0:1": false, ":1": false,
		"192.168.1.2:1": false, "localhost:1": false, "[::]:1": false} {
		if (loopback(a) == nil) != ok {
			t.Errorf("%s: want ok=%v", a, ok)
		}
	}
}

func TestIDs(t *testing.T) {
	var s ids
	for _, v := range []string{"0", "1000", "4294967294"} {
		if err := s.Set(v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	// 65534 is the id the kernel gives callers it can't map; 4294967295 is (uid_t)-1.
	for _, v := range []string{"", "-1", "x", "1e3", " 1", "+1", "65534", "4294967295", "4294967296"} {
		if err := s.Set(v); err == nil {
			t.Errorf("%q: want error", v)
		}
	}
	if got := s.String(); got != "0,1000,4294967294" {
		t.Errorf("String() = %q", got)
	}
}

func TestCheckAPI(t *testing.T) {
	const sock = "/run/deskbox/api.sock"
	root, group := ids{0}, ids{1001}
	for _, c := range []struct {
		listen, socket string
		uids, gids     ids
		err            string // part of the error; "" for none, which off Linux a socket can't have
	}{
		{"127.0.0.1:18170", "", nil, nil, ""}, // the default: loopback, no auth, as before
		{"", "", nil, nil, "no API"},
		{"0.0.0.0:18170", "", nil, nil, "loopback IPs only"},
		{"0.0.0.0:18170", sock, root, nil, "loopback IPs only"},  // a socket doesn't widen TCP
		{"127.0.0.1:18170", "", root, nil, "need --socket"},      // an allowlist protects nothing on TCP
		{"", sock, nil, nil, "needs --allow-uid or --allow-gid"}, // a socket no one may use
		{"", sock, root, ids{1001, 1002}, "takes one group"},     // the socket has one group
		{"", sock, root, nil, ""},
		{"", sock, nil, group, ""},
		{"127.0.0.1:18170", sock, root, group, ""},
	} {
		want := c.err
		if want == "" && c.socket != "" && !api.PeerCreds {
			want = "needs Linux"
		}
		err := checkAPI(c.listen, c.socket, c.uids, c.gids)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%+v: %v, want %q", c, err, want)
		}
	}
}

func TestListenSocket(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "deskbox-sock-") // short: macOS caps a socket path at 104 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	run := filepath.Join(dir, "run")
	path := filepath.Join(run, "api.sock")
	if _, err := listenSocket(filepath.Join(dir, "a", "b", "api.sock"), -1); err == nil {
		t.Error("made a dir two levels deep")
	}

	l, err := listenSocket(path, os.Getgid())
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm() != 0o660 {
		t.Fatalf("socket %v %v", fi.Mode(), err)
	}
	if g := fi.Sys().(*syscall.Stat_t).Gid; int(g) != os.Getgid() {
		t.Errorf("socket group %d, want %d", g, os.Getgid())
	}
	if _, err := listenSocket(path, -1); err == nil {
		t.Fatal("took over a live socket")
	}

	// A socket a dead deskboxd left behind is replaced.
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if l, err = listenSocket(path, -1); err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	l.Close()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket left after Close: %v", err)
	}

	// Anything else at the path is never removed.
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := listenSocket(path, -1); err == nil {
		t.Error("replaced a regular file")
	}
	if b, _ := os.ReadFile(path); string(b) != "keep" {
		t.Errorf("regular file now %q", b)
	}
	os.Remove(path)
	if err := os.Symlink(filepath.Join(dir, "target"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := listenSocket(path, -1); err == nil {
		t.Error("replaced a symlink")
	}
	os.Remove(path)

	// A dir someone else could write to: refused.
	if err := os.Chmod(run, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := listenSocket(path, -1); err == nil {
		t.Error("made a socket in a dir others can write")
	}
}

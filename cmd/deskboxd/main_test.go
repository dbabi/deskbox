package main

import (
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"deskbox/internal/api"
	"deskbox/internal/egress"
)

func TestLoopback(t *testing.T) {
	for a, ok := range map[string]bool{"127.0.0.1:1": true, "[::1]:1": true, "0.0.0.0:1": false, ":1": false,
		"192.168.1.2:1": false, "localhost:1": false, "[::]:1": false} {
		if (loopback(a) == nil) != ok {
			t.Errorf("%s: want ok=%v", a, ok)
		}
	}
}

// Only gVisor measured refill contention, so only it waits by default.
func TestDefaultRefillDelay(t *testing.T) {
	for rt, want := range map[string]time.Duration{"runsc": 2 * time.Second, "runc": 0, "crun": 0, "firecracker": 0} {
		if got := defaultRefillDelay(rt); got != want {
			t.Errorf("%s: %v, want %v", rt, got, want)
		}
	}
}

// The deskbox VM has 5927 MiB: three sessions and a pool of one fit at 1 GiB each, four and one do not.
func TestVMBudget(t *testing.T) {
	for _, c := range []struct {
		sessions, pool int
		mem            int64
		ok             bool
	}{{3, 1, 1024, true}, {4, 1, 1024, false}, {4, 1, 768, true}, {1, 0, 1536, true}, {1, 0, 1537, false},
		// --max 0 is 8 sessions to the session manager; a pool of -1 would take one VM off the sum.
		{0, 1, 1024, false}, {-1, 1, 1024, false}, {3, -1, 1024, false},
		// The runtime refuses a microVM under 128 MiB at every boot.
		{1, 0, 128, true}, {1, 0, 127, false}, {1, 0, 0, false}} {
		if err := vmBudget(c.sessions, c.pool, c.mem, 5927); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
	if total, err := memTotalMiB(); err == nil && total <= 0 {
		t.Errorf("MemTotal %d MiB", total)
	}
}

func TestCPUCap(t *testing.T) {
	for cpus, ok := range map[float64]bool{0: true, 1.5: true, 4: true, 4.01: false, 64: false} {
		if err := cpuCap(cpus, 4); (err == nil) != ok {
			t.Errorf("--cpus %v on 4 CPUs: %v, want ok=%v", cpus, err, ok)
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
		{"", sock, ids{1000}, nil, "needs --allow-gid"},          // uid 1000 can't open a root:root 0660 socket
		{"", sock, ids{0, 1000}, nil, "needs --allow-gid"},
		{"", sock, root, nil, ""},
		{"", sock, nil, group, ""},
		{"", sock, ids{0, 1000}, group, ""},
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
	old := syscall.Umask(0o022) // the dir listenSocket makes is 0711 under the usual umask
	t.Cleanup(func() { syscall.Umask(old) })
	// Short (macOS caps a socket path at 104 bytes), with no symlink on the way (macOS's /tmp is one), and passable
	// like /run.
	tmp, err := os.MkdirTemp("/tmp", "deskbox-sock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(tmp) })
	dir, err := filepath.EvalSymlinks(tmp)
	if err == nil {
		err = os.Chmod(dir, 0o711)
	}
	if err != nil {
		t.Fatal(err)
	}
	gid := os.Getgid()
	run := filepath.Join(dir, "run")
	path := filepath.Join(run, "api.sock")
	if _, err := listenSocket(filepath.Join(dir, "a", "b", "api.sock"), -1); err == nil {
		t.Error("made a dir two levels deep")
	}

	l, err := listenSocket(path, gid)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode().Type() != os.ModeSocket || fi.Mode().Perm() != 0o660 {
		t.Fatalf("socket %v %v", fi.Mode(), err)
	}
	if g := fi.Sys().(*syscall.Stat_t).Gid; int(g) != gid {
		t.Errorf("socket group %d, want %d", g, gid)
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

	// Who else can change the dirs on the way to the socket, and whether its group gets through them.
	if err := os.Lchown(run, -1, gid); err != nil { // macOS gives a new dir its parent's group
		t.Fatal(err)
	}
	for _, c := range []struct {
		dir  string
		mode os.FileMode
		gid  int
		ok   bool
	}{
		{run, 0o777, gid, false},                 // others could swap the socket for a symlink
		{run, 0o777 | os.ModeSticky, gid, false}, // in the socket's own dir, sticky is not enough
		{dir, 0o777, gid, false},                 // others could move the socket's dir away and put theirs there
		{dir, 0o777 | os.ModeSticky, gid, true},  // like /tmp: others can't move ours
		{run, 0o700, gid, false},                 // the group can't get to the socket (runc makes /run/deskbox so)
		{dir, 0o700, gid, false},                 // nor through a dir above it
		{run, 0o700, -1, true},                   // no group: only root and deskboxd's user, who get through anyway
		{run, 0o710, gid, true},                  // the dir's own group is the socket's
	} {
		if err := os.Chmod(c.dir, c.mode); err != nil {
			t.Fatal(err)
		}
		l, err := listenSocket(path, c.gid)
		if (err == nil) != c.ok {
			t.Errorf("%s %v, gid %d: %v, want ok=%v", c.dir, c.mode, c.gid, err, c.ok)
		}
		if err == nil {
			l.Close()
		}
		if err := os.Chmod(c.dir, 0o711); err != nil {
			t.Fatal(err)
		}
	}
	// A relative path is checked all the way up, not only to the working dir.
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	t.Chdir(run)
	if l, err := listenSocket("api.sock", gid); err == nil {
		l.Close()
		t.Error("relative path: made a socket below a dir others can write")
	}
	if err := os.Chmod(dir, 0o711); err != nil {
		t.Fatal(err)
	}

	// No symlink anywhere on the way: one in a dir others can write could point elsewhere by the time of bind.
	link := filepath.Join(dir, "link")
	if err := os.Symlink(run, link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(link, "api.sock"), filepath.Join(link, "sub", "api.sock")} {
		if l, err := listenSocket(p, gid); err == nil {
			l.Close()
			t.Errorf("%s: made a socket through a symlink", p)
		}
	}
}

func TestStandinMap(t *testing.T) {
	m := standinMap("127.0.0.1:18171", "127.0.0.1:18172")
	for k, want := range map[string]string{"app.deskbox.test": "127.0.0.1:18171", "app.deskbox.test:443": "127.0.0.1:18172",
		"other.deskbox.test": "127.0.0.1:18171", "other.deskbox.test:443": "127.0.0.1:18172"} {
		if m[k] != want {
			t.Errorf("%s -> %q, want %q", k, m[k], want)
		}
	}
	if len(m) != 4 {
		t.Errorf("map %v", m)
	}
}

func TestStandinTLS(t *testing.T) {
	ca, err := egress.NewCA("deskbox stand-in")
	if err != nil {
		t.Fatal(err)
	}
	l, err := tls.Listen("tcp", "127.0.0.1:0", standinTLS(ca, standinHosts))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { c.(*tls.Conn).Handshake(); c.Close() }()
		}
	}()
	shake := func(name string) error {
		c, err := tls.Dial("tcp", l.Addr().String(), &tls.Config{ServerName: name, RootCAs: roots(ca.Cert)})
		if err != nil {
			return err
		}
		return c.Close()
	}
	for _, name := range []string{"app.deskbox.test", "other.deskbox.test", "APP.deskbox.test"} {
		if err := shake(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A name the sandbox picks gets no certificate minted for it.
	if err := shake("evil.test"); err == nil {
		t.Error("stand-in served a certificate for evil.test")
	}
}

// Only Firecracker takes snapshots, and they go to disk, not the state dir's tmpfs.
func TestSnapshotDir(t *testing.T) {
	if d, err := snapshotDir("firecracker", true); err != nil || d != fcSnapshotDir {
		t.Errorf("firecracker: %q %v", d, err)
	}
	if d, err := snapshotDir("runc", false); err != nil || d != "" {
		t.Errorf("no --snapshot: %q %v", d, err)
	}
	for _, rt := range []string{"runc", "crun", "runsc"} {
		if _, err := snapshotDir(rt, true); err == nil {
			t.Errorf("--snapshot accepted with %s", rt)
		}
	}
}

package firecracker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"deskbox/internal/proto"
)

type apiCall struct {
	Method, Path string
	Body         map[string]any
}

// apiServer plays a VMM's API: it answers 204, or for the path fail 400 with a fault message, as Firecracker does. A
// snapshot create writes the two files where it was told to, as the VMM's uid would.
type apiServer struct {
	fail  string
	mu    sync.Mutex
	calls []apiCall
}

func (a *apiServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	a.mu.Lock()
	a.calls = append(a.calls, apiCall{r.Method, r.URL.Path, body})
	a.mu.Unlock()
	if r.URL.Path == a.fail {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"fault_message":"no can do"}`))
		return
	}
	if r.URL.Path == "/snapshot/create" {
		os.WriteFile(body["snapshot_path"].(string), []byte("state"), 0o600)
		os.WriteFile(body["mem_file_path"].(string), []byte("memory"), 0o600)
	}
	w.WriteHeader(http.StatusNoContent)
}

// Calls are the requests so far.
func (a *apiServer) Calls() []apiCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func (a *apiServer) serve(t *testing.T, l net.Listener) {
	srv := &http.Server{Handler: a}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
}

// fakeAPI serves an apiServer on sock/api.sock and returns its Calls.
func fakeAPI(t *testing.T, sock, fail string) func() []apiCall {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(sock, apiName))
	if err != nil {
		t.Fatal(err)
	}
	a := &apiServer{fail: fail}
	a.serve(t, l)
	return a.Calls
}

// shortDir is a temp dir with a path short enough for a Unix socket in it.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "deskbox-fc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// A snapshot pauses the VM, writes it in full without an fsync, and becomes deskboxd's, readable by /dev/kvm's group
// only. A newer one replaces it, and the older one's files go once no restore is loading from them; a failed one
// leaves the one before. A retake after a newer deskboxd emptied SnapshotDir makes this run's dir again.
func TestSnapshot(t *testing.T) {
	gid := os.Getgid()
	if gid == 0 {
		t.Skip("a test /dev/kvm needs a group other than root's")
	}
	kvm := filepath.Join(t.TempDir(), "kvm")
	os.WriteFile(kvm, nil, 0o660)
	os.Chmod(kvm, 0o660)
	old := kvmDevice
	kvmDevice = kvm
	t.Cleanup(func() { kvmDevice = old })
	umask(t, 0o077)
	snaps := filepath.Join(t.TempDir(), "snapshot")
	r := &Runtime{cfg: Config{SnapshotDir: snaps}, snaps: filepath.Join(snaps, "run-1"), vms: map[string]*vm{}}
	calls := map[string]func() []apiCall{}
	for _, id := range []string{"dbx-1", "dbx-2", "dbx-3", "dbx-4"} {
		sock := shortDir(t)
		r.vms[id] = &vm{sock: sock, uid: uint32(os.Getuid())}
		fail := ""
		if id == "dbx-3" {
			fail = "/snapshot/create"
		}
		calls[id] = fakeAPI(t, sock, fail)
	}
	current := func() string {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.snap == nil {
			return ""
		}
		return r.snap.dir
	}
	passable := func() {
		t.Helper()
		for _, d := range []string{snaps, r.snaps} {
			if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o711 {
				t.Errorf("%s: %v %v, want mode 711", d, fi, err)
			}
		}
	}
	ctx := context.Background()
	if err := r.Snapshot(ctx, "dbx-1"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(r.snaps, "dbx-1")
	want := []apiCall{
		{"PATCH", "/vm", map[string]any{"state": "Paused"}},
		{"PUT", "/snapshot/create", map[string]any{"snapshot_type": "Full", "snapshot_path": filepath.Join(dir, "vm.snap"),
			"mem_file_path": filepath.Join(dir, "mem"), "sync_snapshot_files": false}},
	}
	if got := calls["dbx-1"](); !reflect.DeepEqual(got, want) {
		t.Errorf("API calls %v, want %v", got, want)
	}
	for p, mode := range map[string]os.FileMode{dir: 0o750, filepath.Join(dir, "vm.snap"): 0o640, filepath.Join(dir, "mem"): 0o640} {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != mode || int(fi.Sys().(*syscall.Stat_t).Gid) != gid {
			t.Errorf("%s: %v %v, want mode %o and group %d", p, fi, err, mode, gid)
		}
	}
	passable()
	if current() != dir {
		t.Fatalf("snapshot %q, want %q", current(), dir)
	}
	// A restore that took dbx-1's snapshot before dbx-2's came keeps its files until it has loaded them.
	held := r.hold()
	if err := r.Snapshot(ctx, "dbx-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "mem")); err != nil || current() != filepath.Join(r.snaps, "dbx-2") {
		t.Errorf("a snapshot still loading after a newer one: %v, current %q", err, current())
	}
	r.loaded(held)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("an older snapshot no restore is loading: %v", err)
	}
	if held := r.hold(); held == nil || held.dir != current() {
		t.Errorf("hold %+v, want the current snapshot", held)
	} else if r.loaded(held); current() != held.dir {
		t.Error("loading from the current snapshot replaced it")
	} else if _, err := os.Stat(filepath.Join(held.dir, "mem")); err != nil {
		t.Errorf("the current snapshot's files after a restore loaded them: %v", err)
	}
	if err := r.Snapshot(ctx, "dbx-3"); err == nil || !strings.Contains(err.Error(), "no can do") {
		t.Errorf("a VMM that can't snapshot: %v", err)
	}
	if _, err := os.Stat(filepath.Join(r.snaps, "dbx-3")); !os.IsNotExist(err) ||
		current() != filepath.Join(r.snaps, "dbx-2") {
		t.Errorf("after a failed snapshot: its dir %v, current %q", err, current())
	}
	os.RemoveAll(snaps) // as a newer deskboxd's New does
	if err := r.Snapshot(ctx, "dbx-4"); err != nil || current() != filepath.Join(r.snaps, "dbx-4") {
		t.Fatalf("a retake after SnapshotDir was emptied: %v, current %q", err, current())
	}
	passable()
	if err := r.Snapshot(ctx, "dbx-5"); err == nil {
		t.Error("a snapshot of a microVM that isn't there")
	}
	r.snaps = ""
	if err := r.Snapshot(ctx, "dbx-1"); err == nil {
		t.Error("a snapshot with no snapshot dir")
	}
	if err := r.StartTemplate(ctx, "dbx-1", "/b", io.Discard); err == nil {
		t.Error("a template with no snapshot dir")
	}
}

// New empties the snapshot dir, since a snapshot an earlier deskboxd left may be of another guest, and makes this
// run's dir in it. Close removes that one only: another deskboxd may already have made its own.
func TestNewSnapshotDir(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"fc", "k", "img", "guest"} {
		os.WriteFile(filepath.Join(dir, f), []byte(f), 0o644)
	}
	snaps := filepath.Join(dir, "snapshot")
	os.MkdirAll(filepath.Join(snaps, "run-1", "dbx-old"), 0o700)
	cfg := Config{Bin: filepath.Join(dir, "fc"), Kernel: filepath.Join(dir, "k"), Image: filepath.Join(dir, "img"),
		Guest: filepath.Join(dir, "guest"), Dir: filepath.Join(dir, "out"), VCPUs: 2, SnapshotDir: snaps}
	umask(t, 0o077)
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(snaps)
	if err != nil || len(ents) != 1 || filepath.Join(snaps, ents[0].Name()) != r.snaps {
		t.Fatalf("snapshot dir after New: %v %v, want only %s", ents, err, r.snaps)
	}
	for _, d := range []string{snaps, r.snaps} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o711 {
			t.Errorf("%s: %v %v, want mode 711", d, fi, err)
		}
	}
	other := filepath.Join(snaps, "run-2")
	os.Mkdir(other, 0o711)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r.snaps); !os.IsNotExist(err) {
		t.Errorf("this run's dir after Close: %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another run's dir after Close: %v", err)
	}
	cfg.SnapshotDir = ""
	if r, err := New(cfg); err != nil || r.snaps != "" || r.Close() != nil {
		t.Errorf("no snapshot dir: %v %+v", err, r)
	}
}

func TestLoadParams(t *testing.T) {
	b, _ := json.Marshal(loadParams("/snap/dbx-1", "/s/dbx-2/sock/v.sock"))
	want := `{"mem_backend":{"backend_path":"/snap/dbx-1/mem","backend_type":"File"},"resume_vm":true,` +
		`"snapshot_path":"/snap/dbx-1/vm.snap","vsock_override":{"uds_path":"/s/dbx-2/sock/v.sock"}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
}

func TestCAArg(t *testing.T) {
	if der, err := caArg([]string{"--width=1280", "--ca=QUJD"}); err != nil || string(der) != "ABC" {
		t.Errorf("%q %v", der, err)
	}
	for _, args := range [][]string{{"--width=1280"}, {"--ca=not base64!"}} {
		if _, err := caArg(args); err == nil {
			t.Errorf("%q: no error", args)
		}
	}
}

// The restore message goes to the guest's restore port, with the CA, the host's clock and a seed of its own each time;
// the guest's error, or a closed port, fails the restore.
func TestRestoreOver(t *testing.T) {
	answer := func(res proto.Restored) *bytes.Buffer {
		b := bytes.NewBufferString("OK 1\n")
		proto.WriteMsg(b, res)
		return b
	}
	var seeds [][]byte
	for range 2 {
		var sent bytes.Buffer
		t0 := time.Now()
		if err := restoreOver(&rw{answer(proto.Restored{}), &sent}, []byte("ABC")); err != nil {
			t.Fatal(err)
		}
		line, err := sent.ReadString('\n')
		var m proto.Restore
		if err == nil {
			err = proto.ReadMsg(&sent, &m, 4096)
		}
		if err != nil || line != "CONNECT 1027\n" || string(m.CA) != "ABC" || len(m.Seed) != proto.SeedSize ||
			m.Time.Before(t0.Add(-time.Second)) || m.Time.After(time.Now()) {
			t.Fatalf("sent %q then %+v, %v", line, m, err)
		}
		seeds = append(seeds, m.Seed)
	}
	if bytes.Equal(seeds[0], seeds[1]) || bytes.Equal(seeds[0], make([]byte, proto.SeedSize)) {
		t.Errorf("seeds %x", seeds)
	}
	var sent bytes.Buffer
	if err := restoreOver(&rw{answer(proto.Restored{Error: "nss: boom"}), &sent}, nil); err == nil ||
		!strings.Contains(err.Error(), "nss: boom") {
		t.Errorf("the guest's error: %v", err)
	}
	if err := restoreOver(&rw{strings.NewReader(""), &sent}, nil); err == nil {
		t.Error("closed restore port: no error")
	}
}

// writeStat writes a cpu.stat whole, as the kernel's always reads.
func writeStat(t *testing.T, cg string, usec int) {
	tmp := filepath.Join(cg, "cpu.stat.new")
	if err := os.WriteFile(tmp, []byte(fmt.Sprintf("usage_usec %d\nuser_usec 1\n", usec)), 0o644); err == nil {
		os.Rename(tmp, filepath.Join(cg, "cpu.stat"))
	}
}

// quiesce waits for two calm intervals in a row, gives up at its limit, and does not wait on a cgroup it can't read.
func TestQuiesce(t *testing.T) {
	cg := t.TempDir()
	writeStat(t, cg, 0)
	busy := make(chan struct{})
	go func() {
		// A CPU's worth of time for 500 ms, then nothing. The calm intervals are 100 ms, so only a stall of this
		// goroutine for two of them could pass for idle.
		usec := 0
		for t0 := time.Now(); time.Since(t0) < 500*time.Millisecond; time.Sleep(5 * time.Millisecond) {
			usec += 5000
			writeStat(t, cg, usec)
		}
		close(busy)
	}()
	waited := quiesce(context.Background(), cg, 100*time.Millisecond, 10*time.Second)
	select {
	case <-busy:
	default:
		t.Errorf("idle after %v, while still busy", waited)
	}
	if waited > 5*time.Second {
		t.Errorf("waited %v for a cgroup idle since 500 ms", waited)
	}
	never := t.TempDir()
	writeStat(t, never, 0)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for i := 1; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
			writeStat(t, never, i*20000)
		}
	}()
	waited = quiesce(context.Background(), never, 20*time.Millisecond, 150*time.Millisecond)
	close(stop)
	<-stopped // before the test's dirs go
	if waited < 150*time.Millisecond || waited > time.Second {
		t.Errorf("a cgroup never idle: waited %v, want the limit", waited)
	}
	if waited := quiesce(context.Background(), filepath.Join(cg, "none"), time.Second, time.Minute); waited > 100*time.Millisecond {
		t.Errorf("no cgroup: waited %v", waited)
	}
}

// Firecracker binds its API socket a moment before it listens on it: a call then is refused, and the restore tries
// again only on that error.
func TestCallRefused(t *testing.T) {
	sock := filepath.Join(shortDir(t), apiName)
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: sock}); err != nil {
		t.Fatal(err)
	}
	err = call(context.Background(), sock, http.MethodPut, "/snapshot/load", nil)
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Errorf("a socket bound but not listening: %v, want ECONNREFUSED", err)
	}
}

// The VMM's command line. Booted in full it reads the config vmm wrote, with the guest ready to be snapshotted only
// in a template; restored it has no config and its CA is the clone's own. Only a template and a clone get the API.
func TestVMM(t *testing.T) {
	r := &Runtime{cfg: Config{Kernel: "/k", Image: "/img"}, initrd: "/initrd"}
	sb := sandbox{Args: []string{"--width=1280", "--ca=QUJD"}, MemMiB: 1024}
	for _, c := range []struct {
		name     string
		snap     *snapshot
		template bool
		args     string
		boot     string // the VM's config's boot args, after "--"; "" for no config
	}{
		{"booted", nil, false, "--id dbx-1 --level Warning --no-api --config-file SOCK/vm.json",
			"--microvm --width=1280 --ca=QUJD"},
		{"template", nil, true, "--id dbx-1 --level Warning --api-sock SOCK/api.sock --config-file SOCK/vm.json",
			"--microvm --width=1280 --ca=QUJD --snapshot"},
		{"clone", &snapshot{dir: "/snap/dbx-0"}, false, "--id dbx-1 --level Warning --api-sock SOCK/api.sock", ""},
	} {
		sock := t.TempDir()
		args, ca, err := r.vmm("dbx-1", sb, sock, c.snap, c.template)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := strings.ReplaceAll(strings.Join(args, " "), sock, "SOCK"); got != c.args {
			t.Errorf("%s: args %q, want %q", c.name, got, c.args)
		}
		b, err := os.ReadFile(filepath.Join(sock, cfgName))
		var vc vmConfig
		json.Unmarshal(b, &vc)
		switch _, boot, _ := strings.Cut(vc.BootSource.BootArgs, " -- "); {
		case c.boot == "" && !os.IsNotExist(err):
			t.Errorf("%s: a VM config to restore with: %v %s", c.name, err, b)
		case c.boot != "" && boot != c.boot:
			t.Errorf("%s: boot args %q, want %q", c.name, boot, c.boot)
		}
		if wantCA := c.snap != nil; (string(ca) == "ABC") != wantCA || (ca == nil) == wantCA {
			t.Errorf("%s: CA %q", c.name, ca)
		}
	}
	if _, _, err := r.vmm("dbx-1", sandbox{Args: []string{"--width=1280"}}, t.TempDir(), &snapshot{}, false); err == nil {
		t.Error("a clone whose bundle gives its guest no CA")
	}
}

// fakeGuest plays a restored guest behind Firecracker's vsock socket uds: each connection asks for the restore port,
// gets Firecracker's "OK", and sends a Restore, which goes to the returned channel. answer, if not nil, is the
// guest's reply; with nil the guest never replies.
func fakeGuest(t *testing.T, uds string, answer *proto.Restored) <-chan proto.Restore {
	t.Helper()
	l, err := net.Listen("unix", uds)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got := make(chan proto.Restore, 4)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { c.Close() })
			go func() {
				br := bufio.NewReader(c)
				if line, err := br.ReadString('\n'); err != nil || line != "CONNECT 1027\n" {
					c.Close()
					return
				}
				c.Write([]byte("OK 1073741824\n"))
				var m proto.Restore
				if proto.ReadMsg(br, &m, 64<<10) != nil {
					return
				}
				got <- m
				if answer != nil {
					proto.WriteMsg(c, *answer)
				}
			}()
		}
	}()
	return got
}

// A restore waits for the VMM's API, loads the snapshot with the clone's own vsock socket, then gives the guest its
// CA on the restore port and waits for its answer. A load refused before Firecracker listens goes again; one that
// reached Firecracker does not. The guest's error fails the restore, and so does a guest that never answers.
func TestRestore(t *testing.T) {
	ctx := context.Background()
	newVM := func() *vm { return &vm{sock: shortDir(t), done: make(chan struct{})} }

	// The API socket is bound at first, but not listening: the first loads are refused.
	v := newVM()
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Bind(fd, &syscall.SockaddrUnix{Name: filepath.Join(v.sock, apiName)}); err != nil {
		t.Fatal(err)
	}
	a := &apiServer{}
	go func() {
		time.Sleep(100 * time.Millisecond)
		syscall.Listen(fd, 8)
		l, err := net.FileListener(os.NewFile(uintptr(fd), "api.sock"))
		if err != nil {
			t.Error(err)
			return
		}
		a.serve(t, l)
	}()
	guest := fakeGuest(t, filepath.Join(v.sock, udsName), &proto.Restored{})
	var logged []string
	logf := func(f string, args ...any) { logged = append(logged, fmt.Sprintf(f, args...)) }
	if err := v.restore(ctx, "/snap/dbx-0", []byte("ABC"), logf); err != nil {
		t.Fatal(err)
	}
	want := []apiCall{{"PUT", "/snapshot/load", map[string]any{"snapshot_path": "/snap/dbx-0/vm.snap",
		"mem_backend":    map[string]any{"backend_type": "File", "backend_path": "/snap/dbx-0/mem"},
		"vsock_override": map[string]any{"uds_path": filepath.Join(v.sock, udsName)}, "resume_vm": true}}}
	if got := a.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("API calls %v, want %v", got, want)
	}
	if m := <-guest; string(m.CA) != "ABC" || m.Time.IsZero() || len(m.Seed) != proto.SeedSize {
		t.Errorf("the guest got CA %q, time %v, seed %x", m.CA, m.Time, m.Seed)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "restored") {
		t.Errorf("logged %q", logged)
	}

	// Firecracker refuses the load: no second try, and the guest is never asked.
	v = newVM()
	calls := fakeAPI(t, v.sock, "/snapshot/load")
	guest = fakeGuest(t, filepath.Join(v.sock, udsName), &proto.Restored{})
	err = v.restore(ctx, "/snap/dbx-0", []byte("ABC"), nil)
	if err == nil || !strings.Contains(err.Error(), "no can do") {
		t.Errorf("a load Firecracker refused: %v", err)
	}
	if n := len(calls()); n != 1 || len(guest) != 0 {
		t.Errorf("%d loads, %d restore messages, after a load Firecracker refused", n, len(guest))
	}

	// The guest could not swap its CA.
	v = newVM()
	fakeAPI(t, v.sock, "")
	fakeGuest(t, filepath.Join(v.sock, udsName), &proto.Restored{Error: "nss: boom"})
	if err = v.restore(ctx, "/snap/dbx-0", []byte("ABC"), nil); err == nil || !strings.Contains(err.Error(), "nss: boom") {
		t.Errorf("the guest's error: %v", err)
	}

	// The guest never answers: the restore ends with its context.
	v = newVM()
	fakeAPI(t, v.sock, "")
	fakeGuest(t, filepath.Join(v.sock, udsName), nil)
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	if err := v.restore(short, "/snap/dbx-0", []byte("ABC"), nil); err == nil || time.Since(t0) > 5*time.Second {
		t.Errorf("a guest that never answers: %v after %v", err, time.Since(t0))
	}

	// The VMM exits before its API is up.
	v = newVM()
	v.err = errors.New("exit status 1")
	close(v.done)
	if err := v.restore(ctx, "/snap/dbx-0", []byte("ABC"), nil); err == nil || !strings.Contains(err.Error(), "exited") {
		t.Errorf("a VMM gone before its API: %v", err)
	}
}

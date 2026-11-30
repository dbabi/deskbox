package firecracker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// fakeAPI plays a VMM's API on sock/api.sock: it answers 204, or for the path fail 400 with a fault message, as
// Firecracker does. A snapshot create writes the two files where it was told to, as the VMM's uid would. It returns
// the requests so far.
func fakeAPI(t *testing.T, sock, fail string) func() []apiCall {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(sock, apiName))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []apiCall
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		calls = append(calls, apiCall{r.Method, r.URL.Path, body})
		mu.Unlock()
		if r.URL.Path == fail {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"fault_message":"no can do"}`))
			return
		}
		if r.URL.Path == "/snapshot/create" {
			os.WriteFile(body["snapshot_path"].(string), []byte("state"), 0o600)
			os.WriteFile(body["mem_file_path"].(string), []byte("memory"), 0o600)
		}
		w.WriteHeader(http.StatusNoContent)
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return func() []apiCall { mu.Lock(); defer mu.Unlock(); return slices.Clone(calls) }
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
// only. A newer one replaces it, a failed one leaves the one before, and dropping it removes its files.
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
	snaps := filepath.Join(t.TempDir(), "snapshot")
	os.Mkdir(snaps, 0o711)
	r := &Runtime{cfg: Config{SnapshotDir: snaps}, vms: map[string]*vm{}}
	calls := map[string]func() []apiCall{}
	for _, id := range []string{"dbx-1", "dbx-2", "dbx-3"} {
		sock := shortDir(t)
		r.vms[id] = &vm{sock: sock, uid: uint32(os.Getuid())}
		fail := ""
		if id == "dbx-3" {
			fail = "/snapshot/create"
		}
		calls[id] = fakeAPI(t, sock, fail)
	}
	ctx := context.Background()
	if err := r.Snapshot(ctx, "dbx-1"); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(snaps, "dbx-1")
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
	if r.snap != dir {
		t.Fatalf("snapshot %q, want %q", r.snap, dir)
	}
	if err := r.Snapshot(ctx, "dbx-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) || r.snap != filepath.Join(snaps, "dbx-2") {
		t.Errorf("after a newer snapshot: the older %v, current %q", err, r.snap)
	}
	if err := r.Snapshot(ctx, "dbx-3"); err == nil || !strings.Contains(err.Error(), "no can do") {
		t.Errorf("a VMM that can't snapshot: %v", err)
	}
	if _, err := os.Stat(filepath.Join(snaps, "dbx-3")); !os.IsNotExist(err) || r.snap != filepath.Join(snaps, "dbx-2") {
		t.Errorf("after a failed snapshot: its dir %v, current %q", err, r.snap)
	}
	r.DropSnapshot()
	if _, err := os.Stat(filepath.Join(snaps, "dbx-2")); !os.IsNotExist(err) || r.snap != "" {
		t.Errorf("after DropSnapshot: its dir %v, current %q", err, r.snap)
	}
	if err := r.Snapshot(ctx, "dbx-4"); err == nil {
		t.Error("a snapshot of a microVM that isn't there")
	}
	r.cfg.SnapshotDir = ""
	if err := r.Snapshot(ctx, "dbx-1"); err == nil {
		t.Error("a snapshot with no snapshot dir")
	}
}

// New empties the snapshot dir: a snapshot an earlier deskboxd left may be of another guest.
func TestNewSnapshotDir(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"fc", "k", "img", "guest"} {
		os.WriteFile(filepath.Join(dir, f), []byte(f), 0o644)
	}
	snaps := filepath.Join(dir, "snapshot")
	os.MkdirAll(filepath.Join(snaps, "dbx-old"), 0o700)
	cfg := Config{Bin: filepath.Join(dir, "fc"), Kernel: filepath.Join(dir, "k"), Image: filepath.Join(dir, "img"),
		Guest: filepath.Join(dir, "guest"), Dir: filepath.Join(dir, "out"), VCPUs: 2, SnapshotDir: snaps}
	umask(t, 0o077)
	if _, err := New(cfg); err != nil {
		t.Fatal(err)
	}
	ents, err := os.ReadDir(snaps)
	fi, serr := os.Stat(snaps)
	if err != nil || len(ents) != 0 || serr != nil || fi.Mode().Perm() != 0o711 {
		t.Errorf("snapshot dir after New: %v %v %v", ents, err, fi)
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

// The restore message goes to the guest's restore port; the guest's error, or a closed port, fails the restore.
func TestRestoreOver(t *testing.T) {
	answer := func(res proto.Restored) *bytes.Buffer {
		b := bytes.NewBufferString("OK 1\n")
		proto.WriteMsg(b, res)
		return b
	}
	var sent bytes.Buffer
	if err := restoreOver(&rw{answer(proto.Restored{}), &sent}, proto.Restore{CA: []byte("ABC")}); err != nil {
		t.Fatal(err)
	}
	var msg bytes.Buffer
	msg.WriteString("CONNECT 1027\n")
	proto.WriteMsg(&msg, proto.Restore{CA: []byte("ABC")})
	if sent.String() != msg.String() {
		t.Errorf("sent %q, want %q", sent.String(), msg.String())
	}
	if err := restoreOver(&rw{answer(proto.Restored{Error: "nss: boom"}), &sent}, proto.Restore{}); err == nil ||
		!strings.Contains(err.Error(), "nss: boom") {
		t.Errorf("the guest's error: %v", err)
	}
	if err := restoreOver(&rw{strings.NewReader(""), &sent}, proto.Restore{}); err == nil {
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

package firecracker

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"deskbox/internal/oci"
	"deskbox/internal/proto"
	"deskbox/internal/seccomp"
)

// bundle writes the OCI config the session manager would for a sandbox, and returns its path.
func bundle(t *testing.T, o oci.Options) string {
	t.Helper()
	sc, err := seccomp.Native()
	if err != nil {
		t.Fatal(err)
	}
	o.Rootfs, o.SockDir, o.GuestBin, o.Seccomp = "/r", "/s", "/g", sc
	if o.HostUID == 0 {
		o.HostUID = 1 << 20
	}
	b, err := oci.Spec(o)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadBundle(t *testing.T) {
	p := bundle(t, oci.Options{HostUID: 1<<20 + 65536, MemoryBytes: 1 << 30, Pids: 1024, CPUShares: 2, CPUs: 1.5,
		Args: []string{"--width=1280", "--ca=QUJD"}})
	sb, err := readBundle(p)
	if err != nil {
		t.Fatal(err)
	}
	want := sandbox{Args: []string{"--width=1280", "--ca=QUJD"}, MemMiB: 1024, Pids: 1024, Shares: 2, Quota: 150000,
		Period: 100000, HostUID: 1<<20 + 65536}
	if strings.Join(sb.Args, " ") != strings.Join(want.Args, " ") || sb.MemMiB != want.MemMiB || sb.Pids != want.Pids ||
		sb.Shares != want.Shares || sb.Quota != want.Quota || sb.Period != want.Period || sb.HostUID != want.HostUID {
		t.Errorf("got %+v, want %+v", sb, want)
	}
	// Too much memory for a microVM on a shared VM, too little to boot, or not whole MiB.
	for _, mem := range []int64{(MaxMemoryMiB + 1) << 20, (MinMemoryMiB - 1) << 20, 1<<30 + 1} {
		if _, err := readBundle(bundle(t, oci.Options{MemoryBytes: mem, Pids: 1})); err == nil {
			t.Errorf("memory %d accepted", mem)
		}
	}
}

func TestBootArgs(t *testing.T) {
	got, err := bootArgs(sandbox{Args: []string{"--width=1280", "--ca=QUJD+/9=="}, Pids: 1024}, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := kernelArgs + " -- --microvm --width=1280 --ca=QUJD+/9== --pids=1024 --allow-exec --snapshot"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, _ := bootArgs(sandbox{}, false, false); strings.Contains(got, "allow-exec") || strings.Contains(got, "pids") ||
		strings.Contains(got, "snapshot") {
		t.Errorf("exec port opened, a pids limit with none in the bundle, or a snapshot without one: %q", got)
	}
	// Each of these would split, quote or reach past one argument on the kernel's command line.
	for _, a := range []string{"", "a b", "a\tb", "a\nb", `a"b`, "é", "a\x00b"} {
		if _, err := bootArgs(sandbox{Args: []string{a}}, false, false); err == nil {
			t.Errorf("%q accepted", a)
		}
	}
	if _, err := bootArgs(sandbox{Args: []string{"--ca=" + strings.Repeat("A", maxCmdline)}}, false, false); err == nil {
		t.Error("an over-long command line accepted")
	}
}

func TestVMConfig(t *testing.T) {
	r := &Runtime{cfg: Config{Kernel: "/k", Image: "/img.ext4", VCPUs: 2}, initrd: "/initrd.cpio"}
	b, err := json.Marshal(r.vmConfig(sandbox{MemMiB: 1024}, "/s/dbx-1/sock", "console=ttyS0"))
	if err != nil {
		t.Fatal(err)
	}
	var c map[string]any
	json.Unmarshal(b, &c)
	// No network device at all: vsock is the guest's only way to the host.
	if _, ok := c["network-interfaces"]; ok {
		t.Error("the microVM has a network interface")
	}
	want := `{"boot-source":{"kernel_image_path":"/k","initrd_path":"/initrd.cpio","boot_args":"console=ttyS0"},` +
		`"drives":[{"drive_id":"rootfs","path_on_host":"/img.ext4","is_root_device":false,"is_read_only":true}],` +
		`"machine-config":{"vcpu_count":2,"mem_size_mib":1024},"vsock":{"guest_cid":3,"uds_path":"/s/dbx-1/sock/v.sock"}}`
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	if ctl, egress := r.SocketNames(); ctl != "v.sock_1024" || egress != "v.sock_1025" {
		t.Errorf("listeners %s %s: Firecracker connects guest ports 1024 and 1025 to <uds_path>_<port>", ctl, egress)
	}
}

func TestSetupCgroup(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "deskbox")
	dir := filepath.Join(parent, "dbx-1")
	if err := setupCgroup(parent, dir, sandbox{MemMiB: 1024, Pids: 1024, Shares: 2, Quota: 150000, Period: 100000}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"memory.max": "1207959552", "pids.max": "1024", "cpu.weight": "1",
		"cpu.max": "150000 100000", "../cgroup.subtree_control": "+cpu +memory +pids"}
	for f, v := range want {
		if b, _ := os.ReadFile(filepath.Join(dir, f)); string(b) != v {
			t.Errorf("%s = %q, want %q", f, b, v)
		}
	}
	if err := setupCgroup(parent, dir, sandbox{MemMiB: 512}); err == nil {
		t.Error("an existing cgroup reused")
	}
	// No swap where the kernel accounts it, and no file where it does not. No pids, shares or cap: the defaults.
	swap := t.TempDir()
	os.WriteFile(filepath.Join(swap, "memory.swap.max"), []byte("max"), 0o644)
	if err := writeLimits(swap, sandbox{MemMiB: 512}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(swap, "memory.swap.max")); string(b) != "0" {
		t.Errorf("memory.swap.max = %q", b)
	}
	bare := t.TempDir()
	if err := writeLimits(bare, sandbox{MemMiB: 512}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"memory.swap.max", "cpu.weight", "cpu.max", "pids.max"} {
		if _, err := os.Stat(filepath.Join(bare, f)); err == nil {
			t.Errorf("%s written with no limit for it", f)
		}
	}
}

func TestKillCgroup(t *testing.T) {
	if err := killCgroup(filepath.Join(t.TempDir(), "gone"), time.Second); err != nil {
		t.Errorf("a missing cgroup: %v", err)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "cgroup.kill"), nil, 0o644)
	os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\nfrozen 0\n"), 0o644)
	if err := killCgroup(dir, 30*time.Millisecond); err == nil {
		t.Error("a cgroup that never empties: no error")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "cgroup.kill")); string(b) != "1" {
		t.Errorf("cgroup.kill = %q", b)
	}
	os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 0\nfrozen 0\n"), 0o644)
	if err := killCgroup(dir, time.Second); err != nil {
		t.Error(err)
	}
}

// up waits for the vsock socket, and fails as soon as the VMM exits.
func TestUp(t *testing.T) {
	uds := filepath.Join(t.TempDir(), udsName)
	v := &vm{done: make(chan struct{})}
	go func() { time.Sleep(20 * time.Millisecond); os.WriteFile(uds, nil, 0o644) }()
	if err := v.up(context.Background(), uds, 5*time.Second); err != nil {
		t.Errorf("socket appeared: %v", err)
	}
	v = &vm{done: make(chan struct{}), err: errors.New("bad config")}
	close(v.done)
	if err := v.up(context.Background(), uds+"x", 5*time.Second); err == nil || !strings.Contains(err.Error(), "bad config") {
		t.Errorf("exited VMM: %v", err)
	}
	v = &vm{done: make(chan struct{})}
	if err := v.up(context.Background(), uds+"y", 20*time.Millisecond); err == nil {
		t.Error("no socket, no error")
	}
}

// fakeVsock plays Firecracker's host side of vsock for one sandbox: it answers CONNECT to the exec port, then plays
// the guest with answer.
func fakeVsock(t *testing.T, answer func(proto.Exec) (proto.ExecResult, bool)) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "deskbox-fc-") // unix socket paths must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	l, err := net.Listen("unix", filepath.Join(dir, udsName))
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
			go func() {
				defer c.Close()
				br := bufio.NewReader(c)
				line, _ := br.ReadString('\n')
				if line != "CONNECT 1026\n" {
					return // Firecracker closes a connection it can't route
				}
				var req proto.Exec
				c.Write([]byte("OK 1073741824\n"))
				if err := proto.ReadMsg(br, &req, 1<<20); err != nil {
					return
				}
				if res, ok := answer(req); ok {
					proto.WriteMsg(c, res)
				}
			}()
		}
	}()
	return dir
}

func TestExec(t *testing.T) {
	sock := fakeVsock(t, func(req proto.Exec) (proto.ExecResult, bool) {
		switch req.Argv[0] {
		case "true":
			return proto.ExecResult{Output: []byte("ok\n")}, true
		case "false":
			return proto.ExecResult{Output: []byte("no\n"), ExitCode: 3}, true
		}
		return proto.ExecResult{}, false // the guest hangs up
	})
	r := &Runtime{cfg: Config{AllowExec: true}, vms: map[string]*vm{"dbx-1": {sock: sock}}}
	ctx := context.Background()
	out, err := r.Exec(ctx, "dbx-1", []string{"true"})
	if err != nil || string(out) != "ok\n" {
		t.Errorf("true: %q %v", out, err)
	}
	out, err = r.Exec(ctx, "dbx-1", []string{"false"})
	var ee interface{ ExitCode() int }
	if !errors.As(err, &ee) || ee.ExitCode() != 3 || string(out) != "no\n" {
		t.Errorf("false: %q %v", out, err)
	}
	if _, err := r.Exec(ctx, "dbx-1", []string{"hang up"}); err == nil || errors.As(err, &ee) {
		t.Errorf("no answer: %v", err)
	}
	if _, err := r.Exec(ctx, "dbx-2", []string{"true"}); err == nil {
		t.Error("exec in a sandbox that isn't there")
	}
	r.cfg.AllowExec = false
	if _, err := r.Exec(ctx, "dbx-1", []string{"true"}); err == nil {
		t.Error("exec without --allow-exec")
	}
}

// A refused CONNECT (the guest's port is closed) and an answer over the cap are errors, not output.
func TestExecOver(t *testing.T) {
	var conn bytes.Buffer
	if _, err := execOver(&rw{strings.NewReader(""), &conn}, []string{"id"}); err == nil {
		t.Error("closed exec port: no error")
	}
	big := new(bytes.Buffer)
	big.WriteString("OK 1\n")
	proto.WriteMsg(big, proto.ExecResult{Output: bytes.Repeat([]byte("x"), maxExecOutput)})
	if _, err := execOver(&rw{big, &conn}, []string{"id"}); err == nil {
		t.Error("an answer over the cap read")
	}
	if !strings.HasPrefix(conn.String(), "CONNECT 1026\n") {
		t.Errorf("sent %q", conn.String())
	}
}

type rw struct {
	r interface{ Read([]byte) (int, error) }
	w *bytes.Buffer
}

func (x *rw) Read(b []byte) (int, error)  { return x.r.Read(b) }
func (x *rw) Write(b []byte) (int, error) { return x.w.Write(b) }

// umask sets the process's umask for the rest of the test, as a systemd unit's UMask=0077 would set deskboxd's.
func umask(t *testing.T, mask int) {
	old := syscall.Umask(mask)
	t.Cleanup(func() { syscall.Umask(old) })
}

// What the VMM reads as the sandbox's unprivileged uid keeps its modes under a umask that would take them away.
func TestNew(t *testing.T) {
	umask(t, 0o077)
	dir := t.TempDir()
	for _, f := range []string{"fc", "k", "img", "guest"} {
		os.WriteFile(filepath.Join(dir, f), []byte(f), 0o644)
	}
	cfg := Config{Bin: filepath.Join(dir, "fc"), Kernel: filepath.Join(dir, "k"), Image: filepath.Join(dir, "img"),
		Guest: filepath.Join(dir, "guest"), Dir: filepath.Join(dir, "out"), VCPUs: 2}
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(r.initrd); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("initrd %v %v: the VMM reads it as an unprivileged uid", fi, err)
	}
	if fi, err := os.Stat(cfg.Dir); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("initrd dir %v %v", fi, err)
	}
	p, err := writeConfig(dir, vmConfig{})
	if fi, serr := os.Stat(p); err != nil || serr != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("vm.json %v %v %v", fi, err, serr)
	}
	for _, v := range []int{0, 3} {
		c := cfg
		c.VCPUs = v
		if _, err := New(c); err == nil {
			t.Errorf("%d vCPUs accepted", v)
		}
	}
	c := cfg
	c.Kernel = filepath.Join(dir, "none")
	if _, err := New(c); err == nil {
		t.Error("a missing kernel accepted")
	}
}

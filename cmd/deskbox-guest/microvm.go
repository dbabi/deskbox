//go:build linux

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"deskbox/internal/guest"
	"deskbox/internal/oci"
	"deskbox/internal/proto"
	"deskbox/internal/seccomp"
	"deskbox/internal/vsock"
)

// In a Firecracker microVM the guest is the kernel's init, started as root from an initrd that holds only itself.
// microVM does as root what an OCI runtime does for a container, then drops to the session user: the VM is the
// boundary, so there are no namespaces, but the sandbox's processes get the same mounts, identity, limits and
// refusals they get in a container.
const (
	rootDev     = "/dev/vda" // the read-only root image, Firecracker's first drive
	newRoot     = "/newroot"
	ptraceScope = "/proc/sys/kernel/yama/ptrace_scope"
)

// microVM sets the VM up and drops to the session user. pids is the bundle's pids limit, 0 for none: in a container
// it is the cgroup's pids.max; here it is RLIMIT_NPROC, which counts the tasks of the session user, who owns every
// task of the sandbox.
func microVM(pids uint64) error {
	if os.Getpid() != 1 || os.Getuid() != 0 {
		return errors.New("--microvm is for a microVM's init: PID 1, as root")
	}
	t0 := time.Now()
	if err := switchRoot(); err != nil {
		return err
	}
	if err := unix.Sethostname([]byte(oci.Hostname)); err != nil {
		return err
	}
	// The browser's proxy port and X's own connections are on loopback; the VM has no other interface.
	if err := loopbackUp(); err != nil {
		return err
	}
	// Yama's scope 1, as the VM gives containers (DECISIONS.md 21): a process may trace only its own descendants, so a
	// renderer can't attach to the browser, nor anything to PID 1. A kernel without Yama fails the boot.
	if err := os.WriteFile(ptraceScope, []byte("1"), 0); err != nil {
		return fmt.Errorf("yama: %w", err)
	}
	if err := unix.Setrlimit(unix.RLIMIT_NOFILE, &unix.Rlimit{Cur: oci.NoFile, Max: oci.NoFile}); err != nil {
		return err
	}
	if pids > 0 {
		if err := unix.Setrlimit(unix.RLIMIT_NPROC, &unix.Rlimit{Cur: pids, Max: pids}); err != nil {
			return err
		}
	}
	os.Clearenv()
	for _, kv := range oci.Env {
		k, v, _ := strings.Cut(kv, "=")
		os.Setenv(k, v)
	}
	if err := os.Chdir(oci.Home); err != nil {
		return err
	}
	if err := dropPrivileges(); err != nil {
		return err
	}
	st, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	if err := checkDropped(string(st)); err != nil {
		return err
	}
	log.Printf("microvm: root switched and privileges dropped in %v", time.Since(t0).Round(time.Microsecond))
	return nil
}

// switchRoot mounts the root image and the sandbox's own filesystems under newRoot, puts the guest binary where an
// exec'd probe finds it, and makes newRoot the root, as switch_root(8) does from an initramfs.
func switchRoot() error {
	if err := mount("devtmpfs", "/dev", "devtmpfs", unix.MS_NOSUID|unix.MS_NOEXEC, ""); err != nil {
		return err
	}
	if err := mount(rootDev, newRoot, "ext4", unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
		return err
	}
	for _, m := range oci.Mounts {
		dst := filepath.Join(newRoot, m.Destination)
		switch m.Destination {
		case "/dev":
			// The kernel's devtmpfs, moved over: a VM's devices are its own, so there is nothing to hide.
			if err := mount("/dev", dst, "", unix.MS_MOVE, ""); err != nil {
				return err
			}
			continue
		case "/sys/fs/cgroup":
			continue // the container's view of its limits; a microVM's are the VM's own size
		}
		if strings.HasPrefix(m.Destination, "/dev/") {
			if err := os.Mkdir(dst, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
		}
		flags, data := mountFlags(m.Options)
		if err := mount(m.Source, dst, m.Type, flags, data); err != nil {
			return err
		}
	}
	guest := filepath.Join(newRoot, oci.GuestPath)
	if err := mount("/init", guest, "", unix.MS_BIND, ""); err != nil {
		return err
	}
	if err := mount("", guest, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|unix.MS_NOSUID|unix.MS_NODEV, ""); err != nil {
		return err
	}
	// MS_MOVE and chroot, not pivot_root: the initramfs is the kernel's rootfs, which cannot be pivoted away.
	if err := os.Chdir(newRoot); err != nil {
		return err
	}
	if err := mount(".", "/", "", unix.MS_MOVE, ""); err != nil {
		return err
	}
	if err := unix.Chroot("."); err != nil {
		return fmt.Errorf("chroot: %w", err)
	}
	return os.Chdir("/")
}

func mount(src, dst, fstype string, flags uintptr, data string) error {
	if err := unix.Mount(src, dst, fstype, flags, data); err != nil {
		return fmt.Errorf("mount %s on %s: %w", src, dst, err)
	}
	return nil
}

// mountFlags splits an OCI mount's options into mount(2) flags and the filesystem's own options.
func mountFlags(opts []string) (uintptr, string) {
	known := map[string]uintptr{"ro": unix.MS_RDONLY, "nosuid": unix.MS_NOSUID, "nodev": unix.MS_NODEV,
		"noexec": unix.MS_NOEXEC, "relatime": unix.MS_RELATIME, "strictatime": unix.MS_STRICTATIME}
	var flags uintptr
	var data []string
	for _, o := range opts {
		if f, ok := known[o]; ok {
			flags |= f
		} else {
			data = append(data, o)
		}
	}
	return flags, strings.Join(data, ",")
}

// loopbackUp brings up lo; the kernel gives it 127.0.0.1 and ::1 as it comes up.
func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return fmt.Errorf("lo: %w", err)
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)
	if err := unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr); err != nil {
		return fmt.Errorf("lo up: %w", err)
	}
	return nil
}

// dropPrivileges makes every thread of this process the session user with no capability and no way to gain one, under
// the guest's seccomp filter: what a container's PID 1 starts with. Bounding-set drops need CAP_SETPCAP, so they come
// first; the change of uid clears the other sets and makes the process non-dumpable, which keeps other processes of
// the session user from its /proc files, and from ptrace of it even without Yama.
func dropPrivileges() error {
	b, err := os.ReadFile("/proc/sys/kernel/cap_last_cap")
	if err != nil {
		return err
	}
	last, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return err
	}
	for c := 0; c <= last; c++ {
		if _, _, e := syscall.AllThreadsSyscall(syscall.SYS_PRCTL, unix.PR_CAPBSET_DROP, uintptr(c), 0); e != 0 {
			return fmt.Errorf("drop capability %d: %w", c, e)
		}
	}
	// Go applies these to every thread.
	if err := syscall.Setgroups(nil); err != nil {
		return err
	}
	if err := syscall.Setresgid(oci.UID, oci.UID, oci.UID); err != nil {
		return err
	}
	if err := syscall.Setresuid(oci.UID, oci.UID, oci.UID); err != nil {
		return err
	}
	return seccomp.InstallGuest()
}

// checkDropped is the guest's own check of /proc/self/status after the drop: the session user, nothing in any
// capability set, no_new_privs, the seccomp filter. A guest that can't confirm it fails closed: PID 1 exits, and the
// kernel's panic ends the VM.
func checkDropped(status string) error {
	want := map[string]string{"NoNewPrivs": "1", "Seccomp": "2", "CapInh": "0000000000000000",
		"CapPrm": "0000000000000000", "CapEff": "0000000000000000", "CapBnd": "0000000000000000",
		"CapAmb": "0000000000000000"}
	id := strconv.Itoa(oci.UID)
	seen := 0
	for _, l := range strings.Split(status, "\n") {
		k, v, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		switch {
		case k == "Uid" || k == "Gid":
			if len(f) != 4 || f[0] != id || f[1] != id || f[2] != id || f[3] != id {
				return fmt.Errorf("after the drop %s is %q", k, v)
			}
			seen++
		case want[k] != "":
			if len(f) != 1 || f[0] != want[k] {
				return fmt.Errorf("after the drop %s is %q, want %s", k, v, want[k])
			}
			seen++
		}
	}
	if seen != len(want)+2 {
		return fmt.Errorf("after the drop: %d of %d fields in /proc/self/status", seen, len(want)+2)
	}
	return nil
}

// Exec, for the isolation checks: the host asks over the guest's exec port, as runc exec does for a container.
const (
	execWait   = 30 * time.Second
	execOrphan = time.Second // how long a command's output may stay open after it has exited
	execOutput = 1 << 20     // kept of a command's output; the rest is read and dropped
)

// serveExec runs each command the host sends on the exec port, one per connection. Only the host may ask, whatever
// vsock transports a guest kernel has.
func serveExec(l *vsock.Listener) {
	for {
		c, err := l.Accept()
		if err != nil {
			log.Printf("exec: %v", err)
			return
		}
		if a, _ := c.RemoteAddr().(vsock.Addr); a.CID != vsock.Host {
			c.Close()
			continue
		}
		go func() {
			defer c.Close()
			c.SetDeadline(time.Now().Add(execWait + 5*time.Second))
			var req proto.Exec
			if err := proto.ReadMsg(c, &req, 64<<10); err != nil || len(req.Argv) == 0 {
				return
			}
			proto.WriteMsg(c, runExec(oci.Home, req.Argv))
		}()
	}
}

// runExec runs argv in dir as this process's child, so with its identity, limits, filter and environment. The reaper
// waits while it runs, or it could take the exit status first. So Run must end when the command does: a child it
// leaves behind holding its output gets execOrphan to finish, then the pipe is closed on it.
func runExec(dir string, argv []string) proto.ExecResult {
	ctx, cancel := context.WithTimeout(context.Background(), execWait)
	defer cancel()
	out := &capped{max: execOutput}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr, cmd.Dir, cmd.WaitDelay = out, out, dir, execOrphan
	reaping.RLock()
	err := cmd.Run()
	reaping.RUnlock()
	res := proto.ExecResult{Output: out.Bytes()}
	var ee *exec.ExitError
	switch {
	case errors.As(err, &ee):
		res.ExitCode = ee.ExitCode()
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			res.ExitCode = 128 + int(ws.Signal()) // as a shell reports a command killed by a signal
		}
	case errors.Is(err, exec.ErrWaitDelay):
		// The command exited 0; what a child it left behind wrote after execOrphan is not in the output.
	case err != nil:
		res.ExitCode, res.Output = 127, []byte(err.Error())
	}
	return res
}

// capped keeps the first max bytes written to it and drops the rest, so a command with a lot to say never blocks. The
// buffer is a field, not embedded: a promoted ReadFrom would let io.Copy go around Write and the cap.
type capped struct {
	buf bytes.Buffer
	max int
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); room > 0 {
		c.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (c *capped) Bytes() []byte { return c.buf.Bytes() }

// restoreRecord is where, under its home, a restored guest keeps the host's restore message as it came: deskbox verify
// reads there which CA the guest was given, since the guest's own arguments are its template's.
const restoreRecord = ".pki/deskbox-restore.json"

// serveRestore takes the host's restore message, one per connection, from the host only, and applies it
// (applyRestore). It answers once the message is applied, so the host learns of a failed swap before it waits for a
// hello that would not come.
func serveRestore(l *vsock.Listener, restored chan<- struct{}) {
	for {
		c, err := l.Accept()
		if err != nil {
			log.Printf("restore: %v", err)
			return
		}
		if a, _ := c.RemoteAddr().(vsock.Addr); a.CID != vsock.Host {
			c.Close()
			continue
		}
		restore(c, func(raw json.RawMessage, m proto.Restore) error {
			return applyRestore(os.Getenv("HOME"), raw, m, runCertutil, restored)
		})
		c.Close()
	}
}

// restoreWait is how long the host waits for a restore's answer (firecracker.restoreWait).
const restoreWait = 60 * time.Second

// restore reads one restore message from c, applies it, and answers with what went wrong, if anything.
func restore(c net.Conn, apply func(raw json.RawMessage, m proto.Restore) error) {
	c.SetDeadline(time.Now().Add(restoreWait))
	var raw json.RawMessage
	if err := proto.ReadMsg(c, &raw, 64<<10); err != nil {
		log.Printf("restore: %v", err)
		return
	}
	var m proto.Restore
	err := json.Unmarshal(raw, &m)
	if err == nil {
		err = apply(raw, m)
	}
	var res proto.Restored
	if err != nil {
		log.Printf("restore: %v", err)
		res.Error = err.Error()
	}
	proto.WriteMsg(c, res)
}

// applyRestore makes a guest restored from a snapshot its sandbox's own. Its browser's store holds its template's CA,
// and its connection to the host is its template's: it puts m's CA in the store in its place, keeps raw for verify,
// drops the connection and tells serve to dial again.
func applyRestore(home string, raw json.RawMessage, m proto.Restore, certutil func(args ...string) error,
	restored chan<- struct{}) error {
	t0 := time.Now()
	if err := guest.ReplaceCA(home, m.CA, certutil); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(home, restoreRecord), raw, 0o600); err != nil {
		return err
	}
	log.Printf("restore: the sandbox's CA in the NSS store in %v", time.Since(t0).Round(time.Microsecond))
	dropCtl()
	select {
	case restored <- struct{}{}:
	default:
	}
	return nil
}

// vsockHost is how a microVM's guest reaches deskboxd.
func vsockHost() (ctl, egress func() (net.Conn, error)) {
	dial := func(port uint32) func() (net.Conn, error) {
		return func() (net.Conn, error) { return vsock.Dial(vsock.Host, port) }
	}
	return dial(proto.CtlPort), dial(proto.EgressPort)
}

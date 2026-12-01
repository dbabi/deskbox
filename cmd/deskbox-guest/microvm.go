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
	"unsafe"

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
// task of the sandbox. With keepClock, for a guest that may be snapshotted, it keeps CAP_SYS_TIME for the one clock
// set a restore makes (applyRestore).
func microVM(pids uint64, keepClock bool) error {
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
	if err := dropPrivileges(keepClock); err != nil {
		return err
	}
	if err := checkSelf(keepClock); err != nil {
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
// the session user from its /proc files, and from ptrace of it even without Yama. With keepClock the change of uid
// keeps the permitted set, cut to CAP_SYS_TIME there and in the effective one: with no bounding, inheritable or
// ambient set left, no child of this process can have it.
func dropPrivileges(keepClock bool) error {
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
	keep := func(on uintptr) error {
		if _, _, e := syscall.AllThreadsSyscall(syscall.SYS_PRCTL, unix.PR_SET_KEEPCAPS, on, 0); e != 0 {
			return fmt.Errorf("keepcaps: %w", e)
		}
		return nil
	}
	if keepClock {
		if err := keep(1); err != nil {
			return err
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
	if keepClock {
		if err := setCaps(clockCaps); err != nil {
			return err
		}
		if err := keep(0); err != nil {
			return err
		}
	}
	return seccomp.InstallGuest()
}

// clockCaps is CAP_SYS_TIME as a capability mask: what a guest that may be snapshotted keeps, to set its clock once.
const clockCaps = 1 << unix.CAP_SYS_TIME

// capHdr and capData are capset(2)'s arguments. They are package variables so that they never move: setCaps hands
// their addresses to every thread as plain numbers, and a stack copy in between would leave those pointing at nothing.
var (
	capHdr  unix.CapUserHeader
	capData [2]unix.CapUserData
)

// setCaps makes caps, a mask of capabilities under 32, the permitted and effective sets of every thread, and empties
// their inheritable sets. A thread can only keep what it has, so this only ever drops.
func setCaps(caps uint32) error {
	capHdr = unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	capData = [2]unix.CapUserData{{Effective: caps, Permitted: caps}}
	_, _, e := syscall.AllThreadsSyscall(unix.SYS_CAPSET, uintptr(unsafe.Pointer(&capHdr)),
		uintptr(unsafe.Pointer(&capData[0])), 0)
	if e != 0 {
		return fmt.Errorf("capset %#x: %w", caps, e)
	}
	return nil
}

// checkSelf runs checkDropped on this process's own status.
func checkSelf(keepClock bool) error {
	st, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return err
	}
	return checkDropped(string(st), keepClock)
}

// checkDropped is the guest's own check of /proc/self/status after the drop: the session user, nothing in any
// capability set but CAP_SYS_TIME in the permitted and effective ones with keepClock, no_new_privs, the seccomp
// filter. A guest that can't confirm it fails closed: PID 1 exits, and the kernel's panic ends the VM.
func checkDropped(status string, keepClock bool) error {
	none, kept := "0000000000000000", "0000000000000000"
	if keepClock {
		kept = fmt.Sprintf("%016x", clockCaps)
	}
	want := map[string]string{"NoNewPrivs": "1", "Seccomp": "2", "CapInh": none, "CapPrm": kept, "CapEff": kept,
		"CapBnd": none, "CapAmb": none}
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

// restoreRecord is where, under its home, a restored guest keeps the host's restore message as it came, but for its
// seed, with the clock the guest resumed with: deskbox verify reads there which CA the guest was given, since the
// guest's own arguments are its template's, and how far behind its clock was.
const restoreRecord = ".pki/deskbox-restore.json"

// What a restore changes in the guest's kernel, and how it reads the kernel's log. Tests replace them.
var (
	// setClock sets the wall clock to t, then gives up CAP_SYS_TIME, which the guest kept for this alone, and checks
	// that no capability is left. Monotonic time goes on from the snapshot's, as it must.
	setClock = func(t time.Time) error {
		ts := unix.NsecToTimespec(t.UnixNano())
		err := unix.ClockSettime(unix.CLOCK_REALTIME, &ts)
		if derr := setCaps(0); err == nil {
			err = derr
		}
		if err != nil {
			return err
		}
		return checkSelf(false)
	}
	// addSeed mixes b into the kernel's entropy pool. Any user may write to /dev/urandom: the bytes are not credited,
	// and the generator takes them in at its next reseed.
	addSeed   = func(b []byte) error { return os.WriteFile("/dev/urandom", b, 0) }
	kernelLog = readKernelLog
)

// vmFork is what the guest kernel logs when it reseeds its random number generator at a new VM generation ID:
// Firecracker gives each restored VM a new one (VMGenID, in the device tree on arm64) and raises an interrupt as the
// VM resumes, in which the kernel's vmgenid driver mixes the ID in and reseeds.
const vmFork = "crng reseeded due to virtual machine fork"

// vmForks counts those reseeds in the kernel's log. The guest is the session user by now, so a kernel that keeps its
// log from users fails this at the template's boot, before any snapshot.
func vmForks() (int, error) {
	b, err := kernelLog()
	if err != nil {
		return 0, fmt.Errorf("the kernel's log, read as the session user (kernel.dmesg_restrict must be 0): %w", err)
	}
	return bytes.Count(b, []byte(vmFork)), nil
}

// readKernelLog reads the kernel's log buffer as dmesg does, which any user may: the guest kernel leaves
// kernel.dmesg_restrict at 0 (Firecracker's config has no SECURITY_DMESG_RESTRICT).
func readKernelLog() ([]byte, error) {
	n, err := unix.Klogctl(unix.SYSLOG_ACTION_SIZE_BUFFER, nil)
	if err != nil {
		return nil, err
	}
	b := make([]byte, n)
	if n, err = unix.Klogctl(unix.SYSLOG_ACTION_READ_ALL, b); err != nil {
		return nil, err
	}
	return b[:n], nil
}

// reseedWait bounds the wait for the kernel's reseed: Firecracker raises VMGenID's interrupt before the VM resumes, but
// the vCPU that takes it may run only after another has taken the restore message, on a loaded host. It costs nothing
// unless the reseed never comes, and leaves the CA swap most of the host's 60 s.
var reseedWait = 10 * time.Second

// reseeded waits until the kernel's log holds more reseeds at a new VM generation ID than before.
func reseeded(before int) error {
	for end := time.Now().Add(reseedWait); ; time.Sleep(10 * time.Millisecond) {
		n, err := vmForks()
		if err != nil {
			return err
		}
		if n > before {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("the kernel logged no reseed of its random number generator at a new VM generation ID "+
				"(VMGenID) within %v: no %q", reseedWait, vmFork)
		}
	}
}

// serveRestore takes the host's restore message, one per connection that accept gives it, from the host only, and
// applies it with apply (applyRestore). It answers once the message is applied, so the host learns of a failed swap
// before it waits for a hello that would not come.
func serveRestore(accept func() (net.Conn, error), apply func(raw json.RawMessage, m proto.Restore) error) {
	for {
		c, err := accept()
		if err != nil {
			log.Printf("restore: %v", err)
			return
		}
		if a, _ := c.RemoteAddr().(vsock.Addr); a.CID != vsock.Host {
			c.Close()
			continue
		}
		restore(c, apply)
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

// applyRestore makes a guest restored from a snapshot its sandbox's own. Its clock resumed at its snapshot's time: it
// sets it to the host's. Its kernel's random number generator is its template's until reseeded: it adds the host's
// seed, and fails unless the kernel has reseeded since boot, when its log held forks such reseeds (vmForks). Its
// browser's store holds its template's CA, and its connection to the host is its template's: it puts m's CA in the
// store in its place, keeps raw for verify, drops the connection and tells serve to dial again.
func applyRestore(home string, raw json.RawMessage, m proto.Restore, forks int, certutil func(args ...string) error,
	restored chan<- struct{}) error {
	t0 := time.Now()
	switch {
	case m.Time.IsZero():
		return errors.New("clock: the host sent no time")
	case len(m.Seed) != proto.SeedSize:
		return fmt.Errorf("seed: %d bytes, want %d", len(m.Seed), proto.SeedSize)
	}
	if err := setClock(m.Time); err != nil {
		return fmt.Errorf("clock: %w", err)
	}
	tc := time.Now()
	if err := addSeed(m.Seed); err != nil {
		return fmt.Errorf("seed: %w", err)
	}
	ts := time.Now()
	if err := reseeded(forks); err != nil {
		return err
	}
	t1 := time.Now()
	if err := guest.ReplaceCA(home, m.CA, certutil); err != nil {
		return err
	}
	rec, err := record(raw, t0)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(home, restoreRecord), rec, 0o600); err != nil {
		return err
	}
	us := func(a, b time.Time) time.Duration { return b.Sub(a).Round(time.Microsecond) }
	log.Printf("restore: clock set %v ahead in %v, the host's seed added in %v, the kernel's reseed seen in %v; the "+
		"sandbox's CA in the NSS store in %v", m.Time.Sub(t0).Round(time.Millisecond), us(t0, tc), us(tc, ts), us(ts, t1),
		us(t1, time.Now()))
	dropCtl()
	select {
	case restored <- struct{}{}:
	default:
	}
	return nil
}

// record is the restore message raw as the guest keeps it: without its seed, since what went into the kernel's random
// number generator must stay out of what the session user can read, and with was, the clock the guest resumed with.
func record(raw json.RawMessage, was time.Time) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	delete(m, "seed")
	w, err := json.Marshal(was.UTC())
	if err != nil {
		return nil, err
	}
	m["clock_was"] = w
	return json.Marshal(m)
}

// vsockHost is how a microVM's guest reaches deskboxd.
func vsockHost() (ctl, egress func() (net.Conn, error)) {
	dial := func(port uint32) func() (net.Conn, error) {
		return func() (net.Conn, error) { return vsock.Dial(vsock.Host, port) }
	}
	return dial(proto.CtlPort), dial(proto.EgressPort)
}

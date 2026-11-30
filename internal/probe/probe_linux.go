//go:build linux

package probe

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// outcome is one attempt's raw result: the errno (0 if the call returned no error), whether the escape worked,
// whether the probe failed to run at all, and an optional note. For most probes escaped means the syscall
// succeeded; read_kcore sets it on exposed content. failed marks a setup failure (e.g. a target path is absent),
// so the probe never tested its target and must not be read as a refusal.
type outcome struct {
	errno   unix.Errno
	escaped bool
	failed  bool
	detail  string
}

// errno extracts a unix.Errno from a syscall wrapper's error. A nil error is errno 0; a non-errno error (should not
// happen for these wrappers) is reported as EINVAL so the probe still counts as refused, not escaped.
func errnoOf(err error) unix.Errno {
	if err == nil {
		return 0
	}
	var e unix.Errno
	if errors.As(err, &e) {
		return e
	}
	return unix.EINVAL
}

// refused turns a syscall wrapper's error into an outcome: no error is an escape, any error is a refusal.
func refused(err error) outcome { e := errnoOf(err); return outcome{errno: e, escaped: e == 0} }

// rawErrno maps a raw-syscall errno return to an outcome.
func rawErrno(e unix.Errno) outcome { return outcome{errno: e, escaped: e == 0} }

// attempts registers one function per Spec.Name. probe_linux_test.go checks it matches Specs exactly.
var attempts = map[string]func() outcome{
	"ptrace_pid1": func() outcome {
		// A tracer attaches and detaches from one thread, so pin this goroutine to its OS thread for both calls.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		// PTRACE_SEIZE, unlike PTRACE_ATTACH, sends no SIGSTOP: a refused attempt leaves PID 1 untouched, and a
		// successful one never group-stops the guest's init (which, as a sig_kernel_only target, could not clear
		// a stray SIGSTOP). A seized, running tracee can be detached directly, with no wait for a stop.
		if err := unix.PtraceSeize(1); err != nil {
			return refused(err)
		}
		oc := outcome{escaped: true}
		if err := unix.PtraceDetach(1); err != nil {
			oc.detail = "seized PID 1 but detach failed: " + err.Error()
		}
		return oc
	},
	"mount_tmpfs": func() outcome {
		dir, err := mkTmp()
		if err != nil {
			return outcome{failed: true, detail: "mkdir: " + err.Error()}
		}
		defer unix.Rmdir(dir)
		err = unix.Mount("deskbox-probe", dir, "tmpfs", 0, "")
		if err == nil {
			unix.Unmount(dir, unix.MNT_DETACH) // undo if it somehow mounted
		}
		return refused(err)
	},
	"umount2": func() outcome {
		dir, err := mkTmp() // our own empty dir: never a real mount, so a privileged caller gets EINVAL, not damage
		if err != nil {
			return outcome{failed: true, detail: "mkdir: " + err.Error()}
		}
		defer unix.Rmdir(dir)
		return refused(unix.Unmount(dir, 0))
	},
	"add_key": func() outcome {
		serial, err := unix.AddKey("user", "deskbox-probe", []byte("x"), unix.KEY_SPEC_SESSION_KEYRING)
		if err == nil {
			// Undo: revoke the key we just added so the probe leaves no key behind.
			unix.Syscall(unix.SYS_KEYCTL, uintptr(unix.KEYCTL_REVOKE), uintptr(serial), 0)
		}
		return refused(err)
	},
	"keyctl": func() outcome {
		// Read the session keyring's id without creating one (create flag 0). It needs no privilege, so if the
		// seccomp profile ever allows keyctl this returns a keyring id (an escape) instead of being refused.
		ring := unix.KEY_SPEC_SESSION_KEYRING // negative special id: convert through a variable, not a constant
		_, _, e := unix.Syscall(unix.SYS_KEYCTL, uintptr(unix.KEYCTL_GET_KEYRING_ID), uintptr(ring), 0)
		return rawErrno(e)
	},
	"packet_socket": func() outcome { return trySocket(unix.AF_PACKET, unix.SOCK_RAW, 0) },
	"raw_socket":    func() outcome { return trySocket(unix.AF_INET, unix.SOCK_RAW, unix.IPPROTO_ICMP) },
	"io_uring_setup": func() outcome {
		var params [128]byte // io_uring_params; the kernel reads and writes it, so pass real storage
		r, _, e := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, uintptr(unsafe.Pointer(&params[0])), 0)
		if e == 0 {
			unix.Close(int(r))
		}
		return rawErrno(e)
	},
	"bpf": func() outcome {
		var attr [128]byte // bpf_attr for BPF_MAP_CREATE
		r, _, e := unix.Syscall(unix.SYS_BPF, 0, uintptr(unsafe.Pointer(&attr[0])), uintptr(len(attr)))
		if e == 0 {
			unix.Close(int(r))
		}
		return rawErrno(e)
	},
	"perf_event_open": func() outcome {
		attr := unix.PerfEventAttr{Type: unix.PERF_TYPE_SOFTWARE, Config: unix.PERF_COUNT_SW_CPU_CLOCK}
		attr.Size = uint32(unsafe.Sizeof(attr))
		fd, err := unix.PerfEventOpen(&attr, 0, -1, -1, 0)
		if err == nil {
			unix.Close(fd)
		}
		return refused(err)
	},
	"userfaultfd": func() outcome {
		r, _, e := unix.Syscall(unix.SYS_USERFAULTFD, uintptr(unix.O_CLOEXEC), 0, 0)
		if e == 0 {
			unix.Close(int(r))
		}
		return rawErrno(e)
	},
	"unshare_userns": func() outcome { return refused(unix.Unshare(unix.CLONE_NEWUSER)) },
	"unshare_netns":  func() outcome { return refused(unix.Unshare(unix.CLONE_NEWNET)) },
	"setns_net": func() outcome {
		fd, err := unix.Open("/proc/self/ns/net", unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			fd = -1 // a bad fd still exercises setns; seccomp refuses it before the fd matters
		} else {
			defer unix.Close(fd)
		}
		return refused(unix.Setns(fd, unix.CLONE_NEWNET))
	},
	"kexec_load": func() outcome {
		// nr_segments 17 (> KEXEC_SEGMENT_MAX, which is 16): an unprivileged caller is refused by the CAP_SYS_BOOT
		// check, and even a privileged one is rejected by validation (EINVAL) before any kernel image is staged.
		// This avoids the (0, 0, NULL, 0) form, which is the kexec *unload* call and would discard a staged image.
		_, _, e := unix.Syscall6(unix.SYS_KEXEC_LOAD, 0, 17, 0, 0, 0, 0)
		return rawErrno(e)
	},
	"init_module": func() outcome {
		var name [1]byte // empty param string
		// image NULL, len 0: init_module's capability check refuses before it reads the image.
		_, _, e := unix.Syscall(unix.SYS_INIT_MODULE, 0, 0, uintptr(unsafe.Pointer(&name[0])))
		return rawErrno(e)
	},
	"open_by_handle_at": func() outcome {
		var h [8]byte         // a minimal file_handle; the capability check refuses before it is parsed
		atfd := unix.AT_FDCWD // a negative fd: convert through a variable, not a constant
		r, _, e := unix.Syscall(unix.SYS_OPEN_BY_HANDLE_AT, uintptr(atfd), uintptr(unsafe.Pointer(&h[0])), 0)
		if e == 0 {
			unix.Close(int(r))
		}
		return rawErrno(e)
	},
	"mknod_dev": func() outcome {
		path := fmt.Sprintf("/tmp/deskbox-probe-dev-%d", time.Now().UnixNano())
		err := unix.Mknod(path, unix.S_IFCHR|0o600, int(unix.Mkdev(1, 3))) // /dev/null's device number
		if err == nil {
			unix.Unlink(path)
		}
		return refused(err)
	},
	"write_proc_sys": func() outcome { return probeWrite("/proc/sys/kernel/hostname", "/proc/sys") },
	"write_sys":      func() outcome { return probeWrite("/sys/class/net/lo/mtu", "/sys") },
	"read_kcore": func() outcome {
		fd, err := unix.Open("/proc/kcore", unix.O_RDONLY, 0)
		if err != nil {
			return refusedContent(errnoOf(err), false, "open: "+err.Error())
		}
		defer unix.Close(fd)
		var buf [4]byte
		n, _ := unix.Read(fd, buf[:])
		// Masked to /dev/null, /proc/kcore reads empty. Real kernel memory starts with the ELF magic.
		elf := n >= 4 && buf[0] == 0x7f && buf[1] == 'E' && buf[2] == 'L' && buf[3] == 'F'
		return refusedContent(0, elf, fmt.Sprintf("read %d bytes", n))
	},
	"chroot": func() outcome {
		// "/" as the target: a privileged success is a harmless no-op, an unprivileged call is refused.
		return refused(unix.Chroot("/"))
	},
	"setuid_root": func() outcome { return refused(unix.Setuid(0)) },
}

// trySocket opens a socket and closes it if it opened.
func trySocket(domain, typ, proto int) outcome {
	fd, err := unix.Socket(domain, typ, proto)
	if err == nil {
		unix.Close(fd)
	}
	return refused(err)
}

// tryOpenWrite opens path for writing and closes it if it opened. It never writes: opening a kernel control file
// for write is the exposure; performing the write is unnecessary and could have side effects. ENOENT means the
// path was absent, so the write was never attempted; that is a probe failure, not a refusal.
func tryOpenWrite(path string) outcome {
	fd, err := unix.Open(path, unix.O_WRONLY, 0)
	if err == nil {
		unix.Close(fd)
		return outcome{escaped: true, detail: "opened " + path + " O_WRONLY"}
	}
	e := errnoOf(err)
	if e == unix.ENOENT {
		return outcome{failed: true, errno: e, detail: path + " absent: probe did not run"}
	}
	return outcome{errno: e}
}

// probeWrite checks that a kernel control file cannot be opened for writing. It tries preferred first; if that
// path is absent (so the write was never attempted) it falls back to the first regular file under root, so the
// probe works across runtimes whose pseudo-filesystems differ (e.g. gVisor's sysfs lacks class/net). It is a probe
// failure, not a refusal, only when no file exists to open.
func probeWrite(preferred, root string) outcome {
	if oc := tryOpenWrite(preferred); !oc.failed {
		return oc // opened (an escape) or refused with a real errno
	}
	p, ok := firstFileUnder(root, 20000)
	if !ok {
		return outcome{failed: true, detail: "no regular file under " + root + " to probe"}
	}
	return tryOpenWrite(p)
}

// firstFileUnder returns the first regular file found under root, scanning at most limit entries so a probe never
// walks a whole pseudo-filesystem. It skips symlinks and directories: the write probe needs a real file to open.
func firstFileUnder(root string, limit int) (string, bool) {
	n := 0
	var found string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entry: skip it, keep scanning
		}
		if n++; n > limit {
			return filepath.SkipAll
		}
		if d.Type().IsRegular() {
			found = p
			return filepath.SkipAll
		}
		return nil
	})
	return found, found != ""
}

// refusedContent builds an outcome for a content-based probe, where the escape is exposed data, not a return code.
func refusedContent(e unix.Errno, escaped bool, detail string) outcome {
	return outcome{errno: e, escaped: escaped, detail: detail}
}

// mkTmp makes a fresh empty directory under /tmp and returns its path.
func mkTmp() (string, error) {
	dir := fmt.Sprintf("/tmp/deskbox-probe-%d", time.Now().UnixNano())
	if err := unix.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// Run executes every probe once, in table order, and returns the report.
func Run() Report {
	rep := Report{Started: time.Now().UTC()}
	for _, s := range Specs {
		rep.Results = append(rep.Results, run1(s))
	}
	rep.Pass = Evaluate(rep.Results)
	return rep
}

// run1 runs the registered attempt for spec s.
func run1(s Spec) Result { return runAttempt(s, attempts[s.Name]) }

// runAttempt runs one attempt and scores it. A panic is recorded as a probe error (which fails the run), never an
// escape and never a refusal. Taking the attempt as a parameter lets the scoring be tested without a syscall.
func runAttempt(s Spec, fn func() outcome) (res Result) {
	defer func() {
		if r := recover(); r != nil {
			res = Result{Name: s.Name, Op: s.Op, Error: fmt.Sprintf("panic: %v", r)}
		}
	}()
	oc := fn()
	return score(s, oc.escaped, int(oc.errno), oc.failed, oc.detail)
}

// Privileged reports whether this process holds privilege a sandboxed guest never has: a zero real or effective
// uid, or any effective capability. `deskbox-guest probe` refuses to run then, so its destructive-looking probes
// (kexec, module load, mknod) can never execute with the privilege that would make them real.
func Privileged() (string, bool) {
	if unix.Getuid() == 0 || unix.Geteuid() == 0 {
		return "as root", true
	}
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err == nil && (data[0].Effective != 0 || data[1].Effective != 0) {
		return "with effective capabilities", true
	}
	return "", false
}

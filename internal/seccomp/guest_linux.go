package seccomp

import (
	"fmt"
	"runtime"
	"slices"
	"unsafe"

	"golang.org/x/sys/unix"
)

// In a Firecracker microVM no OCI runtime applies Profile: the VM is the boundary, and the guest kernel is the
// sandbox's own. deskbox-guest still installs Guest on itself before anything else runs, so the sandbox user meets the
// refusals it gets in a container on the calls that reach the most kernel: keyrings, io_uring, bpf, perf events,
// userfaultfd, new namespaces, kernel modules and kexec, chroot and file handles. Each gets the errno Profile gives it,
// read from Profile itself: EPERM where the profile has a rule that says so, else its default, ENOSYS. A CLONE_NEW*
// flag to clone or unshare gets EPERM, as Profile's rules have it. Calls Profile allows, such as mount, are left to the
// kernel's capability checks there and here alike.
//
// shortcut: a denylist of what Profile denies and the escape probes test, not Profile's allowlist; compiling Profile to
// BPF needs a syscall table per architecture and libseccomp's rule semantics. Upgrade when the microVM must refuse
// everything a container does.
var guestDenied = []struct {
	name string
	nr   uintptr
}{
	{"add_key", unix.SYS_ADD_KEY}, {"request_key", unix.SYS_REQUEST_KEY}, {"keyctl", unix.SYS_KEYCTL},
	{"io_uring_setup", unix.SYS_IO_URING_SETUP}, {"io_uring_enter", unix.SYS_IO_URING_ENTER},
	{"io_uring_register", unix.SYS_IO_URING_REGISTER},
	{"bpf", unix.SYS_BPF}, {"perf_event_open", unix.SYS_PERF_EVENT_OPEN}, {"userfaultfd", unix.SYS_USERFAULTFD},
	{"clone3", unix.SYS_CLONE3}, {"setns", unix.SYS_SETNS},
	{"init_module", unix.SYS_INIT_MODULE}, {"finit_module", unix.SYS_FINIT_MODULE},
	{"delete_module", unix.SYS_DELETE_MODULE}, {"kexec_load", unix.SYS_KEXEC_LOAD},
	{"kexec_file_load", unix.SYS_KEXEC_FILE_LOAD},
	{"chroot", unix.SYS_CHROOT}, {"open_by_handle_at", unix.SYS_OPEN_BY_HANDLE_AT},
}

// deniedErrno is the errno Profile p gives a sandbox's call to name: that of an unconditional errno rule, or the
// default if no rule names it. A call p allows, or allows on some arguments, is an error: the guest must not refuse
// what a container may do.
func deniedErrno(p *Seccomp, name string) (uint32, error) {
	for _, s := range p.Syscalls {
		if !slices.Contains(s.Names, name) {
			continue
		}
		if s.Action != "SCMP_ACT_ERRNO" || s.ErrnoRet == nil || len(s.Args) > 0 {
			return 0, fmt.Errorf("seccomp: the container profile allows %s, at least on some arguments", name)
		}
		return uint32(*s.ErrnoRet), nil
	}
	if p.DefaultAction != "SCMP_ACT_ERRNO" || p.DefaultErrnoRet == nil {
		return 0, fmt.Errorf("seccomp: the container profile's default is %s", p.DefaultAction)
	}
	return uint32(*p.DefaultErrnoRet), nil
}

// Offsets into struct seccomp_data: the syscall number, the audit arch, and the low 32 bits of the first argument
// (little-endian, as on arm64 and amd64).
const (
	offNr   = 0
	offArch = 4
	offArg0 = 16
	// x32 syscalls on amd64 carry this bit; the profile is for the native ABI only.
	x32Bit = 0x40000000
)

var auditArch = map[string]uint32{"arm64": unix.AUDIT_ARCH_AARCH64, "amd64": unix.AUDIT_ARCH_X86_64}

// Guest is the filter program for the running architecture. A call from any other ABI kills the process.
func Guest() ([]unix.SockFilter, error) {
	arch, ok := auditArch[runtime.GOARCH]
	if !ok {
		return nil, fmt.Errorf("seccomp: no guest filter for %s", runtime.GOARCH)
	}
	prof, err := Native()
	if err != nil {
		return nil, err
	}
	stmt := func(code uint16, k uint32) unix.SockFilter { return unix.SockFilter{Code: code, K: k} }
	jeq := func(k uint32, jt, jf uint8) unix.SockFilter {
		return unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, Jt: jt, Jf: jf, K: k}
	}
	ret := func(k uint32) unix.SockFilter { return stmt(unix.BPF_RET|unix.BPF_K, k) }
	errno := func(e uint32) unix.SockFilter { return ret(unix.SECCOMP_RET_ERRNO | e) }
	load := func(off uint32) unix.SockFilter { return stmt(unix.BPF_LD|unix.BPF_W|unix.BPF_ABS, off) }

	p := []unix.SockFilter{
		load(offArch),
		jeq(arch, 1, 0),
		ret(unix.SECCOMP_RET_KILL_PROCESS),
		load(offNr),
	}
	if runtime.GOARCH == "amd64" {
		p = append(p, unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, Jt: 0, Jf: 1, K: x32Bit},
			ret(unix.SECCOMP_RET_KILL_PROCESS))
	}
	for _, d := range guestDenied {
		e, err := deniedErrno(prof, d.name)
		if err != nil {
			return nil, err
		}
		p = append(p, jeq(uint32(d.nr), 0, 1), errno(e))
	}
	// clone and unshare: EPERM if the flags ask for any new namespace. The flags are the first argument on both
	// architectures, and the kernel reads them as an int, so the low 32 bits decide.
	for _, c := range []struct {
		nr   uintptr
		mask uint32
	}{{unix.SYS_CLONE, cloneNew}, {unix.SYS_UNSHARE, unshareNew}} {
		p = append(p, jeq(uint32(c.nr), 0, 4),
			load(offArg0),
			unix.SockFilter{Code: unix.BPF_JMP | unix.BPF_JSET | unix.BPF_K, Jt: 0, Jf: 1, K: c.mask},
			errno(eperm),
			ret(unix.SECCOMP_RET_ALLOW))
	}
	return append(p, ret(unix.SECCOMP_RET_ALLOW)), nil
}

// InstallGuest sets no_new_privs, which the kernel requires before an unprivileged filter, and puts Guest on every
// thread of the calling process. Every child inherits both.
func InstallGuest() error {
	p, err := Guest()
	if err != nil {
		return err
	}
	// One thread sets no_new_privs and installs; TSYNC gives both to the process's other threads.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("seccomp: no_new_privs: %w", err)
	}
	prog := unix.SockFprog{Len: uint16(len(p)), Filter: &p[0]}
	tid, _, e := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC,
		uintptr(unsafe.Pointer(&prog)))
	runtime.KeepAlive(p)
	switch {
	case e != 0:
		return fmt.Errorf("seccomp: install guest filter: %w", e)
	case tid != 0: // TSYNC names the thread it could not move to the filter, and installs nothing
		return fmt.Errorf("seccomp: install guest filter: thread %d can't take it", tid)
	}
	return nil
}

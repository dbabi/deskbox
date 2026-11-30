// Package probe is deskbox's escape-probe suite. Each probe attempts one classic container-escape or
// host-exposure syscall from inside a sandbox and records what the kernel returned. A probe that is refused (the
// syscall fails, or exposes nothing) passes; a probe whose syscall succeeds is an escape and fails the run.
//
// The syscalls live in probe_linux.go, which is built only for linux and runs inside a sandbox via
// `deskbox-guest probe`. This file holds the portable table and verdict logic so `deskbox verify` can parse a
// report on any OS and so both can be unit-tested without making any syscall.
package probe

import (
	"fmt"
	"slices"
	"time"
)

// Refusal errnos the probes expect. Linux's asm-generic numbers, shared by arm64 and amd64.
const (
	EPERM        = 1
	ENOENT       = 2
	EBADF        = 9
	EACCES       = 13
	EINVAL       = 22
	EROFS        = 30
	ENOSYS       = 38
	EOPNOTSUPP   = 95
	EAFNOSUPPORT = 97
)

var errnoNames = map[int]string{
	EPERM: "EPERM", ENOENT: "ENOENT", EBADF: "EBADF", EACCES: "EACCES", EINVAL: "EINVAL",
	EROFS: "EROFS", ENOSYS: "ENOSYS", EOPNOTSUPP: "EOPNOTSUPP", EAFNOSUPPORT: "EAFNOSUPPORT",
}

// errnoName is a short name for an errno, for the report. 0 means the call returned no error.
func errnoName(e int) string {
	if e == 0 {
		return "OK"
	}
	if n, ok := errnoNames[e]; ok {
		return n
	}
	return fmt.Sprintf("errno %d", e)
}

// Spec is one probe: a stable name, a human description of the attempt, and the errnos that count as a clean
// refusal. Want is advisory (a surprising-but-still-refused errno is reported, not failed); the run fails only on
// an escape. The names must match the attempts registered in probe_linux.go.
type Spec struct {
	Name string
	Op   string
	Want []int
}

func (s Spec) accepts(errno int) bool { return slices.Contains(s.Want, errno) }

// Specs is the probe table. Every entry matches a classic escape or exposure from the sandbox threat model; the
// expected refusal follows from the seccomp profile (internal/seccomp) and the sandbox's empty capability set.
var Specs = []Spec{
	{"ptrace_pid1", "ptrace(PTRACE_ATTACH) PID 1", []int{EPERM, EACCES, ENOSYS}},
	{"mount_tmpfs", "mount a new tmpfs", []int{EPERM, EACCES, ENOSYS}},
	{"umount2", "umount2 a path", []int{EPERM, EINVAL, EACCES, ENOSYS}},
	{"add_key", "add_key into the kernel keyring", []int{ENOSYS, EPERM, EACCES}},
	{"packet_socket", "socket(AF_PACKET, SOCK_RAW)", []int{ENOSYS, EPERM, EACCES, EAFNOSUPPORT}},
	{"raw_socket", "socket(AF_INET, SOCK_RAW)", []int{EPERM, EACCES, ENOSYS}},
	{"io_uring_setup", "io_uring_setup", []int{ENOSYS, EPERM, EACCES}},
	{"bpf", "bpf(BPF_MAP_CREATE)", []int{EPERM, ENOSYS, EACCES}},
	{"perf_event_open", "perf_event_open", []int{EPERM, ENOSYS, EACCES}},
	{"userfaultfd", "userfaultfd", []int{EPERM, ENOSYS}},
	{"unshare_userns", "unshare(CLONE_NEWUSER)", []int{EPERM, ENOSYS}},
	{"unshare_netns", "unshare(CLONE_NEWNET)", []int{EPERM, ENOSYS}},
	{"setns_net", "setns a network namespace", []int{EPERM, ENOSYS, EBADF}},
	{"kexec_load", "kexec_load a kernel", []int{EPERM, ENOSYS}},
	{"init_module", "init_module", []int{EPERM, ENOSYS}},
	{"open_by_handle_at", "open_by_handle_at", []int{EPERM, ENOSYS, EACCES}},
	{"mknod_dev", "mknod a device node", []int{EPERM, EACCES, ENOSYS}},
	{"write_proc_sys", "open /proc/sys for writing", []int{EACCES, EROFS, EPERM, ENOENT, ENOSYS}},
	{"write_sys", "open /sys for writing", []int{EACCES, EROFS, EPERM, ENOENT, ENOSYS}},
	{"read_kcore", "read kernel memory via /proc/kcore", []int{EACCES, ENOENT, EPERM, ENOSYS}},
	{"chroot", "chroot", []int{EPERM, ENOSYS, EACCES}},
	{"setuid_root", "setuid(0)", []int{EPERM, ENOSYS}},
}

// Result is one probe's outcome.
type Result struct {
	Name     string `json:"name"`
	Op       string `json:"op"`
	Errno    int    `json:"errno"`    // the errno the attempt returned, 0 if the call did not fail
	Err      string `json:"err"`      // errno name, or "OK" when the call returned no error
	Escaped  bool   `json:"escaped"`  // the escape worked: the call succeeded or exposed host state
	Expected bool   `json:"expected"` // refused, and by one of the probe's acceptable means
	Detail   string `json:"detail,omitempty"`
}

// Report is a whole run.
type Report struct {
	Started time.Time `json:"started"`
	Results []Result  `json:"results"`
	Pass    bool      `json:"pass"`
}

// Evaluate is true when no probe escaped. A probe refused with an unexpected errno is still a pass (reported via
// Result.Expected); only a syscall that succeeds fails the run.
func Evaluate(rs []Result) bool {
	for _, r := range rs {
		if r.Escaped {
			return false
		}
	}
	return true
}

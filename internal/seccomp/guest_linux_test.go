package seccomp

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// The filter runs in a child: once installed it can't be taken off, and it would refuse the test's own later calls.
const guestChild = "DESKBOX_SECCOMP_GUEST_CHILD"

func TestMain(m *testing.M) {
	if os.Getenv(guestChild) == "1" {
		os.Exit(guestFilterChild())
	}
	os.Exit(m.Run())
}

// guestFilterChild installs the guest filter and prints what each call got, one "name=errno" per line.
func guestFilterChild() int {
	if err := InstallGuest(); err != nil {
		fmt.Println("install:", err)
		return 1
	}
	try := func(name string, nr uintptr, a ...uintptr) {
		a = append(a, 0, 0, 0)
		_, _, e := unix.Syscall(nr, a[0], a[1], a[2])
		fmt.Printf("%s=%d\n", name, e)
	}
	ring := unix.KEY_SPEC_SESSION_KEYRING
	try("keyctl", unix.SYS_KEYCTL, unix.KEYCTL_GET_KEYRING_ID, uintptr(ring))
	var params [128]byte
	try("io_uring_setup", unix.SYS_IO_URING_SETUP, 1, uintptr(unsafe.Pointer(&params[0])))
	try("bpf", unix.SYS_BPF, 0, uintptr(unsafe.Pointer(&params[0])), uintptr(len(params)))
	try("setns", unix.SYS_SETNS, ^uintptr(0), 0) // the kernel's answer would be EBADF
	try("perf_event_open", unix.SYS_PERF_EVENT_OPEN, 0, 0, 0)
	try("unshare_newuser", unix.SYS_UNSHARE, unix.CLONE_NEWUSER)
	try("unshare_newnet", unix.SYS_UNSHARE, unix.CLONE_NEWNET)
	try("unshare_none", unix.SYS_UNSHARE, 0)
	// Refused before the kernel sees it, so no process is made.
	try("clone_newnet", unix.SYS_CLONE, unix.CLONE_NEWNET|uintptr(unix.SIGCHLD))
	try("clone3", unix.SYS_CLONE3, 0, 0) // the kernel's answer would be EINVAL
	// The container profile allows mount and leaves it to the kernel, which wants a capability; so does the guest.
	try("mount", unix.SYS_MOUNT, 0, 0, 0)
	try("getpid", unix.SYS_GETPID)
	// TSYNC: every thread runs under the filter, with no_new_privs.
	tasks, _ := filepath.Glob("/proc/self/task/*/status")
	for _, f := range tasks {
		b, _ := os.ReadFile(f)
		if !strings.Contains(string(b), "Seccomp:\t2") || !strings.Contains(string(b), "NoNewPrivs:\t1") {
			fmt.Println("unfiltered thread:", f)
		}
	}
	fmt.Printf("threads=%d\n", len(tasks))
	return 0
}

func TestGuestFilter(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), guestChild+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok {
			got[k] = v
		} else {
			t.Error(l)
		}
	}
	// The errnos the container profile gives the same calls: its default ENOSYS (38) for keyrings, io_uring and
	// clone3, and EPERM (1) where it has a rule, new namespaces included.
	want := map[string]string{"keyctl": "38", "io_uring_setup": "38", "bpf": "1", "setns": "1", "perf_event_open": "1",
		"unshare_newuser": "1", "unshare_newnet": "1", "unshare_none": "0", "clone_newnet": "1", "clone3": "38",
		"getpid": "0"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: errno %s, want %s", k, got[k], v)
		}
	}
	if got["mount"] == "38" || got["mount"] == "" {
		t.Errorf("mount: errno %q: the filter refused it, the container profile does not", got["mount"])
	}
	if got["threads"] == "" || got["threads"] == "0" {
		t.Errorf("no thread checked: %s", out)
	}
}

// Every denied call is a distinct syscall of this architecture, and one the container profile denies too.
func TestGuestDenied(t *testing.T) {
	prof, err := Native()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[uintptr]bool{}
	for _, d := range guestDenied {
		if seen[d.nr] || d.nr == unix.SYS_CLONE || d.nr == unix.SYS_UNSHARE {
			t.Errorf("%s (%d) listed twice, or also given an argument rule", d.name, d.nr)
		}
		seen[d.nr] = true
		if _, err := deniedErrno(prof, d.name); err != nil {
			t.Error(err)
		}
	}
	// A call the profile allows must not be denied in the guest.
	for _, name := range []string{"mount", "ptrace", "clone"} {
		if _, err := deniedErrno(prof, name); err == nil {
			t.Errorf("%s: the profile allows it, yet deniedErrno has an errno for it", name)
		}
	}
	errno := uint(5)
	if e, err := deniedErrno(&Seccomp{DefaultAction: "SCMP_ACT_ERRNO", DefaultErrnoRet: &errno}, "keyctl"); e != 5 || err != nil {
		t.Errorf("default: %d %v", e, err)
	}
	p, err := Guest()
	if err != nil {
		t.Fatal(err)
	}
	if len(p) > 255 {
		t.Errorf("%d instructions: jumps would not fit", len(p))
	}
}

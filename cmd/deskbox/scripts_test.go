package main

import (
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deskbox/internal/api"
	"deskbox/internal/fakert"
	"deskbox/internal/session"
)

// hack/hello-time.sh against deskboxd's own API and session manager on the fake runtime: one line per run with its
// boot's spans, then the p50 and p95 of each.
func TestHelloTime(t *testing.T) {
	for _, bin := range []string{"bash", "curl", "python3"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("no %s", bin)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "deskbox-hello-") // unix socket paths must stay short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	m, err := session.New(session.Config{Runtime: fakert.New(), Rootfs: "/r", GuestBin: "/g", StateDir: dir,
		MaxSessions: 2, ReadyWait: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	srv := httptest.NewServer((&api.Server{M: m}).Handler())
	t.Cleanup(srv.Close)
	cmd := exec.Command("bash", "../../hack/hello-time.sh", "3")
	cmd.Env = append(os.Environ(), "DESKBOX_API="+srv.URL)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	runs, sums := 0, map[string]bool{}
	for _, l := range strings.Split(string(out), "\n") {
		f := strings.Fields(l)
		switch {
		case len(f) == 6 && strings.HasPrefix(f[5], "dbx-"):
			runs++
		case strings.Contains(l, " n=3 p50 ") && strings.Contains(l, " p95 "):
			sums[strings.TrimSpace(l[:15])] = true
		}
	}
	if runs != 3 || !sums["start to hello"] || !sums["runtime_start"] || !sums["guest_hello"] {
		t.Errorf("%d runs, summaries %v:\n%s", runs, sums, out)
	}
	if ids := m.List(); len(ids) != 0 {
		t.Errorf("sessions left: %v", ids)
	}
}

// hack/clone-memory.sh's probe against a fake /proc and cgroup tree: it reads each deskbox VMM's guest memory, the one
// mapping of the guest's size, and skips every other process and mapping.
func TestCloneMemoryProbe(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	root := t.TempDir()
	write := func(p, s string) {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("proc/101/cmdline", "/usr/local/bin/firecracker\x00--id\x00dbx-a\x00--level\x00Warning\x00--api-sock\x00/s\x00")
	write("proc/101/smaps", `aaaa0000-aaab0000 r-xp 00000000 fe:01 1   /usr/local/bin/firecracker
Size:                 64 kB
Rss:                  64 kB
Pss:                  32 kB
Shared_Clean:         64 kB
Private_Dirty:         0 kB
ffff00000000-ffff40000000 rw-p 00000000 fe:01 2   /var/lib/deskbox/snapshot/dbx-t/mem
Size:            1048576 kB
Rss:              300000 kB
Pss:              150000 kB
Shared_Clean:     200000 kB
Shared_Dirty:          0 kB
Private_Clean:      2000 kB
Private_Dirty:     98000 kB
Anonymous:         98000 kB
AnonHugePages:         0 kB
ffff40000000-ffff40001000 rw-p 00000000 00:00 0
Size:                  4 kB
Rss:                   4 kB
Pss:                   4 kB
Private_Dirty:         4 kB
Anonymous:             4 kB
`)
	write("sys/fs/cgroup/deskbox/dbx-a/cpu.weight", "1\n")
	write("sys/fs/cgroup/deskbox/dbx-a/memory.current", "123456\n")
	write("proc/202/cmdline", "/usr/local/bin/firecracker\x00--api-sock\x00/tmp/x\x00") // not a sandbox's VMM
	write("proc/303/cmdline", "bash\x00")
	cmd := exec.Command("bash", "../../hack/clone-memory.sh", "probe", "1048576")
	cmd.Env = append(os.Environ(), "DESKBOX_PROBE_ROOT="+root)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	want := "dbx-a 1 300000 150000 200000 2000 98000 98000 123456"
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "sandbox") || strings.Join(strings.Fields(lines[1]), " ") != want {
		t.Errorf("probe printed:\n%s\nwant the header and %q", out, want)
	}
}

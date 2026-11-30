package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// cgroupDir makes a stand-in cgroup dir. On cgroupfs, rmdir ignores the interface files; here the test drops
// cgroup.events when the cgroup empties so the plain dir can be removed.
func cgroupDir(t *testing.T, populated bool) (dir, ev, kill string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "dbx-1")
	os.Mkdir(dir, 0o755)
	ev, kill = filepath.Join(dir, "cgroup.events"), filepath.Join(dir, "cgroup.kill")
	state := "populated 0\n"
	if populated {
		state = "populated 1\n"
	}
	os.WriteFile(ev, []byte(state), 0o644)
	os.WriteFile(kill, nil, 0o644)
	return
}

func TestRemoveCgroupWaitsForEmpty(t *testing.T) {
	dir, ev, kill := cgroupDir(t, true)
	go func() {
		time.Sleep(50 * time.Millisecond)
		os.Remove(kill)
		os.Remove(ev) // reading it now fails, which removeCgroup treats as empty
	}()
	start := time.Now()
	if err := removeCgroup(dir, 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 40*time.Millisecond {
		t.Fatal("removed before the cgroup emptied")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("dir left")
	}
}

func TestSetCPUWeight(t *testing.T) {
	dir, _, _ := cgroupDir(t, true)
	w := filepath.Join(dir, "cpu.weight")
	os.WriteFile(w, []byte("10000\n"), 0o644)
	if err := setCPUWeight(dir, 100); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(w); string(b) != "100" {
		t.Fatalf("cpu.weight %q, want the old value replaced", b)
	}
	// No cpu controller: an error, and no file made up in its place.
	os.Remove(w)
	if err := setCPUWeight(dir, 100); err == nil {
		t.Fatal("want an error without cpu.weight")
	}
	if _, err := os.Stat(w); !os.IsNotExist(err) {
		t.Fatalf("cpu.weight created: %v", err)
	}
	if err := setCPUWeight(filepath.Join(t.TempDir(), "gone"), 100); err == nil {
		t.Fatal("want an error for a missing cgroup")
	}
}

func TestRemoveCgroupKillsAndTimesOut(t *testing.T) {
	dir, _, kill := cgroupDir(t, true)
	if err := removeCgroup(dir, 50*time.Millisecond); err == nil {
		t.Fatal("want timeout error")
	}
	if b, _ := os.ReadFile(kill); string(b) != "1" {
		t.Fatalf("cgroup.kill got %q", b)
	}
	if err := removeCgroup(filepath.Join(t.TempDir(), "gone"), time.Second); err != nil {
		t.Fatalf("missing dir: %v", err)
	}
}

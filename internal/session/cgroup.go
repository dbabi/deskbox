package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// removeCgroup kills whatever is left in a sandbox's cgroup v2 dir, waits for it to empty, and removes it. A runtime's
// kill returns before the processes are gone, so an immediate rmdir fails with EBUSY.
func removeCgroup(dir string, wait time.Duration) error {
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	// Best effort, and never create the file: cgroup.kill is absent before Linux 5.14.
	if f, err := os.OpenFile(filepath.Join(dir, "cgroup.kill"), os.O_WRONLY, 0); err == nil {
		f.WriteString("1")
		f.Close()
	}
	end := time.Now().Add(wait)
	for {
		b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
		if err != nil || strings.Contains(string(b), "populated 0") {
			break
		}
		if time.Now().After(end) {
			return fmt.Errorf("cgroup %s still populated after %v", dir, wait)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

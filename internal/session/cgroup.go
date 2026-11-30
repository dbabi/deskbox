package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// setCPUWeight writes a sandbox cgroup's cpu.weight. It never creates the file: a missing one means the cgroup or its
// cpu controller is not there, and the caller must learn that the weight did not change. O_TRUNC does nothing on
// cgroupfs; on a plain file (tests) it keeps the old value's tail from staying behind.
func setCPUWeight(dir string, weight int) error {
	f, err := os.OpenFile(filepath.Join(dir, "cpu.weight"), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteString(strconv.Itoa(weight))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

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

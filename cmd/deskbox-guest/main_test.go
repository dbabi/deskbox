//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// The reaper collects every child of PID 1, so run must still get its own command's exit status while other
// children come and go.
func TestRunBesideReaper(t *testing.T) {
	reaper()
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			code := i % 3
			out, err := run("/bin/sh", "-c", fmt.Sprintf("echo %d; exit %d", i, code))
			var ee *exec.ExitError
			switch {
			case strings.TrimSpace(string(out)) != fmt.Sprint(i):
				errs <- fmt.Errorf("run %d: output %q", i, out)
			case code == 0 && err != nil:
				errs <- fmt.Errorf("run %d: %v", i, err)
			case code != 0 && (!errors.As(err, &ee) || ee.ExitCode() != code):
				errs <- fmt.Errorf("run %d: want exit %d, got %v", i, code, err)
			}
		}()
		go func() {
			defer wg.Done()
			if _, err := spawn(os.DevNull, "/bin/true"); err != nil { // the reaper collects these
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

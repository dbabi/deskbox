//go:build linux

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"deskbox/internal/cdp"
	"deskbox/internal/guest"
)

func TestBrowserArgs(t *testing.T) {
	args := browserArgs(1280, 800, startURL)
	pipe := false
	for _, a := range args {
		if a == "--remote-debugging-pipe" {
			pipe = true
		}
		// A debugging port would let any page that reaches the sandbox's loopback drive the browser.
		if strings.HasPrefix(a, "--remote-debugging-port") || strings.HasPrefix(a, "--remote-debugging-address") {
			t.Errorf("browser gets %s", a)
		}
	}
	if !pipe {
		t.Error("browser gets no --remote-debugging-pipe")
	}
	if args[len(args)-1] != startURL {
		t.Errorf("the url is not the last argument: %v", args)
	}
}

// fakeBrowser holds the browser's ends of a cdp.Pipe. It answers as chromium does with one tab open if answer is
// set, and reads without ever answering if not. Each method it reads goes to seen, if not nil.
func fakeBrowser(t *testing.T, answer bool, seen chan<- string) *cdp.Client {
	t.Helper()
	c, files, err := cdp.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	in, out := files[0], files[1]
	t.Cleanup(func() {
		c.Close()
		in.Close()
		out.Close()
	})
	go func() {
		br := bufio.NewReader(in)
		for {
			b, err := br.ReadBytes(0)
			if err != nil {
				return
			}
			var m struct {
				ID        uint64 `json:"id"`
				SessionID string `json:"sessionId"`
				Method    string `json:"method"`
			}
			json.Unmarshal(b[:len(b)-1], &m)
			if seen != nil {
				seen <- m.Method
			}
			if !answer {
				continue
			}
			res := `{"frameId":"T1","loaderId":"L1"}`
			switch m.Method {
			case "Target.getTargets":
				res = `{"targetInfos":[{"targetId":"T1","type":"page","url":"about:blank"}]}`
			case "Target.attachToTarget":
				res = `{"sessionId":"S1"}`
			}
			msg := fmt.Sprintf(`{"id":%d,"result":%s`, m.ID, res)
			if m.SessionID != "" {
				msg += fmt.Sprintf(`,"sessionId":%q`, m.SessionID)
			}
			if _, err := out.WriteString(msg + "}\x00"); err != nil {
				return
			}
		}
	}()
	return c
}

func TestDesktop(t *testing.T) {
	b, ok := desktop(nil, fakeBrowser(t, true, nil), 5*time.Second).(guest.Browser)
	if !ok {
		t.Fatal("the browser attached, but navigate does not use devtools")
	}
	if err := b.Navigate("http://a.test/"); err != nil {
		t.Fatal(err)
	}
	// A browser that never answers on the pipe: navigate types URLs from the start.
	if _, ok := desktop(nil, fakeBrowser(t, false, nil), 100*time.Millisecond).(guest.Browser); ok {
		t.Fatal("navigate uses devtools on a browser that never answered")
	}
}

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
			if _, err := spawn(os.DevNull, nil, "/bin/true"); err != nil { // the reaper collects these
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

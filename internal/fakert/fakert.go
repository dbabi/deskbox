// Package fakert is a fake OCI runtime for tests: instead of starting a container it plays deskbox-guest in-process.
package fakert

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"deskbox/internal/proto"
)

// Runtime is a fake session.Runtime that plays the guest in-process: it dials ctl.sock, says hello and answers actions.
type Runtime struct {
	Mu       sync.Mutex
	Conns    map[string]net.Conn // sandbox id -> its ctl connection
	dirs     map[string]string
	started  int
	Killed   []string
	Navs     map[string][]string // sandbox id -> URLs navigated to
	FailNext bool
	// CgroupRoot, if set before the first Start, gets a stand-in cgroup dir per sandbox, made at Start and removed at
	// Kill, holding the cpu.weight a real runtime would set from the bundle.
	CgroupRoot string
}

// New returns a fake runtime.
func New() *Runtime {
	return &Runtime{Conns: map[string]net.Conn{}, dirs: map[string]string{}, Navs: map[string][]string{}}
}

func (f *Runtime) Name() string { return "fake" }

func (f *Runtime) Start(_ context.Context, id, bundle string, _ io.Writer) error {
	f.Mu.Lock()
	if f.FailNext {
		f.FailNext = false
		f.Mu.Unlock()
		return errors.New("boom")
	}
	f.started++
	sock := filepath.Join(filepath.Dir(bundle), "sock")
	f.dirs[id] = sock
	f.Mu.Unlock()
	spec, err := os.ReadFile(filepath.Join(bundle, "config.json"))
	if err != nil {
		return err
	}
	if f.CgroupRoot != "" {
		if err := f.cgroup(id, spec); err != nil {
			return err
		}
	}
	c, err := net.Dial("unix", filepath.Join(sock, "ctl.sock"))
	if err != nil {
		return err
	}
	f.Mu.Lock()
	f.Conns[id] = c
	f.Mu.Unlock()
	go func() {
		proto.WriteMsg(c, proto.Hello{Width: 1280, Height: 800, BrowserMS: 5})
		for {
			var req proto.Request
			if err := proto.ReadMsg(c, &req, 1<<20); err != nil {
				return
			}
			resp := proto.Response{ID: req.ID}
			switch req.Action.Action {
			case "screenshot":
				resp.Image = []byte("png:" + id)
			case "navigate":
				f.Mu.Lock()
				f.Navs[id] = append(f.Navs[id], req.Action.URL)
				f.Mu.Unlock()
			case "bad":
				resp.Error = "unknown action"
			}
			proto.WriteMsg(c, resp)
		}
	}()
	return nil
}

// cgroup makes sandbox id's cgroup dir with the cpu.weight runc 1.1, crun 1.21 and runsc derive from the spec's
// cpu.shares on cgroup v2, or the kernel's default of 100 when the spec sets none.
func (f *Runtime) cgroup(id string, spec []byte) error {
	var s struct {
		Linux struct {
			Resources struct {
				CPU *struct {
					Shares uint64 `json:"shares"`
				} `json:"cpu"`
			} `json:"resources"`
		} `json:"linux"`
	}
	if err := json.Unmarshal(spec, &s); err != nil {
		return err
	}
	weight := uint64(100)
	if c := s.Linux.Resources.CPU; c != nil && c.Shares != 0 {
		weight = 1 + (c.Shares-2)*9999/262142
	}
	dir := filepath.Join(f.CgroupRoot, id)
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "cpu.weight"), []byte(strconv.FormatUint(weight, 10)+"\n"), 0o644)
}

// Weight is sandbox id's cpu.weight under CgroupRoot, or "" if it has none.
func (f *Runtime) Weight(id string) string {
	b, _ := os.ReadFile(filepath.Join(f.CgroupRoot, id, "cpu.weight"))
	return strings.TrimSpace(string(b))
}

func (f *Runtime) Kill(id string) error {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if c, ok := f.Conns[id]; ok {
		c.Close()
		delete(f.Conns, id)
	}
	f.Killed = append(f.Killed, id)
	if f.CgroupRoot != "" {
		os.RemoveAll(filepath.Join(f.CgroupRoot, id))
	}
	return nil
}

func (f *Runtime) Exec(_ context.Context, id string, argv []string) ([]byte, error) {
	return []byte(id + ":" + strings.Join(argv, " ")), nil
}

// Get fetches url through sandbox id's egress socket, as the guest's forwarder would.
func (f *Runtime) Get(t testing.TB, id, url string) (int, string) {
	t.Helper()
	f.Mu.Lock()
	sock := f.dirs[id]
	f.Mu.Unlock()
	c, err := net.Dial("unix", filepath.Join(sock, "egress.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n", url)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

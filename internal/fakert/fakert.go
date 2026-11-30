// Package fakert is a fake OCI runtime for tests: instead of starting a container it plays deskbox-guest in-process.
package fakert

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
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
	// Screen, if set, makes every screenshot's image (a PNG, say), called from each sandbox's goroutine. Unset, the
	// image is "png:<sandbox id>".
	Screen func() []byte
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
	if _, err := os.Stat(filepath.Join(bundle, "config.json")); err != nil {
		return err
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
				if f.Screen != nil {
					resp.Image = f.Screen()
				}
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

func (f *Runtime) Kill(id string) error {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if c, ok := f.Conns[id]; ok {
		c.Close()
		delete(f.Conns, id)
	}
	f.Killed = append(f.Killed, id)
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

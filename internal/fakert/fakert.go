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
	// Browse makes navigate fetch the URL through the sandbox's egress socket, as the browser would. Set it only
	// when the session policy maps the URL's host to a local upstream (Static), so no fetch leaves the machine.
	Browse bool
	// Shot is what screenshot returns for a sandbox; nil means "png:<sandbox id>".
	Shot func(id string) []byte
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
				f.Mu.Lock()
				shot := f.Shot
				f.Mu.Unlock()
				resp.Image = []byte("png:" + id)
				if shot != nil {
					resp.Image = shot(id)
				}
			case "cursor_position":
				resp.Cursor = []int{640, 400}
			case "navigate":
				f.Mu.Lock()
				f.Navs[id] = append(f.Navs[id], req.Action.URL)
				browse := f.Browse
				f.Mu.Unlock()
				if browse {
					fetch(sock, req.Action.URL) // a page that fails to load doesn't fail the navigation
				}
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
	code, body, err := fetch(sock, url)
	if err != nil {
		t.Fatal(err)
	}
	return code, body
}

// fetch GETs url through the egress socket in sock.
func fetch(sock, url string) (int, string, error) {
	c, err := net.Dial("unix", filepath.Join(sock, "egress.sock"))
	if err != nil {
		return 0, "", err
	}
	defer c.Close()
	fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n", url)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return 0, "", err
	}
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b), nil
}

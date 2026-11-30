// Package fakert is a fake OCI runtime for tests: instead of starting a container it plays deskbox-guest in-process.
package fakert

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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
	// Browse makes navigate fetch the URL through the sandbox's egress socket, as the browser would. Set it only
	// when the session policy maps the URL's host to a local upstream (Static), so no fetch leaves the machine.
	Browse bool
	// Shot is what screenshot returns for a sandbox; nil means "png:<sandbox id>".
	Shot func(id string) []byte
	// CtlSock and EgressSock, if set before the first Start, are the socket names the guest dials instead of ctl.sock
	// and egress.sock, as a runtime that is a session.SocketNamer has them.
	CtlSock, EgressSock string
}

func (f *Runtime) names() (ctl, egress string) {
	ctl, egress = "ctl.sock", "egress.sock"
	if f.CtlSock != "" {
		ctl, egress = f.CtlSock, f.EgressSock
	}
	return ctl, egress
}

// New returns a fake runtime.
func New() *Runtime {
	return &Runtime{Conns: map[string]net.Conn{}, dirs: map[string]string{}, Navs: map[string][]string{}}
}

func (f *Runtime) Name() string { return "fake" }

func (f *Runtime) Start(_ context.Context, id, bundle string, _ io.Writer) error {
	started := time.Now() // the hello's times count from here, as deskbox-guest's count from its own start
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
	ctl, egress := f.names()
	c, err := net.Dial("unix", filepath.Join(sock, ctl))
	if err != nil {
		return err
	}
	f.Mu.Lock()
	f.Conns[id] = c
	f.Mu.Unlock()
	go func() {
		up := time.Since(started).Milliseconds()
		proto.WriteMsg(c, proto.Hello{Width: 1280, Height: 800, XReadyMS: up / 3, BrowserMS: up / 2, HelloMS: up})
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
				resp.DevTools = true // as deskbox-guest answers when the browser took the URL over DevTools
				if browse {
					fetch(filepath.Join(sock, egress), req.Action.URL) // a page that fails to load doesn't fail the navigation
				}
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

// Client sends requests through sandbox id's egress socket, as the sandbox's browser does, CONNECT for HTTPS
// included. It trusts roots for TLS, as the browser trusts its NSS store.
func (f *Runtime) Client(id string, roots *x509.CertPool) *http.Client {
	_, egress := f.names()
	f.Mu.Lock()
	sock := filepath.Join(f.dirs[id], egress)
	f.Mu.Unlock()
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "egress.sock"}),
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", sock)
		},
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		DisableKeepAlives: true,
	}}
}

// Get fetches url through sandbox id's egress socket, as the guest's forwarder would.
func (f *Runtime) Get(t testing.TB, id, url string) (int, string) {
	t.Helper()
	_, egress := f.names()
	f.Mu.Lock()
	sock := filepath.Join(f.dirs[id], egress)
	f.Mu.Unlock()
	code, body, err := fetch(sock, url)
	if err != nil {
		t.Fatal(err)
	}
	return code, body
}

// fetch GETs url through the egress socket at sock.
func fetch(sock, url string) (int, string, error) {
	c, err := net.Dial("unix", sock)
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

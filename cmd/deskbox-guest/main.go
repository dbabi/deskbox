//go:build linux

// Command deskbox-guest is PID 1 inside a deskbox sandbox. It starts Xvfb and the browser, forwards the browser's
// proxy port to the host's egress socket, and runs the host's computer-use actions on the X display. It runs as the
// unprivileged session user with no capabilities; the host is its only peer.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"deskbox/internal/guest"
	"deskbox/internal/proto"
	"deskbox/internal/x11"
)

const (
	ctlSock    = "/run/deskbox/ctl.sock"
	egressSock = "/run/deskbox/egress.sock"
	proxyAddr  = "127.0.0.1:3128"
	display    = ":0"
	certutil   = "/usr/bin/certutil"
)

var start = time.Now()

func main() {
	w := flag.Int("width", 1280, "screen width")
	h := flag.Int("height", 800, "screen height")
	url := flag.String("url", "about:blank", "page the browser opens")
	browser := flag.String("browser", "/usr/bin/chromium", "browser binary")
	ca := flag.String("ca", "", "the sandbox CA's certificate, base64 DER: the browser trusts it for TLS")
	flag.Parse()
	log.SetPrefix("deskbox-guest: ")
	log.SetFlags(log.Lmicroseconds)

	watch := reaper()
	if err := forwardProxy(); err != nil {
		log.Fatal(err)
	}
	// The CA goes into the browser's certificate store while Xvfb starts; chromium reads the store as it starts.
	trusted := make(chan error, 1)
	go func() { trusted <- trustCA(*ca) }()
	xvfb, err := spawn("/tmp/xvfb.log", "/usr/bin/Xvfb", display, "-screen", "0", fmt.Sprintf("%dx%dx24", *w, *h),
		"-nolisten", "tcp", "-nolisten", "local", "-noreset")
	if err != nil {
		log.Fatal(err)
	}
	watch(xvfb, "Xvfb")
	d, err := waitX()
	if err != nil {
		log.Fatal(err)
	}
	xReady := time.Since(start)
	if err := <-trusted; err != nil {
		log.Fatal(err)
	}
	b, err := spawn("/tmp/browser.log", *browser, browserArgs(*w, *h, *url)...)
	if err != nil {
		log.Fatal(err)
	}
	watch(b, "browser")
	if err := waitWindow(d, *w/2); err != nil {
		log.Fatal(err)
	}
	hello := proto.Hello{Width: d.W, Height: d.H, XReadyMS: xReady.Milliseconds(), BrowserMS: time.Since(start).Milliseconds()}
	if err := serve(d, hello); err != nil {
		log.Fatal(err)
	}
}

func browserArgs(w, h int, url string) []string {
	return []string{
		// The container (namespaces, seccomp, no capabilities) is the sandbox; chromium's own needs userns.
		"--no-sandbox", "--test-type",
		"--proxy-server=http://" + proxyAddr,
		"--user-data-dir=/home/desk/.chromium",
		"--no-first-run", "--no-default-browser-check", "--disable-gpu", "--disable-dev-shm-usage",
		"--disable-background-networking", "--disable-component-update", "--disable-sync",
		"--disable-features=Translate,MediaRouter,OptimizationHints",
		"--password-store=basic", "--use-mock-keychain",
		"--window-position=0,0", fmt.Sprintf("--window-size=%d,%d", w, h),
		url,
	}
}

// spawn starts a child with its output in logPath. The reaper collects it.
func spawn(logPath, bin string, args ...string) (int, error) {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	c := exec.Command(bin, args...)
	c.Stdout, c.Stderr = f, f
	c.Env = append(os.Environ(), "DISPLAY="+display)
	if err := c.Start(); err != nil {
		return 0, err
	}
	return c.Process.Pid, nil
}

// reaping is held for reading while a command started by run is going, and for writing while the reaper collects
// children. The reaper waits for any child, so without it the reaper could take the exit status os/exec waits for.
var reaping sync.RWMutex

// reaper reaps every child, as PID 1 must, and exits if a watched one dies.
func reaper() func(pid int, name string) {
	var mu sync.Mutex
	watched := map[int]string{}
	ch := make(chan os.Signal, 16)
	signal.Notify(ch, syscall.SIGCHLD)
	go func() {
		for range ch {
			reaping.Lock()
			for {
				var ws syscall.WaitStatus
				pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
				if pid <= 0 || err != nil {
					break
				}
				mu.Lock()
				name, ok := watched[pid]
				mu.Unlock()
				if ok {
					log.Fatalf("%s (pid %d) exited: %v", name, pid, ws)
				}
			}
			reaping.Unlock()
		}
	}()
	return func(pid int, name string) {
		mu.Lock()
		watched[pid] = name
		mu.Unlock()
	}
}

// run runs a short command to the end and returns its combined output. Other children's exits wait until it is done.
func run(bin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reaping.RLock()
	defer reaping.RUnlock()
	return exec.CommandContext(ctx, bin, args...).CombinedOutput()
}

// trustCA puts the sandbox CA's certificate, base64 DER from deskboxd, in the browser's certificate store.
func trustCA(b64 string) error {
	if b64 == "" {
		return nil
	}
	der, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return fmt.Errorf("ca: %w", err)
	}
	return guest.TrustCA(os.Getenv("HOME"), der, func(args ...string) error {
		if out, err := run(certutil, args...); err != nil {
			return fmt.Errorf("%s: %v: %s", certutil, err, bytes.TrimSpace(out))
		}
		return nil
	})
}

func waitX() (*x11.Display, error) {
	deadline := time.Now().Add(20 * time.Second)
	for {
		d, err := x11.Open(display)
		if err == nil {
			return d, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("x server: %w", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitWindow(d *x11.Display, minW int) error {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		ws, err := d.TopLevels()
		if err != nil {
			return err
		}
		for _, w := range ws {
			if w.W >= minW {
				return nil
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("browser window never mapped")
}

// forwardProxy listens on the browser's proxy port and pipes each connection to the host's egress socket. The
// sandbox has no other network: this socket is its only way out, and the host decides what passes.
func forwardProxy() error {
	l, err := net.Listen("tcp", proxyAddr)
	if err != nil {
		return err
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				log.Printf("proxy accept: %v", err)
				return
			}
			go pipe(c)
		}
	}()
	return nil
}

func pipe(c net.Conn) {
	defer c.Close()
	u, err := net.Dial("unix", egressSock)
	if err != nil {
		log.Printf("egress dial: %v", err)
		return
	}
	defer u.Close()
	done := make(chan struct{})
	go func() {
		io.Copy(u, c)
		u.(*net.UnixConn).CloseWrite()
		close(done)
	}()
	io.Copy(c, u)
	c.(*net.TCPConn).CloseWrite()
	<-done
}

// serve dials the host and runs its requests in order until the host hangs up.
func serve(d *x11.Display, hello proto.Hello) error {
	c, err := net.Dial("unix", ctlSock)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := proto.WriteMsg(c, hello); err != nil {
		return err
	}
	for {
		var req proto.Request
		if err := proto.ReadMsg(c, &req, 1<<20); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		resp, err := guest.Run(d, req.Action, time.Sleep)
		resp.ID = req.ID
		if err != nil {
			resp.Error = err.Error()
		}
		if err := proto.WriteMsg(c, resp); err != nil {
			return err
		}
	}
}

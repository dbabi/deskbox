//go:build linux

// Command deskbox-guest is PID 1 inside a deskbox sandbox. It starts Xvfb and the browser, forwards the browser's
// proxy port to the host's egress socket, and runs the host's computer-use actions on the X display. It runs as the
// unprivileged session user with no capabilities; the host is its only peer.
package main

import (
	"encoding/json"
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
	"deskbox/internal/probe"
	"deskbox/internal/proto"
	"deskbox/internal/x11"
)

const (
	ctlSock    = "/run/deskbox/ctl.sock"
	egressSock = "/run/deskbox/egress.sock"
	proxyAddr  = "127.0.0.1:3128"
	display    = ":0"
)

var start = time.Now()

func main() {
	// `deskbox-guest probe` runs the escape-probe suite and prints its JSON report. The host execs it inside a
	// live sandbox (the guest binary is already mounted there), so the probes run under the sandbox's seccomp
	// filter, empty capabilities and namespaces. It exits non-zero unless every probe was refused as expected.
	if len(os.Args) > 1 && os.Args[1] == "probe" {
		// The probes assume the sandbox's unprivileged context. Run as root or with capabilities, some would act
		// for real (kexec unload, module load); refuse rather than run them privileged.
		if why, priv := probe.Privileged(); priv {
			fmt.Fprintln(os.Stderr, "deskbox-guest probe: refusing to run "+why)
			os.Exit(2)
		}
		rep := probe.Run()
		b, _ := json.Marshal(rep)
		os.Stdout.Write(append(b, '\n'))
		if !rep.Pass {
			os.Exit(1)
		}
		return
	}

	w := flag.Int("width", 1280, "screen width")
	h := flag.Int("height", 800, "screen height")
	url := flag.String("url", "about:blank", "page the browser opens")
	browser := flag.String("browser", "/usr/bin/chromium", "browser binary")
	flag.Parse()
	log.SetPrefix("deskbox-guest: ")
	log.SetFlags(log.Lmicroseconds)

	watch := reaper()
	if err := forwardProxy(); err != nil {
		log.Fatal(err)
	}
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

// reaper reaps every child, as PID 1 must, and exits if a watched one dies.
func reaper() func(pid int, name string) {
	var mu sync.Mutex
	watched := map[int]string{}
	ch := make(chan os.Signal, 16)
	signal.Notify(ch, syscall.SIGCHLD)
	go func() {
		for range ch {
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
		}
	}()
	return func(pid int, name string) {
		mu.Lock()
		watched[pid] = name
		mu.Unlock()
	}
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

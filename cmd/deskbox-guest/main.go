//go:build linux

// Command deskbox-guest is PID 1 inside a deskbox sandbox. It starts Xvfb and the browser, forwards the browser's
// proxy port to the host's egress socket, and runs the host's computer-use actions on the X display. It runs as the
// unprivileged session user with no capabilities; the host is its only peer. It opens pages over the browser's
// DevTools pipe: two anonymous pipes with no network address, which other processes of the session user can still
// reach through /proc (see internal/cdp).
//
// With --microvm it is a Firecracker microVM's init instead: it sets the VM up as root, drops to the session user
// (microvm.go), and reaches the host over vsock rather than Unix sockets. With --snapshot too, it outlives a restore
// from a snapshot of it: it takes the host's clock, a seed for its kernel's random number generator and its sandbox's
// own CA from the host, then dials the host again.
package main

import (
	"bytes"
	"context"
	"encoding/base64"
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

	"deskbox/internal/cdp"
	"deskbox/internal/guest"
	"deskbox/internal/probe"
	"deskbox/internal/proto"
	"deskbox/internal/vsock"
	"deskbox/internal/x11"
)

const (
	ctlSock    = "/run/deskbox/ctl.sock"
	egressSock = "/run/deskbox/egress.sock"
	proxyAddr  = "127.0.0.1:3128"
	display    = ":0"
	certutil   = "/usr/bin/certutil"
	// startURL is not about:blank: chromium focuses the address bar when it starts there, and a DevTools navigation
	// leaves focus where it is, so an agent's first keys would land in the address bar. From data:, the page has focus
	// and keeps it across DevTools navigations.
	startURL = "data:,"
)

var start = time.Now()

// How the guest reaches deskboxd: by default the Unix sockets an OCI runtime bind-mounts in; in a microVM, vsock.
var (
	dialCtl    = func() (net.Conn, error) { return net.Dial("unix", ctlSock) }
	dialEgress = func() (net.Conn, error) { return net.Dial("unix", egressSock) }
)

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
	url := flag.String("url", startURL, "page the browser opens")
	browserBin := flag.String("browser", "/usr/bin/chromium", "browser binary")
	ca := flag.String("ca", "", "the sandbox CA's certificate, base64 DER: the browser trusts it for TLS")
	micro := flag.Bool("microvm", false, "run as a Firecracker microVM's init: set it up as root, drop to the session "+
		"user, reach the host over vsock")
	allowExec := flag.Bool("allow-exec", false, "microVM: run the host's commands on the exec port (isolation tests only)")
	pids := flag.Uint64("pids", 0, "microVM: most tasks the session user may have (RLIMIT_NPROC), the container's pids.max")
	snapshot := flag.Bool("snapshot", false, "microVM: the VM may be snapshotted: once restored, take the host's clock, a "+
		"seed and the sandbox's CA on the restore port, then dial the host again")
	flag.Parse()
	log.SetPrefix("deskbox-guest: ")
	log.SetFlags(log.Lmicroseconds)

	if (*allowExec || *pids != 0 || *snapshot) && !*micro {
		log.Fatal("--allow-exec, --pids and --snapshot are for --microvm: in a container the runtime runs commands, its " +
			"cgroup limits tasks, and nothing is snapshotted")
	}
	var restored chan struct{}
	if *micro {
		if err := microVM(*pids, *snapshot); err != nil {
			log.Fatal(err)
		}
		dialCtl, dialEgress = vsockHost()
		if *allowExec {
			l, err := vsock.Listen(vsock.Any, proto.ExecPort)
			if err != nil {
				log.Fatal(err)
			}
			go serveExec(l)
		}
		if *snapshot {
			// A restore must log one more reseed at a new VM generation ID than the kernel has by now (applyRestore).
			forks, err := vmForks()
			if err != nil {
				log.Fatal(err)
			}
			// Listening before the snapshot: a guest's listeners outlive its restore, its connections do not.
			l, err := vsock.Listen(vsock.Any, proto.RestorePort)
			if err != nil {
				log.Fatal(err)
			}
			restored = make(chan struct{}, 1)
			go serveRestore(func() (net.Conn, error) { return l.Accept() }, func(raw json.RawMessage, m proto.Restore) error {
				return applyRestore(os.Getenv("HOME"), raw, m, forks, runCertutil, restored)
			})
		}
	}
	watch := reaper()
	if err := forwardProxy(); err != nil {
		log.Fatal(err)
	}
	// The CA goes into the browser's certificate store while Xvfb starts; chromium reads the store as it starts.
	trusted := make(chan error, 1)
	go func() {
		t0 := time.Now()
		err := trustCA(*ca)
		if err == nil && *ca != "" {
			log.Printf("ca: in the NSS store in %v", time.Since(t0).Round(time.Microsecond))
		}
		trusted <- err
	}()
	xvfb, err := spawn("/tmp/xvfb.log", nil, "/usr/bin/Xvfb", display, "-screen", "0", fmt.Sprintf("%dx%dx24", *w, *h),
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
	browser, ends, err := cdp.Pipe()
	if err != nil {
		log.Fatal(err)
	}
	b, err := spawn("/tmp/browser.log", ends, *browserBin, browserArgs(*w, *h, *url)...)
	for _, f := range ends {
		f.Close() // the browser has its own copies; ours would hide its exit from the client
	}
	if err != nil {
		log.Fatal(err)
	}
	watch(b, "browser")
	if err := waitWindow(d, *w/2); err != nil {
		log.Fatal(err)
	}
	browserMS := time.Since(start).Milliseconds()
	// Attached before the hello, so a warm sandbox is ready to navigate; HelloMS lets the host place the guest's times.
	desk := desktop(d, browser, guest.DevToolsStart)
	hello := proto.Hello{Width: d.W, Height: d.H, XReadyMS: xReady.Milliseconds(), BrowserMS: browserMS}
	if err := serve(desk, hello, restored); err != nil {
		log.Fatal(err)
	}
}

// desktop is what actions run on: the X display, and the browser's DevTools pipe for navigate if the browser attaches
// within wait. If it does not, navigate types URLs, as before the pipe, rather than wait on a browser that never
// answers at every navigate.
func desktop(d *x11.Display, c *cdp.Client, wait time.Duration) guest.Desktop {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	t0 := time.Now()
	if err := c.Attach(ctx); err != nil {
		log.Printf("devtools: %v; navigate types urls", err)
		return d
	}
	log.Printf("devtools: attached to the tab in %v", time.Since(t0).Round(time.Microsecond))
	return devtools{d, c}
}

// devtools is the X display with navigate over DevTools.
type devtools struct {
	*x11.Display
	c *cdp.Client
}

// restoreAttach bounds the attach after a restore. A clone runs its vCPUs flat out for its first seconds, a minute on a
// loaded host, and its browser answers DevTools late until then: waiting for the answer before the hello keeps that
// wait out of the session's first navigate. It stays well inside the host's 60 s for the hello.
const restoreAttach = 30 * time.Second

// reattach attaches to the browser's tab again within wait, as desktop does at boot. A guest restored from a snapshot
// does it before its new hello: its browser's first DevTools exchange after a restore took longer than navigate's
// 2 s under nested virtualization, and the URL typed instead was lost (results/firecracker/snapshot/).
func (d devtools) reattach(wait time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	t0 := time.Now()
	if err := d.c.Attach(ctx); err != nil {
		log.Printf("devtools: after the restore: %v", err)
		return
	}
	log.Printf("devtools: attached again after the restore in %v", time.Since(t0).Round(time.Microsecond))
}

// Navigate opens url over DevTools. An error sends the navigate action to the keyboard.
func (d devtools) Navigate(url string) error {
	ctx, cancel := context.WithTimeout(context.Background(), guest.DevToolsWait)
	defer cancel()
	t0 := time.Now()
	if err := d.c.Navigate(ctx, url); err != nil {
		log.Printf("navigate: devtools: %v; typing the url", err)
		return err
	}
	log.Printf("navigate: devtools in %v", time.Since(t0).Round(time.Microsecond))
	return nil
}

func browserArgs(w, h int, url string) []string {
	return []string{
		// The container (namespaces, seccomp, no capabilities) is the sandbox; chromium's own needs userns.
		"--no-sandbox", "--test-type",
		// DevTools on fds 3 and 4 (cdp.Pipe). Never a TCP port: pages in this browser can reach its loopback, which
		// chromium does not send through the proxy.
		"--remote-debugging-pipe",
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

// spawn starts a child with its output in logPath and extra as its fds 3 and up. The reaper collects it.
func spawn(logPath string, extra []*os.File, bin string, args ...string) (int, error) {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	c := exec.Command(bin, args...)
	c.Stdout, c.Stderr = f, f
	c.ExtraFiles = extra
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
// Its limit is the host's for a guest's hello, and for a restore: certutil in a guest just restored from a snapshot
// took tens of seconds under nested virtualization (results/firecracker/snapshot/).
func run(bin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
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
	return guest.TrustCA(os.Getenv("HOME"), der, runCertutil)
}

// runCertutil runs certutil with args to the end.
func runCertutil(args ...string) error {
	if out, err := run(certutil, args...); err != nil {
		return fmt.Errorf("%s: %v: %s", certutil, err, bytes.TrimSpace(out))
	}
	return nil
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
	u, err := dialEgress()
	if err != nil {
		log.Printf("egress dial: %v", err)
		return
	}
	defer u.Close()
	done := make(chan struct{})
	go func() {
		w := &hostWriter{Writer: u}
		io.Copy(w, c)
		switch hc, ok := u.(interface{ CloseWrite() error }); {
		case w.failed:
			// The host stopped taking bytes: it has shut the conn down, as Firecracker does both ways at the proxy's
			// half-close, and what it sent before is still to be read. Keep taking what the browser sends, so that the
			// end of c is a FIN after all of that, not a reset over unread bytes that drops what is still on its way.
			io.Copy(io.Discard, c)
		case ok:
			// The browser is done sending, or gone. A Unix socket passes that on as a half-close.
			hc.CloseWrite()
		default:
			// A vsock conn has no half-close that reaches the host, so it ends whole, or the proxy would wait on it.
			u.Close()
		}
		close(done)
	}()
	io.Copy(c, u)
	c.(*net.TCPConn).CloseWrite()
	<-done
}

// hostWriter tells a copy that ended on a failed write to the host from one that ended on the browser's side.
type hostWriter struct {
	io.Writer
	failed bool
}

func (w *hostWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.failed = w.failed || err != nil
	return n, err
}

// ctl is the guest's connection to the host, which a restore drops.
var ctl struct {
	sync.Mutex
	c net.Conn
}

// dropCtl closes the guest's connection to the host, so serve dials again.
func dropCtl() {
	ctl.Lock()
	defer ctl.Unlock()
	if ctl.c != nil {
		ctl.c.Close()
	}
}

// serve dials the host, says hello and runs the host's requests in order until the host hangs up. In a microVM that
// may be snapshotted (restored is not nil), a restore resets the connection, and a clone's would be its template's
// anyway: serve waits until the host has restored this guest, attaches to the browser again, then dials again and
// says hello again.
func serve(d guest.Desktop, hello proto.Hello, restored <-chan struct{}) error {
	for {
		err := serveConn(d, hello)
		if restored == nil {
			return err
		}
		log.Printf("ctl: %v; waiting for a restore", err)
		<-restored
		if dt, ok := d.(devtools); ok {
			dt.reattach(restoreAttach)
		}
	}
}

// serveConn is one connection to the host: the hello, stamped as it goes, then the host's requests.
func serveConn(d guest.Desktop, hello proto.Hello) error {
	c, err := dialCtl()
	if err != nil {
		return err
	}
	defer c.Close()
	ctl.Lock()
	ctl.c = c
	ctl.Unlock()
	hello.HelloMS = time.Since(start).Milliseconds()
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

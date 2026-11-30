//go:build linux

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"deskbox/internal/egress"
	"deskbox/internal/oci"
	"deskbox/internal/proto"
	"deskbox/internal/vsock"
)

func TestMountFlags(t *testing.T) {
	flags, data := mountFlags([]string{"nosuid", "nodev", "mode=700", "uid=1000", "ro", "size=536870912"})
	if flags != unix.MS_NOSUID|unix.MS_NODEV|unix.MS_RDONLY || data != "mode=700,uid=1000,size=536870912" {
		t.Errorf("flags %#x data %q", flags, data)
	}
	// Every option the sandbox's mounts use is either a flag or one its filesystem takes as data.
	for _, m := range oci.Mounts {
		_, data := mountFlags(m.Options)
		for _, d := range strings.Split(data, ",") {
			if d != "" && !strings.Contains(d, "=") && d != "newinstance" {
				t.Errorf("%s: %q would reach the filesystem as data", m.Destination, d)
			}
		}
	}
}

const dropped = "Name:\tdeskbox-guest\nUid:\t1000\t1000\t1000\t1000\nGid:\t1000\t1000\t1000\t1000\n" +
	"CapInh:\t0000000000000000\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\n" +
	"CapBnd:\t0000000000000000\nCapAmb:\t0000000000000000\nNoNewPrivs:\t1\nSeccomp:\t2\nSeccomp_filters:\t1\n"

func TestCheckDropped(t *testing.T) {
	if err := checkDropped(dropped); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][2]string{
		{"Uid:\t1000\t1000\t1000\t1000", "Uid:\t1000\t0\t1000\t1000"},
		{"Gid:\t1000\t1000\t1000\t1000", "Gid:\t0\t0\t0\t0"},
		{"CapBnd:\t0000000000000000", "CapBnd:\t000001ffffffffff"},
		{"CapEff:\t0000000000000000", "CapEff:\t0000000000200000"},
		{"NoNewPrivs:\t1", "NoNewPrivs:\t0"},
		{"Seccomp:\t2", "Seccomp:\t0"},
		{"CapAmb:\t0000000000000000\n", ""},
	} {
		if err := checkDropped(strings.Replace(dropped, bad[0], bad[1], 1)); err == nil {
			t.Errorf("%q passed", bad[1])
		}
	}
}

func TestRunExec(t *testing.T) {
	dir := t.TempDir()
	res := runExec(dir, []string{"sh", "-c", "echo hi; echo err >&2; exit 3"})
	if res.ExitCode != 3 || string(res.Output) != "hi\nerr\n" {
		t.Errorf("%d %q", res.ExitCode, res.Output)
	}
	if res := runExec(dir, []string{"deskbox-no-such-command"}); res.ExitCode != 127 || len(res.Output) == 0 {
		t.Errorf("missing command: %d %q", res.ExitCode, res.Output)
	}
	if res := runExec(dir, []string{"sh", "-c", "kill -9 $$"}); res.ExitCode != 128+9 {
		t.Errorf("killed: %d", res.ExitCode)
	}
	if res := runExec(dir, []string{"pwd"}); strings.TrimSpace(string(res.Output)) != dir {
		t.Errorf("ran in %q, not %s", res.Output, dir)
	}
	big := runExec(dir, []string{"head", "-c", "3000000", "/dev/zero"})
	if big.ExitCode != 0 || len(big.Output) != execOutput {
		t.Errorf("3 MB of output: exit %d, kept %d bytes", big.ExitCode, len(big.Output))
	}
	// A child left behind with the output open: the exec ends execOrphan after the command, not with the child, so
	// the reaper and the next exec don't wait on it.
	t0 := time.Now()
	res = runExec(dir, []string{"sh", "-c", "sleep 30 & echo $!"})
	took := time.Since(t0)
	if pid, err := strconv.Atoi(strings.TrimSpace(string(res.Output))); err == nil {
		syscall.Kill(pid, syscall.SIGKILL)
	}
	if res.ExitCode != 0 || took > execOrphan+5*time.Second {
		t.Errorf("a background child holding the output: exit %d %q after %v", res.ExitCode, res.Output, took)
	}
}

// noHalfClose is an egress conn with no CloseWrite, like a vsock conn.
type noHalfClose struct{ net.Conn }

// The host stops taking bytes before the browser is done, as Firecracker shuts a vsock conn down whole when the proxy
// half-closes it. The browser still gets everything the host sent, though its next write fails in the guest.
func TestPipeHostShutsDownFirst(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "egress.sock")
	host, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	old := dialEgress
	defer func() { dialEgress = old }()
	dialEgress = func() (net.Conn, error) {
		c, err := net.Dial("unix", sock)
		return noHalfClose{c}, err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	browser, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	accepted, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	// Small TCP buffers, so most of the answer is still in the egress conn when the host goes away.
	browser.(*net.TCPConn).SetReadBuffer(16 << 10)
	accepted.(*net.TCPConn).SetWriteBuffer(16 << 10)
	done := make(chan struct{})
	go func() { pipe(accepted); close(done) }()
	h, err := host.Accept()
	if err != nil {
		t.Fatal(err)
	}
	browser.Write([]byte("GET / HTTP/1.1\r\n\r\n"))
	// Far more than the TCP buffers hold, and all of it sent before the host goes, so never more than the host's
	// socket takes without a reader: half its send buffer, 208 KiB where wmem_max is the usual 208 KiB.
	uc := h.(*net.UnixConn)
	uc.SetWriteBuffer(1 << 20)
	sndbuf := 0
	if raw, err := uc.SyscallConn(); err == nil {
		raw.Control(func(fd uintptr) { sndbuf, _ = unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_SNDBUF) })
	}
	if sndbuf/2 < 128<<10 {
		t.Skipf("the host's send buffer is %d bytes: too small to leave most of the answer in the egress conn", sndbuf)
	}
	answer := bytes.Repeat([]byte("x"), min(256<<10, sndbuf/2))
	if _, err := h.Write(answer); err != nil {
		t.Fatal(err)
	}
	h.Close()
	time.Sleep(50 * time.Millisecond)
	browser.Write([]byte("more")) // a window update or ping ack, say: the guest's write of it to the host fails
	time.Sleep(50 * time.Millisecond)
	browser.SetReadDeadline(time.Now().Add(10 * time.Second))
	got, err := io.ReadAll(browser)
	if err != nil || len(got) != len(answer) {
		t.Fatalf("the browser read %d of %d bytes, %v", len(got), len(answer), err)
	}
	browser.Close() // as a browser does at the end of the stream
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pipe still running after both ends closed")
	}
}

// The exec port serves only the host. A guest process can reach it over the local transport where the guest kernel
// has one; it is hung up on, and nothing runs.
func TestServeExecHostOnly(t *testing.T) {
	const port = 52393
	l, err := vsock.Listen(vsock.Local, port) // never Any: a listener the machine outside could reach
	if err != nil {
		t.Skipf("no local vsock transport: %v", err)
	}
	defer l.Close()
	go serveExec(l)
	c, err := vsock.Dial(vsock.Local, port)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	marker := filepath.Join(t.TempDir(), "ran")
	proto.WriteMsg(c, proto.Exec{Argv: []string{"touch", marker}})
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	var res proto.ExecResult
	err = proto.ReadMsg(c, &res, 1<<20)
	if err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("a peer on CID %d: %+v %v, want a hang-up", vsock.Local, res, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the command ran")
	}
}

// With no half-close, the egress conn ends whole once the browser is done, so the proxy sees the end.
func TestPipeWithoutHalfClose(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "egress.sock")
	host, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	old := dialEgress
	defer func() { dialEgress = old }()
	dialEgress = func() (net.Conn, error) {
		c, err := net.Dial("unix", sock)
		return noHalfClose{c}, err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	browser, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	accepted, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { pipe(accepted); close(done) }()
	h, err := host.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	browser.Write([]byte("GET / HTTP/1.1\r\n\r\n"))
	browser.Close()
	h.SetReadDeadline(time.Now().Add(5 * time.Second))
	got, err := io.ReadAll(h)
	if err != nil || string(got) != "GET / HTTP/1.1\r\n\r\n" {
		t.Fatalf("the proxy read %q, %v: it never saw the end", got, err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("pipe still running after both ends closed")
	}
}

// One restore message per connection: the guest answers with apply's error, a message it can't read gets an error,
// and one over the cap gets no answer at all.
func TestRestore(t *testing.T) {
	ask := func(msg any, apply func(json.RawMessage, proto.Restore) error) (proto.Restored, error) {
		host, g := net.Pipe()
		defer host.Close()
		go func() { restore(g, apply); g.Close() }()
		host.SetDeadline(time.Now().Add(5 * time.Second))
		if b, ok := msg.([]byte); ok {
			host.Write(b)
		} else if err := proto.WriteMsg(host, msg); err != nil {
			return proto.Restored{}, err
		}
		var res proto.Restored
		return res, proto.ReadMsg(host, &res, 4096)
	}
	var got json.RawMessage
	res, err := ask(proto.Restore{CA: []byte("ABC")}, func(raw json.RawMessage, m proto.Restore) error {
		got = raw
		if string(m.CA) != "ABC" {
			return errors.New("wrong CA")
		}
		return nil
	})
	if err != nil || res.Error != "" || string(got) != `{"ca":"QUJD"}` {
		t.Errorf("%+v %v, applied %s", res, err, got)
	}
	never := func(json.RawMessage, proto.Restore) error { t.Error("applied"); return nil }
	if res, err := ask(proto.Restore{}, func(json.RawMessage, proto.Restore) error { return errors.New("nss: boom") }); err != nil ||
		res.Error != "nss: boom" {
		t.Errorf("a failed apply: %+v %v", res, err)
	}
	if res, err := ask("not an object", never); err != nil || res.Error == "" {
		t.Errorf("not a restore message: %+v %v", res, err)
	}
	if _, err := ask([]byte{0, 1, 0, 1}, never); err == nil {
		t.Error("a message over the cap got an answer")
	}
}

// fromCID is a connection as a vsock listener would give it, from a peer on cid.
type fromCID struct {
	net.Conn
	cid uint32
}

func (c fromCID) RemoteAddr() net.Addr { return vsock.Addr{CID: c.cid, Port: 52394} }

// The restore port serves only the host. A guest process can reach it over the local transport where the guest kernel
// has one; it is hung up on, and nothing is applied. The host's message, on the next connection, is.
func TestServeRestoreHostOnly(t *testing.T) {
	conns := make(chan net.Conn, 2)
	dial := func(cid uint32) net.Conn {
		peer, g := net.Pipe()
		t.Cleanup(func() { peer.Close() })
		peer.SetDeadline(time.Now().Add(5 * time.Second))
		conns <- fromCID{g, cid}
		return peer
	}
	applied := make(chan proto.Restore, 2)
	go serveRestore(func() (net.Conn, error) {
		c, ok := <-conns
		if !ok {
			return nil, net.ErrClosed
		}
		return c, nil
	}, func(_ json.RawMessage, m proto.Restore) error { applied <- m; return nil })
	defer close(conns)

	local := dial(vsock.Local)
	go proto.WriteMsg(local, proto.Restore{CA: []byte("local")})
	var res proto.Restored
	if err := proto.ReadMsg(local, &res, 4096); err == nil || errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("a peer on CID %d: %+v %v, want a hang-up", vsock.Local, res, err)
	}
	host := dial(vsock.Host)
	if err := proto.WriteMsg(host, proto.Restore{CA: []byte("host")}); err != nil {
		t.Fatal(err)
	}
	if err := proto.ReadMsg(host, &res, 4096); err != nil || res.Error != "" {
		t.Fatalf("the host: %+v %v", res, err)
	}
	if m := <-applied; string(m.CA) != "host" || len(applied) != 0 {
		t.Errorf("applied %q, then %d more", m.CA, len(applied))
	}
}

// Applied, a restore swaps the CA in the browser's store, keeps the message as it came, drops the connection to the
// template's host and tells serve to dial again. A swap that fails does none of the rest.
func TestApplyRestore(t *testing.T) {
	ca, err := egress.NewCA("deskbox test")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	host, g := net.Pipe()
	defer host.Close()
	ctl.Lock()
	ctl.c = g
	ctl.Unlock()
	raw, _ := json.Marshal(proto.Restore{CA: ca.Cert.Raw})
	var calls []string
	certutil := func(args ...string) error { calls = append(calls, args[0]); return nil }
	restored := make(chan struct{}, 1)
	if err := applyRestore(home, raw, proto.Restore{CA: ca.Cert.Raw}, certutil, restored); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, " ") != "-D -A" {
		t.Errorf("certutil %v", calls)
	}
	if b, err := os.ReadFile(filepath.Join(home, restoreRecord)); err != nil || !bytes.Equal(b, raw) {
		t.Errorf("record %q %v", b, err)
	}
	host.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := host.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("the old connection after the restore: %v, want it closed", err)
	}
	select {
	case <-restored:
	default:
		t.Error("serve not told to dial again")
	}
	home = t.TempDir()
	fail := func(...string) error { return errors.New("boom") }
	if err := applyRestore(home, raw, proto.Restore{CA: ca.Cert.Raw}, fail, restored); err == nil {
		t.Error("a failed swap applied")
	}
	if _, err := os.Stat(filepath.Join(home, restoreRecord)); !os.IsNotExist(err) || len(restored) != 0 {
		t.Errorf("a failed swap kept the message (%v) or told serve to dial (%d)", err, len(restored))
	}
}

// After a restore, serve attaches to the browser again, then dials the host again and says hello again, whether the
// old connection ended on its own or a restore dropped it. Without a restore channel, as in a container or a microVM
// that is never snapshotted, serve returns once the host hangs up.
func TestServeAfterRestore(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "ctl.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	old := dialCtl
	defer func() { dialCtl = old }()
	dialCtl = func() (net.Conn, error) { return net.Dial("unix", sock) }
	hello := func() (net.Conn, proto.Hello) {
		t.Helper()
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(5 * time.Second))
		var h proto.Hello
		if err := proto.ReadMsg(c, &h, 4096); err != nil {
			t.Fatal(err)
		}
		return c, h
	}
	seen := make(chan string, 16)
	d := desktop(nil, fakeBrowser(t, true, seen), 5*time.Second)
	for len(seen) > 0 {
		<-seen // the attach at boot
	}
	restored := make(chan struct{}, 1)
	go serve(d, proto.Hello{Width: 1280, Height: 800}, restored)
	c1, h1 := hello()
	c1.Close() // as a restore resets it
	if len(seen) != 0 {
		t.Errorf("a DevTools exchange before the restore: %s", <-seen)
	}
	restored <- struct{}{}
	c2, h2 := hello()
	defer c2.Close()
	if h2.Width != 1280 || h2.HelloMS < h1.HelloMS {
		t.Errorf("hellos %+v then %+v", h1, h2)
	}
	if len(seen) != 1 || <-seen != "Target.getTargets" {
		t.Error("no DevTools exchange between the restore and the hello")
	}
	dropCtl() // the restore message came first: the connection is still up
	restored <- struct{}{}
	c3, _ := hello()
	defer c3.Close()

	done := make(chan error, 1)
	go func() { done <- serve(nil, proto.Hello{}, nil) }()
	c4, _ := hello()
	c4.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve after the host hung up: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("serve without a restore channel kept going after the host hung up")
	}
}

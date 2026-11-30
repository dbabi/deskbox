//go:build linux

package main

import (
	"bytes"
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

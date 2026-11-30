//go:build linux

package main

import (
	"io"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"deskbox/internal/oci"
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
}

// noHalfClose is an egress conn with no CloseWrite, like a vsock conn.
type noHalfClose struct{ net.Conn }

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

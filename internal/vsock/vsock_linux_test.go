package vsock

import (
	"errors"
	"io"
	"os"
	"testing"
	"time"
)

// listenLocal listens on the kernel's local vsock transport (CID 1), or skips the test where there is none: without
// vsock_loopback, absent on most CI hosts, a connect to CID 1 goes to the guest-to-host transport (hv_sock ignores
// the CID), and a listener on Any is one the machine outside this one can reach. Binding CID 1 fails first there.
func listenLocal(t *testing.T, port uint32) *Listener {
	t.Helper()
	l, err := Listen(Local, port)
	if err != nil {
		t.Skipf("no local vsock transport: %v", err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

// A connection over the kernel's local vsock transport, which never leaves this kernel.
func TestLoopback(t *testing.T) {
	const port = 52391
	l := listenLocal(t, port)
	type accepted struct {
		c   *Conn
		err error
	}
	got := make(chan accepted, 1)
	go func() {
		c, err := l.Accept()
		got <- accepted{c, err}
	}()
	c, err := Dial(Local, port)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	a := <-got
	if a.err != nil {
		t.Fatal(a.err)
	}
	defer a.c.Close()
	if a.c.RemoteAddr().(Addr).CID != Local || c.RemoteAddr().String() != "1:52391" || l.Addr().String() != "1:52391" {
		t.Errorf("peer %v, dialed %v", a.c.RemoteAddr(), c.RemoteAddr())
	}
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4)
	if _, err := io.ReadFull(a.c, b); err != nil || string(b) != "ping" {
		t.Fatalf("read %q %v", b, err)
	}
	// The fd is in Go's poller, so a deadline ends a read with nothing to read.
	a.c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	if _, err := a.c.Read(b); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("read past its deadline: %v", err)
	}
	// Close is the end the peer sees.
	c.Close()
	a.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if n, err := a.c.Read(b); n != 0 || err != io.EOF {
		t.Errorf("after the peer's close: %d %v", n, err)
	}
}

// Accept returns once the listener is closed, instead of blocking forever.
func TestAcceptAfterClose(t *testing.T) {
	l := listenLocal(t, 52392)
	done := make(chan error, 1)
	go func() { _, err := l.Accept(); done <- err }()
	time.Sleep(20 * time.Millisecond)
	l.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Error("accept on a closed listener succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("accept still blocked after close")
	}
}

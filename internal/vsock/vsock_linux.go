// Package vsock is the guest's side of virtio-vsock: how deskbox-guest reaches deskboxd from a Firecracker microVM,
// which has no network device. Firecracker connects a guest's connection to host port P to the Unix socket
// <uds_path>_P on the host, and a host connection to <uds_path> that asks "CONNECT P" to the guest's port P.
package vsock

import (
	"fmt"
	"net"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Context ids. Host is the one every guest dials (VMADDR_CID_HOST); the ports are in internal/proto. A listener on
// Any takes peers from every transport the kernel has. Local is the kernel's own loopback transport (vsock_loopback):
// binding it fails where that transport is absent, so a test can know it would reach nothing outside this kernel.
const (
	Host  = unix.VMADDR_CID_HOST
	Any   = unix.VMADDR_CID_ANY
	Local = unix.VMADDR_CID_LOCAL
)

// Addr is a vsock address.
type Addr struct {
	CID, Port uint32
}

func (a Addr) Network() string { return "vsock" }
func (a Addr) String() string  { return fmt.Sprintf("%d:%d", a.CID, a.Port) }

// Conn is one vsock stream. It has deadlines, since the fd is in Go's poller. It has no CloseWrite: Firecracker does
// not pass a guest's half-close on to the host's socket (results/firecracker/vsock-halfclose.txt), so the only end the
// host sees is Close.
type Conn struct {
	*os.File
	local, remote Addr
}

func (c *Conn) LocalAddr() net.Addr  { return c.local }
func (c *Conn) RemoteAddr() net.Addr { return c.remote }

// Dial connects to port on cid.
func Dial(cid, port uint32) (*Conn, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("vsock: socket: %w", err)
	}
	// A blocking connect: the kernel bounds it (2 s by default), and an fd that is non-blocking only after it is
	// connected needs no wait for writability.
	for {
		err = unix.Connect(fd, &unix.SockaddrVM{CID: cid, Port: port})
		if err != unix.EINTR {
			break
		}
	}
	if err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("vsock: connect %d:%d: %w", cid, port, err)
	}
	return conn(fd, Addr{cid, port})
}

// conn hands a connected fd to Go's poller.
func conn(fd int, remote Addr) (*Conn, error) {
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}
	c := &Conn{File: os.NewFile(uintptr(fd), "vsock:"+remote.String()), remote: remote}
	if sa, err := unix.Getsockname(fd); err == nil {
		if vm, ok := sa.(*unix.SockaddrVM); ok {
			c.local = Addr{vm.CID, vm.Port}
		}
	}
	return c, nil
}

// Listener accepts vsock connections on one port.
type Listener struct {
	f    *os.File
	rc   syscall.RawConn
	addr Addr
}

// Listen listens on port of cid: Any for every peer, or a context id of this kernel's own.
func Listen(cid, port uint32) (*Listener, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("vsock: socket: %w", err)
	}
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: cid, Port: port}); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("vsock: bind %d:%d: %w", cid, port, err)
	}
	if err := unix.Listen(fd, 16); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("vsock: listen %d: %w", port, err)
	}
	f := os.NewFile(uintptr(fd), fmt.Sprintf("vsock:listen:%d", port))
	rc, err := f.SyscallConn()
	if err != nil {
		f.Close()
		return nil, err
	}
	return &Listener{f: f, rc: rc, addr: Addr{cid, port}}, nil
}

// Accept waits for the next connection. The peer's context id is in RemoteAddr: a caller decides whom it serves.
func (l *Listener) Accept() (*Conn, error) {
	var nfd int
	var sa unix.Sockaddr
	var aerr error
	err := l.rc.Read(func(fd uintptr) bool {
		nfd, sa, aerr = unix.Accept4(int(fd), unix.SOCK_CLOEXEC)
		return aerr != unix.EAGAIN && aerr != unix.EINTR // false waits for the fd to be readable again
	})
	if err == nil {
		err = aerr
	}
	if err != nil {
		return nil, fmt.Errorf("vsock: accept %v: %w", l.addr, err)
	}
	remote := Addr{}
	if vm, ok := sa.(*unix.SockaddrVM); ok {
		remote = Addr{vm.CID, vm.Port}
	}
	return conn(nfd, remote)
}

// Close stops the listener; a blocked Accept returns an error.
func (l *Listener) Close() error { return l.f.Close() }

// Addr is the listener's address.
func (l *Listener) Addr() net.Addr { return l.addr }

// A Conn is a net.Conn, so the guest's code takes either transport.
var _ net.Conn = (*Conn)(nil)

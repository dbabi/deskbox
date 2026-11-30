package api

import (
	"errors"
	"net"
	"slices"
	"unsafe"

	"golang.org/x/sys/unix"
)

// PeerCreds says whether this OS names a Unix socket's callers, which PeerServer needs.
const PeerCreds = true

// peerCred asks the kernel who is on the other end of c, as of its connect(2). Adapted from agentbox
// (internal/rootd/sockets_linux.go, peerCred; Apache-2.0, same owner).
func peerCred(c net.Conn) (Peer, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return Peer{}, errors.New("not a Unix socket")
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return Peer{}, err
	}
	var p Peer
	var serr error
	err = raw.Control(func(fd uintptr) {
		var cr *unix.Ucred
		if cr, serr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED); serr != nil {
			return
		}
		p.PID, p.UID, p.GID = cr.Pid, cr.Uid, cr.Gid
		// x/sys has no wrapper for SO_PEERGROUPS (Linux 4.13). A caller in more than 1024 groups gets ERANGE, which
		// refuses it rather than judging it on part of its groups.
		buf := make([]uint32, 1024)
		l := uint32(len(buf) * 4)
		if _, _, e := unix.Syscall6(unix.SYS_GETSOCKOPT, fd, unix.SOL_SOCKET, unix.SO_PEERGROUPS,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&l)), 0); e != 0 {
			serr = e
			return
		}
		p.Groups = slices.Clone(buf[:l/4])
	})
	if err == nil {
		err = serr
	}
	return p, err
}

//go:build !linux

package api

import (
	"errors"
	"net"
)

// PeerCreds says whether this OS names a Unix socket's callers, which PeerServer needs. deskboxd runs on Linux;
// elsewhere PeerServer refuses every caller.
const PeerCreds = false

func peerCred(net.Conn) (Peer, error) { return Peer{}, errors.New("peer credentials need Linux") }

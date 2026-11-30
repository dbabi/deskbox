package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"time"
)

// Peer is the caller on a Unix socket connection as the kernel recorded it at connect(2): SO_PEERCRED's pid,
// effective uid and gid, and SO_PEERGROUPS's supplementary groups. Nothing the caller sends can change it.
type Peer struct {
	PID    int32
	UID    uint32
	GID    uint32
	Groups []uint32
}

// Allow is who may use the API's Unix socket: a listed uid, or a member of a listed group.
type Allow struct {
	UIDs []uint32
	GIDs []uint32
}

// Allows says whether p may use the socket. The zero Allow admits no one, root included: the operator lists every
// caller.
func (a Allow) Allows(p Peer) bool {
	if slices.Contains(a.UIDs, p.UID) || slices.Contains(a.GIDs, p.GID) {
		return true
	}
	// A supplementary group counts as much as the effective one: the socket's 0660 mode already admits either at
	// connect(2), and a member who did not switch groups with sg(1) is still a member.
	for _, g := range p.Groups {
		if slices.Contains(a.GIDs, g) {
			return true
		}
	}
	return false
}

type peerKey struct{}

// peerConn is what the kernel said about a connection's caller, read once when the connection is accepted.
type peerConn struct {
	p   Peer
	err error
}

// PeerServer serves h to the Unix socket callers a allows and answers everyone else 403, logging each refusal. Run it
// only on Unix listeners: a connection whose caller the kernel can't name (TCP, or an OS without SO_PEERCRED) is
// refused.
func PeerServer(h http.Handler, a Allow, logf func(format string, args ...any)) *http.Server {
	return &http.Server{
		Handler: peerAuth(h, a, logf),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			p, err := peerCred(c)
			return context.WithValue(ctx, peerKey{}, peerConn{p, err})
		},
		// Else net/http answers OPTIONS * itself: 200 to anyone, no log line, and the connection stays open.
		DisableGeneralOptionsHandler: true,
		ReadHeaderTimeout:            10 * time.Second,
		IdleTimeout:                  2 * time.Minute, // an idle connection doesn't hold a file forever
	}
}

func peerAuth(h http.Handler, a Allow, logf func(format string, args ...any)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pc, ok := r.Context().Value(peerKey{}).(peerConn)
		if !ok {
			pc.err = errors.New("no peer credentials")
		}
		if pc.err == nil && a.Allows(pc.p) {
			h.ServeHTTP(w, r)
			return
		}
		msg := fmt.Sprintf("forbidden: uid %d gid %d may not use this socket", pc.p.UID, pc.p.GID)
		// %q: the path is the caller's text and may hold a newline that would forge a log line.
		if pc.err != nil {
			msg = "forbidden: " + pc.err.Error()
			logf("api: refused a caller the kernel did not name (%v): %s %q", pc.err, r.Method, r.URL.Path)
		} else {
			logf("api: refused unix peer uid=%d gid=%d groups=%v pid=%d: %s %q", pc.p.UID, pc.p.GID, pc.p.Groups,
				pc.p.PID, r.Method, r.URL.Path)
		}
		// One refusal per connection, so a refused caller costs a connect per log line.
		w.Header().Set("Connection", "close")
		reply(w, http.StatusForbidden, map[string]string{"error": msg})
	})
}

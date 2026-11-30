// Package proto is the wire format between deskboxd (host) and deskbox-guest (inside the sandbox).
//
// The guest dials the host's per-session ctl.sock and sends one Hello. After that the host sends Requests and the
// guest answers each with one Response, in order. A microVM restored from a snapshot dials again and sends a new
// Hello. Every message is a 4-byte big-endian length and a JSON body. The host treats everything the guest sends as
// untrusted: ReadMsg caps every message at a size the caller picks.
package proto

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// MaxMsg is the default cap on one message: a 4K RGBA screenshot as PNG fits well under it.
const MaxMsg = 32 << 20

// ErrTooBig is a message whose length prefix is over the reader's cap.
var ErrTooBig = errors.New("proto: message too big")

// Action is one computer-use action. Field names follow Anthropic's computer-use tool input, so an agent's tool call
// can be passed through as is. Navigate is a deskbox extra: it opens URL in the browser, over the guest's DevTools
// pipe for an http or https URL, else by typing it into the address bar.
type Action struct {
	Action          string  `json:"action"`
	Coordinate      []int   `json:"coordinate,omitempty"`
	StartCoordinate []int   `json:"start_coordinate,omitempty"`
	Text            string  `json:"text,omitempty"`
	ScrollDirection string  `json:"scroll_direction,omitempty"`
	ScrollAmount    int     `json:"scroll_amount,omitempty"`
	Duration        float64 `json:"duration,omitempty"`
	URL             string  `json:"url,omitempty"`
}

// Request is one action the host asks the guest to run.
type Request struct {
	ID     uint64 `json:"id"`
	Action Action `json:"action"`
}

// Response is the guest's answer to the Request with the same ID. Image is a PNG for screenshot. DevTools says a
// navigate went over the browser's DevTools pipe, not the keyboard: evidence for tests, not something to trust.
type Response struct {
	ID       uint64 `json:"id"`
	Error    string `json:"error,omitempty"`
	Image    []byte `json:"image,omitempty"`
	Cursor   []int  `json:"cursor,omitempty"`
	DevTools bool   `json:"devtools,omitempty"`
}

// Hello is the guest's first message, sent once the browser window is mapped and the guest's first DevTools exchange
// with the browser is over.
type Hello struct {
	Width     int   `json:"width"`
	Height    int   `json:"height"`
	XReadyMS  int64 `json:"x_ready_ms"` // guest start to X server accepting connections
	BrowserMS int64 `json:"browser_ms"` // guest start to browser window mapped
	HelloMS   int64 `json:"hello_ms"`   // guest start to sending this hello
}

// A Firecracker microVM's guest reaches deskboxd over vsock instead of Unix sockets: these are its ports. Firecracker
// connects a guest's connection to host port P to the host's Unix socket <uds_path>_P, so deskboxd listens on the host
// side of CtlPort and EgressPort. The guest listens on ExecPort only when it runs with --allow-exec, and on RestorePort
// only when it runs with --snapshot.
const (
	CtlPort     = 1024
	EgressPort  = 1025
	ExecPort    = 1026
	RestorePort = 1027
)

// Restore tells a guest restored from a snapshot what is its own: CA is the DER certificate of its sandbox's CA, which
// the browser must trust in place of the snapshot's. Time is the host's clock as it sent the message: the guest's
// resumed at the snapshot's, and is set to it. Seed is SeedSize bytes from the host's random number generator, which
// the guest adds to its kernel's. It is the only message on its own connection to RestorePort; the answer is one
// Restored. A restored guest then dials CtlPort again and sends a new Hello.
type Restore struct {
	CA   []byte    `json:"ca"`
	Time time.Time `json:"time"`
	Seed []byte    `json:"seed"`
}

// SeedSize is the length of a Restore's seed: as much as the kernel's pool hashes into a new key (BLAKE2s-256).
const SeedSize = 32

// Restored is the guest's answer to a Restore: what went wrong, if anything.
type Restored struct {
	Error string `json:"error,omitempty"`
}

// Exec asks a microVM's guest to run Argv as the session user, for the isolation checks (deskboxd --allow-exec). It
// is the only message on its own connection to ExecPort; the answer is one ExecResult.
type Exec struct {
	Argv []string `json:"argv"`
}

// ExecResult is the command's combined output and exit code. A command that could not start has exit code 127 and the
// reason as its output, as a shell reports it.
type ExecResult struct {
	Output   []byte `json:"output"`
	ExitCode int    `json:"exit_code"`
}

// WriteMsg writes v as one framed message.
func WriteMsg(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > MaxMsg {
		return ErrTooBig
	}
	buf := make([]byte, 4+len(b))
	binary.BigEndian.PutUint32(buf, uint32(len(b)))
	copy(buf[4:], b)
	_, err = w.Write(buf)
	return err
}

// ReadMsg reads one framed message into v. A length over max is ErrTooBig and nothing more is read.
func ReadMsg(r io.Reader, v any, max int) error {
	var h [4]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return err
	}
	n := binary.BigEndian.Uint32(h[:])
	if uint64(n) > uint64(max) {
		return fmt.Errorf("%w: %d > %d", ErrTooBig, n, max)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

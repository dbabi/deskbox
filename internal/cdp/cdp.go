// Package cdp is a minimal Chrome DevTools Protocol client for the pipe chromium opens with --remote-debugging-pipe:
// the browser reads commands on its fd 3 and writes answers and events on its fd 4, each message one JSON object and
// a NUL byte. deskbox-guest uses it to open pages without typing into the address bar. A pipe, unlike
// --remote-debugging-port, has no network address, so no page can connect to it. It is not private inside the
// sandbox: any process of the session user can open both pipes through /proc/<pid>/fd, send the browser any command
// and forge answers to the guest. That user already controls the browser and the guest, and the host trusts neither.
//
// The browser renders untrusted pages without its own sandbox, and other processes can write to the pipe, so the
// client treats everything on it as untrusted. A message over MaxMsg is read to its end and dropped, anything that is
// not an answer to an open call is dropped, an answer must come from the session it was asked on, every call has a
// deadline, and the client enables no domains, so the browser has no event stream to send. Only a read or write error
// ends the client: callers then drive the browser another way.
package cdp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// MaxMsg caps one message from the browser. The largest the client asks for is Target.getTargets, which carries every
// target's URL, and chromium allows a URL of up to 2 MiB.
const MaxMsg = 4 << 20

var (
	// ErrNoAnswer is a call whose command went out but whose answer did not come back before its context ended.
	ErrNoAnswer = errors.New("no answer")
	// ErrTabs is a browser with no tab or with several: which one has focus is something only the keyboard knows.
	ErrTabs = errors.New("not exactly one tab")

	errTooBig = errors.New("message too big")
)

// Error is the browser's error answer to a command.
type Error struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s (%d)", clip(e.Message), e.Code) }

// clip bounds browser-supplied text that ends up in an error, and so in the guest's log on the host.
func clip(s string) string {
	const n = 200
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// Client is one DevTools connection to a browser. It is safe for concurrent use. Give every call a context with a
// deadline: the browser may never answer, or stop reading.
type Client struct {
	r io.Reader
	w io.Writer

	wmu sync.Mutex // one command on the pipe at a time

	mu      sync.Mutex
	next    uint64
	pending map[uint64]chan message
	err     error
	done    chan struct{} // closed with err set

	nav     sync.Mutex // Attach and Navigate share the attached tab
	tab     string     // target id of the attached tab
	session string     // its flat session id
}

type command struct {
	ID        uint64 `json:"id"`
	SessionID string `json:"sessionId,omitempty"`
	Method    string `json:"method"`
	Params    any    `json:"params,omitempty"`
}

// message is an answer (id with result or error) or an event (method, no id). The client asks for no events, and
// drops the few the browser sends anyway.
type message struct {
	ID        uint64          `json:"id"`
	SessionID string          `json:"sessionId"`
	Result    json.RawMessage `json:"result"`
	Error     *Error          `json:"error"`
}

// New starts a client that writes commands to w and reads the browser's messages from r. When w has a write deadline
// (an os.File pipe does), a call's context bounds its write as well as its wait.
func New(r io.Reader, w io.Writer) *Client {
	c := &Client{r: r, w: w, pending: map[uint64]chan message{}, done: make(chan struct{})}
	go c.read()
	return c
}

// Pipe makes the two pipes --remote-debugging-pipe needs, and a client on the guest's ends. The browser's ends come
// back in fd order, ready for exec.Cmd.ExtraFiles: fd 3 it reads commands from, fd 4 it writes to. Close them once
// the browser has started; the client then sees EOF if the browser goes.
func Pipe() (*Client, []*os.File, error) {
	cmdR, cmdW, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	msgR, msgW, err := os.Pipe()
	if err != nil {
		cmdR.Close()
		cmdW.Close()
		return nil, nil, err
	}
	return New(msgR, cmdW), []*os.File{cmdR, msgW}, nil
}

// Err is why the client stopped, or nil while it works.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close closes the client's ends of the pipe. Chromium exits when its command pipe closes, so the guest never calls
// this while the browser should live.
func (c *Client) Close() error {
	c.fail(errors.New("cdp: closed"))
	var first error
	for _, x := range []any{c.w, c.r} {
		if cl, ok := x.(io.Closer); ok {
			if err := cl.Close(); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

func (c *Client) fail(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
		close(c.done)
	}
}

func (c *Client) read() {
	br := bufio.NewReaderSize(c.r, 64<<10)
	for {
		b, err := next(br, MaxMsg)
		if errors.Is(err, errTooBig) {
			continue
		}
		if err != nil {
			c.fail(fmt.Errorf("cdp: read: %w", err))
			return
		}
		var m message
		if json.Unmarshal(b, &m) != nil || m.ID == 0 {
			continue // an event, or junk: neither answers a call
		}
		c.mu.Lock()
		ch, ok := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ok {
			ch <- m // buffered for the one answer
		}
	}
}

// next reads one NUL-terminated message. A message over max is read to its NUL and dropped (errTooBig), so one bad
// message costs only itself: the NUL still frames the next one.
func next(br *bufio.Reader, max int) ([]byte, error) {
	var msg []byte
	over := false
	for {
		frag, err := br.ReadSlice(0)
		if !over && len(msg)+len(frag) > max+1 {
			over, msg = true, nil
		}
		if !over {
			msg = append(msg, frag...)
		}
		switch {
		case err == nil && over:
			return nil, errTooBig
		case err == nil:
			return msg[:len(msg)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && (over || len(msg) > 0):
			return nil, io.ErrUnexpectedEOF
		default:
			return nil, err
		}
	}
}

// call sends one command and waits for its answer. session "" is the browser itself. result may be nil.
func (c *Client) call(ctx context.Context, session, method string, params, result any) error {
	ch := make(chan message, 1)
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return err
	}
	c.next++
	id := c.next
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	b, err := json.Marshal(command{ID: id, SessionID: session, Method: method, Params: params})
	if err != nil {
		return err
	}
	if err := c.write(ctx, method, append(b, 0)); err != nil {
		return err
	}
	var m message
	select {
	case m = <-ch:
	case <-c.done:
		return c.Err()
	case <-ctx.Done():
		return fmt.Errorf("cdp: %s: %w: %v", method, ErrNoAnswer, ctx.Err())
	}
	switch {
	case m.Error != nil:
		// Before the session check: chromium answers a command for a session it does not know without a session id.
		return fmt.Errorf("cdp: %s: %w", method, m.Error)
	case m.SessionID != session:
		return fmt.Errorf("cdp: %s: answer from session %q", method, clip(m.SessionID))
	case m.Result == nil:
		return fmt.Errorf("cdp: %s: answer without a result", method)
	case result != nil:
		if err := json.Unmarshal(m.Result, result); err != nil {
			return fmt.Errorf("cdp: %s: bad result: %s", method, clip(err.Error()))
		}
	}
	return nil
}

// write sends one command. A command it cannot finish ends the client: whatever part went out would run into the next
// one, and the browser's stream would be out of step for good.
func (c *Client) write(ctx context.Context, method string, b []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if err := c.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("cdp: %s: not sent: %w", method, err)
	}
	if d, ok := c.w.(interface{ SetWriteDeadline(time.Time) error }); ok {
		dl, _ := ctx.Deadline()
		if err := d.SetWriteDeadline(dl); err != nil {
			return fmt.Errorf("cdp: %s: not sent: %w", method, err)
		}
	}
	if _, err := c.w.Write(b); err != nil {
		c.fail(fmt.Errorf("cdp: write %s: %w", method, err))
		return c.Err()
	}
	return nil
}

// Attach finds the browser's one tab and attaches to it, so that Navigate does not have to.
func (c *Client) Attach(ctx context.Context) error {
	c.nav.Lock()
	defer c.nav.Unlock()
	_, err := c.attach(ctx)
	return err
}

// attach returns a session on the browser's only tab: the one already attached if it is still that tab, else a new
// flat session (its messages share this pipe, tagged with the session id).
func (c *Client) attach(ctx context.Context) (string, error) {
	var targets struct {
		TargetInfos []struct {
			TargetID string `json:"targetId"`
			Type     string `json:"type"`
			Subtype  string `json:"subtype"`
		} `json:"targetInfos"`
	}
	if err := c.call(ctx, "", "Target.getTargets", nil, &targets); err != nil {
		return "", err
	}
	var tabs []string
	for _, t := range targets.TargetInfos {
		// A tab is a page target. A prerendered page is one too, with a subtype, and nobody sees it.
		if t.Type == "page" && t.Subtype == "" {
			tabs = append(tabs, t.TargetID)
		}
	}
	if len(tabs) != 1 {
		return "", fmt.Errorf("cdp: %w: %d open", ErrTabs, len(tabs))
	}
	if tabs[0] == c.tab && c.session != "" {
		return c.session, nil
	}
	var att struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tabs[0], "flatten": true}, &att); err != nil {
		return "", err
	}
	if att.SessionID == "" {
		return "", errors.New("cdp: Target.attachToTarget: no session id")
	}
	c.tab, c.session = tabs[0], att.SessionID
	return c.session, nil
}

// Navigate sends the browser's one tab to url, as typing it into the address bar would. With no tab or several it
// does nothing and returns ErrTabs.
//
// The browser answers Page.navigate once the page's response starts or the navigation fails. Navigate returns at
// that answer, or when ctx ends after the command went out: a slow server or a beforeunload dialog only holds the
// answer back, and the browser is already on its way. A page that fails to load (the proxy refused it, say) is a
// navigation too, so it is not an error here; the error means the browser did not take the URL.
func (c *Client) Navigate(ctx context.Context, url string) error {
	c.nav.Lock()
	defer c.nav.Unlock()
	session, err := c.attach(ctx)
	if err != nil {
		return err
	}
	err = c.call(ctx, session, "Page.navigate", map[string]string{"url": url}, nil)
	if err == nil || errors.Is(err, ErrNoAnswer) {
		return nil
	}
	c.tab, c.session = "", "" // the session may be stale: attach afresh next time
	return err
}

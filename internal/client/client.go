// Package client is a small Go client for the deskboxd API.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"deskbox/internal/proto"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

// Client talks to one deskboxd.
type Client struct {
	Base string
	HTTP *http.Client
	// OnAct, if set, is called after each action returns, and after each reset as action "reset": what was asked,
	// when, how long the call took and its error. A session recording's trace is made of these.
	OnAct func(a proto.Action, start time.Time, d time.Duration, err error)
}

// New returns a client for base (e.g. http://127.0.0.1:18170).
func New(base string) *Client {
	return &Client{Base: base, HTTP: &http.Client{Timeout: 120 * time.Second}}
}

// Error is a non-2xx answer.
type Error struct {
	Code int
	Msg  string
}

func (e *Error) Error() string { return fmt.Sprintf("deskboxd %d: %s", e.Code, e.Msg) }

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	_, b, err := c.send(ctx, method, path, in)
	if err != nil || out == nil || len(b) == 0 {
		return err
	}
	return json.Unmarshal(b, out)
}

// maxAnswer is the most of an answer the client reads: twice proto.MaxMsg, which bounds the largest, a screenshot.
const maxAnswer = 64 << 20

// send makes one request and returns the answer's header and body. A non-2xx answer is an *Error.
func (c *Client) send(ctx context.Context, method, path string, in any) (http.Header, []byte, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	// One byte past the cap tells an answer that fits from one cut at the cap, which must never pass for whole.
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return nil, nil, err
	}
	if len(b) > maxAnswer {
		return nil, nil, fmt.Errorf("deskboxd answer over %d bytes", maxAnswer)
	}
	if resp.StatusCode/100 != 2 {
		var e struct{ Error string }
		json.Unmarshal(b, &e)
		return nil, nil, &Error{Code: resp.StatusCode, Msg: e.Error}
	}
	return resp.Header, b, nil
}

// Health is GET /healthz.
type Health struct {
	OK      bool   `json:"ok"`
	Warm    int    `json:"warm"`
	Runtime string `json:"runtime"`
}

func (c *Client) Health(ctx context.Context) (Health, error) {
	var h Health
	return h, c.do(ctx, "GET", "/healthz", nil, &h)
}

// Clock is deskboxd's clock, from the Date header of its answer to /healthz: to the second, as HTTP dates are.
func (c *Client) Clock(ctx context.Context) (time.Time, error) {
	h, _, err := c.send(ctx, "GET", "/healthz", nil)
	if err != nil {
		return time.Time{}, err
	}
	return http.ParseTime(h.Get("Date"))
}

// WaitWarm waits until at least n warm sandboxes are ready.
func (c *Client) WaitWarm(ctx context.Context, n int, timeout time.Duration) error {
	end := time.Now().Add(timeout)
	for {
		h, err := c.Health(ctx)
		if err == nil && h.Warm >= n {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("pool not warm after %v (last %+v, %v)", timeout, h, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Created is a create or reset answer.
type Created struct {
	Session session.Info   `json:"session"`
	Timing  session.Timing `json:"timing"`
}

func (c *Client) Create(ctx context.Context, spec session.Spec) (Created, error) {
	var out Created
	return out, c.do(ctx, "POST", "/v1/sessions", spec, &out)
}

func (c *Client) Reset(ctx context.Context, id string) (Created, error) {
	var out Created
	t0 := time.Now()
	err := c.do(ctx, "POST", "/v1/sessions/"+id+"/reset", nil, &out)
	c.onAct(proto.Action{Action: "reset"}, t0, err)
	return out, err
}

func (c *Client) onAct(a proto.Action, t0 time.Time, err error) {
	if c.OnAct != nil {
		c.OnAct(a, t0, time.Since(t0), err)
	}
}

func (c *Client) Delete(ctx context.Context, id string) error {
	return c.do(ctx, "DELETE", "/v1/sessions/"+id, nil, nil)
}

func (c *Client) Info(ctx context.Context, id string) (session.Info, error) {
	var out session.Info
	return out, c.do(ctx, "GET", "/v1/sessions/"+id, nil, &out)
}

// Result is an action's answer.
type Result struct {
	Image  []byte  `json:"image"`
	Cursor []int   `json:"cursor"`
	MS     float64 `json:"ms"`
}

func (c *Client) Act(ctx context.Context, id string, a proto.Action) (Result, error) {
	var out Result
	t0 := time.Now()
	err := c.do(ctx, "POST", "/v1/sessions/"+id+"/actions", a, &out)
	c.onAct(a, t0, err)
	return out, err
}

func (c *Client) Screenshot(ctx context.Context, id string) (Result, error) {
	return c.Act(ctx, id, proto.Action{Action: "screenshot"})
}

func (c *Client) Egress(ctx context.Context, id string) ([]session.Event, error) {
	var out struct{ Events []session.Event }
	return out.Events, c.do(ctx, "GET", "/v1/sessions/"+id+"/egress", nil, &out)
}

// The egress log's api.DroppedAllowedHeader and api.DroppedRefusedHeader: like the rest of the wire format, the
// client mirrors them instead of importing the server.
const (
	droppedAllowedHeader = "Deskbox-Egress-Dropped-Allowed"
	droppedRefusedHeader = "Deskbox-Egress-Dropped-Refused"
)

// EgressJSONL is session id's egress log as JSON Lines, one event per line, oldest first, ready to save as is, and how
// many older events of each kind the session's caps have dropped. A log without the counts, or whose last line is
// cut off, is an error: a partial log must not pass for a whole one.
func (c *Client) EgressJSONL(ctx context.Context, id string) (lines []byte, dropped session.Dropped, err error) {
	h, b, err := c.send(ctx, "GET", "/v1/sessions/"+id+"/egress?format=jsonl", nil)
	if err != nil {
		return nil, dropped, err
	}
	if len(b) > 0 && b[len(b)-1] != '\n' {
		return nil, dropped, errors.New("egress log: last line cut off")
	}
	a, errA := strconv.Atoi(h.Get(droppedAllowedHeader))
	r, errR := strconv.Atoi(h.Get(droppedRefusedHeader))
	if err := errors.Join(errA, errR); err != nil {
		return nil, dropped, fmt.Errorf("egress log: bad dropped-event headers: %w", err)
	}
	return b, session.Dropped{Allowed: a, Refused: r}, nil
}

// Trace is the session's timeline: one generation per create or reset.
func (c *Client) Trace(ctx context.Context, id string) (session.Trace, error) {
	var out session.Trace
	return out, c.do(ctx, "GET", "/v1/sessions/"+id+"/trace", nil, &out)
}

func (c *Client) Standin(ctx context.Context, id string) (standin.Record, error) {
	var out standin.Record
	return out, c.do(ctx, "GET", "/v1/sessions/"+id+"/standin", nil, &out)
}

// ExecResult is POST /exec's answer.
type ExecResult struct {
	Output   string `json:"output"`
	ExitCode int    `json:"exit_code"`
}

func (c *Client) Exec(ctx context.Context, id string, argv ...string) (ExecResult, error) {
	var out ExecResult
	return out, c.do(ctx, "POST", "/v1/sessions/"+id+"/exec", map[string]any{"argv": argv}, &out)
}

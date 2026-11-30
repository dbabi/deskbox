// Package client is a small Go client for the deskboxd API.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e struct{ Error string }
		json.Unmarshal(b, &e)
		return &Error{Code: resp.StatusCode, Msg: e.Error}
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

// Health is GET /healthz.
type Health struct {
	OK   bool `json:"ok"`
	Warm int  `json:"warm"`
}

func (c *Client) Health(ctx context.Context) (Health, error) {
	var h Health
	return h, c.do(ctx, "GET", "/healthz", nil, &h)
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

package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"deskbox/internal/client"
	"deskbox/internal/guest"
	"deskbox/internal/proto"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

// The request follows Anthropic's computer use docs as of 2026-11: Claude Opus 5.5 takes computer use only as the
// computer_toolset_20260801 toolset (GA, no beta header, no display size). Coordinates are in the pixels of the
// screenshots we send, and deskbox's 1280x800 PNGs are inside the model's image limits as they are, so nothing is
// scaled; checkShot refuses a screen that is not.
const (
	defaultModel = "claude-opus-5-5"
	messagesURL  = "https://api.anthropic.com/v1/messages"
	apiVersion   = "2026-10-21"
	// With "fallbacks": "default", a classifier refusal is re-run server-side on the model Anthropic picks for it.
	fallbackBeta = "server-side-fallback-2026-07-01"
	// The answer to each call after a failed one in the same turn, word for word from the docs.
	haltText    = "Not executed: an earlier computer action in this turn failed."
	agentSystem = "You are using a disposable Linux desktop with one Chromium window. Its network reaches only the " +
		"hosts this session allows, so other sites fail to load by design."
)

// claudeHTTP has the SDKs' timeout for a request that is not streamed. It follows no redirects: Go would resend
// the X-Api-Key header to wherever one points.
var claudeHTTP = &http.Client{Timeout: 10 * time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// agentRun is one "deskbox agent" run.
type agentRun struct {
	Task     string
	Session  string // drive this session instead of creating one
	MaxSteps int
	Model    string // default defaultModel
	Key      string // the Anthropic API key: sent to the Messages API only, never to deskboxd
	Messages string // Messages API URL, default messagesURL; tests point it at a fake
}

// agentLog is agent.json: each model call and each action, with timings and screenshot files.
type agentLog struct {
	Started time.Time   `json:"started"`
	Model   string      `json:"model"`
	Task    string      `json:"task"`
	Session string      `json:"session"`
	Stop    string      `json:"stop"` // the last stop_reason, max_steps, or the error that ended the run
	Steps   []agentStep `json:"steps"`
	// What the stand-in page received, read when the run ended: the measured outcome, where Stop is Claude's word.
	Standin *standin.Record `json:"standin,omitempty"`
}

// agentStep is one model call and the actions it asked for. Step 0 is the first screenshot.
type agentStep struct {
	Step       int             `json:"step"`
	ModelMS    float64         `json:"model_ms,omitempty"`
	Model      string          `json:"model,omitempty"` // who answered: a fallback model can serve a turn
	StopReason string          `json:"stop_reason,omitempty"`
	Thinking   []string        `json:"thinking,omitempty"` // summaries: the reasoning itself is never returned
	Text       []string        `json:"text,omitempty"`
	Usage      json.RawMessage `json:"usage,omitempty"`
	Actions    []agentAction   `json:"actions,omitempty"`
}

// agentAction is one action. ID is the tool call's; the loop's own screenshots have none.
type agentAction struct {
	ID         string          `json:"id,omitempty"`
	Name       string          `json:"name"`
	Input      json.RawMessage `json:"input,omitempty"`
	MS         float64         `json:"ms"`
	Error      string          `json:"error,omitempty"`
	Screenshot string          `json:"screenshot,omitempty"`
}

// turn is one message. An assistant turn's content is Claude's reply exactly as it came.
type turn struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
}

// part is a content block we send: text, an image, or a tool_result holding text and images.
type part struct {
	Type        string  `json:"type"`
	Text        string  `json:"text,omitempty"`
	Source      *source `json:"source,omitempty"`
	ToolUseID   string  `json:"tool_use_id,omitempty"`
	ToolsetName string  `json:"toolset_name,omitempty"`
	IsError     bool    `json:"is_error,omitempty"`
	Content     []part  `json:"content,omitempty"`
}

type source struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      []byte `json:"data"` // encoding/json writes []byte as base64, the form the API takes
}

func textPart(s string) part { return part{Type: "text", Text: s} }

func pngPart(img []byte) part {
	return part{Type: "image", Source: &source{Type: "base64", MediaType: "image/png", Data: img}}
}

// reply is what the loop reads from a Messages API answer. Content stays raw so it goes back exactly as it came.
type reply struct {
	Model      string            `json:"model"`
	StopReason string            `json:"stop_reason"`
	Content    []json.RawMessage `json:"content"`
	Usage      json.RawMessage   `json:"usage"`
}

// block is one content block of a reply.
type block struct {
	Type        string          `json:"type"`
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	ToolsetName string          `json:"toolset_name"`
	Input       json.RawMessage `json:"input"`
	Text        string          `json:"text"`
	Thinking    string          `json:"thinking"`
}

// agent runs Anthropic's computer use loop against a session: screenshot, model, actions, repeat, until the model
// ends its turn or MaxSteps model calls have run. Every step goes to out/agent.json, every screenshot next to it, and
// at the end what the stand-in page received.
func agent(ctx context.Context, c *client.Client, out string, r agentRun) (err error) {
	if r.Key == "" {
		return errors.New("ANTHROPIC_API_KEY is not set: the agent needs it on this host and sends it only to Anthropic")
	}
	if r.Task == "" {
		return errors.New("agent needs --task")
	}
	// How many screenshots a run leaves depends on how long it lasts, so a second run into the same directory would
	// leave screens the new agent.json never reached.
	ents, _ := os.ReadDir(out)
	for _, e := range ents {
		if old, _ := filepath.Match("[0-9][0-9]-*.png", e.Name()); old || e.Name() == "agent.json" {
			return fmt.Errorf("%s already holds an agent run: give --out an empty directory", out)
		}
	}
	r.Model = cmp.Or(r.Model, defaultModel)
	r.Messages = cmp.Or(r.Messages, messagesURL)
	id := r.Session
	if id == "" {
		cr, err := c.Create(ctx, session.Spec{Allow: []string{"app.deskbox.test"},
			Credentials: []session.CredSpec{{Host: "app.deskbox.test"}}, URL: appURL})
		if err != nil {
			return err
		}
		id = cr.Session.ID
		log.Printf("created session %s", id)
		// Not ctx itself: Ctrl-C cancels it, and the session must still go.
		defer c.Delete(context.WithoutCancel(ctx), id)
	}
	lg := agentLog{Started: time.Now().UTC(), Model: r.Model, Task: r.Task, Session: id}
	path := filepath.Join(out, "agent.json")
	write := func() error {
		b, _ := json.MarshalIndent(lg, "", "  ")
		return os.WriteFile(path, append(b, '\n'), 0o644)
	}
	// However the run ends, keep what the stand-in page received before the session and its record go: end_turn
	// says only that Claude stopped, which it also does when it could not finish.
	defer func() {
		if err != nil {
			lg.Stop = cmp.Or(lg.Stop, err.Error())
		}
		if rec, serr := c.Standin(context.WithoutCancel(ctx), id); serr == nil {
			lg.Standin = &rec
			log.Printf("the stand-in page got %d requests, %d with the session credential; its text box holds %q",
				rec.Requests, rec.Authorized, rec.Typed)
		}
		if werr := write(); err == nil {
			err = werr
		}
	}()
	// Create returns once the URL is typed, before the page loads, and Claude plans its first turn on this screen.
	if r.Session == "" {
		if err := waitPage(ctx, c, id, 30*time.Second); err != nil {
			return err
		}
	}
	shot, first, err := act(ctx, c, id, proto.Action{Action: "screenshot"}, out, "00-start.png")
	lg.Steps = append(lg.Steps, agentStep{Actions: []agentAction{first}})
	if err != nil {
		return err
	}
	// The task goes before the screenshot: the docs say that order helps clicks land.
	msgs := []turn{{Role: "user", Content: []part{textPart(r.Task), pngPart(shot.Image)}}}
	for step := 1; step <= r.MaxSteps && lg.Stop == ""; step++ {
		t0 := time.Now()
		rep, err := r.ask(ctx, msgs)
		if err != nil {
			return err
		}
		st := agentStep{Step: step, ModelMS: msSince(t0), Model: rep.Model, StopReason: rep.StopReason, Usage: rep.Usage}
		var calls []block
		for _, raw := range rep.Content {
			var b block
			if err := json.Unmarshal(raw, &b); err != nil {
				return err
			}
			switch b.Type {
			case "thinking":
				st.Thinking = append(st.Thinking, b.Thinking)
			case "text":
				st.Text = append(st.Text, b.Text)
			case "tool_use":
				calls = append(calls, b)
			}
		}
		// Tools run only on a tool_use stop: on max_tokens the last call's input can be cut short.
		if rep.StopReason == "tool_use" && len(calls) > 0 {
			// The reply goes back unchanged: its thinking blocks are valid only in the conversation as Claude saw it.
			msgs = append(msgs, turn{Role: "assistant", Content: rep.Content},
				turn{Role: "user", Content: batch(ctx, c, id, out, step, calls, &st)})
		} else {
			lg.Stop = cmp.Or(rep.StopReason, "no stop_reason")
		}
		lg.Steps = append(lg.Steps, st)
		log.Printf("step %d: %s after %.0f ms, %d actions %s", step, st.StopReason, st.ModelMS, len(st.Actions),
			strings.Join(st.Text, " "))
		if err := write(); err != nil {
			return err
		}
	}
	lg.Stop = cmp.Or(lg.Stop, "max_steps")
	if lg.Stop != "end_turn" {
		return fmt.Errorf("agent stopped: %s (see %s)", lg.Stop, path)
	}
	return nil
}

// ask sends the conversation to the Messages API, and retries a failed call as retryWait says.
func (r agentRun) ask(ctx context.Context, msgs []turn) (reply, error) {
	body, err := json.Marshal(map[string]any{
		"model":      r.Model,
		"max_tokens": 16000,
		"system":     agentSystem,
		// The guest has no zoom, and the docs say to withhold a member rather than fail its calls.
		"tools": []any{map[string]any{"type": "computer_toolset_20260801",
			"configs": map[string]any{"zoom": map[string]bool{"enabled": false}}}},
		// Thinking is always on for Opus 5.5; summarized puts readable summaries in agent.json.
		"thinking":      map[string]string{"type": "adaptive", "display": "summarized"},
		"output_config": map[string]string{"effort": "medium"},
		// Every step resends all earlier screenshots; this caches the conversation up to the newest turn.
		"cache_control": map[string]string{"type": "ephemeral"},
		"fallbacks":     "default",
		"messages":      msgs,
	})
	if err != nil {
		return reply{}, err
	}
	for try := 0; ; try++ {
		req, err := http.NewRequestWithContext(ctx, "POST", r.Messages, bytes.NewReader(body))
		if err != nil {
			return reply{}, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Api-Key", r.Key)
		req.Header.Set("Anthropic-Version", apiVersion)
		req.Header.Set("Anthropic-Beta", fallbackBeta)
		resp, err := claudeHTTP.Do(req)
		var b []byte
		if err == nil {
			b, err = io.ReadAll(io.LimitReader(resp.Body, 64<<20))
			resp.Body.Close()
		}
		status, h := 0, http.Header(nil) // no answer: a dropped connection or a timeout
		switch {
		case ctx.Err() != nil:
			return reply{}, ctx.Err()
		case err == nil && resp.StatusCode == http.StatusOK:
			var rep reply
			err := json.Unmarshal(b, &rep)
			return rep, err
		case err == nil:
			status, h = resp.StatusCode, resp.Header
			err = fmt.Errorf("messages API %d: %s", resp.StatusCode, bytes.TrimSpace(b))
		}
		wait, retry := retryWait(try, status, h)
		if !retry {
			return reply{}, err
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return reply{}, ctx.Err()
		}
	}
}

// retryWait is whether to retry a Messages API call that failed for the try-th time with status (0 for no answer)
// and header h, and how long to wait first. Like the SDKs, it retries twice what may be transient: no answer, 408,
// 409, 429 and 5xx (529 is overloaded), unless X-Should-Retry says otherwise, and waits as Retry-After asks.
func retryWait(try, status int, h http.Header) (time.Duration, bool) {
	retry := status == 0 || status == http.StatusRequestTimeout || status == http.StatusConflict ||
		status == http.StatusTooManyRequests || status >= 500
	if v := h.Get("X-Should-Retry"); v != "" {
		retry = v == "true"
	}
	if !retry || try >= 2 {
		return 0, false
	}
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil && s >= 0 {
		return time.Duration(s) * time.Second, true
	}
	return time.Second << try, true
}

// batch runs one reply's tool calls in order and answers every one, as the toolset requires; after a failure the
// rest are not run. A batch that does not end on a screenshot gets one on its last answer, so Claude sees the
// outcome without another round trip.
func batch(ctx context.Context, c *client.Client, id, out string, step int, calls []block, st *agentStep) []part {
	var results []part
	failed := false
	for i, b := range calls {
		res := part{Type: "tool_result", ToolUseID: b.ID, ToolsetName: b.ToolsetName}
		a := agentAction{Name: b.Name, Error: haltText}
		if !failed {
			var err error
			if a, res.Content, err = call(ctx, c, id, out, fmt.Sprintf("%02d-%d.png", step, i+1), b); err != nil {
				a.Error = err.Error()
			}
		}
		if a.Error != "" {
			failed = true
			res.IsError, res.Content = true, []part{textPart(a.Error)}
		}
		a.ID, a.Input = b.ID, b.Input
		st.Actions = append(st.Actions, a)
		results = append(results, res)
	}
	if !failed && calls[len(calls)-1].Name != "screenshot" {
		shot, a, err := act(ctx, c, id, proto.Action{Action: "screenshot"}, out, fmt.Sprintf("%02d-after.png", step))
		st.Actions = append(st.Actions, a)
		if err == nil {
			last := &results[len(results)-1]
			last.Content = append(last.Content, pngPart(shot.Image))
		}
	}
	return results
}

// call runs one toolset call on session id; a screenshot is saved in out as shot.
func call(ctx context.Context, c *client.Client, id, out, shot string, b block) (agentAction, []part, error) {
	a, err := member(b)
	if err != nil {
		return agentAction{Name: b.Name}, nil, err
	}
	res, entry, err := act(ctx, c, id, a, out, shot)
	if err != nil {
		return entry, nil, err
	}
	content, err := answer(a, res)
	return entry, content, err
}

// member maps a computer toolset call onto a deskbox action: the member's name is the action, and its input uses
// proto.Action's field names. key's repeat becomes repeated chords, which the guest presses in turn.
func member(b block) (proto.Action, error) {
	var in struct {
		proto.Action
		Repeat int `json:"repeat"`
	}
	if b.ToolsetName != "computer" {
		return in.Action, fmt.Errorf("no tool %q", b.Name)
	}
	if err := json.Unmarshal(b.Input, &in); err != nil {
		return in.Action, fmt.Errorf("bad input: %v", err)
	}
	if in.Repeat < 0 || in.Repeat > 100 {
		return in.Action, errors.New("repeat must be 1 to 100")
	}
	a := in.Action
	a.Action = b.Name
	// The guest cuts wait and hold_key short at guest.MaxWait and drags without modifiers: run as is, such a call
	// would be answered OK without having been done as asked.
	switch {
	case (b.Name == "wait" || b.Name == "hold_key") && a.Duration > guest.MaxWait.Seconds():
		return a, fmt.Errorf("duration %vs is over this desktop's limit of %v", a.Duration, guest.MaxWait)
	case b.Name == "left_click_drag" && a.Text != "":
		return a, errors.New("modifier keys on left_click_drag are not supported on this desktop")
	}
	if b.Name == "key" && in.Repeat > 1 {
		a.Text = strings.TrimSpace(strings.Repeat(a.Text+" ", in.Repeat))
	}
	return a, nil
}

// answer is the tool_result content for a's result: the image for screenshot, the position for cursor_position,
// OK for the rest.
func answer(a proto.Action, res client.Result) ([]part, error) {
	switch {
	case a.Action == "screenshot":
		return []part{pngPart(res.Image)}, nil
	case a.Action != "cursor_position":
		return []part{textPart("OK")}, nil
	case len(res.Cursor) != 2:
		return nil, errors.New("deskboxd sent no cursor position")
	}
	return []part{textPart(fmt.Sprintf("X=%d, Y=%d", res.Cursor[0], res.Cursor[1]))}, nil
}

// act runs a on session id and times it; a screenshot is checked and saved in out as name.
func act(ctx context.Context, c *client.Client, id string, a proto.Action, out, name string) (client.Result, agentAction, error) {
	t0 := time.Now()
	res, err := c.Act(ctx, id, a)
	entry := agentAction{Name: a.Action, MS: msSince(t0)}
	if err == nil && a.Action == "screenshot" {
		if err = checkShot(res.Image); err == nil {
			entry.Screenshot, err = name, save(out, name, res.Image)
		}
	}
	if err != nil {
		entry.Error = err.Error()
	}
	return res, entry, err
}

// The image limits of every model that takes computer_toolset_20260801. The toolset rejects a bigger screenshot
// rather than scale it, and the API would scale the first one, which is not a tool result, so that Claude's first
// coordinates would be off.
const (
	maxEdge   = 2576
	maxTokens = 4784 // visual tokens: ceil(w/28) * ceil(h/28)
)

// checkShot checks a screenshot before it goes to the model. The guest is untrusted, and an empty or broken image
// fails the whole Messages API request rather than the one call it answers.
func checkShot(img []byte) error {
	cfg, err := png.DecodeConfig(bytes.NewReader(img))
	if err != nil {
		return fmt.Errorf("screenshot is not a PNG (%d bytes): %v", len(img), err)
	}
	if w, h := cfg.Width, cfg.Height; max(w, h) > maxEdge || ((w+27)/28)*((h+27)/28) > maxTokens {
		return fmt.Errorf("screenshot is %dx%d, over the model's image limits (%d px long edge, %d visual tokens)",
			w, h, maxEdge, maxTokens)
	}
	return nil
}

// waitPage waits until session id's browser has fetched the stand-in page and painted its text box, as demo does.
func waitPage(ctx context.Context, c *client.Client, id string, timeout time.Duration) error {
	end := time.Now().Add(timeout)
	loaded := poll(timeout, func() bool {
		rec, _ := c.Standin(ctx, id)
		return rec.FirstVisits >= 1 || ctx.Err() != nil
	})
	shown := loaded && poll(time.Until(end), func() bool {
		s, err := c.Screenshot(ctx, id)
		return (err == nil && showsPage(s.Image)) || ctx.Err() != nil
	})
	if err := ctx.Err(); err != nil {
		return err
	}
	if !shown {
		return fmt.Errorf("the stand-in page was not on screen after %v", timeout)
	}
	return nil
}

func msSince(t time.Time) float64 { return float64(time.Since(t).Microseconds()) / 1000 }

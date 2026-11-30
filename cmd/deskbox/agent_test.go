package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"deskbox/internal/api"
	"deskbox/internal/client"
	"deskbox/internal/fakert"
	"deskbox/internal/proto"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

const fakeKey = "fake-anthropic-key-for-tests"

type got struct {
	Method, Path string
	Header       http.Header
	Body         []byte
}

// recorder keeps a copy of every request before h answers it.
type recorder struct {
	h    http.Handler
	mu   sync.Mutex
	reqs []got
}

func (rec *recorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	rec.mu.Lock()
	rec.reqs = append(rec.reqs, got{r.Method, r.URL.Path, r.Header.Clone(), b})
	rec.mu.Unlock()
	r.Body = io.NopCloser(bytes.NewReader(b))
	rec.h.ServeHTTP(w, r)
}

func (rec *recorder) all() []got {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return slices.Clone(rec.reqs)
}

// fakes starts deskboxd's API on the fake runtime and a fake Messages API, both recording what they get. The fake
// Messages API answers with the fail statuses first, then with the script's replies in order, repeating the last.
func fakes(t *testing.T, fail []int, script ...string) (c *client.Client, desk, claude *recorder, url string) {
	t.Helper()
	c, desk, _ = fakeDesk(t)
	claude, url = fakeClaude(t, fail, script...)
	return c, desk, claude, url
}

// screen is every screenshot of the fake guest: the stand-in page, painted.
var screen = shotOf(1280, 800, true)

// shotOf is a white w x h PNG, with the stand-in page's text box on it if painted.
func shotOf(w, h int, painted bool) []byte {
	m := image.NewPaletted(image.Rect(0, 0, w, h), color.Palette{color.White, color.Black})
	if painted {
		m.SetColorIndex(41, inputBox[1], 1)
	}
	var b bytes.Buffer
	png.Encode(&b, m)
	return b.Bytes()
}

// fakeDesk starts deskboxd's API on the fake runtime, recording what it gets. Its browser loads a page through the
// session's proxy, where app.deskbox.test is the stand-in on this machine, and its screen is screen.
func fakeDesk(t *testing.T) (*client.Client, *recorder, *fakert.Runtime) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "deskbox-agent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	rt := fakert.New()
	rt.Browse, rt.Shot = true, func(string) []byte { return screen }
	up := httptest.NewUnstartedServer(nil)
	m, err := session.New(session.Config{Runtime: rt, Rootfs: "/r", GuestBin: "/g", StateDir: dir,
		MaxSessions: 2, ReadyWait: 5 * time.Second, Static: map[string]string{"app.deskbox.test": up.Listener.Addr().String()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	st := standin.New(m.Whose)
	up.Config.Handler = st
	up.Start()
	t.Cleanup(up.Close)
	desk := &recorder{h: (&api.Server{M: m, S: st}).Handler()}
	ds := httptest.NewServer(desk)
	t.Cleanup(ds.Close)
	return client.New(ds.URL), desk, rt
}

// fakeClaude starts a fake Messages API that answers with the fail statuses first, then with the script's replies in
// order, repeating the last.
func fakeClaude(t *testing.T, fail []int, script ...string) (*recorder, string) {
	t.Helper()
	var mu sync.Mutex
	n := 0
	claude := &recorder{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n < len(fail) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(fail[n])
			fmt.Fprintf(w, `{"type":"error","error":{"type":"overloaded_error","message":"busy %d"}}`, n)
		} else {
			io.WriteString(w, script[min(n-len(fail), len(script)-1)])
		}
		n++
	})}
	cs := httptest.NewServer(claude)
	t.Cleanup(cs.Close)
	return claude, cs.URL
}

// sent is a Messages API request as the fake got it.
type sent struct {
	Model    string           `json:"model"`
	Tools    []map[string]any `json:"tools"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

func decode(t *testing.T, b []byte) sent {
	t.Helper()
	var s sent
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// sentPart is a content block of a user turn; String renders it short: "text:hi", "image", "tu1 computer text:OK".
type sentPart struct {
	Type   string `json:"type"`
	Text   string `json:"text"`
	Source *struct {
		Type      string `json:"type"`
		MediaType string `json:"media_type"`
		Data      []byte `json:"data"`
	} `json:"source"`
	ToolUseID   string     `json:"tool_use_id"`
	ToolsetName string     `json:"toolset_name"`
	IsError     bool       `json:"is_error"`
	Content     []sentPart `json:"content"`
}

func (p sentPart) String() string {
	switch p.Type {
	case "text":
		return "text:" + p.Text
	case "image":
		if p.Source == nil || p.Source.Type != "base64" || p.Source.MediaType != "image/png" ||
			!bytes.Equal(p.Source.Data, screen) {
			return "bad image"
		}
		return "image"
	}
	s := p.Type + " " + p.ToolUseID + " " + p.ToolsetName
	if p.IsError {
		s += " error"
	}
	for _, c := range p.Content {
		s += " " + c.String()
	}
	return s
}

// lastTurn renders the newest message of a request.
func lastTurn(t *testing.T, s sent) []string {
	t.Helper()
	m := s.Messages[len(s.Messages)-1]
	var ps []sentPart
	if err := json.Unmarshal(m.Content, &ps); err != nil || m.Role != "user" {
		t.Fatalf("last turn %s %s: %v", m.Role, m.Content, err)
	}
	var out []string
	for _, p := range ps {
		out = append(out, p.String())
	}
	return out
}

// The model's replies, as the Messages API sends them. "bad" is the action fakert's guest fails.
var script = []string{
	`{"model":"claude-opus-5-5","stop_reason":"tool_use","usage":{"input_tokens":5000,"output_tokens":90},"content":[
		{"type":"thinking","thinking":"The text box is near the top.","signature":"sig-1"},
		{"type":"text","text":"Typing into the box."},
		{"type":"tool_use","id":"tu1","name":"left_click","toolset_name":"computer","input":{"coordinate":[400,314]}},
		{"type":"tool_use","id":"tu2","name":"type","toolset_name":"computer","input":{"text":"hello"}},
		{"type":"tool_use","id":"tu3","name":"key","toolset_name":"computer","input":{"text":"Tab","repeat":3}}]}`,
	`{"model":"claude-opus-5-5","stop_reason":"tool_use","content":[
		{"type":"tool_use","id":"tu4","name":"screenshot","toolset_name":"computer","input":{}},
		{"type":"tool_use","id":"tu5","name":"cursor_position","toolset_name":"computer","input":{}}]}`,
	`{"model":"claude-opus-5-5","stop_reason":"tool_use","content":[
		{"type":"tool_use","id":"tu6","name":"left_click","toolset_name":"computer","input":{"coordinate":[1,1]}},
		{"type":"tool_use","id":"tu7","name":"bad","toolset_name":"computer","input":{}},
		{"type":"tool_use","id":"tu8","name":"type","toolset_name":"computer","input":{"text":"never"}}]}`,
	`{"model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"Done."}]}`,
}

func TestAgent(t *testing.T) {
	c, desk, claude, url := fakes(t, []int{529}, script...)
	out := t.TempDir()
	if err := agent(context.Background(), c, out, agentRun{Task: "Type hello", MaxSteps: 10, Key: fakeKey,
		Messages: url}); err != nil {
		t.Fatal(err)
	}

	reqs := claude.all()
	if len(reqs) != 5 {
		t.Fatalf("%d Messages API calls, want 5: one overloaded and retried, then four steps", len(reqs))
	}
	for _, r := range reqs {
		if r.Header.Get("X-Api-Key") != fakeKey || r.Header.Get("Anthropic-Version") != apiVersion ||
			r.Header.Get("Anthropic-Beta") != fallbackBeta {
			t.Fatalf("headers %v", r.Header)
		}
	}
	if !bytes.Equal(reqs[0].Body, reqs[1].Body) {
		t.Fatal("the retry sent a different request")
	}
	first := decode(t, reqs[1].Body)
	toolset := []map[string]any{{"type": "computer_toolset_20260801",
		"configs": map[string]any{"zoom": map[string]any{"enabled": false}}}}
	if first.Model != defaultModel || !reflect.DeepEqual(first.Tools, toolset) {
		t.Fatalf("model %q, tools %v", first.Model, first.Tools)
	}
	// One user turn per step: the task and a screenshot, then a tool_result for every call, each naming the
	// toolset; a batch that doesn't end on a screenshot gets one on its last result; after a failure, the halt text.
	want := [][]string{
		{"text:Type hello", "image"},
		{"tool_result tu1 computer text:OK", "tool_result tu2 computer text:OK",
			"tool_result tu3 computer text:OK image"},
		{"tool_result tu4 computer image", "tool_result tu5 computer text:X=640, Y=400 image"},
		{"tool_result tu6 computer text:OK", "tool_result tu7 computer error text:deskboxd 400: bad request: unknown action",
			"tool_result tu8 computer error text:" + haltText},
	}
	for i, w := range want {
		if g := lastTurn(t, decode(t, reqs[i+1].Body)); !slices.Equal(g, w) {
			t.Errorf("step %d sent\n%q\nwant\n%q", i+1, g, w)
		}
	}
	// Claude's reply goes back as it came, thinking signature and all.
	second := decode(t, reqs[2].Body)
	var gotReply, wantReply struct{ Content any }
	json.Unmarshal([]byte(`{"content":`+string(second.Messages[1].Content)+`}`), &gotReply)
	json.Unmarshal([]byte(script[0]), &wantReply)
	if second.Messages[1].Role != "assistant" || !reflect.DeepEqual(gotReply, wantReply) {
		t.Fatalf("reply sent back as %s", second.Messages[1].Content)
	}

	// What deskboxd ran, in order. The agent looked until the page was on screen before 00-start.png; key's repeat
	// became repeated chords; nothing ran after the failed action.
	var acts []string
	all := desk.all()
	for _, r := range all {
		if bytes.Contains(r.Body, []byte(fakeKey)) || strings.Contains(fmt.Sprint(r.Header), fakeKey) {
			t.Fatalf("the API key reached deskboxd: %s %s", r.Method, r.Path)
		}
		if strings.HasSuffix(r.Path, "/actions") {
			var a proto.Action
			json.Unmarshal(r.Body, &a)
			acts = append(acts, strings.TrimSpace(a.Action+" "+a.Text))
		}
	}
	wantActs := []string{"screenshot", "screenshot", "left_click", "type hello", "key Tab Tab Tab", "screenshot",
		"screenshot", "cursor_position", "screenshot", "left_click", "bad"}
	if !slices.Equal(acts, wantActs) {
		t.Fatalf("deskboxd ran %q\nwant %q", acts, wantActs)
	}
	if !strings.HasSuffix(all[1].Path, "/standin") || !strings.HasSuffix(all[len(all)-2].Path, "/standin") {
		t.Fatalf("the stand-in record was not read before the first look and before the delete: %v", all)
	}
	if last := all[len(all)-1]; last.Method != "DELETE" {
		t.Fatalf("the session the agent created was not deleted; last call %s %s", last.Method, last.Path)
	}

	b, err := os.ReadFile(filepath.Join(out, "agent.json"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(b, []byte(fakeKey)) {
		t.Fatal("the API key is in agent.json")
	}
	var lg agentLog
	if err := json.Unmarshal(b, &lg); err != nil {
		t.Fatal(err)
	}
	if lg.Stop != "end_turn" || len(lg.Steps) != 5 || lg.Model != defaultModel ||
		!slices.Equal(lg.Steps[1].Thinking, []string{"The text box is near the top."}) ||
		!slices.Equal(lg.Steps[4].Text, []string{"Done."}) || lg.Steps[1].Usage == nil {
		t.Fatalf("log %s", b)
	}
	// The fake browser's one page load went through the proxy, which added the session's credential.
	if s := lg.Standin; s == nil || s.Requests != 1 || s.Authorized != 1 || s.FirstVisits != 1 {
		t.Fatalf("stand-in record in the log: %+v", lg.Standin)
	}
	var names []string
	for _, s := range lg.Steps {
		for _, a := range s.Actions {
			names = append(names, fmt.Sprintf("%d %s %s %s", s.Step, a.Name, a.Screenshot, a.Error))
		}
	}
	wantNames := []string{"0 screenshot 00-start.png ", "1 left_click  ", "1 type  ", "1 key  ", "1 screenshot 01-after.png ",
		"2 screenshot 02-1.png ", "2 cursor_position  ", "2 screenshot 02-after.png ", "3 left_click  ",
		"3 bad  deskboxd 400: bad request: unknown action", "3 type  " + haltText}
	if !slices.Equal(names, wantNames) {
		t.Fatalf("log actions %q\nwant %q", names, wantNames)
	}
	for _, f := range []string{"00-start.png", "01-after.png", "02-1.png", "02-after.png"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAgentStops(t *testing.T) {
	ctx := context.Background()
	shot := `{"model":"claude-test","stop_reason":"tool_use","content":[
		{"type":"tool_use","id":"s","name":"screenshot","toolset_name":"computer","input":{}}]}`

	t.Run("no key", func(t *testing.T) {
		c, desk, claude, url := fakes(t, nil, shot)
		err := agent(ctx, c, t.TempDir(), agentRun{Task: "x", MaxSteps: 3, Messages: url})
		if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
			t.Fatalf("ran without a key: %v", err)
		}
		if len(desk.all()) != 0 || len(claude.all()) != 0 {
			t.Fatal("without a key the agent still called deskboxd or the model")
		}
	})

	t.Run("max steps on an existing session", func(t *testing.T) {
		c, _, claude, url := fakes(t, nil, shot)
		cr, err := c.Create(ctx, session.Spec{})
		if err != nil {
			t.Fatal(err)
		}
		out := t.TempDir()
		err = agent(ctx, c, out, agentRun{Task: "x", Session: cr.Session.ID, MaxSteps: 2, Model: "claude-test",
			Key: fakeKey, Messages: url})
		if err == nil || !strings.Contains(err.Error(), "max_steps") {
			t.Fatalf("want max_steps, got %v", err)
		}
		reqs := claude.all()
		if len(reqs) != 2 || decode(t, reqs[0].Body).Model != "claude-test" {
			t.Fatalf("%d model calls", len(reqs))
		}
		if _, err := c.Info(ctx, cr.Session.ID); err != nil {
			t.Fatalf("the agent deleted a session it did not create: %v", err)
		}
		b, _ := os.ReadFile(filepath.Join(out, "agent.json"))
		var lg agentLog
		if json.Unmarshal(b, &lg) != nil || lg.Stop != "max_steps" || lg.Standin == nil {
			t.Fatalf("log %s", b)
		}
	})

	t.Run("refusal", func(t *testing.T) {
		c, _, claude, url := fakes(t, nil,
			`{"model":"claude-opus-5-5","stop_reason":"refusal","stop_details":{"type":"refusal","category":null},"content":[]}`)
		out := t.TempDir()
		err := agent(ctx, c, out, agentRun{Task: "x", MaxSteps: 5, Key: fakeKey, Messages: url})
		if err == nil || !strings.Contains(err.Error(), "refusal") || len(claude.all()) != 1 {
			t.Fatalf("refusal: %v, %d calls", err, len(claude.all()))
		}
	})

	t.Run("max_tokens runs no tools", func(t *testing.T) {
		c, desk, _, url := fakes(t, nil, `{"model":"claude-opus-5-5","stop_reason":"max_tokens","content":[
			{"type":"tool_use","id":"t","name":"left_click","toolset_name":"computer","input":{"coordinate":[1,1]}}]}`)
		err := agent(ctx, c, t.TempDir(), agentRun{Task: "x", MaxSteps: 5, Key: fakeKey, Messages: url})
		if err == nil || !strings.Contains(err.Error(), "max_tokens") {
			t.Fatalf("want max_tokens, got %v", err)
		}
		for _, r := range desk.all() {
			if bytes.Contains(r.Body, []byte("left_click")) {
				t.Fatal("ran a tool call from a reply cut short by max_tokens")
			}
		}
	})

	t.Run("client error is not retried", func(t *testing.T) {
		c, _, claude, url := fakes(t, []int{400}, shot)
		out := t.TempDir()
		err := agent(ctx, c, out, agentRun{Task: "x", MaxSteps: 5, Key: fakeKey, Messages: url})
		if err == nil || !strings.Contains(err.Error(), "messages API 400") || len(claude.all()) != 1 {
			t.Fatalf("400: %v, %d calls", err, len(claude.all()))
		}
		b, _ := os.ReadFile(filepath.Join(out, "agent.json"))
		var lg agentLog
		if json.Unmarshal(b, &lg) != nil || !strings.Contains(lg.Stop, "messages API 400") {
			t.Fatalf("log %s", b)
		}
	})

	t.Run("the key does not follow a redirect", func(t *testing.T) {
		c, _, _, _ := fakes(t, nil, shot)
		elsewhere := &recorder{h: http.NotFoundHandler()}
		es := httptest.NewServer(elsewhere)
		defer es.Close()
		rs := httptest.NewServer(http.RedirectHandler(es.URL, http.StatusTemporaryRedirect))
		defer rs.Close()
		err := agent(ctx, c, t.TempDir(), agentRun{Task: "x", MaxSteps: 1, Key: fakeKey, Messages: rs.URL})
		if err == nil || !strings.Contains(err.Error(), "messages API 307") || len(elsewhere.all()) != 0 {
			t.Fatalf("redirect: %v, %d requests elsewhere", err, len(elsewhere.all()))
		}
	})

	t.Run("transient errors are retried twice", func(t *testing.T) {
		c, _, claude, url := fakes(t, []int{529, 500, 529}, shot)
		err := agent(ctx, c, t.TempDir(), agentRun{Task: "x", MaxSteps: 5, Key: fakeKey, Messages: url})
		if err == nil || !strings.Contains(err.Error(), "messages API 529") || len(claude.all()) != 3 {
			t.Fatalf("529: %v, %d calls", err, len(claude.all()))
		}
	})

	done := script[len(script)-1] // end_turn

	t.Run("an earlier run in --out", func(t *testing.T) {
		c, desk, claude, url := fakes(t, nil, done)
		for _, f := range []string{"agent.json", "03-after.png"} {
			out := t.TempDir()
			os.WriteFile(filepath.Join(out, f), nil, 0o644)
			err := agent(ctx, c, out, agentRun{Task: "x", MaxSteps: 3, Key: fakeKey, Messages: url})
			if err == nil || !strings.Contains(err.Error(), "already holds an agent run") {
				t.Fatalf("%s: %v", f, err)
			}
		}
		if len(desk.all()) != 0 || len(claude.all()) != 0 {
			t.Fatal("with an earlier run in --out the agent still called deskboxd or the model")
		}
	})

	t.Run("cancelled, it still deletes its session", func(t *testing.T) {
		c, desk, _ := fakeDesk(t)
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		cs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cancel() // Ctrl-C while Claude thinks: whatever the answer, the run is over
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer cs.Close()
		out := t.TempDir()
		err := agent(ctx, c, out, agentRun{Task: "x", MaxSteps: 5, Key: fakeKey, Messages: cs.URL})
		all := desk.all()
		last := all[len(all)-1]
		if !errors.Is(err, context.Canceled) || last.Method != "DELETE" {
			t.Fatalf("%v; last call %s %s", err, last.Method, last.Path)
		}
		if _, err := c.Info(context.Background(), strings.TrimPrefix(last.Path, "/v1/sessions/")); err == nil {
			t.Fatal("the session is still there")
		}
		b, _ := os.ReadFile(filepath.Join(out, "agent.json"))
		var lg agentLog
		if json.Unmarshal(b, &lg) != nil || lg.Stop != context.Canceled.Error() || lg.Standin == nil {
			t.Fatalf("log %s", b)
		}
	})

	t.Run("x-should-retry overrides the status", func(t *testing.T) {
		c, _, _ := fakeDesk(t)
		for _, tc := range []struct {
			status      int
			retry, want string
			calls       int
		}{{529, "false", "messages API 529", 1}, {400, "true", "", 2}} {
			var n atomic.Int32
			claude := &recorder{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if n.Add(1) > 1 {
					io.WriteString(w, done)
					return
				}
				w.Header().Set("X-Should-Retry", tc.retry)
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(tc.status)
			})}
			cs := httptest.NewServer(claude)
			err := agent(ctx, c, t.TempDir(), agentRun{Task: "x", MaxSteps: 5, Key: fakeKey, Messages: cs.URL})
			cs.Close()
			ok := err == nil
			if tc.want != "" {
				ok = err != nil && strings.Contains(err.Error(), tc.want)
			}
			if !ok || len(claude.all()) != tc.calls {
				t.Fatalf("%d with X-Should-Retry %s: %v, %d calls", tc.status, tc.retry, err, len(claude.all()))
			}
		}
	})

	t.Run("a dropped connection is retried", func(t *testing.T) {
		c, _, _ := fakeDesk(t)
		var n atomic.Int32
		claude := &recorder{h: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if n.Add(1) > 1 {
				io.WriteString(w, done)
				return
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		})}
		cs := httptest.NewServer(claude)
		defer cs.Close()
		err := agent(ctx, c, t.TempDir(), agentRun{Task: "x", MaxSteps: 5, Key: fakeKey, Messages: cs.URL})
		if err != nil || len(claude.all()) != 2 {
			t.Fatalf("%v, %d calls", err, len(claude.all()))
		}
	})

	t.Run("a broken screenshot fails its call, not the request", func(t *testing.T) {
		c, _, rt := fakeDesk(t)
		claude, url := fakeClaude(t, nil, shot, done)
		var n atomic.Int32
		rt.Mu.Lock()
		rt.Shot = func(string) []byte {
			if n.Add(1) > 2 { // after waitPage's look and 00-start.png, the guest sends nothing
				return nil
			}
			return screen
		}
		rt.Mu.Unlock()
		if err := agent(ctx, c, t.TempDir(), agentRun{Task: "x", MaxSteps: 5, Key: fakeKey, Messages: url}); err != nil {
			t.Fatal(err)
		}
		reqs := claude.all()
		if g := lastTurn(t, decode(t, reqs[1].Body)); len(g) != 1 ||
			!strings.HasPrefix(g[0], "tool_result s computer error text:screenshot is not a PNG (0 bytes)") {
			t.Fatalf("sent %q", g)
		}
	})

	t.Run("a screen over the image limits stops the run before the model", func(t *testing.T) {
		c, _, rt := fakeDesk(t)
		claude, url := fakeClaude(t, nil, shot)
		big := shotOf(2560, 1600, true)
		rt.Mu.Lock()
		rt.Shot = func(string) []byte { return big }
		rt.Mu.Unlock()
		err := agent(ctx, c, t.TempDir(), agentRun{Task: "x", MaxSteps: 5, Key: fakeKey, Messages: url})
		if err == nil || !strings.Contains(err.Error(), "2560x1600, over the model's image limits") || len(claude.all()) != 0 {
			t.Fatalf("%v, %d model calls", err, len(claude.all()))
		}
	})

	t.Run("408 and 409 are retried", func(t *testing.T) {
		c, _, claude, url := fakes(t, []int{408, 409}, done)
		err := agent(ctx, c, t.TempDir(), agentRun{Task: "x", MaxSteps: 5, Key: fakeKey, Messages: url})
		if err != nil || len(claude.all()) != 3 {
			t.Fatalf("%v, %d calls", err, len(claude.all()))
		}
	})
}

func TestMember(t *testing.T) {
	for _, tc := range []struct {
		name, toolset, input string
		want                 proto.Action
		err                  string
	}{
		{"left_click", "computer", `{"coordinate":[5,6],"text":"shift"}`,
			proto.Action{Action: "left_click", Coordinate: []int{5, 6}, Text: "shift"}, ""},
		{"scroll", "computer", `{"coordinate":[1,2],"scroll_direction":"down","scroll_amount":3}`,
			proto.Action{Action: "scroll", Coordinate: []int{1, 2}, ScrollDirection: "down", ScrollAmount: 3}, ""},
		{"key", "computer", `{"text":"ctrl+z","repeat":2}`, proto.Action{Action: "key", Text: "ctrl+z ctrl+z"}, ""},
		{"key", "computer", `{"text":"Return","repeat":1}`, proto.Action{Action: "key", Text: "Return"}, ""},
		{"key", "computer", `{"text":"a","repeat":101}`, proto.Action{}, "repeat must be"},
		{"wait", "computer", `{"duration":1.5}`, proto.Action{Action: "wait", Duration: 1.5}, ""},
		{"wait", "computer", `{"duration":10}`, proto.Action{Action: "wait", Duration: 10}, ""},
		// the toolset allows 300 s, but the guest would stop at guest.MaxWait
		{"wait", "computer", `{"duration":30}`, proto.Action{}, "over this desktop's limit of 10s"},
		{"hold_key", "computer", `{"text":"shift","duration":10.5}`, proto.Action{}, "over this desktop's limit"},
		{"left_click_drag", "computer", `{"start_coordinate":[1,2],"coordinate":[3,4]}`,
			proto.Action{Action: "left_click_drag", StartCoordinate: []int{1, 2}, Coordinate: []int{3, 4}}, ""},
		// the guest would drag without the modifier
		{"left_click_drag", "computer", `{"start_coordinate":[1,2],"coordinate":[3,4],"text":"shift"}`, proto.Action{},
			"modifier keys on left_click_drag are not supported"},
		{"type", "computer", `[1]`, proto.Action{}, "bad input"},
		{"bash", "", `{"command":"id"}`, proto.Action{}, `no tool "bash"`},
	} {
		a, err := member(block{Name: tc.name, ToolsetName: tc.toolset, Input: json.RawMessage(tc.input)})
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s %s: err %v, want %q", tc.name, tc.input, err, tc.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(a, tc.want) {
			t.Errorf("%s %s: %+v %v, want %+v", tc.name, tc.input, a, err, tc.want)
		}
	}
}

func TestAnswer(t *testing.T) {
	if p, err := answer(proto.Action{Action: "wait"}, client.Result{}); err != nil || p[0].Text != "OK" {
		t.Fatalf("wait %+v %v", p, err)
	}
	if p, err := answer(proto.Action{Action: "cursor_position"}, client.Result{Cursor: []int{3, 4}}); err != nil ||
		p[0].Text != "X=3, Y=4" {
		t.Fatalf("cursor %+v %v", p, err)
	}
	if _, err := answer(proto.Action{Action: "cursor_position"}, client.Result{}); err == nil {
		t.Fatal("cursor_position without a position: no error")
	}
}

func TestRetryWait(t *testing.T) {
	h := func(kv ...string) http.Header {
		h := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			h.Set(kv[i], kv[i+1])
		}
		return h
	}
	for _, tc := range []struct {
		try, status int // status 0: no answer
		h           http.Header
		wait        time.Duration
		retry       bool
	}{
		{0, 0, nil, time.Second, true},
		{1, 0, nil, 2 * time.Second, true},
		{2, 0, nil, 0, false}, // two retries at most
		{0, 408, nil, time.Second, true},
		{0, 409, nil, time.Second, true},
		{1, 500, nil, 2 * time.Second, true},
		{0, 429, h("Retry-After", "7"), 7 * time.Second, true},
		{0, 529, h("Retry-After", "0"), 0, true},
		{0, 529, h("Retry-After", "soon"), time.Second, true},
		{0, 529, h("Retry-After", "-1"), time.Second, true},
		{0, 400, nil, 0, false},
		{0, 307, nil, 0, false},
		{0, 529, h("X-Should-Retry", "false"), 0, false},
		{0, 400, h("X-Should-Retry", "true", "Retry-After", "3"), 3 * time.Second, true},
		{2, 400, h("X-Should-Retry", "true"), 0, false},
	} {
		if wait, retry := retryWait(tc.try, tc.status, tc.h); wait != tc.wait || retry != tc.retry {
			t.Errorf("try %d, %d %v: %v %v, want %v %v", tc.try, tc.status, tc.h, wait, retry, tc.wait, tc.retry)
		}
	}
}

func TestCheckShot(t *testing.T) {
	for _, tc := range []struct {
		name string
		img  []byte
		err  string
	}{
		{"1280x800", screen, ""},
		{"92 x 52 = 4784 visual tokens, the most there can be", shotOf(2576, 1456, false), ""},
		{"no image", nil, "not a PNG"},
		{"not a PNG", []byte("png:dbx-1"), "not a PNG"},
		{"92 x 58 = 5336 visual tokens", shotOf(2560, 1600, false), "2560x1600, over the model's image limits"},
		{"long edge over 2576", shotOf(2600, 100, false), "over the model's image limits"},
	} {
		err := checkShot(tc.img)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: err %v, want %q", tc.name, err, tc.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestWaitPage(t *testing.T) {
	ctx := context.Background()
	c, _, rt := fakeDesk(t)
	app, err := c.Create(ctx, session.Spec{Allow: []string{"app.deskbox.test"},
		Credentials: []session.CredSpec{{Host: "app.deskbox.test"}}, URL: appURL})
	if err != nil {
		t.Fatal(err)
	}
	if err := waitPage(ctx, c, app.Session.ID, 5*time.Second); err != nil {
		t.Fatalf("page loaded and painted: %v", err)
	}
	// Off the session's allowlist, the proxy refuses the name before any lookup, so the page never loads.
	off, err := c.Create(ctx, session.Spec{URL: otherURL})
	if err != nil {
		t.Fatal(err)
	}
	if err := waitPage(ctx, c, off.Session.ID, 200*time.Millisecond); err == nil {
		t.Fatal("a page that never loaded: no error")
	}
	blank := shotOf(1280, 800, false)
	rt.Mu.Lock()
	rt.Shot = func(string) []byte { return blank }
	rt.Mu.Unlock()
	if err := waitPage(ctx, c, app.Session.ID, 200*time.Millisecond); err == nil {
		t.Fatal("a page that loaded but is not on screen: no error")
	}
}

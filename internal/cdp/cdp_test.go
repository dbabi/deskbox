package cdp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// cmd is a command as the fake browser reads it.
type cmd struct {
	ID        uint64          `json:"id"`
	SessionID string          `json:"sessionId"`
	Method    string          `json:"method"`
	Params    json.RawMessage `json:"params"`
}

// fake plays chromium on the browser's ends of Pipe: it reads commands from fd 3 and writes reply's messages, each
// with a NUL after it, to fd 4.
type fake struct {
	c   *Client
	in  *os.File
	out *os.File
	mu  sync.Mutex
	got []cmd
}

func start(t *testing.T, reply func(cmd) []string) *fake {
	t.Helper()
	c, files, err := Pipe()
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{c: c, in: files[0], out: files[1]}
	t.Cleanup(func() {
		c.Close()
		f.in.Close()
		f.out.Close()
	})
	if reply != nil {
		go f.serve(reply)
	}
	return f
}

func (f *fake) serve(reply func(cmd) []string) {
	br := bufio.NewReader(f.in)
	for {
		b, err := br.ReadBytes(0)
		if err != nil {
			return
		}
		var m cmd
		json.Unmarshal(b[:len(b)-1], &m)
		f.mu.Lock()
		f.got = append(f.got, m)
		f.mu.Unlock()
		for _, s := range reply(m) {
			if _, err := f.out.WriteString(s + "\x00"); err != nil {
				return
			}
		}
	}
}

// log is the commands the browser got: method, then session and decoded params where there are any.
func (f *fake) log() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.got {
		s := m.Method
		if m.SessionID != "" {
			s += " @" + m.SessionID
		}
		if len(m.Params) > 0 {
			var p map[string]any
			json.Unmarshal(m.Params, &p)
			s += fmt.Sprint(" ", p)
		}
		out = append(out, s)
	}
	return strings.Join(out, "\n")
}

// browser answers as chromium does (shapes from chromium 159 on the pipe): its tabs are page targets, listed next to
// a service worker and a prerendered page, which are not tabs.
type browser struct {
	mu       sync.Mutex
	tabs     []string
	sessions int
	navigate func(m cmd) []string // nil: answer as chromium does
}

func (b *browser) setTabs(ids ...string) {
	b.mu.Lock()
	b.tabs = ids
	b.mu.Unlock()
}

func (b *browser) reply(m cmd) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch m.Method {
	case "Target.getTargets":
		infos := []string{
			`{"targetId":"W1","type":"service_worker","title":"sw","url":"http://a.test/sw.js","attached":false}`,
			`{"targetId":"P1","type":"page","subtype":"prerender","title":"","url":"http://a.test/next","attached":false}`,
		}
		for _, id := range b.tabs {
			infos = append(infos, fmt.Sprintf(`{"targetId":%q,"type":"page","title":"about:blank","url":"about:blank","attached":false,"canAccessOpener":false}`, id))
		}
		return []string{fmt.Sprintf(`{"id":%d,"result":{"targetInfos":[%s]}}`, m.ID, strings.Join(infos, ","))}
	case "Target.attachToTarget":
		b.sessions++
		s := fmt.Sprintf("S%d", b.sessions)
		return []string{
			// chromium sends the event before the answer
			fmt.Sprintf(`{"method":"Target.attachedToTarget","params":{"sessionId":%q,"targetInfo":{"type":"page"},"waitingForDebugger":false}}`, s),
			fmt.Sprintf(`{"id":%d,"result":{"sessionId":%q}}`, m.ID, s),
		}
	case "Page.navigate":
		if b.navigate != nil {
			return b.navigate(m)
		}
		return []string{fmt.Sprintf(`{"id":%d,"result":{"frameId":"F","loaderId":"L","isDownload":false},"sessionId":%q}`, m.ID, m.SessionID)}
	}
	return []string{fmt.Sprintf(`{"id":%d,"error":{"code":-32601,"message":"'%s' wasn't found"}}`, m.ID, m.Method)}
}

func deadline(t *testing.T, d time.Duration) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	t.Cleanup(cancel)
	return ctx
}

func TestNavigate(t *testing.T) {
	b := &browser{tabs: []string{"T1"}}
	f := start(t, b.reply)
	if err := f.c.Navigate(deadline(t, 5*time.Second), "http://a.test/"); err != nil {
		t.Fatal(err)
	}
	// The second navigate reuses the session: no second attach.
	if err := f.c.Navigate(deadline(t, 5*time.Second), "https://b.test/x?y=1&z=<2>"); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		`Target.getTargets`,
		`Target.attachToTarget map[flatten:true targetId:T1]`,
		`Page.navigate @S1 map[url:http://a.test/]`,
		`Target.getTargets`,
		`Page.navigate @S1 map[url:https://b.test/x?y=1&z=<2>]`,
	}, "\n")
	if got := f.log(); got != want {
		t.Fatalf("browser got\n%s\nwant\n%s", got, want)
	}
}

func TestNavigateNewTab(t *testing.T) {
	b := &browser{tabs: []string{"T1"}}
	f := start(t, b.reply)
	if err := f.c.Attach(deadline(t, 5*time.Second)); err != nil {
		t.Fatal(err)
	}
	b.setTabs("T2") // the agent closed the tab and opened another
	if err := f.c.Navigate(deadline(t, 5*time.Second), "http://a.test/"); err != nil {
		t.Fatal(err)
	}
	if got := f.log(); !strings.HasSuffix(got, "Target.attachToTarget map[flatten:true targetId:T2]\nPage.navigate @S2 map[url:http://a.test/]") {
		t.Fatalf("browser got\n%s", got)
	}
}

func TestNavigateNotOneTab(t *testing.T) {
	for _, tabs := range [][]string{nil, {"T1", "T2"}} {
		b := &browser{tabs: tabs}
		f := start(t, b.reply)
		err := f.c.Navigate(deadline(t, 5*time.Second), "http://a.test/")
		if !errors.Is(err, ErrTabs) {
			t.Errorf("%d tabs: %v, want ErrTabs", len(tabs), err)
		}
		if got := f.log(); got != "Target.getTargets" {
			t.Errorf("%d tabs: browser got\n%s", len(tabs), got)
		}
		if f.c.Err() != nil {
			t.Errorf("%d tabs: client ended: %v", len(tabs), f.c.Err())
		}
	}
}

func TestNavigateRefused(t *testing.T) {
	b := &browser{tabs: []string{"T1"}}
	b.navigate = func(m cmd) []string {
		return []string{fmt.Sprintf(`{"id":%d,"error":{"code":-32000,"message":"Cannot navigate to invalid URL"},"sessionId":%q}`, m.ID, m.SessionID)}
	}
	f := start(t, b.reply)
	err := f.c.Navigate(deadline(t, 5*time.Second), "http://a.test/")
	var e *Error
	if !errors.As(err, &e) || e.Code != -32000 || e.Message != "Cannot navigate to invalid URL" {
		t.Fatalf("got %v, want the browser's error", err)
	}
	// A refused navigate may mean a stale session, so the next one attaches again.
	b.mu.Lock()
	b.navigate = nil
	b.mu.Unlock()
	if err := f.c.Navigate(deadline(t, 5*time.Second), "http://a.test/"); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(f.log(), "Target.attachToTarget"); n != 2 {
		t.Fatalf("%d attaches, want 2:\n%s", n, f.log())
	}
}

func TestUnknownSession(t *testing.T) {
	// What chromium 159 sends for a session it does not know: an error answer with no session id.
	b := &browser{tabs: []string{"T1"}}
	b.navigate = func(m cmd) []string {
		return []string{fmt.Sprintf(`{"id":%d,"error":{"code":-32001,"message":"Session with given id not found."}}`, m.ID)}
	}
	f := start(t, b.reply)
	err := f.c.Navigate(deadline(t, 5*time.Second), "http://a.test/")
	var e *Error
	if !errors.As(err, &e) || e.Code != -32001 {
		t.Fatalf("got %v, want the browser's error", err)
	}
}

func TestNavigateSlowPage(t *testing.T) {
	// The browser answers Page.navigate only when the page's response starts. A page that takes longer than the
	// caller waits is still a navigation, and the late answer must not be taken for the next call's.
	b := &browser{tabs: []string{"T1"}}
	var held uint64
	b.navigate = func(m cmd) []string {
		if held == 0 {
			held = m.ID
			return nil
		}
		return []string{
			fmt.Sprintf(`{"id":%d,"error":{"code":1,"message":"late answer"},"sessionId":%q}`, held, m.SessionID),
			fmt.Sprintf(`{"id":%d,"result":{"frameId":"F"},"sessionId":%q}`, m.ID, m.SessionID),
		}
	}
	f := start(t, b.reply)
	t0 := time.Now()
	if err := f.c.Navigate(deadline(t, 100*time.Millisecond), "http://slow.test/"); err != nil {
		t.Fatalf("slow page: %v, want nil", err)
	}
	if d := time.Since(t0); d < 100*time.Millisecond {
		t.Fatalf("returned after %v, before the deadline", d)
	}
	if err := f.c.Navigate(deadline(t, 5*time.Second), "http://a.test/"); err != nil {
		t.Fatalf("next navigate: %v", err)
	}
	if n := strings.Count(f.log(), "Target.attachToTarget"); n != 1 {
		t.Fatalf("%d attaches, want 1: an unanswered navigate keeps its session", n)
	}
}

func TestNoAnswer(t *testing.T) {
	// A browser that reads but never answers: Navigate fails (the URL never went out), and the client lives on.
	f := start(t, func(cmd) []string { return nil })
	err := f.c.Navigate(deadline(t, 100*time.Millisecond), "http://a.test/")
	if !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("got %v, want ErrNoAnswer", err)
	}
	if f.c.Err() != nil {
		t.Fatalf("client ended: %v", f.c.Err())
	}
	// A context already over sends nothing at all.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.c.Navigate(ctx, "http://a.test/"); err == nil || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("got %v, want not sent", err)
	}
	if got := f.log(); got != "Target.getTargets" {
		t.Fatalf("browser got\n%s", got)
	}
}

func TestJunkIsDropped(t *testing.T) {
	// Everything the browser sends before the real answer is dropped without ending the client, including an
	// answer to this very call that is over MaxMsg.
	f := start(t, func(m cmd) []string {
		return []string{
			"not json",
			"",
			`{"id":"1","result":{"n":-1}}`,
			`{"id":-1,"result":{"n":-1}}`,
			`{"id":1.5,"result":{"n":-1}}`,
			`[1,2,3]`,
			`{"method":"Target.targetCrashed","params":{"targetId":"T1"}}`,
			`{"id":999,"result":{"n":-1}}`,
			`{"error":{"code":-32700,"message":"JSON: invalid token at position 0"}}`,
			fmt.Sprintf(`{"id":%d,"result":{"n":-1,"pad":"%s"}}`, m.ID, strings.Repeat("x", MaxMsg)),
			fmt.Sprintf(`{"id":%d,"result":{"n":7}}`, m.ID),
		}
	})
	var out struct{ N int }
	if err := f.c.call(deadline(t, 10*time.Second), "", "Test.echo", nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.N != 7 {
		t.Fatalf("got the answer %d, want 7", out.N)
	}
	if f.c.Err() != nil {
		t.Fatalf("client ended: %v", f.c.Err())
	}
}

func TestBadAnswers(t *testing.T) {
	long := strings.Repeat("s", 10000)
	cases := map[string]string{
		"wrong session":  `{"id":%d,"result":{},"sessionId":"` + long + `"}`,
		"no result":      `{"id":%d}`,
		"bad result":     `{"id":%d,"result":{"sessionId":` + strings.Repeat("9", 10000) + `}}`,
		"no session id":  `{"id":%d,"result":{}}`,
		"browser error":  `{"id":%d,"error":{"code":-32000,"message":"` + long + `"}}`,
		"result is null": `{"id":%d,"result":null}`,
	}
	for name, ans := range cases {
		f := start(t, func(m cmd) []string {
			if m.Method == "Target.getTargets" {
				return []string{fmt.Sprintf(`{"id":%d,"result":{"targetInfos":[{"targetId":"T1","type":"page"}]}}`, m.ID)}
			}
			return []string{fmt.Sprintf(ans, m.ID)}
		})
		err := f.c.Attach(deadline(t, 5*time.Second))
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		// The browser's text is clipped: it ends up in the guest's log on the host.
		if len(err.Error()) > 500 {
			t.Errorf("%s: %d-byte error", name, len(err.Error()))
		}
		if f.c.Err() != nil {
			t.Errorf("%s: client ended: %v", name, f.c.Err())
		}
	}
}

func TestOutOfOrder(t *testing.T) {
	// Answers come back in any order; each goes to its own call.
	const n = 8
	var mu sync.Mutex
	var held []cmd
	f := start(t, func(m cmd) []string {
		mu.Lock()
		defer mu.Unlock()
		if held = append(held, m); len(held) < n {
			return nil
		}
		var out []string
		for i := len(held) - 1; i >= 0; i-- {
			out = append(out, fmt.Sprintf(`{"id":%d,"result":%s}`, held[i].ID, held[i].Params))
		}
		return out
	})
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 1; i <= n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out struct{ N int }
			if err := f.c.call(deadline(t, 10*time.Second), "", "Test.echo", map[string]int{"n": i}, &out); err != nil {
				errs <- err
			} else if out.N != i {
				errs <- fmt.Errorf("call %d got the answer for %d", i, out.N)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestBrowserGone(t *testing.T) {
	f := start(t, nil)
	go f.serve(func(cmd) []string {
		f.out.Close() // the browser exits instead of answering
		return nil
	})
	err := f.c.Navigate(deadline(t, 5*time.Second), "http://a.test/")
	if !errors.Is(err, io.EOF) || f.c.Err() == nil {
		t.Fatalf("got %v (client: %v), want EOF", err, f.c.Err())
	}
	// Once the pipe is gone, calls fail at once and send nothing.
	t0 := time.Now()
	if err := f.c.Navigate(deadline(t, 5*time.Second), "http://a.test/"); !errors.Is(err, io.EOF) {
		t.Fatalf("after EOF: %v", err)
	}
	if d := time.Since(t0); d > time.Second {
		t.Fatalf("after EOF the call took %v", d)
	}
	if got := f.log(); got != "Target.getTargets" {
		t.Fatalf("browser got\n%s", got)
	}
}

func TestBrowserStopsReading(t *testing.T) {
	// Nothing reads the browser's fd 3. A command bigger than the pipe's buffer blocks until the deadline, and a
	// half-written command ends the client.
	f := start(t, nil)
	err := f.c.call(deadline(t, 200*time.Millisecond), "", "Page.navigate", map[string]string{"url": strings.Repeat("x", 1<<20)}, nil)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("got %v, want a write deadline", err)
	}
	if f.c.Err() == nil {
		t.Fatal("client still up after a half-written command")
	}
	if err := f.c.Attach(deadline(t, 5*time.Second)); err == nil {
		t.Fatal("call after a failed write succeeded")
	}
}

func TestClose(t *testing.T) {
	f := start(t, (&browser{tabs: []string{"T1"}}).reply)
	f.c.Close()
	if err := f.c.Attach(deadline(t, 5*time.Second)); err == nil {
		t.Fatal("attach after close succeeded")
	}
}

func TestNext(t *testing.T) {
	const max = 40
	in := "a\x00" + strings.Repeat("b", max) + "\x00" + strings.Repeat("c", max+1) + "\x00" + "\x00" + "d\x00" + "tail"
	br := bufio.NewReaderSize(strings.NewReader(in), 16) // smaller than a message: the fragment path runs
	want := []struct {
		msg string
		err error
	}{
		{"a", nil}, {strings.Repeat("b", max), nil}, {"", errTooBig}, {"", nil}, {"d", nil},
		{"", io.ErrUnexpectedEOF}, {"", io.EOF},
	}
	for i, w := range want {
		got, err := next(br, max)
		if string(got) != w.msg || !errors.Is(err, w.err) {
			t.Fatalf("message %d: got %q, %v; want %q, %v", i, got, err, w.msg, w.err)
		}
	}
}

func FuzzNext(f *testing.F) {
	for _, s := range []string{"", "\x00", "{}\x00", `{"id":1}` + "\x00junk", strings.Repeat("x", 100) + "\x00y\x00"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		const max = 32
		br := bufio.NewReaderSize(bytes.NewReader(b), 16)
		// Each message takes at least its NUL, so len(b)+1 reads reach the end.
		for i := 0; i <= len(b); i++ {
			m, err := next(br, max)
			if len(m) > max || bytes.IndexByte(m, 0) >= 0 {
				t.Fatalf("message %q: over the cap or holds a NUL", m)
			}
			if err != nil && !errors.Is(err, errTooBig) {
				return
			}
		}
		t.Fatal("next never reached the end")
	})
}

func FuzzRead(f *testing.F) {
	for _, s := range []string{
		`{"id":1,"result":{"targetInfos":[{"targetId":"T1","type":"page"}]}}` + "\x00",
		`{"id":1,"error":{"code":-32000,"message":"x"}}` + "\x00",
		"junk\x00" + `{"id":1,"result":null}` + "\x00",
		`{"method":"Target.attachedToTarget","params":{}}` + "\x00",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		pr, pw := io.Pipe()
		c := New(pr, io.Discard)
		done := make(chan error, 1)
		go func() { done <- c.Attach(deadline(t, 5*time.Second)) }()
		pw.Write(b)
		pw.Close()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("call never returned")
		}
		if c.Err() == nil {
			// The reader stops only at EOF here, and may not have reached it yet; it must, soon.
			select {
			case <-c.done:
			case <-time.After(5 * time.Second):
				t.Fatal("reader never saw EOF")
			}
		}
	})
}

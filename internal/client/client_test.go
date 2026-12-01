package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"deskbox/internal/api"
	"deskbox/internal/fakert"
	"deskbox/internal/proto"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

func TestClient(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "deskbox-client-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	f := fakert.New()
	m, err := session.New(session.Config{Runtime: f, Rootfs: "/r", GuestBin: "/g", StateDir: dir,
		PoolSize: 1, MaxSessions: 2, ReadyWait: 5 * time.Second, AllowExec: true})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	srv := httptest.NewServer((&api.Server{M: m, S: standin.New(m.Whose)}).Handler())
	defer srv.Close()
	c := New(srv.URL)
	var acts []string
	c.OnAct = func(a proto.Action, start time.Time, d time.Duration, err error) {
		if start.IsZero() || d <= 0 {
			t.Errorf("%s: start %v, took %v", a.Action, start, d)
		}
		acts = append(acts, fmt.Sprintf("%s failed=%v", a.Action, err != nil))
	}
	ctx := context.Background()
	if err := c.WaitWarm(ctx, 1, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	cr, err := c.Create(ctx, session.Spec{URL: "http://a.test/"})
	if err != nil || !cr.Timing.Warm || cr.Session.Generation != 1 {
		t.Fatalf("create %+v %v", cr, err)
	}
	if r, err := c.Screenshot(ctx, cr.Session.ID); err != nil || len(r.Image) == 0 {
		t.Fatalf("screenshot %v", err)
	}
	if _, err := c.Act(ctx, cr.Session.ID, proto.Action{Action: "bad"}); err == nil {
		t.Fatal("bad action: no error")
	} else {
		var e *Error
		if !errors.As(err, &e) || e.Code != 400 || e.Msg == "" {
			t.Fatalf("error %v", err)
		}
	}
	if x, err := c.Exec(ctx, cr.Session.ID, "id"); err != nil || x.Output == "" {
		t.Fatalf("exec %+v %v", x, err)
	}
	rs, err := c.Reset(ctx, cr.Session.ID)
	if err != nil || rs.Session.Generation != 2 {
		t.Fatalf("reset %+v %v", rs, err)
	}
	if _, err := c.Egress(ctx, cr.Session.ID); err != nil {
		t.Fatal(err)
	}
	f.Get(t, rs.Session.Sandbox, "http://other.test/") // off the (empty) allowlist: refused before any lookup
	lines, dropped, err := c.EgressJSONL(ctx, cr.Session.ID)
	var e session.Event
	if err != nil || dropped != (session.Dropped{}) || json.Unmarshal(bytes.TrimSuffix(lines, []byte("\n")), &e) != nil ||
		e.Host != "other.test" || e.Allowed || e.Generation != 2 {
		t.Fatalf("jsonl %q dropped %+v %v", lines, dropped, err)
	}
	var nf *Error
	if _, _, err := c.EgressJSONL(ctx, "s-nope"); !errors.As(err, &nf) || nf.Code != 404 {
		t.Fatalf("jsonl of an unknown session: %v", err)
	}
	if tr, err := c.Trace(ctx, cr.Session.ID); err != nil || len(tr.Generations) != 2 || tr.Generations[1].Op != session.SpanReset {
		t.Fatalf("trace %+v %v", tr, err)
	}
	if _, err := c.Standin(ctx, cr.Session.ID); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, cr.Session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Info(ctx, cr.Session.ID); err == nil {
		t.Fatal("info after delete")
	}
	// Actions and resets reach OnAct; reads, exec and lifecycle calls don't.
	if got, want := strings.Join(acts, ", "), "screenshot failed=false, bad failed=true, reset failed=false"; got != want {
		t.Fatalf("OnAct saw %q, want %q", got, want)
	}
	if err := New(srv.URL).WaitWarm(ctx, 99, 100*time.Millisecond); err == nil {
		t.Fatal("WaitWarm: want timeout")
	}
}

// EgressJSONL fails closed: a log that may not be whole is an error, never a shorter log.
func TestEgressJSONLFailsClosed(t *testing.T) {
	line := `{"host":"a.test","generation":1}` + "\n"
	pad := bytes.Repeat([]byte("x"), 1<<20)
	for _, tc := range []struct {
		name    string
		counts  bool   // send the dropped-event headers
		padding int    // bytes of padding before body
		body    string // what the server sends
		ok      bool
	}{
		{"whole", true, 0, line + line, true},
		{"empty", true, 0, "", true},
		{"no dropped counts", false, 0, line, false},
		{"last line cut off", true, 0, line + `{"host":"b.te`, false},
		// One byte over, with a line end at the cap and one past it: only the size check can tell.
		{"over the size cap", true, maxAnswer - 1, "\n\n", false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.counts {
				w.Header().Set(droppedAllowedHeader, "1")
				w.Header().Set(droppedRefusedHeader, "2")
			}
			for n := tc.padding; n > 0; n -= len(pad) {
				w.Write(pad[:min(n, len(pad))])
			}
			fmt.Fprint(w, tc.body)
		}))
		lines, dropped, err := New(srv.URL).EgressJSONL(context.Background(), "s-1")
		srv.Close()
		if !tc.ok {
			if err == nil || lines != nil {
				t.Errorf("%s: %d bytes, %v, want an error", tc.name, len(lines), err)
			}
			continue
		}
		if err != nil || len(lines) != tc.padding+len(tc.body) || dropped != (session.Dropped{Allowed: 1, Refused: 2}) {
			t.Errorf("%s: %d bytes, dropped %+v, %v", tc.name, len(lines), dropped, err)
		}
	}
}

// Clock is the server's Date header, to the second; an answer with none is an error, not a zero time.
func TestClock(t *testing.T) {
	date := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch date {
		case "":
		case "none":
			w.Header()["Date"] = nil // net/http's way to send no Date
		default:
			w.Header()["Date"] = []string{date}
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	c := New(srv.URL)
	t0 := time.Now().Truncate(time.Second)
	got, err := c.Clock(context.Background())
	if err != nil || got.Before(t0) || got.After(time.Now()) {
		t.Errorf("the server's own Date: %v %v, want about %v", got, err, t0)
	}
	date = "Mon, 30 Nov 2026 22:51:12 GMT"
	if got, err := c.Clock(context.Background()); err != nil || !got.Equal(time.Date(2026, 11, 30, 22, 51, 12, 0, time.UTC)) {
		t.Errorf("%s: %v %v", date, got, err)
	}
	for _, date = range []string{"not a date", "none"} {
		if got, err := c.Clock(context.Background()); err == nil {
			t.Errorf("%q read as %v", date, got)
		}
	}
}

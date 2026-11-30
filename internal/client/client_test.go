package client

import (
	"context"
	"errors"
	"fmt"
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
	m, err := session.New(session.Config{Runtime: fakert.New(), Rootfs: "/r", GuestBin: "/g", StateDir: dir,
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

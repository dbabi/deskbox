package client

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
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
	if err := New(srv.URL).WaitWarm(ctx, 99, 100*time.Millisecond); err == nil {
		t.Fatal("WaitWarm: want timeout")
	}
}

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
	if err != nil || dropped != 0 || json.Unmarshal(bytes.TrimSuffix(lines, []byte("\n")), &e) != nil ||
		e.Host != "other.test" || e.Allowed || e.Generation != 2 {
		t.Fatalf("jsonl %q dropped %d %v", lines, dropped, err)
	}
	var nf *Error
	if _, _, err := c.EgressJSONL(ctx, "s-nope"); !errors.As(err, &nf) || nf.Code != 404 {
		t.Fatalf("jsonl of an unknown session: %v", err)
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

func TestEgressJSONLNeedsDroppedCount(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, `{"host":"a.test","generation":1}`) // a log that does not say whether it is whole
	}))
	defer srv.Close()
	if _, _, err := New(srv.URL).EgressJSONL(context.Background(), "s-1"); err == nil {
		t.Fatal("want an error without the dropped header")
	}
}

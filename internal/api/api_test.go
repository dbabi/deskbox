package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"deskbox/internal/fakert"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

func setup(t *testing.T, allowExec bool) *httptest.Server {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "deskbox-api-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	m, err := session.New(session.Config{Runtime: fakert.New(), Rootfs: "/r", GuestBin: "/g", StateDir: dir,
		MaxSessions: 2, ReadyWait: 5 * time.Second, AllowExec: allowExec})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	srv := httptest.NewServer((&Server{M: m, S: standin.New(m.Whose)}).Handler())
	t.Cleanup(srv.Close)
	return srv
}

func call(t *testing.T, srv *httptest.Server, method, path, body string, out any) int {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, bytes.NewBufferString(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

func TestFlow(t *testing.T) {
	srv := setup(t, false)
	var created struct {
		Session session.Info
		Timing  session.Timing
	}
	if c := call(t, srv, "POST", "/v1/sessions", `{"allow":["app.test"],"url":"http://app.test/"}`, &created); c != 201 {
		t.Fatalf("create %d", c)
	}
	id := created.Session.ID
	var shot ActionResult
	if c := call(t, srv, "POST", "/v1/sessions/"+id+"/actions", `{"action":"screenshot"}`, &shot); c != 200 || len(shot.Image) == 0 {
		t.Fatalf("screenshot %d %+v", c, shot)
	}
	resp, err := http.Get(srv.URL + "/v1/sessions/" + id + "/screenshot")
	if err != nil || resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("png %v %v", err, resp.Header)
	}
	resp.Body.Close()
	if c := call(t, srv, "POST", "/v1/sessions/"+id+"/actions", `{"action":"bad"}`, nil); c != 400 {
		t.Fatalf("bad action %d", c)
	}
	if c := call(t, srv, "POST", "/v1/sessions/"+id+"/actions", `{"action":"x","nope":1}`, nil); c != 400 {
		t.Fatalf("unknown field %d", c)
	}
	var reset struct {
		Session session.Info
		Timing  session.Timing
	}
	if c := call(t, srv, "POST", "/v1/sessions/"+id+"/reset", "", &reset); c != 200 || reset.Session.Generation != 2 {
		t.Fatalf("reset %d %+v", c, reset)
	}
	if c := call(t, srv, "GET", "/v1/sessions/"+id+"/egress", "", nil); c != 200 {
		t.Fatalf("egress %d", c)
	}
	if c := call(t, srv, "GET", "/v1/sessions/"+id+"/standin", "", nil); c != 200 {
		t.Fatalf("standin %d", c)
	}
	if c := call(t, srv, "POST", "/v1/sessions/"+id+"/exec", `{"argv":["id"]}`, nil); c != 400 {
		t.Fatalf("exec with exec disabled %d", c)
	}
	if c := call(t, srv, "DELETE", "/v1/sessions/"+id, "", nil); c != 204 {
		t.Fatalf("delete %d", c)
	}
	if c := call(t, srv, "GET", "/v1/sessions/"+id, "", nil); c != 404 {
		t.Fatalf("get deleted %d", c)
	}
	if c := call(t, srv, "POST", "/v1/sessions", `{"allow":["1.2.3.4"]}`, nil); c != 400 {
		t.Fatalf("bad allow %d", c)
	}
}

// The trace joins the stand-in's view: a browser's page request, through the proxy with the session's credential,
// is the first page request of the generation whose sandbox sent it.
func TestTrace(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "deskbox-api-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	var m *session.Manager
	si := standin.New(func(c string) (string, bool) { return m.Whose(c) })
	up := httptest.NewServer(si)
	t.Cleanup(up.Close)
	f := fakert.New()
	m, err = session.New(session.Config{Runtime: f, Rootfs: "/r", GuestBin: "/g", StateDir: dir, MaxSessions: 2,
		ReadyWait: 5 * time.Second, Static: map[string]string{"app.test": up.Listener.Addr().String()}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	srv := httptest.NewServer((&Server{M: m, S: si}).Handler())
	t.Cleanup(srv.Close)

	var created struct{ Session session.Info }
	if c := call(t, srv, "POST", "/v1/sessions", `{"allow":["app.test"],"credentials":[{"host":"app.test"}],"url":"http://app.test/"}`, &created); c != 201 {
		t.Fatalf("create %d", c)
	}
	id := created.Session.ID
	var tr session.Trace
	if c := call(t, srv, "GET", "/v1/sessions/"+id+"/trace", "", &tr); c != 200 || len(tr.Generations) != 1 {
		t.Fatalf("trace %d %+v", c, tr)
	}
	if page := find(tr.Generations[0], session.SpanFirstPage); page != nil {
		t.Fatalf("first page request before the browser asked: %+v", page)
	}
	if code, _ := f.Get(t, created.Session.Sandbox, "http://app.test/"); code != 200 { // what the browser does next
		t.Fatalf("page %d", code)
	}
	call(t, srv, "GET", "/v1/sessions/"+id+"/trace", "", &tr)
	g := tr.Generations[0]
	nav, page := find(g, session.SpanNavigate), find(g, session.SpanFirstPage)
	if tr.Session != id || g.Op != session.SpanCreate || nav == nil || page == nil || page.Source != session.SourceStandin ||
		page.StartMS < nav.StartMS || page.DurationMS != 0 {
		t.Fatalf("trace %+v", tr)
	}

	var reset struct{ Session session.Info }
	if c := call(t, srv, "POST", "/v1/sessions/"+id+"/reset", "", &reset); c != 200 {
		t.Fatalf("reset %d", c)
	}
	f.Get(t, reset.Session.Sandbox, "http://app.test/")
	var tr2 session.Trace
	call(t, srv, "GET", "/v1/sessions/"+id+"/trace", "", &tr2)
	if len(tr2.Generations) != 2 || tr2.Generations[1].Op != session.SpanReset || tr2.Generations[1].Sandbox != reset.Session.Sandbox {
		t.Fatalf("after reset %+v", tr2)
	}
	if p1, p2 := find(tr2.Generations[0], session.SpanFirstPage), find(tr2.Generations[1], session.SpanFirstPage); p1 == nil ||
		*p1 != *page || p2 == nil || p2.StartMS < 0 {
		t.Fatalf("first page requests %+v, %+v; want the create's unchanged and one for the reset", p1, p2)
	}
	if c := call(t, srv, "GET", "/v1/sessions/s-nope/trace", "", nil); c != 404 {
		t.Fatalf("unknown session %d", c)
	}
}

func find(g session.Generation, name string) *session.Span {
	for i := range g.Spans {
		if g.Spans[i].Name == name {
			return &g.Spans[i]
		}
	}
	return nil
}

func TestLimitAndExec(t *testing.T) {
	srv := setup(t, true)
	var created struct{ Session session.Info }
	call(t, srv, "POST", "/v1/sessions", `{}`, &created)
	call(t, srv, "POST", "/v1/sessions", `{}`, nil)
	if c := call(t, srv, "POST", "/v1/sessions", `{}`, nil); c != 429 {
		t.Fatalf("over limit %d", c)
	}
	var out struct {
		Output   string
		ExitCode int `json:"exit_code"`
	}
	if c := call(t, srv, "POST", "/v1/sessions/"+created.Session.ID+"/exec", `{"argv":["echo","hi"]}`, &out); c != 200 || out.Output == "" {
		t.Fatalf("exec %d %+v", c, out)
	}
}

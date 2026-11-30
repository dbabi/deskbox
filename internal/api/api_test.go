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

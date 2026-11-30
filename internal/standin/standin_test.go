package standin

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStandin(t *testing.T) {
	s := New(func(tok string) (string, bool) { return "s-1", tok == "good" })
	do := func(method, path, auth, cookie, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	w := do("GET", "/", "Bearer good", "", "")
	if !strings.Contains(w.Body.String(), "credential valid for s-1") || !strings.Contains(w.Body.String(), "first visit") {
		t.Fatalf("page %s", w.Body)
	}
	if c := w.Result().Cookies(); len(c) != 1 || c[0].Value != "1" {
		t.Fatalf("cookie %v", c)
	}
	w = do("GET", "/", "Bearer good", "visits=1", "")
	if !strings.Contains(w.Body.String(), "visit 2") {
		t.Fatalf("returning %s", w.Body)
	}
	do("POST", "/typed", "Bearer good", "", "2\nhello <b>")
	do("POST", "/typed", "Bearer good", "", "1\nhello") // late, older report: ignored
	if w := do("POST", "/typed", "Bearer good", "", "nonumber"); w.Code != 400 {
		t.Fatalf("bad body %d", w.Code)
	}
	if w := do("GET", "/typed", "Bearer good", "", ""); w.Code != 405 {
		t.Fatalf("GET /typed %d", w.Code)
	}
	w = do("GET", "/", "Bearer bad", "", "")
	if !strings.Contains(w.Body.String(), "no valid credential") {
		t.Fatalf("bad cred %s", w.Body)
	}
	r := s.Get("s-1")
	if r.Requests != 6 || r.Authorized != 6 || r.Typed != "hello <b>" || r.MaxVisits != 1 || r.FirstVisits != 1 {
		t.Fatalf("record %+v", r)
	}
	if s.Get("s-2") != (Record{}) {
		t.Fatal("unknown session has a record")
	}
	if w := do("GET", "/nope", "", "", ""); w.Code != http.StatusNotFound {
		t.Fatalf("404 %d", w.Code)
	}
}

func TestFirstVisitTimes(t *testing.T) {
	s := New(func(tok string) (string, bool) { return "s-1", tok == "good" })
	get := func(path, auth, cookie string) {
		r := httptest.NewRequest("GET", path, nil)
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		if cookie != "" {
			r.Header.Set("Cookie", cookie)
		}
		s.ServeHTTP(httptest.NewRecorder(), r)
	}
	before := time.Now()
	get("/", "Bearer good", "")
	after := time.Now()
	get("/", "Bearer good", "visits=1") // returning visitor
	get("/", "Bearer bad", "")          // nobody's session
	get("/", "", "")
	get("/typed", "Bearer good", "")
	got := s.FirstVisitTimes("s-1")
	if len(got) != 1 || got[0].Before(before) || got[0].After(after) {
		t.Fatalf("first visits %v, want one in [%v, %v]", got, before, after)
	}
	got[0] = time.Time{} // a copy: the caller can't change the stand-in's
	if s.FirstVisitTimes("s-1")[0].IsZero() {
		t.Fatal("FirstVisitTimes returned the stand-in's own slice")
	}
	if s.FirstVisitTimes("s-2") != nil {
		t.Fatal("unknown session has first visits")
	}
	for range maxFirsts + 5 {
		get("/", "Bearer good", "")
	}
	last := time.Now()
	got = s.FirstVisitTimes("s-1")
	if len(got) != maxFirsts || got[0].Before(after) || got[len(got)-1].After(last) {
		t.Fatalf("kept %d first visits, %v to %v", len(got), got[0], got[len(got)-1])
	}
}

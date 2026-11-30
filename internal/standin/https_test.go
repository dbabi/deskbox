package standin

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStandinHTTPS(t *testing.T) {
	s := New(func(tok string) (string, bool) { return "s-1", tok == "good" })
	do := func(url, auth string) string {
		r := httptest.NewRequest("GET", url, nil) // an https URL gives the request a TLS state, as a TLS listener does
		if auth != "" {
			r.Header.Set("Authorization", auth)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Body.String()
	}
	if b := do("https://app.test/", "Bearer good"); !strings.Contains(b, "credential valid for s-1, over HTTPS") {
		t.Fatalf("page %s", b)
	}
	if b := do("http://app.test/", "Bearer good"); strings.Contains(b, "HTTPS") {
		t.Fatalf("plain page claims HTTPS: %s", b)
	}
	if b := do("https://app.test/", "Bearer bad"); !strings.Contains(b, "no valid credential, over HTTPS") {
		t.Fatalf("bad cred %s", b)
	}
	r := s.Get("s-1")
	if r.Requests != 2 || r.Authorized != 2 || r.HTTPS != 1 || r.HTTPSAuthorized != 1 {
		t.Fatalf("record %+v", r)
	}
	if s.anon.HTTPS != 1 || s.anon.HTTPSAuthorized != 0 {
		t.Fatalf("anonymous record %+v", s.anon)
	}
}

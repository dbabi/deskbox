// Package standin is deskbox's stand-in upstream: a local web app the sandbox's browser can reach through the egress
// proxy, over plain HTTP and HTTPS. Tests and the demo use it instead of real sites, so no test traffic leaves the
// machine. It checks the credential the proxy injected against the session manager, counts cookies to show reset
// clears browser state, and records what the page's text box receives, so a driver can check that typing reached
// the page.
package standin

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Record is what the stand-in saw for one session.
type Record struct {
	Requests    int    `json:"requests"`
	Authorized  int    `json:"authorized"`
	Typed       string `json:"typed"`
	typedSeq    int
	MaxVisits   int `json:"max_cookie_visits"` // highest visit count a request's cookie carried
	FirstVisits int `json:"first_visits"`      // requests for / with no visit cookie
	// Of Requests and Authorized, the ones that came over HTTPS: the proxy's own TLS, inside a tunnel it terminated.
	HTTPS           int `json:"https_requests"`
	HTTPSAuthorized int `json:"https_authorized"`
}

// Server is the stand-in app.
type Server struct {
	Whose  func(cred string) (string, bool)
	mu     sync.Mutex
	recs   map[string]*Record
	anon   Record
	firsts map[string][]time.Time // session id -> when its first visits arrived, the latest maxFirsts
}

// maxFirsts is how many first-visit times the stand-in keeps per session: a few per sandbox generation is plenty.
const maxFirsts = 64

// New returns a stand-in that checks credentials with whose.
func New(whose func(string) (string, bool)) *Server {
	return &Server{Whose: whose, recs: map[string]*Record{}, firsts: map[string][]time.Time{}}
}

// Get is session id's record.
func (s *Server) Get(id string) Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.recs[id]; ok {
		return *r
	}
	return Record{}
}

// FirstVisitTimes is when session id's first visits (requests for / with no visit cookie) arrived, in arrival order.
// A session's trace takes its first page requests from them.
func (s *Server) FirstVisitTimes(id string) []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.firsts[id])
}

// who is the session behind r's credential, or "".
func (s *Server) who(r *http.Request) string {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return ""
	}
	id, ok := s.Whose(tok)
	if !ok {
		return ""
	}
	return id
}

func (s *Server) rec(id string) *Record {
	if id == "" {
		return &s.anon
	}
	r, ok := s.recs[id]
	if !ok {
		r = &Record{}
		s.recs[id] = r
	}
	return r
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Taken before the credential check: if the credential was live at the check, it was live at this time, so the
	// time falls inside the sandbox generation that held it.
	now := time.Now()
	id := s.who(r)
	visits := 0
	if c, err := r.Cookie("visits"); err == nil {
		visits, _ = strconv.Atoi(c.Value)
	}
	s.mu.Lock()
	rec := s.rec(id)
	rec.Requests++
	if id != "" {
		rec.Authorized++
	}
	if r.TLS != nil {
		rec.HTTPS++
		if id != "" {
			rec.HTTPSAuthorized++
		}
	}
	rec.MaxVisits = max(rec.MaxVisits, visits)
	if r.URL.Path == "/" && visits == 0 {
		rec.FirstVisits++
		if id != "" {
			f := s.firsts[id]
			if len(f) >= maxFirsts {
				f = f[1:]
			}
			s.firsts[id] = append(f, now)
		}
	}
	s.mu.Unlock()

	switch r.URL.Path {
	case "/typed":
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		// Body is "<seq>\n<value>": the page's reports can arrive out of order, so keep the latest.
		b, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		seqs, val, _ := strings.Cut(string(b), "\n")
		seq, err := strconv.Atoi(seqs)
		if err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		if seq > rec.typedSeq {
			rec.Typed, rec.typedSeq = val, seq
		}
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	case "/":
		http.SetCookie(w, &http.Cookie{Name: "visits", Value: strconv.Itoa(visits + 1), Path: "/"})
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		cred := "no valid credential"
		if id != "" {
			cred = "credential valid for " + id
		}
		if r.TLS != nil {
			cred += ", over HTTPS" // same line, so the page's layout (and the demo's click target) stays put
		}
		visit := "first visit"
		if visits > 0 {
			visit = fmt.Sprintf("returning visitor, visit %d", visits+1)
		}
		fmt.Fprintf(w, page, html.EscapeString(cred), html.EscapeString(visit))
	default:
		http.NotFound(w, r)
	}
}

const page = `<!doctype html>
<html><head><meta charset="utf-8"><title>deskbox stand-in</title>
<style>body{font:20px sans-serif;margin:40px;background:#f4f1ea}h1{color:#333}#q{font-size:28px;width:700px;padding:8px}
#echo{font-size:36px;color:#0a5;margin-top:20px;min-height:44px}.k{color:#555}</style></head>
<body><h1>deskbox stand-in upstream</h1>
<p class="k" id="cred">%s</p><p class="k" id="visit">%s</p>
<input id="q" autofocus placeholder="type here">
<div id="echo"></div>
<script>
const q=document.getElementById('q'), echo=document.getElementById('echo');
let seq=0;
q.addEventListener('input',()=>{echo.textContent=q.value;fetch('/typed',{method:'POST',body:(++seq)+'\n'+q.value});});
</script></body></html>
`

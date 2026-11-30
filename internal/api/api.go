// Package api is deskboxd's HTTP API. On TCP it listens on loopback only (cmd/deskboxd refuses anything else) and has
// no authentication of its own: anyone who can reach the port can drive the sandboxes, which hold only fake
// credentials. PeerServer serves the same API on a Unix socket to the callers the kernel names as allowed. See
// DECISIONS.md.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"deskbox/internal/proto"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

// Server routes the API onto a session manager.
type Server struct {
	M *session.Manager
	S *standin.Server
}

const maxBody = 1 << 20

// The dropped-event headers are on both formats of a session's egress log: how many of its oldest allowed and refused
// events the per-session caps (1000 of each) have dropped. Headers, because a JSON Lines body has no place for
// anything but events.
const (
	DroppedAllowedHeader = "Deskbox-Egress-Dropped-Allowed"
	DroppedRefusedHeader = "Deskbox-Egress-Dropped-Refused"
)

// Handler is the API's routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"ok": true, "warm": s.M.PoolSize(), "runtime": s.M.Runtime()})
	})
	mux.HandleFunc("POST /v1/sessions", s.create)
	mux.HandleFunc("GET /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"sessions": s.M.List()})
	})
	mux.HandleFunc("GET /v1/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		in, err := s.M.Info(r.PathValue("id"))
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, 200, in)
	})
	mux.HandleFunc("DELETE /v1/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.M.Delete(r.PathValue("id")); err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/sessions/{id}/actions", s.act)
	mux.HandleFunc("GET /v1/sessions/{id}/screenshot", s.screenshot)
	mux.HandleFunc("POST /v1/sessions/{id}/reset", s.reset)
	mux.HandleFunc("GET /v1/sessions/{id}/egress", s.egress)
	mux.HandleFunc("GET /v1/sessions/{id}/trace", s.trace)
	mux.HandleFunc("GET /v1/sessions/{id}/standin", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, err := s.M.Info(id); err != nil {
			fail(w, err)
			return
		}
		reply(w, 200, s.S.Get(id))
	})
	mux.HandleFunc("POST /v1/sessions/{id}/exec", s.exec)
	return mux
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, session.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, session.ErrBadReq):
		code = http.StatusBadRequest
	case errors.Is(err, session.ErrFull):
		code = http.StatusTooManyRequests
	case errors.Is(err, session.ErrGone):
		code = http.StatusConflict
	}
	reply(w, code, map[string]string{"error": err.Error()})
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		reply(w, http.StatusBadRequest, map[string]string{"error": "bad json: " + err.Error()})
		return false
	}
	return true
}

func (s *Server) create(w http.ResponseWriter, r *http.Request) {
	var spec session.Spec
	if !decode(w, r, &spec) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	sess, tm, err := s.M.Create(ctx, spec)
	if err != nil {
		fail(w, err)
		return
	}
	in, _ := s.M.Info(sess.ID)
	reply(w, http.StatusCreated, map[string]any{"session": in, "timing": tm})
}

// ActionResult is an action's answer. Image is a base64 PNG (screenshot only).
type ActionResult struct {
	Image  []byte  `json:"image,omitempty"`
	Cursor []int   `json:"cursor,omitempty"`
	MS     float64 `json:"ms"`
}

func (s *Server) act(w http.ResponseWriter, r *http.Request) {
	var a proto.Action
	if !decode(w, r, &a) {
		return
	}
	t0 := time.Now()
	resp, err := s.M.Act(r.Context(), r.PathValue("id"), a)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, 200, ActionResult{Image: resp.Image, Cursor: resp.Cursor, MS: float64(time.Since(t0).Microseconds()) / 1000})
}

func (s *Server) screenshot(w http.ResponseWriter, r *http.Request) {
	resp, err := s.M.Act(r.Context(), r.PathValue("id"), proto.Action{Action: "screenshot"})
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Write(resp.Image)
}

func (s *Server) reset(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	tm, err := s.M.Reset(ctx, r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	in, _ := s.M.Info(r.PathValue("id"))
	reply(w, 200, map[string]any{"session": in, "timing": tm})
}

// trace is the session's timeline. The manager can't see a browser's requests, the stand-in can: its first visits
// for the session become each generation's first page request.
func (s *Server) trace(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var pages []time.Time
	if s.S != nil {
		pages = s.S.FirstVisitTimes(id)
	}
	tr, err := s.M.Trace(id, pages)
	if err != nil {
		fail(w, err)
		return
	}
	reply(w, 200, tr)
}

// egress is a session's egress log: one JSON object by default, or with ?format=jsonl JSON Lines, one event per line,
// which an audit file can append and a reader can stream.
func (s *Server) egress(w http.ResponseWriter, r *http.Request) {
	format := r.URL.Query().Get("format")
	if format != "" && format != "json" && format != "jsonl" {
		reply(w, http.StatusBadRequest, map[string]string{"error": "format must be json or jsonl"})
		return
	}
	ev, dropped, err := s.M.Events(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set(DroppedAllowedHeader, strconv.Itoa(dropped.Allowed))
	w.Header().Set(DroppedRefusedHeader, strconv.Itoa(dropped.Refused))
	if format != "jsonl" {
		reply(w, 200, map[string]any{"events": ev})
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	enc := json.NewEncoder(w) // Encode ends each event with a newline and escapes any inside it
	for _, e := range ev {
		if enc.Encode(e) != nil {
			return // the client went away
		}
	}
}

func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Argv []string `json:"argv"`
	}
	if !decode(w, r, &req) {
		return
	}
	if len(req.Argv) == 0 {
		reply(w, http.StatusBadRequest, map[string]string{"error": "argv required"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	out, err := s.M.Exec(ctx, r.PathValue("id"), req.Argv)
	if errors.Is(err, session.ErrBadReq) || errors.Is(err, session.ErrNotFound) {
		fail(w, err)
		return
	}
	res := map[string]any{"output": string(out), "exit_code": 0}
	var ee interface{ ExitCode() int }
	if errors.As(err, &ee) {
		res["exit_code"] = ee.ExitCode()
	} else if err != nil {
		fail(w, err)
		return
	}
	reply(w, 200, res)
}

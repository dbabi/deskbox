package session

import (
	"cmp"
	"slices"
	"time"

	"deskbox/internal/proto"
)

// Span names in a trace.
const (
	SpanCreate       = "create"             // the create call, until it returns
	SpanReset        = "reset"              // the reset call, until it returns
	SpanClaim        = "claim"              // getting a ready sandbox: a pool take, or a whole boot
	SpanBoot         = "boot"               // the sandbox's boot, from its first step to the guest's hello
	SpanPrepare      = "prepare"            // state dir, sockets, egress proxy and OCI bundle
	SpanRuntimeStart = "runtime_start"      // the OCI runtime's create and start
	SpanGuestHello   = "guest_hello"        // after the runtime returned, waiting for the guest's hello
	SpanXReady       = "x_ready"            // guest start until its X server accepts connections (guest-reported)
	SpanBrowser      = "browser_window"     // X ready until the browser's window is mapped (guest-reported)
	SpanDevTools     = "devtools_attach"    // window mapped until the hello: attaching to the tab (guest-reported)
	SpanNavigate     = "navigate"           // sending the browser to the session's URL
	SpanFirstPage    = "first_page_request" // the stand-in saw this generation's browser ask for a page (a point)
)

// Span sources: whose clock or report a span comes from.
const (
	SourceHost    = "host"    // deskboxd measured it
	SourceGuest   = "guest"   // the guest reported it in its hello: untrusted, and placed by deskboxd
	SourceStandin = "standin" // the stand-in upstream's request log
)

// maxGenerations is how many creates and resets a session's trace keeps.
const maxGenerations = 32

// Trace is a session's timeline: one Generation per create or reset, oldest first.
type Trace struct {
	Session     string       `json:"session"`
	Generations []Generation `json:"generations"`
}

// Generation is the timeline of the create or reset that gave a session one sandbox. Every span's StartMS is an offset
// from Start, when the call began. A warm sandbox's boot spans are negative: it booted in the pool, before the call.
// A reset whose navigate failed is a generation too, with Error set: its sandbox had already become the session's.
type Generation struct {
	Number  int       `json:"generation"`
	Op      string    `json:"op"` // SpanCreate or SpanReset
	Sandbox string    `json:"sandbox"`
	Warm    bool      `json:"warm"`
	Start   time.Time `json:"start"`           // UTC, which drops the monotonic reading; start keeps it for offsets
	Error   string    `json:"error,omitempty"` // what the call returned, if it failed
	Spans   []Span    `json:"spans"`
	start   time.Time
	// attached is when the sandbox got the session's credential: a page request carrying it is this generation's.
	attached time.Time
}

// Span is one timed step. A span with no duration is a point in time.
type Span struct {
	Name       string  `json:"name"`
	Source     string  `json:"source"`
	StartMS    float64 `json:"start_ms"`
	DurationMS float64 `json:"duration_ms"`
}

// mark is a step as it happened, on deskboxd's clock. A sandbox keeps its boot steps as marks until a session claims
// it, because the call they get offsets from has not happened yet.
type mark struct {
	name, source string
	start, end   time.Time
}

// bootMarks are a sandbox's boot steps: started is the boot's first step, rtStart and rtEnd bracket the runtime's
// start, and helloAt is when the guest's hello was read.
func bootMarks(h proto.Hello, started, rtStart, rtEnd, helloAt time.Time) []mark {
	return append([]mark{
		{SpanBoot, SourceHost, started, helloAt},
		{SpanPrepare, SourceHost, started, rtStart},
		{SpanRuntimeStart, SourceHost, rtStart, rtEnd},
		{SpanGuestHello, SourceHost, rtEnd, helloAt},
	}, guestMarks(h, rtStart, helloAt)...)
}

// guestMarks puts the guest's X-ready, browser-window and DevTools-attach times on deskboxd's clock. The guest counts
// from its own start and says when it sent the hello (HelloMS), so it started HelloMS before the hello arrived. The
// guest is untrusted: times that are out of order or don't fit between the runtime start and the hello are dropped,
// not clamped, so a trace never shows a step the host can't place.
func guestMarks(h proto.Hello, rtStart, helloAt time.Time) []mark {
	// Compare in whole milliseconds, as the guest counts: a huge HelloMS must not overflow a Duration.
	if h.XReadyMS < 0 || h.XReadyMS > h.BrowserMS || h.BrowserMS > h.HelloMS || h.HelloMS > helloAt.Sub(rtStart).Milliseconds() {
		return nil
	}
	guestStart := helloAt.Add(-time.Duration(h.HelloMS) * time.Millisecond)
	xReady := guestStart.Add(time.Duration(h.XReadyMS) * time.Millisecond)
	window := guestStart.Add(time.Duration(h.BrowserMS) * time.Millisecond)
	return []mark{
		{SpanXReady, SourceGuest, guestStart, xReady},
		{SpanBrowser, SourceGuest, xReady, window},
		{SpanDevTools, SourceGuest, window, helloAt},
	}
}

// claimed adds sb's claim, begun at t0, to its marks and is how long it took, in milliseconds.
func (sb *sandbox) claimed(t0 time.Time) float64 {
	end := time.Now()
	sb.marks = append(sb.marks, mark{SpanClaim, SourceHost, t0, end})
	return ms(end.Sub(t0))
}

// record keeps a finished create or reset that made sb generation gen: start is when the call began, attached when
// sb got the session's credential (navigation starts there), end when the call returned, err what it returned.
func (s *Session) record(op string, gen int, sb *sandbox, warm bool, start, attached, end time.Time, err error) {
	g := Generation{Number: gen, Op: op, Sandbox: sb.id, Warm: warm, Start: start.UTC(), start: start, attached: attached}
	if err != nil {
		g.Error = err.Error()
	}
	add := func(m mark) {
		g.Spans = append(g.Spans, Span{Name: m.name, Source: m.source, StartMS: ms(m.start.Sub(start)), DurationMS: ms(m.end.Sub(m.start))})
	}
	add(mark{op, SourceHost, start, end})
	for _, m := range sb.marks {
		add(m)
	}
	if s.Spec.URL != "" {
		add(mark{SpanNavigate, SourceHost, attached, end})
	}
	sortSpans(g.Spans)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.traces) >= maxGenerations {
		s.traces = s.traces[1:]
	}
	s.traces = append(s.traces, g)
}

// sortSpans orders spans by start; the stable sort keeps the call ahead of the steps that start with it.
func sortSpans(sp []Span) {
	slices.SortStableFunc(sp, func(a, b Span) int { return cmp.Compare(a.StartMS, b.StartMS) })
}

// trace is s's timeline. pages are times an upstream saw s's browser ask for a page with an empty cookie jar; each
// generation gets the earliest one between its sandbox getting the credential and the next generation's doing so.
func (s *Session) trace(pages []time.Time) Trace {
	s.mu.Lock()
	gens := append([]Generation{}, s.traces...) // never null in JSON: a session mid-create has no generation yet
	s.mu.Unlock()
	for i := range gens {
		g := &gens[i]
		var until time.Time
		if i+1 < len(gens) {
			until = gens[i+1].attached
		}
		var first time.Time
		for _, p := range pages {
			if !p.Before(g.attached) && (until.IsZero() || p.Before(until)) && (first.IsZero() || p.Before(first)) {
				first = p
			}
		}
		g.Spans = slices.Clone(g.Spans) // neither the join nor the caller may change what the session keeps
		if !first.IsZero() {
			g.Spans = append(g.Spans, Span{Name: SpanFirstPage, Source: SourceStandin, StartMS: ms(first.Sub(g.start))})
			sortSpans(g.Spans)
		}
	}
	return Trace{Session: s.ID, Generations: gens}
}

// Trace is session id's timeline: its most recent creates and resets, oldest first. pages are the stand-in's first
// visits for the session (nil without a stand-in): each generation's earliest one becomes its first_page_request.
func (m *Manager) Trace(id string, pages []time.Time) (Trace, error) {
	s, err := m.get(id)
	if err != nil {
		return Trace{}, err
	}
	return s.trace(pages), nil
}

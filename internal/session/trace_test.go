package session

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"deskbox/internal/proto"
)

// Offsets and durations are truncated to microseconds one by one, so a span's end can miss another's by one.
const eps = 0.002

func byName(t *testing.T, g Generation) map[string]Span {
	t.Helper()
	m := map[string]Span{}
	for _, s := range g.Spans {
		if _, dup := m[s.Name]; dup {
			t.Fatalf("span %s twice in %+v", s.Name, g.Spans)
		}
		m[s.Name] = s
	}
	return m
}

func end(s Span) float64 { return s.StartMS + s.DurationMS }

// inside is whether span in lies within span out.
func inside(in, out Span) bool {
	return in.StartMS >= out.StartMS-eps && end(in) <= end(out)+eps
}

func near(a, b float64) bool { return math.Abs(a-b) <= eps }

func sorted(g Generation) bool {
	return slices.IsSortedFunc(g.Spans, func(a, b Span) int { return cmp.Compare(a.StartMS, b.StartMS) })
}

func TestGuestMarks(t *testing.T) {
	rt := time.Now()
	hello := rt.Add(150 * time.Millisecond)
	got := guestMarks(proto.Hello{XReadyMS: 30, BrowserMS: 100, HelloMS: 120}, rt, hello)
	want := []mark{
		{SpanXReady, SourceGuest, hello.Add(-120 * time.Millisecond), hello.Add(-90 * time.Millisecond)},
		{SpanBrowser, SourceGuest, hello.Add(-90 * time.Millisecond), hello.Add(-20 * time.Millisecond)},
		{SpanDevTools, SourceGuest, hello.Add(-20 * time.Millisecond), hello},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i].name != want[i].name || got[i].source != want[i].source || !got[i].start.Equal(want[i].start) ||
			!got[i].end.Equal(want[i].end) {
			t.Errorf("mark %d: got %+v, want %+v", i, got[i], want[i])
		}
	}
	if len(guestMarks(proto.Hello{XReadyMS: 150, BrowserMS: 150, HelloMS: 150}, rt, hello)) != 3 {
		t.Error("a guest that took the whole window was dropped")
	}
	for _, h := range []proto.Hello{
		{XReadyMS: -1, BrowserMS: 100, HelloMS: 100},
		{XReadyMS: 0, BrowserMS: -5, HelloMS: 100},
		{XReadyMS: 120, BrowserMS: 100, HelloMS: 130},         // X ready after the browser window
		{XReadyMS: 30, BrowserMS: 100, HelloMS: 90},           // the hello before the browser window
		{XReadyMS: 30, BrowserMS: 100},                        // no hello time: an older guest's hello
		{XReadyMS: 30, BrowserMS: 100, HelloMS: 151},          // started before the runtime was asked to start it
		{XReadyMS: 0, BrowserMS: 0, HelloMS: math.MaxInt64},   // would overflow a Duration
		{XReadyMS: math.MaxInt64, BrowserMS: -1, HelloMS: -1}, // and the other way round
		{XReadyMS: 0, BrowserMS: math.MaxInt64, HelloMS: 100}, // a window after the hello
	} {
		if m := guestMarks(h, rt, hello); m != nil {
			t.Errorf("%+v: kept %+v", h, m)
		}
	}
}

func TestTraceColdCreate(t *testing.T) {
	m, _ := newManager(t, 0, nil)
	s, tm, err := m.Create(context.Background(), Spec{URL: "http://app.test/"})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := m.Info(s.ID)
	tr, err := m.Trace(s.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tr.Session != s.ID || len(tr.Generations) != 1 {
		t.Fatalf("trace %+v", tr)
	}
	g := tr.Generations[0]
	if g.Number != 1 || g.Op != SpanCreate || g.Warm || g.Sandbox != in.Sandbox || g.Start.Location() != time.UTC || !sorted(g) {
		t.Fatalf("generation %+v", g)
	}
	sp := byName(t, g)
	for _, n := range []string{SpanCreate, SpanClaim, SpanBoot, SpanPrepare, SpanRuntimeStart, SpanGuestHello, SpanXReady,
		SpanBrowser, SpanDevTools, SpanNavigate} {
		got, ok := sp[n]
		if !ok {
			t.Fatalf("no %s span in %+v", n, g.Spans)
		}
		want := SourceHost
		if n == SpanXReady || n == SpanBrowser || n == SpanDevTools {
			want = SourceGuest
		}
		if got.Source != want || got.StartMS < 0 || got.DurationMS < 0 {
			t.Errorf("%+v: want source %s and a cold boot inside the call", got, want)
		}
	}
	// The trace and the timing are the same measurement.
	if sp[SpanCreate].StartMS != 0 || sp[SpanCreate].DurationMS != tm.TotalMS || sp[SpanClaim].DurationMS != tm.ClaimMS ||
		sp[SpanNavigate].DurationMS != tm.NavigateMS {
		t.Errorf("spans %+v, timing %+v", sp, tm)
	}
	for _, c := range [][2]string{{SpanClaim, SpanCreate}, {SpanBoot, SpanClaim}, {SpanRuntimeStart, SpanBoot},
		{SpanGuestHello, SpanBoot}, {SpanXReady, SpanBoot}, {SpanBrowser, SpanBoot}, {SpanDevTools, SpanBoot},
		{SpanNavigate, SpanCreate}} {
		if !inside(sp[c[0]], sp[c[1]]) {
			t.Errorf("%s %+v is not inside %s %+v", c[0], sp[c[0]], c[1], sp[c[1]])
		}
	}
	// The host's steps cover the boot end to end, and the guest's end with it.
	if sp[SpanPrepare].StartMS != sp[SpanBoot].StartMS || !near(end(sp[SpanPrepare]), sp[SpanRuntimeStart].StartMS) ||
		!near(sp[SpanGuestHello].StartMS, end(sp[SpanRuntimeStart])) || !near(end(sp[SpanGuestHello]), end(sp[SpanBoot])) ||
		!near(end(sp[SpanXReady]), sp[SpanBrowser].StartMS) || !near(end(sp[SpanBrowser]), sp[SpanDevTools].StartMS) ||
		!near(end(sp[SpanDevTools]), end(sp[SpanBoot])) {
		t.Errorf("boot steps don't line up: %+v", sp)
	}
	if sp[SpanXReady].StartMS < sp[SpanRuntimeStart].StartMS-eps || sp[SpanNavigate].StartMS < end(sp[SpanClaim])-eps {
		t.Errorf("steps out of order: %+v", sp)
	}
	if _, err := m.Trace("s-nope", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown session: %v", err)
	}
}

func TestTraceWarmAndReset(t *testing.T) {
	m, _ := newManager(t, 1, nil)
	waitPool(t, m, 1)
	s, tm, err := m.Create(context.Background(), Spec{})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := m.Trace(s.ID, nil)
	g := first.Generations[0]
	sp := byName(t, g)
	if !tm.Warm || !g.Warm || !sorted(g) {
		t.Fatalf("not warm: %+v %+v", tm, g)
	}
	if _, ok := sp[SpanNavigate]; ok {
		t.Error("navigate span without a URL")
	}
	// The pool booted the sandbox before the call: its boot is over before offset 0, its claim is not.
	if b := sp[SpanBoot]; b.StartMS >= 0 || end(b) >= 0 || !inside(sp[SpanRuntimeStart], b) {
		t.Errorf("warm boot %+v", sp)
	}
	if c := sp[SpanClaim]; c.StartMS < 0 || c.DurationMS != tm.ClaimMS || !inside(c, sp[SpanCreate]) {
		t.Errorf("warm claim %+v", sp)
	}

	waitPool(t, m, 1)
	rt, err := m.Reset(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := m.Info(s.ID)
	tr, _ := m.Trace(s.ID, nil)
	if len(tr.Generations) != 2 {
		t.Fatalf("generations %+v", tr.Generations)
	}
	g2 := tr.Generations[1]
	if g2.Number != 2 || g2.Op != SpanReset || g2.Sandbox != after.Sandbox || g2.Sandbox == g.Sandbox || !g2.Warm ||
		!g2.Start.After(g.Start) {
		t.Errorf("reset generation %+v", g2)
	}
	if r := byName(t, g2)[SpanReset]; r.StartMS != 0 || r.DurationMS != rt.TotalMS {
		t.Errorf("reset span %+v, timing %+v", r, rt)
	}
	if !slices.Equal(tr.Generations[0].Spans, g.Spans) {
		t.Errorf("reset changed the create's trace: %+v, was %+v", tr.Generations[0].Spans, g.Spans)
	}
}

// A reset whose navigate fails has still swapped its sandbox in. Its generation is in the trace with the error, and a
// page request that sandbox makes counts for it, not for the generation before.
func TestTraceResetNavigateFails(t *testing.T) {
	m, _ := newManager(t, 1, nil)
	waitPool(t, m, 1)
	s, _, err := m.Create(context.Background(), Spec{URL: "http://app.test/"})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := m.Trace(s.ID, nil)
	waitPool(t, m, 1) // a warm claim doesn't look at the context, so navigate is the step that fails
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, err = m.Reset(ctx, s.ID); !errors.Is(err, ErrGone) {
		t.Fatalf("reset with an expired context: %v", err)
	}
	in, _ := m.Info(s.ID)
	tr, _ := m.Trace(s.ID, []time.Time{time.Now()}) // the new sandbox's browser asks for the page
	if in.Generation != 2 || len(tr.Generations) != 2 {
		t.Fatalf("session on generation %d, trace %+v", in.Generation, tr.Generations)
	}
	if g := tr.Generations[0]; !slices.Equal(g.Spans, before.Generations[0].Spans) || g.Error != "" {
		t.Errorf("generation 1 changed: %+v, was %+v", g, before.Generations[0])
	}
	g := tr.Generations[1]
	sp := byName(t, g)
	if g.Number != 2 || g.Op != SpanReset || g.Sandbox != in.Sandbox || g.Error != err.Error() || !sorted(g) {
		t.Errorf("failed reset's generation %+v, reset error %v", g, err)
	}
	if nav, ok := sp[SpanNavigate]; !ok || !near(end(nav), end(sp[SpanReset])) {
		t.Errorf("navigate doesn't run until the reset failed: %+v", g.Spans)
	}
	if _, ok := sp[SpanFirstPage]; !ok {
		t.Errorf("the page request is not generation 2's: %+v", g.Spans)
	}
}

func TestTraceFirstPage(t *testing.T) {
	t0 := time.Now()
	at := func(d time.Duration) time.Time { return t0.Add(d) }
	// Room to grow, and a span after the page request: a join that wrote into the kept spans would show.
	kept := append(make([]Span, 0, 8), Span{Name: SpanCreate, Source: SourceHost, DurationMS: 100},
		Span{Name: "late", Source: SourceHost, StartMS: 900})
	s := &Session{ID: "s-1", traces: []Generation{
		{Number: 1, Op: SpanCreate, Start: t0.UTC(), start: t0, attached: at(10 * time.Millisecond), Spans: kept},
		{Number: 2, Op: SpanReset, Start: at(time.Second).UTC(), start: at(time.Second), attached: at(time.Second + 10*time.Millisecond),
			Spans: []Span{{Name: SpanReset, Source: SourceHost, DurationMS: 100}}},
	}}
	pages := []time.Time{
		at(5 * time.Millisecond),               // before generation 1 had the credential
		at(700 * time.Millisecond),             // a later first visit of generation 1
		at(500 * time.Millisecond),             // generation 1's earliest, arriving out of order
		at(time.Second + 5*time.Millisecond),   // the reset began, but generation 2 has no credential yet
		at(time.Second + 200*time.Millisecond), // generation 2's
	}
	tr := s.trace(pages)
	for i, want := range []float64{500, 200} {
		g := tr.Generations[i]
		p, ok := byName(t, g)[SpanFirstPage]
		if !ok || p.StartMS != want || p.DurationMS != 0 || p.Source != SourceStandin || !sorted(g) {
			t.Errorf("generation %d: %+v, want a first page request at %v ms", g.Number, g.Spans, want)
		}
	}
	// Joining is per read: what the session keeps doesn't change.
	if !slices.Equal(s.traces[0].Spans, []Span{{Name: SpanCreate, Source: SourceHost, DurationMS: 100},
		{Name: "late", Source: SourceHost, StartMS: 900}}) || len(s.trace(nil).Generations[1].Spans) != 1 {
		t.Errorf("join leaked into the kept trace: %+v", s.traces)
	}
}

func TestTraceKeepsLast(t *testing.T) {
	s := &Session{ID: "s-1"}
	b, _ := json.Marshal(s.trace(nil))
	if !strings.Contains(string(b), `"generations":[]`) {
		t.Errorf("empty trace %s", b)
	}
	sb := &sandbox{id: "dbx-1"}
	now := time.Now()
	for i := 1; i <= maxGenerations+8; i++ {
		s.record(SpanReset, i, sb, true, now, now, now, nil)
	}
	gens := s.trace(nil).Generations
	if len(gens) != maxGenerations || gens[0].Number != 9 || gens[len(gens)-1].Number != maxGenerations+8 {
		t.Fatalf("kept %d generations, %d to %d", len(gens), gens[0].Number, gens[len(gens)-1].Number)
	}
}

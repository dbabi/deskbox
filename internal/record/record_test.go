package record

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"deskbox/internal/proto"
)

func encode(t *testing.T, m image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func white(w, h int) *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(m, m.Rect, image.White, image.Point{}, draw.Src)
	return m
}

func paint(m *image.RGBA, r image.Rectangle, c color.RGBA) *image.RGBA {
	out := image.NewRGBA(m.Rect)
	copy(out.Pix, m.Pix)
	draw.Draw(out, r, &image.Uniform{c}, image.Point{}, draw.Src)
	return out
}

func sqDist(c color.Color, r, g, b int) int {
	x := color.RGBAModel.Convert(c).(color.RGBA)
	return (int(x.R)-r)*(int(x.R)-r) + (int(x.G)-g)*(int(x.G)-g) + (int(x.B)-b)*(int(x.B)-b)
}

func TestIndex(t *testing.T) {
	if len(pal) != 256 {
		t.Fatalf("palette has %d colors", len(pal))
	}
	for _, c := range pal {
		x := c.(color.RGBA)
		if got := pal[index(int(x.R), int(x.G), int(x.B))]; got != c {
			t.Fatalf("%v maps to %v", c, got)
		}
	}
	// The ramp's values are rounded to whole numbers, so a near-gray can land one step from the nearest entry:
	// at most 21 in squared distance, over every color.
	check := func(r, g, b int) {
		best := sqDist(pal[pal.Index(color.RGBA{uint8(r), uint8(g), uint8(b), 0xff})], r, g, b)
		if d := sqDist(pal[index(r, g, b)], r, g, b); d > best+21 {
			t.Fatalf("(%d,%d,%d): distance %d, nearest %d", r, g, b, d, best)
		}
	}
	for v := range 256 {
		check(v, v, v)
		check(v, min(v+3, 255), max(v-3, 0))
	}
	for r := 0; r < 256; r += 9 {
		for g := 0; g < 256; g += 9 {
			for b := 0; b < 256; b += 9 {
				check(r, g, b)
			}
		}
	}
}

func TestShrink(t *testing.T) {
	m := image.NewRGBA(image.Rect(0, 0, 3, 3))
	set := func(x, y int, v uint8) { m.SetRGBA(x, y, color.RGBA{v, v, v, 0xff}) }
	set(0, 0, 0)
	set(1, 0, 255)
	set(0, 1, 255)
	set(1, 1, 40)
	set(2, 0, 100) // the lone last column averages with itself
	set(2, 1, 200)
	set(0, 2, 10) // and the lone last row
	set(1, 2, 30)
	set(2, 2, 90)
	f := shrink(m)
	if f.Rect != image.Rect(0, 0, 2, 2) {
		t.Fatalf("bounds %v", f.Rect)
	}
	for _, c := range []struct{ x, y, v int }{{0, 0, 138}, {1, 0, 150}, {0, 1, 20}, {1, 1, 90}} {
		if got, want := f.ColorIndexAt(c.x, c.y), index(c.v, c.v, c.v); got != want {
			t.Errorf("(%d,%d): index %d, want %d (gray %d)", c.x, c.y, got, want, c.v)
		}
	}
	// Any other image type is converted first.
	g := image.NewGray(image.Rect(0, 0, 2, 2))
	for i := range g.Pix {
		g.Pix[i] = 200
	}
	if f := shrink(g); f.Rect != image.Rect(0, 0, 1, 1) || f.Pix[0] != index(200, 200, 200) {
		t.Fatalf("gray: %v %v", f.Rect, f.Pix)
	}
}

func TestChanged(t *testing.T) {
	a := image.NewPaletted(image.Rect(0, 0, 8, 6), pal)
	b := image.NewPaletted(a.Rect, pal)
	if d := changed(a, b); !d.Empty() {
		t.Fatalf("equal frames: %v", d)
	}
	b.SetColorIndex(2, 1, 5)
	b.SetColorIndex(6, 4, 7)
	if d := changed(a, b); d != image.Rect(2, 1, 7, 5) {
		t.Fatalf("changed %v", d)
	}
}

// stopped is a Recorder with no capture goroutine, for feeding frames by hand.
func stopped(t0 time.Time) *Recorder {
	r := &Recorder{t0: t0, fps: DefaultFPS, cancel: func() {}, done: make(chan struct{})}
	close(r.done)
	return r
}

func TestRecording(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Now()
	r := stopped(t0)
	a := white(8, 6)
	b := paint(a, image.Rect(2, 2, 4, 4), color.RGBA{0, 0, 0, 0xff})
	c := paint(b, image.Rect(6, 0, 8, 2), color.RGBA{0xff, 0, 0, 0xff})
	shots := []struct {
		at  time.Duration
		png []byte
		ok  bool
	}{
		{10 * time.Millisecond, encode(t, a), true},
		{250 * time.Millisecond, encode(t, a), true}, // unchanged: no frame, the first shows longer
		{500 * time.Millisecond, encode(t, b), true},
		{600 * time.Millisecond, []byte("not a png"), false},
		{700 * time.Millisecond, encode(t, white(10, 6)), false},                             // the screen can't change size
		{800 * time.Millisecond, encode(t, image.NewGray(image.Rect(0, 0, 4097, 1))), false}, // refused before decoding
		{1250 * time.Millisecond, encode(t, c), true},
	}
	for _, s := range shots {
		if err := r.frame(s.png, s.at); (err == nil) != s.ok {
			t.Fatalf("shot at %v: %v", s.at, err)
		}
	}
	r.end = 1500 * time.Millisecond
	r.Trace(proto.Action{Action: "left_click", Coordinate: []int{400, 314}}, t0.Add(1500*time.Millisecond),
		2500*time.Microsecond, nil)
	r.Trace(proto.Action{Action: "reset"}, t0.Add(2*time.Second), 240*time.Millisecond, errors.New("deskboxd 409: gone"))
	st, err := r.Stop(dir)
	if err != nil {
		t.Fatal(err)
	}
	// 4 good shots in 1.5 s; the longest stretch unread is from 500 to 1250 ms, across the three bad ones.
	if want := (Stats{FPS: DefaultFPS, AchievedFPS: 2.67, MaxGapMS: 750, DurationMS: 1500, Shots: 4, Frames: 3,
		Steps: 2}); st != want {
		t.Fatalf("stats %+v, want %+v", st, want)
	}
	if st2, err2 := r.Stop(t.TempDir()); st2 != st || err2 != nil {
		t.Fatalf("second Stop: %+v %v", st2, err2)
	}

	f, err := os.Open(filepath.Join(dir, "recording.gif"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	g, err := gif.DecodeAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if g.Config.Width != 4 || g.Config.Height != 3 {
		t.Fatalf("canvas %dx%d, want half of 8x6", g.Config.Width, g.Config.Height)
	}
	// Each frame holds only what changed; the delays put frame i on screen when its screenshot was asked for.
	bounds := []image.Rectangle{image.Rect(0, 0, 4, 3), image.Rect(1, 1, 2, 2), image.Rect(3, 0, 4, 1)}
	delays := []int{50, 75, 25}
	if len(g.Image) != 3 {
		t.Fatalf("%d frames", len(g.Image))
	}
	canvas := image.NewRGBA(image.Rect(0, 0, 4, 3))
	for i, m := range g.Image {
		if m.Bounds() != bounds[i] || g.Delay[i] != delays[i] || g.Disposal[i] != gif.DisposalNone {
			t.Errorf("frame %d: bounds %v delay %d disposal %d", i, m.Bounds(), g.Delay[i], g.Disposal[i])
		}
		draw.Draw(canvas, m.Bounds(), m, m.Bounds().Min, draw.Src)
	}
	// Painted in order, the frames add up to the last screenshot.
	want := shrink(c)
	for y := range 3 {
		for x := range 4 {
			if got, w := canvas.RGBAAt(x, y), color.RGBAModel.Convert(want.At(x, y)); got != w {
				t.Errorf("(%d,%d): %v, want %v", x, y, got, w)
			}
		}
	}

	trace, err := os.ReadFile(filepath.Join(dir, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	wantTrace := `{"t_ms":1500,"action":"left_click","coordinate":[400,314],"ms":2.5}` + "\n" +
		`{"t_ms":2000,"action":"reset","ms":240,"error":"deskboxd 409: gone"}` + "\n"
	if string(trace) != wantTrace {
		t.Fatalf("trace:\n%s\nwant:\n%s", trace, wantTrace)
	}
}

func TestStartStop(t *testing.T) {
	dir := t.TempDir()
	frames := [][]byte{encode(t, white(8, 6)), encode(t, paint(white(8, 6), image.Rect(0, 0, 2, 2), color.RGBA{A: 0xff}))}
	var mu sync.Mutex
	var calls []time.Time
	good := 0
	enough := make(chan struct{})
	shoot := func(context.Context) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, time.Now())
		switch len(calls) {
		case 2:
			return nil, errors.New("deskboxd 409: gone")
		case 5: // shots 1 to 4 are counted by now: a shot is counted before the next one starts
			close(enough)
		}
		good++
		return frames[good%2], nil
	}
	r := Start(context.Background(), shoot, 1000)
	select {
	case <-enough:
	case <-time.After(10 * time.Second):
		t.Fatal("5 screenshots took over 10s")
	}
	st, err := r.Stop(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Every good shot differs from the good one before it, so each is a frame.
	if st.FPS != MaxFPS || st.Dropped != 1 || st.Shots < 3 || st.Frames != st.Shots || st.DurationMS <= 0 ||
		st.Truncated || st.AchievedFPS <= 0 || st.MaxGapMS <= 0 {
		t.Fatalf("stats %+v", st)
	}
	mu.Lock()
	defer mu.Unlock()
	for i := 1; i < len(calls); i++ {
		if gap := calls[i].Sub(calls[i-1]); gap < time.Second/MaxFPS/2 {
			t.Fatalf("shots %d and %d %v apart at %d fps", i-1, i, gap, MaxFPS)
		}
	}
	for _, name := range []string{"recording.gif", "trace.jsonl"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMemoryBound(t *testing.T) {
	defer func(n int) { maxBytes = n }(maxBytes)
	maxBytes = 1 // the first frame fills it
	shot := encode(t, white(8, 6))
	var calls atomic.Int32
	r := Start(context.Background(), func(context.Context) ([]byte, error) {
		calls.Add(1)
		return shot, nil
	}, MaxFPS)
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		t.Fatal("capture went on past the memory bound")
	}
	// Capture stopped before Stop, and Stats says so and when.
	seen := time.Since(r.t0)
	time.Sleep(20 * time.Millisecond)
	st, err := r.Stop(t.TempDir())
	if err != nil || st.Frames != 1 || calls.Load() != 1 || !st.Truncated || st.DurationMS <= 0 ||
		st.DurationMS > ms(seen) {
		t.Fatalf("stats %+v (capture stopped by %v), %d screenshots, %v", st, seen, calls.Load(), err)
	}
}

// A shot that waits behind a slow action reads the screen after that action, so its frame must not show in the GIF
// before the action ended on the trace's clock. The wait is the recording's longest gap.
func TestSlowShot(t *testing.T) {
	dir := t.TempDir()
	const slow = 300 * time.Millisecond
	before, after := encode(t, white(8, 6)), encode(t, paint(white(8, 6), image.Rect(0, 0, 8, 6), color.RGBA{A: 0xff}))
	var from, to time.Time // the action's start and end, set before acted is closed
	acted, third := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	r := Start(context.Background(), func(ctx context.Context) ([]byte, error) {
		switch calls.Add(1) {
		case 1:
			return before, nil
		case 2: // queued behind an action that runs for slow and changes the screen as it ends
			from = time.Now()
			time.Sleep(slow)
			to = time.Now()
			close(acted)
			return after, nil
		case 3:
			close(third) // so the second shot is in
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}, MaxFPS)
	for _, c := range []chan struct{}{acted, third} {
		select {
		case <-c:
		case <-time.After(10 * time.Second):
			t.Fatal("screenshots stalled")
		}
	}
	r.Trace(proto.Action{Action: "wait", Duration: slow.Seconds()}, from, to.Sub(from), nil)
	st, err := r.Stop(dir)
	if err != nil || st.Shots != 2 || st.Frames != 2 || st.Dropped != 0 || st.Steps != 1 {
		t.Fatalf("stats %+v, %v", st, err)
	}
	if st.MaxGapMS < ms(slow) || st.AchievedFPS <= 0 || st.AchievedFPS >= MaxFPS {
		t.Fatalf("the wait should be the longest gap and pull the rate under %d fps: %+v", MaxFPS, st)
	}
	f, err := os.Open(filepath.Join(dir, "recording.gif"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	g, err := gif.DecodeAll(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var s Step
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	// The second frame shows once the first one's delay is over; GIF delays round to the nearest 10 ms.
	if shown, ended := float64(10*g.Delay[0]), s.T+s.MS; shown < ended-5 {
		t.Fatalf("the action's frame shows at %v ms, before the action ended at %v ms", shown, ended)
	}
}

// The guest's error text reaches the trace verbatim: a whole message of it keeps maxErr bytes, cut on a rune
// boundary, and the trace stops growing at maxTrace, counting the steps it left out.
func TestTraceBound(t *testing.T) {
	dir := t.TempDir()
	r := stopped(time.Now())
	if err := r.frame(encode(t, white(8, 6)), 0); err != nil {
		t.Fatal(err)
	}
	const head = "deskboxd 400: bad request: " // 27 bytes, so byte 512 falls inside an é
	const n, steps = len(head) + 30<<20, 2 * maxTrace / maxErr
	func() {
		huge := errors.New(head + strings.Repeat("é", (n-len(head))/2))
		for range steps {
			r.Trace(proto.Action{Action: "screenshot"}, r.t0, time.Millisecond, huge)
		}
	}()
	r.Trace(proto.Action{Action: "wait"}, r.t0, 0, nil) // small enough to fit, but the trace is cut only at its end
	runtime.GC()
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	if mem.HeapAlloc > 16<<20 {
		t.Errorf("%d MiB of heap still in use once the error is gone", mem.HeapAlloc>>20)
	}
	st, err := r.Stop(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "trace.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > maxTrace || st.Steps == 0 || st.StepsCut == 0 || st.Steps+st.StepsCut != steps+1 ||
		bytes.Count(b, []byte("\n")) != st.Steps || bytes.Contains(b, []byte(`"wait"`)) {
		t.Fatalf("trace of %d bytes, stats %+v", len(b), st)
	}
	var s Step
	if err := json.Unmarshal(b[:bytes.IndexByte(b, '\n')], &s); err != nil {
		t.Fatal(err)
	}
	kept := head + strings.Repeat("é", (maxErr-len(head))/2) // 511 bytes: 512 would split an é
	if want := fmt.Sprintf("%s [%d bytes cut]", kept, n-len(kept)); s.Error != want {
		t.Fatalf("error of %d bytes, %.40q...; want %d bytes", len(s.Error), s.Error, len(want))
	}
}

func TestNoFrames(t *testing.T) {
	dir := t.TempDir()
	tried := make(chan struct{})
	var once sync.Once
	r := Start(context.Background(), func(context.Context) ([]byte, error) {
		once.Do(func() { close(tried) })
		return nil, errors.New("down")
	}, 0)
	<-tried
	st, err := r.Stop(dir)
	if err == nil || !strings.Contains(err.Error(), "no frames") || st.FPS != 1 || st.Frames != 0 {
		t.Fatalf("stats %+v err %v", st, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "trace.jsonl")); err != nil {
		t.Fatal("the trace is written even without frames:", err)
	}
}

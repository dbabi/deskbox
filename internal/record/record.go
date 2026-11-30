// Package record records a session: a screenshot at a fixed rate, written as an animated GIF, and every action the
// driver took, written as JSON Lines beside it. The frames are the guest's own GetImage screenshots, taken through
// the API like any other action, so recording adds nothing to the guest or to the host-guest channel. The price: a
// screenshot waits behind any action in flight, so the rate holds only between actions. Stats says what it achieved.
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
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"deskbox/internal/proto"
)

const (
	// DefaultFPS is the default capture rate. MaxFPS caps it: a screenshot holds the sandbox's one action slot for
	// tens of milliseconds (results/README.md), so polling faster would crowd out the session's own actions.
	DefaultFPS = 4
	MaxFPS     = 10
	// maxSide bounds a screenshot before it is decoded: the PNG comes from the guest, which is untrusted.
	maxSide = 4096
	// maxErr bounds an action's error in the trace. deskboxd passes the guest's own error text through, and the
	// guest is untrusted: one error can be a whole message (proto.MaxMsg, 32 MiB).
	maxErr = 512
	// maxTrace bounds trace.jsonl, which lands in results/: thousands of steps.
	maxTrace = 1 << 20
)

// maxBytes bounds the frames kept in memory, and with them recording.gif, which lands in results/. 16 MiB is 65 whole
// 640x400 frames; LZW on noise comes to 1.38 times the raw size, so the GIF stays under about 22 MiB, and a browser's
// screens compress far better. A screenshot that changed nothing costs nothing. Capture stops at the bound. A var so
// a test can lower it.
var maxBytes = 16 << 20

// Step is one line of the trace: the action as the API took it, when it started (ms since the recording started,
// which is the GIF's time 0), how long the call took as the driver saw it, and its error, if any, clipped to maxErr
// bytes.
type Step struct {
	T float64 `json:"t_ms"`
	proto.Action
	MS    float64 `json:"ms"`
	Error string  `json:"error,omitempty"`
}

// Stats sums up a recording.
type Stats struct {
	FPS         int     `json:"fps"`          // the rate asked for
	AchievedFPS float64 `json:"achieved_fps"` // screenshots per second of capture
	// MaxGapMS is the longest the screen went unread: a screenshot waits behind any action in flight, so a long
	// action stretches it. The GIF can't show what happened in a gap.
	MaxGapMS float64 `json:"max_gap_ms"`
	// DurationMS is what the GIF covers: from Start until capture stopped, at Stop or, if Truncated, at the memory
	// bound. The trace goes on to Stop either way.
	DurationMS float64 `json:"duration_ms"`
	Truncated  bool    `json:"truncated"` // capture stopped at the memory bound, before Stop
	Shots      int     `json:"shots"`     // screenshots in the recording
	Frames     int     `json:"frames"`    // GIF frames: the first shot, then each shot that changed the screen
	Dropped    int     `json:"dropped"`   // screenshots that failed or did not decode
	Steps      int     `json:"steps"`     // actions in the trace
	StepsCut   int     `json:"steps_cut"` // actions left out of it: the trace was full
}

// Recorder takes screenshots at a fixed rate until Stop, and collects the trace.
type Recorder struct {
	t0     time.Time
	fps    int
	cancel context.CancelFunc
	done   chan struct{}

	// The capture goroutine's until done is closed.
	frames               []*image.Paletted // the first whole, then only the rectangle that changed
	at                   []time.Duration   // when each frame's screenshot came back
	last                 *image.Paletted   // the latest screenshot, whole
	prev, gap            time.Duration     // when the latest screenshot came back; the longest wait for one
	end                  time.Duration     // when capture stopped
	truncated            bool              // capture stopped at maxBytes, before Stop
	shots, dropped, kept int               // kept: bytes of frames

	mu         sync.Mutex
	trace      bytes.Buffer // JSON Lines, at most maxTrace bytes
	steps, cut int          // lines in trace; steps that didn't fit

	once  sync.Once
	stats Stats
	err   error
}

// Start takes a screenshot with shoot every 1/fps seconds (fps is held to 1..MaxFPS) until Stop.
func Start(ctx context.Context, shoot func(context.Context) ([]byte, error), fps int) *Recorder {
	ctx, cancel := context.WithCancel(ctx)
	r := &Recorder{t0: time.Now(), fps: min(max(fps, 1), MaxFPS), cancel: cancel, done: make(chan struct{})}
	go r.capture(ctx, shoot)
	return r
}

func (r *Recorder) capture(ctx context.Context, shoot func(context.Context) ([]byte, error)) {
	defer close(r.done)
	every := time.Second / time.Duration(r.fps)
	for ctx.Err() == nil {
		t := time.Now()
		b, err := shoot(ctx)
		if ctx.Err() != nil {
			break
		}
		// Stamped when the answer came, not when it was asked for: a shot that queued behind an action read the
		// screen after that action, and its frame must not show before it.
		if err != nil || r.frame(b, time.Since(r.t0)) != nil {
			r.dropped++
		}
		if r.kept >= maxBytes {
			r.truncated = true
			break
		}
		// The next shot starts one interval after this one did, or at once if this one took longer: never a burst.
		select {
		case <-ctx.Done():
		case <-time.After(time.Until(t.Add(every))):
		}
	}
	r.end = time.Since(r.t0)
}

// frame turns a screenshot that came back at offset at into a frame: halved, mapped onto pal, and cut down to the
// rectangle that changed since the last screenshot. One that changed nothing adds no frame; the last one shows longer.
func (r *Recorder) frame(b []byte, at time.Duration) error {
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return err
	}
	if cfg.Width > maxSide || cfg.Height > maxSide {
		return fmt.Errorf("record: screenshot is %dx%d", cfg.Width, cfg.Height)
	}
	m, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return err
	}
	f := shrink(m)
	d := f.Rect
	if r.last != nil {
		if f.Rect != r.last.Rect {
			return fmt.Errorf("record: screenshot size changed to %dx%d", cfg.Width, cfg.Height)
		}
		d = changed(r.last, f)
	}
	r.shots++
	r.last = f
	r.gap, r.prev = max(r.gap, at-r.prev), at
	if !d.Empty() {
		c := crop(f, d)
		r.frames, r.at, r.kept = append(r.frames, c), append(r.at, at), r.kept+len(c.Pix)
	}
	return nil
}

// Trace adds an action to the trace. It fits client.Client's OnAct hook.
func (r *Recorder) Trace(a proto.Action, start time.Time, d time.Duration, err error) {
	s := Step{T: ms(start.Sub(r.t0)), Action: a, MS: ms(d)}
	if err != nil {
		s.Error = clip(err.Error(), maxErr)
	}
	line, _ := json.Marshal(s)
	r.mu.Lock()
	defer r.mu.Unlock()
	// Once a step doesn't fit, no later one goes in either: the trace is cut at its end, never in the middle.
	if r.cut > 0 || r.trace.Len()+len(line)+1 > maxTrace {
		r.cut++
		return
	}
	r.trace.Write(append(line, '\n'))
	r.steps++
}

// clip cuts s to at most n bytes, on a rune boundary, and says how much it cut.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := 0
	for i := range s { // stops just past n: never walks the rest of a long s
		if i > n {
			break
		}
		cut = i
	}
	return fmt.Sprintf("%s [%d bytes cut]", s[:cut], len(s)-cut)
}

// Stop stops capturing and writes recording.gif and trace.jsonl into dir. Only the first call does that; later
// calls return its result.
func (r *Recorder) Stop(dir string) (Stats, error) {
	r.once.Do(func() {
		r.cancel()
		<-r.done
		r.mu.Lock()
		defer r.mu.Unlock()
		r.stats = Stats{FPS: r.fps, MaxGapMS: ms(max(r.gap, r.end-r.prev)), DurationMS: ms(r.end), Truncated: r.truncated,
			Shots: r.shots, Frames: len(r.frames), Dropped: r.dropped, Steps: r.steps, StepsCut: r.cut}
		if r.end > 0 {
			r.stats.AchievedFPS = math.Round(float64(r.shots)/r.end.Seconds()*100) / 100
		}
		r.err = errors.Join(r.writeGIF(filepath.Join(dir, "recording.gif")), r.writeTrace(filepath.Join(dir, "trace.jsonl")))
	})
	return r.stats, r.err
}

func (r *Recorder) writeGIF(path string) error {
	if len(r.frames) == 0 {
		return errors.New("record: no frames")
	}
	g := &gif.GIF{Image: r.frames, Config: image.Config{ColorModel: pal, Width: r.last.Rect.Dx(), Height: r.last.Rect.Dy()}}
	for i := range r.frames {
		// The first frame stands from time 0, so the GIF and the trace keep one clock.
		from, to := time.Duration(0), r.end
		if i > 0 {
			from = r.at[i]
		}
		if i+1 < len(r.frames) {
			to = r.at[i+1]
		}
		// Rounding each end, not each delay, keeps the frames from drifting; a delay is 16 bits of 1/100 s.
		g.Delay = append(g.Delay, min(cs(to)-cs(from), 0xffff))
		g.Disposal = append(g.Disposal, gif.DisposalNone) // a frame holds only what changed: paint it over the last
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

func (r *Recorder) writeTrace(path string) error {
	return os.WriteFile(path, r.trace.Bytes(), 0o644)
}

// pal is a 6x6x6 color cube and a 40-step gray ramp. A fixed palette makes mapping a pixel arithmetic instead of a
// search, and gives equal pixels equal indexes in every frame, which is what changed compares. The ramp is there
// because a browser's UI and text are mostly grays, which the cube has only six of.
var pal = func() color.Palette {
	p := make(color.Palette, 0, 256)
	for r := range 6 {
		for g := range 6 {
			for b := range 6 {
				p = append(p, color.RGBA{uint8(51 * r), uint8(51 * g), uint8(51 * b), 0xff})
			}
		}
	}
	for i := range 40 {
		v := uint8(i * 255 / 39)
		p = append(p, color.RGBA{v, v, v, 0xff})
	}
	return p
}()

// index is the pal entry nearest r, g, b: the nearer of the nearest cube color and the nearest gray (to within the
// ramp's rounding).
func index(r, g, b int) uint8 {
	cr, cg, cb := (r+25)/51, (g+25)/51, (b+25)/51
	gi := ((r+g+b)*39 + 382) / 765
	v := gi * 255 / 39
	sq := func(a int) int { return a * a }
	if sq(r-v)+sq(g-v)+sq(b-v) < sq(r-51*cr)+sq(g-51*cg)+sq(b-51*cb) {
		return uint8(216 + gi)
	}
	return uint8(36*cr + 6*cg + cb)
}

// shrink halves m each way, averaging each 2x2 block (a lone last row or column averages with itself), onto pal.
func shrink(m image.Image) *image.Paletted {
	src, ok := m.(*image.RGBA)
	if !ok {
		src = image.NewRGBA(m.Bounds())
		draw.Draw(src, src.Rect, m, m.Bounds().Min, draw.Src)
	}
	w, h := src.Rect.Dx(), src.Rect.Dy()
	f := image.NewPaletted(image.Rect(0, 0, (w+1)/2, (h+1)/2), pal)
	for y := range f.Rect.Dy() {
		for x := range f.Rect.Dx() {
			var c [3]int
			for _, d := range [4]image.Point{{0, 0}, {1, 0}, {0, 1}, {1, 1}} {
				o := src.PixOffset(src.Rect.Min.X+min(2*x+d.X, w-1), src.Rect.Min.Y+min(2*y+d.Y, h-1))
				c[0], c[1], c[2] = c[0]+int(src.Pix[o]), c[1]+int(src.Pix[o+1]), c[2]+int(src.Pix[o+2])
			}
			f.Pix[y*f.Stride+x] = index((c[0]+2)/4, (c[1]+2)/4, (c[2]+2)/4)
		}
	}
	return f
}

// changed is the smallest rectangle holding every pixel where a and b differ: empty if none do.
func changed(a, b *image.Paletted) image.Rectangle {
	var d image.Rectangle
	w := a.Rect.Dx()
	for y := range a.Rect.Dy() {
		pa, pb := a.Pix[y*a.Stride:][:w], b.Pix[y*b.Stride:][:w]
		if bytes.Equal(pa, pb) {
			continue
		}
		x0, x1 := 0, w
		for pa[x0] == pb[x0] {
			x0++
		}
		for pa[x1-1] == pb[x1-1] {
			x1--
		}
		d = d.Union(image.Rect(x0, y, x1, y+1))
	}
	return d
}

// crop copies the pixels of f inside d into a frame of their own, so a small change keeps no whole screen alive.
func crop(f *image.Paletted, d image.Rectangle) *image.Paletted {
	c := image.NewPaletted(d, f.Palette)
	for y := d.Min.Y; y < d.Max.Y; y++ {
		copy(c.Pix[c.PixOffset(d.Min.X, y):], f.Pix[f.PixOffset(d.Min.X, y):f.PixOffset(d.Max.X, y)])
	}
	return c
}

// cs is d in a GIF's time unit, hundredths of a second.
func cs(d time.Duration) int { return int((d + 5*time.Millisecond) / (10 * time.Millisecond)) }

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

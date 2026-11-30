package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"deskbox/internal/client"
	"deskbox/internal/session"
)

// maxDensity caps a sweep whose memory floor never stops it. It sits above where the floor should: at the sizes
// measured so far (about 200 MiB a runc session, 260 MiB a gVisor one) the VM's 6 GiB is down to 20% available near
// 22 runc and 17 gVisor sessions, so a sweep ends at the floor and measures how many sessions fit, not the cap.
const maxDensity = 32

// densityOpts are a sweep's settings.
type densityOpts struct {
	Sessions int           // most sessions to start, 1 to maxDensity
	Floor    float64       // stop before the VM's available memory falls under this percent of its total
	Settle   time.Duration // wait after a page paints, before measuring
	Load     time.Duration // how long a session may take to load
	Label    string        // names the output file
	Probe    func(context.Context) (vmProbe, error)
}

// densityResult is density-sweep.json.
type densityResult struct {
	When        time.Time      `json:"when"`
	Label       string         `json:"label,omitempty"`
	Deskboxd    string         `json:"deskboxd"` // the daemon's command line, as the probe read it
	MaxSessions int            `json:"max_sessions"`
	FloorPct    float64        `json:"floor_pct"`
	Sessions    int            `json:"sessions"` // sessions that loaded
	Stop        string         `json:"stop"`
	Summary     densitySummary `json:"summary"`
	Steps       []densityStep  `json:"steps"`
}

// densityStep is the VM after the sweep's nth session loaded, or failed to; step 0 is before the first.
type densityStep struct {
	Sessions  int          `json:"sessions"`
	New       *loadTime    `json:"new,omitempty"`
	Error     string       `json:"error,omitempty"`
	VM        vmMem        `json:"vm"`
	Sandboxes []sandboxMem `json:"sandboxes"` // the sweep's own oldest first
}

// loadTime is how long one session took to load, counted from the create call.
type loadTime struct {
	Session       string  `json:"session"`
	Sandbox       string  `json:"sandbox"`
	CreateMS      float64 `json:"create_ms"`       // deskboxd's own time for the create call
	PageRequestMS float64 `json:"page_request_ms"` // until the stand-in got the browser's request for the page
	PaintedMS     float64 `json:"painted_ms"`      // until a screenshot showed the page's text box
}

// vmMem is the VM's memory from /proc/meminfo, in bytes.
type vmMem struct {
	Total        int64   `json:"mem_total_bytes"`
	Free         int64   `json:"mem_free_bytes"`
	Available    int64   `json:"mem_available_bytes"`
	Cached       int64   `json:"cached_bytes"`
	Shmem        int64   `json:"shmem_bytes"`
	AvailablePct float64 `json:"available_pct"`
}

// sandboxMem is one sandbox: its cgroup's memory and CPU files, and the smaps_rollup totals of its processes' address
// spaces, each counted once; memory in bytes. Rss counts a page once for every address space that maps it; Pss divides
// it between them. So a sandbox's Pss falling as more sandboxes start is pages shared between sandboxes, such as the
// read-only rootfs's binaries and libraries in the page cache. memory.current can't show that: the kernel charges a
// shared page to one cgroup only.
type sandboxMem struct {
	Sandbox       string `json:"sandbox"`
	Session       string `json:"session,omitempty"`
	MemoryCurrent int64  `json:"memory_current_bytes"`
	MemoryPeak    int64  `json:"memory_peak_bytes"`
	Anon          int64  `json:"anon_bytes"` // anon, file and shmem are from memory.stat
	File          int64  `json:"file_bytes"`
	Shmem         int64  `json:"shmem_bytes"`
	CPUMax        string `json:"cpu_max"` // "max 100000" is no cap
	CPUUsageUsec  int64  `json:"cpu_usage_usec"`
	NrThrottled   int64  `json:"cpu_nr_throttled"` // periods the cap held the sandbox back
	ThrottledUsec int64  `json:"cpu_throttled_usec"`
	Procs         int    `json:"procs"`
	AddressSpaces int    `json:"address_spaces"` // fewer than procs where processes share one, as gVisor's stubs do
	Rss           int64  `json:"rss_bytes"`
	Pss           int64  `json:"pss_bytes"`
	PssAnon       int64  `json:"pss_anon_bytes"`
	PssFile       int64  `json:"pss_file_bytes"`
	PssShmem      int64  `json:"pss_shmem_bytes"`
}

// densitySummary is the sweep in a few numbers, in MiB where not named otherwise; the steps have the rest.
type densitySummary struct {
	PageRequestMS    stats   `json:"page_request_ms"`
	PaintedMS        stats   `json:"painted_ms"`
	AvailablePct     float64 `json:"vm_available_pct"`               // at the last step
	VMUsedMiB        float64 `json:"vm_used_mib_per_session"`        // growth of MemTotal-MemAvailable since step 0
	MemoryCurrentMiB float64 `json:"memory_current_mib_per_sandbox"` // this and Rss and Pss: means at the last step
	RssMiB           float64 `json:"rss_mib_per_sandbox"`
	PssMiB           float64 `json:"pss_mib_per_sandbox"`
	// Page sharing: the sweep's first sandbox's Pss_File while it ran alone, and the same sandbox's at the last step.
	// The drop is file pages (the rootfs's binaries and libraries in the page cache) it shares with the sandboxes
	// started after it. One sandbox at two times, so neither its own anon growth nor the others' ages can hide the
	// drop, as they can in a mean over sandboxes of different ages. Each is left out when zero, as when the probe
	// didn't see that sandbox at that step.
	FirstPssFileAloneMiB float64 `json:"first_pss_file_mib_alone,omitempty"`
	FirstPssFileLastMiB  float64 `json:"first_pss_file_mib_last,omitempty"`
}

// densitySpec is the session every step starts: the stand-in page, with a credential so the stand-in can tell which
// session's browser asked for it.
var densitySpec = session.Spec{Allow: []string{"app.deskbox.test"},
	Credentials: []session.CredSpec{{Host: "app.deskbox.test"}}, URL: appURL}

// density starts sessions one at a time, each with the stand-in page open, until o.Sessions have loaded or one more
// would take the VM's available memory under o.Floor percent. It runs the probe before the first and after each one,
// so every step has the VM's memory, every sandbox's memory, and how long the new session took to load. It deletes
// its sessions when it ends, and writes what it measured even when a session fails to load.
func density(ctx context.Context, c *client.Client, out string, o densityOpts) error {
	if o.Sessions < 1 || o.Sessions > maxDensity {
		return fmt.Errorf("density: --sessions %d: want 1 to %d", o.Sessions, maxDensity)
	}
	if o.Probe == nil {
		return errors.New("density: no probe; give its command after --")
	}
	if _, err := c.Health(ctx); err != nil {
		return err
	}
	r := densityResult{When: time.Now().UTC(), Label: o.Label, MaxSessions: o.Sessions, FloorPct: o.Floor}
	var started []loadTime // this sweep's sessions, oldest first
	defer func() {
		for _, lt := range started {
			c.Delete(context.Background(), lt.Session)
		}
	}()
	measure := func(lt *loadTime, failed error) error {
		p, err := o.Probe(ctx)
		if err != nil {
			return err
		}
		if r.Deskboxd == "" {
			r.Deskboxd = p.Deskboxd
		}
		st := densityStep{Sessions: len(started), New: lt, VM: p.VM, Sandboxes: p.ordered(started)}
		msg := fmt.Sprintf("sessions %d: VM memory available %.1f%%", st.Sessions, st.VM.AvailablePct)
		switch {
		case failed != nil:
			st.Error = failed.Error()
			msg += "; " + st.Error
		case lt != nil:
			msg += fmt.Sprintf("; %s page request %.0f ms, painted %.0f ms", lt.Session, lt.PageRequestMS, lt.PaintedMS)
		}
		r.Steps = append(r.Steps, st)
		log.Print(msg)
		return nil
	}
	err := measure(nil, nil)
	for err == nil {
		if r.Stop = o.stop(r.Sessions, r.Steps); r.Stop != "" {
			break
		}
		lt, lerr := loadSession(ctx, c, o.Load)
		var nw *loadTime
		if lt.Session != "" {
			started = append(started, lt)
			nw = &lt
		}
		if lerr != nil {
			err = fmt.Errorf("session %d did not load: %w", r.Sessions+1, lerr)
			measure(nw, err) // the memory it failed at, if the probe still answers
			break
		}
		r.Sessions++
		time.Sleep(o.Settle)
		err = measure(nw, nil)
	}
	if err != nil {
		r.Stop = err.Error()
	}
	r.Summary = summarizeSweep(r.Steps)
	b, _ := json.MarshalIndent(r, "", "  ")
	name := "density-sweep.json"
	if o.Label != "" {
		name = "density-sweep-" + o.Label + ".json"
	}
	return errors.Join(err, os.WriteFile(filepath.Join(out, name), append(b, '\n'), 0o644))
}

// stop says why a sweep with loaded sessions and these steps measured starts no more, or "" to go on. Besides the
// floor itself, it stops when one more session costing what the last step did would take the VM under the floor, so
// a sweep ends just above the floor rather than one session below it.
func (o densityOpts) stop(loaded int, steps []densityStep) string {
	now := steps[len(steps)-1].VM.AvailablePct
	switch {
	case loaded == o.Sessions:
		return fmt.Sprintf("reached %d sessions", loaded)
	case now < o.Floor:
		return fmt.Sprintf("VM memory available %.1f%% is under %g%%", now, o.Floor)
	case len(steps) > 1:
		if took := steps[len(steps)-2].VM.AvailablePct - now; now-took < o.Floor {
			return fmt.Sprintf("VM memory available %.1f%% would fall under %g%% with one more session (the last took %.1f%%)",
				now, o.Floor, took)
		}
	}
	return ""
}

// loadSession creates one session and times it from the create call: until the stand-in sees its browser's request
// for the page, and until a screenshot shows the page's text box.
func loadSession(ctx context.Context, c *client.Client, timeout time.Duration) (loadTime, error) {
	t0 := time.Now()
	since := func() float64 { return float64(time.Since(t0).Microseconds()) / 1000 }
	cr, err := c.Create(ctx, densitySpec)
	if err != nil {
		return loadTime{}, err
	}
	lt := loadTime{Session: cr.Session.ID, Sandbox: cr.Session.Sandbox, CreateMS: cr.Timing.TotalMS}
	if !poll(timeout, func() bool { rec, _ := c.Standin(ctx, lt.Session); return rec.FirstVisits > 0 }) {
		return lt, fmt.Errorf("%s: no page request after %v", lt.Session, timeout)
	}
	lt.PageRequestMS = since()
	if !poll(timeout, func() bool {
		s, err := c.Screenshot(ctx, lt.Session)
		return err == nil && dark(s.Image, 41, inputBox[1])
	}) {
		return lt, fmt.Errorf("%s: page not painted after %v", lt.Session, timeout)
	}
	lt.PaintedMS = since()
	return lt, nil
}

// vmProbe is one run of hack/density-probe.sh.
type vmProbe struct {
	Deskboxd  string
	VM        vmMem
	Sandboxes map[string]*sandboxMem
}

// commandProbe runs argv (hack/density-probe.sh in the VM, through limactl) and parses what it prints.
func commandProbe(argv []string) func(context.Context) (vmProbe, error) {
	if len(argv) == 0 {
		return nil
	}
	return func(ctx context.Context) (vmProbe, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return vmProbe{}, fmt.Errorf("probe %q: %v: %s", argv, err, strings.TrimSpace(stderr.String()))
		}
		return parseProbe(out)
	}
}

// parseProbe reads the probe's output: one "<kind> <sandbox or -> <key> <value>" per line, /proc numbers in kB and
// cgroup numbers in bytes. It skips kinds and keys it doesn't know, so the probe may print more.
func parseProbe(b []byte) (vmProbe, error) {
	p := vmProbe{Sandboxes: map[string]*sandboxMem{}}
	for line := range strings.Lines(string(b)) {
		f := strings.SplitN(strings.TrimSpace(line), " ", 4)
		if len(f) < 4 {
			continue
		}
		kind, id, key, val := f[0], f[1], f[2], f[3]
		switch {
		case kind == "daemon":
			p.Deskboxd = val
			continue
		case kind == "proc":
			p.sandbox(id).Procs++
			continue
		case kind == "mm":
			p.sandbox(id).AddressSpaces++
			continue
		case kind == "cg" && key == "cpu.max":
			p.sandbox(id).CPUMax = val
			continue
		}
		dst, unit := p.field(kind, id, key)
		if dst == nil {
			continue
		}
		n, err := strconv.ParseInt(val, 10, 64)
		if err != nil {
			return vmProbe{}, fmt.Errorf("probe: %q: %v", strings.TrimSpace(line), err)
		}
		*dst += n * unit // smaps numbers add up over a sandbox's processes; every other key comes once
	}
	if p.VM.Total <= 0 {
		return vmProbe{}, errors.New("probe: no MemTotal in its output")
	}
	p.VM.AvailablePct = 100 * float64(p.VM.Available) / float64(p.VM.Total)
	return p, nil
}

func (p *vmProbe) sandbox(id string) *sandboxMem {
	s := p.Sandboxes[id]
	if s == nil {
		s = &sandboxMem{Sandbox: id}
		p.Sandboxes[id] = s
	}
	return s
}

// field is where a probe line's number goes, and how many bytes one of its units is.
func (p *vmProbe) field(kind, id, key string) (*int64, int64) {
	const kB = 1024
	switch kind {
	case "mem":
		switch key {
		case "MemTotal":
			return &p.VM.Total, kB
		case "MemFree":
			return &p.VM.Free, kB
		case "MemAvailable":
			return &p.VM.Available, kB
		case "Cached":
			return &p.VM.Cached, kB
		case "Shmem":
			return &p.VM.Shmem, kB
		}
	case "cg":
		s := p.sandbox(id)
		switch key {
		case "memory.current":
			return &s.MemoryCurrent, 1
		case "memory.peak":
			return &s.MemoryPeak, 1
		case "memory.stat.anon":
			return &s.Anon, 1
		case "memory.stat.file":
			return &s.File, 1
		case "memory.stat.shmem":
			return &s.Shmem, 1
		case "cpu.stat.usage_usec":
			return &s.CPUUsageUsec, 1
		case "cpu.stat.nr_throttled":
			return &s.NrThrottled, 1
		case "cpu.stat.throttled_usec":
			return &s.ThrottledUsec, 1
		}
	case "smaps":
		s := p.sandbox(id)
		switch key {
		case "Rss":
			return &s.Rss, kB
		case "Pss":
			return &s.Pss, kB
		case "Pss_Anon":
			return &s.PssAnon, kB
		case "Pss_File":
			return &s.PssFile, kB
		case "Pss_Shmem":
			return &s.PssShmem, kB
		}
	}
	return nil, 0
}

// ordered is the probe's sandboxes: the sweep's own oldest first, tagged with their sessions, then any others by id.
func (p vmProbe) ordered(started []loadTime) []sandboxMem {
	out := []sandboxMem{}
	ours := map[string]bool{}
	for _, lt := range started {
		if s, ok := p.Sandboxes[lt.Sandbox]; ok {
			s.Session = lt.Session
			out = append(out, *s)
			ours[lt.Sandbox] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(p.Sandboxes)) {
		if !ours[id] {
			out = append(out, *p.Sandboxes[id])
		}
	}
	return out
}

func summarizeSweep(steps []densityStep) densitySummary {
	var s densitySummary
	var page, painted []float64
	var firstSB string // the sweep's first sandbox, which ran alone at the step with one session
	for _, st := range steps {
		if st.New == nil || st.Error != "" {
			continue
		}
		page = append(page, st.New.PageRequestMS)
		painted = append(painted, st.New.PaintedMS)
		if st.Sessions == 1 {
			firstSB = st.New.Sandbox
			s.FirstPssFileAloneMiB = pssFileMiB(st, firstSB)
		}
	}
	s.PageRequestMS, s.PaintedMS = summarize(page), summarize(painted)
	if len(steps) == 0 {
		return s
	}
	first, last := steps[0], steps[len(steps)-1]
	s.AvailablePct = round1(last.VM.AvailablePct)
	if last.Sessions > 0 {
		used := func(m vmMem) int64 { return m.Total - m.Available }
		s.VMUsedMiB = round1(mib(used(last.VM)-used(first.VM)) / float64(last.Sessions))
	}
	if n := float64(len(last.Sandboxes)); n > 0 {
		var cur, rss, pss int64
		for _, sb := range last.Sandboxes {
			cur, rss, pss = cur+sb.MemoryCurrent, rss+sb.Rss, pss+sb.Pss
		}
		s.MemoryCurrentMiB, s.RssMiB, s.PssMiB = round1(mib(cur)/n), round1(mib(rss)/n), round1(mib(pss)/n)
	}
	s.FirstPssFileLastMiB = pssFileMiB(last, firstSB)
	return s
}

// pssFileMiB is sandbox id's Pss_File at a step, 0 if the probe didn't see it there.
func pssFileMiB(st densityStep, id string) float64 {
	i := slices.IndexFunc(st.Sandboxes, func(sb sandboxMem) bool { return sb.Sandbox == id })
	if id == "" || i < 0 {
		return 0
	}
	return round1(mib(st.Sandboxes[i].PssFile))
}

func mib(b int64) float64 { return float64(b) / (1 << 20) }

// round1 rounds to 0.1, which is all the precision a summary needs; the steps keep the exact numbers.
func round1(x float64) float64 { return math.Round(x*10) / 10 }

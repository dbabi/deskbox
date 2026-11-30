package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deskbox/internal/client"
)

// fakeDeskboxd is just enough of deskboxd's API for a sweep: sessions with a sandbox each, a stand-in that saw every
// page, and screenshots with the text box painted. Its probe reports a VM of 1000 MiB with 900 available, less
// perSandbox MiB for every live sandbox, and per sandbox 100 MiB of cgroup memory, 200 MiB of Rss and a Pss of 40
// MiB of its own plus 120 MiB of file pages it shares with the other sandboxes (its Pss_File).
type fakeDeskboxd struct {
	mu         sync.Mutex
	creates    int
	live       []string          // sandbox ids, oldest first
	sandboxOf  map[string]string // session id -> sandbox id
	deleted    []string
	failCreate int  // this create call (1 is the first) answers 500
	noPage     bool // the stand-in never sees a page request
	perSandbox int
}

func newFakeDeskboxd(t *testing.T) (*fakeDeskboxd, *client.Client) {
	t.Helper()
	f := &fakeDeskboxd{sandboxOf: map[string]string{}, perSandbox: 250}
	shot := paintedPNG(t)
	reply := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"ok": true, "warm": 0})
	})
	mux.HandleFunc("POST /v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.creates++
		if f.creates == f.failCreate {
			reply(w, 500, map[string]string{"error": "sandbox dbx-x: no guest after 1m0s"})
			return
		}
		id, sb := fmt.Sprintf("s-%d", f.creates), fmt.Sprintf("dbx-%d", f.creates)
		f.sandboxOf[id] = sb
		f.live = append(f.live, sb)
		reply(w, 201, map[string]any{"session": map[string]any{"id": id, "sandbox": sb}, "timing": map[string]any{"total_ms": 400.5}})
	})
	mux.HandleFunc("GET /v1/sessions/{id}/standin", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		n := 1
		if f.noPage {
			n = 0
		}
		reply(w, 200, map[string]any{"first_visits": n})
	})
	mux.HandleFunc("POST /v1/sessions/{id}/actions", func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"image": shot, "ms": 1})
	})
	mux.HandleFunc("DELETE /v1/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		f.live = slices.DeleteFunc(f.live, func(sb string) bool { return sb == f.sandboxOf[id] })
		f.deleted = append(f.deleted, id)
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, client.New(srv.URL)
}

func (f *fakeDeskboxd) probe(context.Context) (vmProbe, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	n := len(f.live)
	fmt.Fprintf(&b, "daemon - cmdline deskboxd --runtime fake --pool 0\nmem - MemTotal %d\nmem - MemAvailable %d\n",
		1000<<10, (900-f.perSandbox*n)<<10)
	for _, sb := range f.live {
		fmt.Fprintf(&b, "cg %s memory.current %d\ncg %s cpu.max max 100000\nproc %s pid 1\nmm %s pid 1\n", sb, 100<<20, sb,
			sb, sb)
		fmt.Fprintf(&b, "smaps %s Rss %d\nsmaps %s Pss %d\nsmaps %s Pss_File %d\n", sb, 200<<10, sb, (40+120/n)<<10, sb, (120/n)<<10)
	}
	return parseProbe([]byte(b.String()))
}

func (f *fakeDeskboxd) state() (live, deleted []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.live), slices.Clone(f.deleted)
}

// paintedPNG is a screenshot with the stand-in's text box on screen: dark where the sweep looks.
func paintedPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, inputBox[1]+1))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	img.Set(41, inputBox[1], color.Black)
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func readSweep(t *testing.T, path string) densityResult {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r densityResult
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestDensityStopsAtMemoryFloor(t *testing.T) {
	f, c := newFakeDeskboxd(t)
	out := t.TempDir()
	// Available memory: 90% before the first session, then 65 and 40%. A third session would take it to 15%, under the
	// floor of 20, so the sweep stops at two.
	err := density(context.Background(), c, out, densityOpts{Sessions: maxDensity, Floor: 20, Load: time.Second, Label: "cpus1.5",
		Probe: f.probe})
	if err != nil {
		t.Fatal(err)
	}
	r := readSweep(t, filepath.Join(out, "density-sweep-cpus1.5.json"))
	if r.Sessions != 2 || len(r.Steps) != 3 || !strings.Contains(r.Stop, "40.0% would fall under 20%") {
		t.Fatalf("sessions %d, %d steps, stop %q", r.Sessions, len(r.Steps), r.Stop)
	}
	if r.Deskboxd != "deskboxd --runtime fake --pool 0" || r.MaxSessions != maxDensity || r.FloorPct != 20 || r.Label != "cpus1.5" {
		t.Errorf("header %+v", r)
	}
	if st := r.Steps[0]; st.Sessions != 0 || st.New != nil || len(st.Sandboxes) != 0 || st.VM.AvailablePct != 90 {
		t.Errorf("step 0 %+v", st)
	}
	for i, st := range r.Steps[1:] {
		n := i + 1
		if st.Sessions != n || st.New == nil || st.New.Session != fmt.Sprintf("s-%d", n) || st.New.CreateMS != 400.5 ||
			st.New.PageRequestMS <= 0 || st.New.PaintedMS < st.New.PageRequestMS || st.Error != "" {
			t.Errorf("step %d: %+v %+v", n, st, st.New)
		}
		if len(st.Sandboxes) != n || st.Sandboxes[0].Session != "s-1" || st.Sandboxes[n-1].Sandbox != fmt.Sprintf("dbx-%d", n) ||
			st.Sandboxes[0].MemoryCurrent != 100<<20 || st.Sandboxes[0].CPUMax != "max 100000" || st.Sandboxes[0].Procs != 1 ||
			st.Sandboxes[0].AddressSpaces != 1 {
			t.Errorf("step %d sandboxes %+v", n, st.Sandboxes)
		}
	}
	s := r.Summary
	if s.PaintedMS.N != 2 || s.PageRequestMS.N != 2 || s.AvailablePct != 40 || s.VMUsedMiB != 250 ||
		s.MemoryCurrentMiB != 100 || s.RssMiB != 200 || s.PssMiB != 100 || s.FirstPssFileAloneMiB != 120 ||
		s.FirstPssFileLastMiB != 60 {
		t.Errorf("summary %+v", s)
	}
	if live, deleted := f.state(); len(live) != 0 || len(deleted) != 2 {
		t.Errorf("after the sweep: live %v, deleted %v", live, deleted)
	}
}

func TestDensityStop(t *testing.T) {
	at := func(pcts ...float64) []densityStep {
		var steps []densityStep
		for _, p := range pcts {
			steps = append(steps, densityStep{VM: vmMem{AvailablePct: p}})
		}
		return steps
	}
	o := densityOpts{Sessions: 4, Floor: 20}
	for _, c := range []struct {
		loaded int
		steps  []densityStep
		want   string
	}{
		{0, at(90), ""},
		{0, at(15), "VM memory available 15.0% is under 20%"},
		{1, at(90, 70), ""},
		{2, at(90, 60, 30), "VM memory available 30.0% would fall under 20% with one more session (the last took 30.0%)"},
		{2, at(90, 60, 40), ""}, // one more at the last one's 20% lands on the floor, not under it
		{2, at(50, 30, 35), ""}, // memory came back; the floor still holds
		{2, at(90, 60, 19), "VM memory available 19.0% is under 20%"},
		{4, at(90, 80, 70, 60, 10), "reached 4 sessions"},
	} {
		if got := o.stop(c.loaded, c.steps); got != c.want {
			t.Errorf("%d sessions, steps %v: got %q, want %q", c.loaded, c.steps, got, c.want)
		}
	}
}

// The sharing figure follows the first sandbox by id, in whatever order the probe lists it, and is left out rather
// than taken from another sandbox.
func TestSummarizeSweepSharing(t *testing.T) {
	sb := func(id string, pssFile int64) sandboxMem {
		return sandboxMem{Sandbox: id, PssFile: pssFile << 20, Pss: 400 << 20}
	}
	steps := []densityStep{
		{Sessions: 0},
		{Sessions: 1, New: &loadTime{Sandbox: "dbx-a"}, Sandboxes: []sandboxMem{sb("dbx-a", 120)}},
		{Sessions: 2, New: &loadTime{Sandbox: "dbx-b"}, Sandboxes: []sandboxMem{sb("dbx-b", 60), sb("dbx-a", 61)}},
		{Sessions: 3, New: &loadTime{Sandbox: "dbx-c"}, Sandboxes: []sandboxMem{sb("dbx-c", 40), sb("dbx-b", 41), sb("dbx-a", 42)}},
	}
	if s := summarizeSweep(steps); s.FirstPssFileAloneMiB != 120 || s.FirstPssFileLastMiB != 42 {
		t.Errorf("summary %+v", s)
	}
	steps[3].Sandboxes = steps[3].Sandboxes[:2] // the probe no longer sees dbx-a
	if s := summarizeSweep(steps); s.FirstPssFileAloneMiB != 120 || s.FirstPssFileLastMiB != 0 {
		t.Errorf("first sandbox gone: %+v", s)
	}
	steps[1].Error = "s-1: no page request after 1m0s" // nothing loaded, so nothing ran alone
	if s := summarizeSweep(steps[:2]); s.FirstPssFileAloneMiB != 0 || s.FirstPssFileLastMiB != 0 {
		t.Errorf("first session failed: %+v", s)
	}
}

func TestDensityStopsAtSessions(t *testing.T) {
	f, c := newFakeDeskboxd(t)
	f.perSandbox = 10
	out := t.TempDir()
	if err := density(context.Background(), c, out, densityOpts{Sessions: 2, Floor: 20, Load: time.Second, Probe: f.probe}); err != nil {
		t.Fatal(err)
	}
	r := readSweep(t, filepath.Join(out, "density-sweep.json"))
	if r.Sessions != 2 || len(r.Steps) != 3 || r.Stop != "reached 2 sessions" {
		t.Fatalf("sessions %d, %d steps, stop %q", r.Sessions, len(r.Steps), r.Stop)
	}
	if live, deleted := f.state(); len(live) != 0 || len(deleted) != 2 {
		t.Errorf("after the sweep: live %v, deleted %v", live, deleted)
	}
}

func TestDensityCreateFails(t *testing.T) {
	f, c := newFakeDeskboxd(t)
	f.failCreate = 2
	out := t.TempDir()
	err := density(context.Background(), c, out, densityOpts{Sessions: 12, Floor: 20, Load: time.Second, Probe: f.probe})
	if err == nil || !strings.Contains(err.Error(), "session 2 did not load") || !strings.Contains(err.Error(), "no guest") {
		t.Fatalf("err %v", err)
	}
	// What it measured is kept, with the failure as the last step.
	r := readSweep(t, filepath.Join(out, "density-sweep.json"))
	if r.Sessions != 1 || len(r.Steps) != 3 || r.Stop != err.Error() {
		t.Fatalf("sessions %d, %d steps, stop %q", r.Sessions, len(r.Steps), r.Stop)
	}
	if last := r.Steps[2]; last.New != nil || last.Sessions != 1 || !strings.Contains(last.Error, "no guest") {
		t.Errorf("failed step %+v", last)
	}
	if r.Summary.PaintedMS.N != 1 {
		t.Errorf("summary counts the failed load: %+v", r.Summary.PaintedMS)
	}
	if live, deleted := f.state(); len(live) != 0 || !slices.Equal(deleted, []string{"s-1"}) {
		t.Errorf("after the sweep: live %v, deleted %v", live, deleted)
	}
}

func TestDensityPageNeverLoads(t *testing.T) {
	f, c := newFakeDeskboxd(t)
	f.noPage = true
	out := t.TempDir()
	err := density(context.Background(), c, out, densityOpts{Sessions: 12, Floor: 20, Load: 100 * time.Millisecond, Probe: f.probe})
	if err == nil || !strings.Contains(err.Error(), "no page request") {
		t.Fatalf("err %v", err)
	}
	r := readSweep(t, filepath.Join(out, "density-sweep.json"))
	if r.Sessions != 0 || len(r.Steps) != 2 || r.Steps[1].New == nil || r.Steps[1].New.Session != "s-1" || r.Steps[1].Sessions != 1 {
		t.Fatalf("result %+v", r)
	}
	if live, deleted := f.state(); len(live) != 0 || !slices.Equal(deleted, []string{"s-1"}) {
		t.Errorf("the session that never loaded was not deleted: live %v, deleted %v", live, deleted)
	}
}

func TestDensityRefuses(t *testing.T) {
	f, c := newFakeDeskboxd(t)
	for _, o := range []densityOpts{{Sessions: 0, Probe: f.probe}, {Sessions: maxDensity + 1, Probe: f.probe}, {Sessions: 1}} {
		if err := density(context.Background(), c, t.TempDir(), o); err == nil {
			t.Errorf("%+v: want error", o)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.creates != 0 {
		t.Errorf("%d sessions created", f.creates)
	}
}

func TestParseProbe(t *testing.T) {
	p, err := parseProbe([]byte(`daemon - cmdline deskboxd --runtime runsc --cpus 1
mem - MemTotal 4000
mem - MemFree 1000
mem - MemAvailable 3000
mem - Cached 500
mem - Shmem 200
mem - HugePages_Total 0
cg dbx-1 memory.current 8192
cg dbx-1 memory.stat.anon 4096
cg dbx-1 memory.stat.kernel 123
cg dbx-1 cpu.max 100000 100000
cg dbx-1 cpu.stat.nr_throttled 3
proc dbx-1 pid 7
mm dbx-1 pid 7
smaps dbx-1 Rss 10
smaps dbx-1 Pss 4
proc dbx-1 pid 9
proc dbx-1 pid 8
mm dbx-1 pid 8
smaps dbx-1 Rss 20
smaps dbx-1 Pss 6
smaps dbx-1 Pss_Shmem 6
future dbx-1 thing 1
short line
`))
	if err != nil {
		t.Fatal(err)
	}
	vm := vmMem{Total: 4000 << 10, Free: 1000 << 10, Available: 3000 << 10, Cached: 500 << 10, Shmem: 200 << 10, AvailablePct: 75}
	if p.Deskboxd != "deskboxd --runtime runsc --cpus 1" || p.VM != vm || len(p.Sandboxes) != 1 {
		t.Fatalf("%+v", p)
	}
	want := sandboxMem{Sandbox: "dbx-1", MemoryCurrent: 8192, Anon: 4096, CPUMax: "100000 100000", NrThrottled: 3,
		Procs: 3, AddressSpaces: 2, Rss: 30 << 10, Pss: 10 << 10, PssShmem: 6 << 10}
	if got := *p.Sandboxes["dbx-1"]; got != want {
		t.Errorf("sandbox\n got %+v\nwant %+v", got, want)
	}
	for _, bad := range []string{"mem - MemAvailable 3000\n", "mem - MemTotal 4000\ncg dbx-1 memory.current lots\n", ""} {
		if _, err := parseProbe([]byte(bad)); err == nil {
			t.Errorf("%q: want error", bad)
		}
	}
}

func TestOrdered(t *testing.T) {
	p := vmProbe{Sandboxes: map[string]*sandboxMem{"dbx-b": {Sandbox: "dbx-b"}, "dbx-a": {Sandbox: "dbx-a"},
		"dbx-z": {Sandbox: "dbx-z"}, "dbx-c": {Sandbox: "dbx-c"}}}
	got := p.ordered([]loadTime{{Session: "s-z", Sandbox: "dbx-z"}, {Session: "s-gone", Sandbox: "dbx-gone"}, {Session: "s-b", Sandbox: "dbx-b"}})
	var ids []string
	for _, s := range got {
		ids = append(ids, s.Sandbox+"/"+s.Session)
	}
	// The sweep's own first, oldest first, then the rest by id; a sandbox the probe didn't see is left out.
	if want := []string{"dbx-z/s-z", "dbx-b/s-b", "dbx-a/", "dbx-c/"}; !slices.Equal(ids, want) {
		t.Errorf("got %v, want %v", ids, want)
	}
}

func TestCommandProbe(t *testing.T) {
	if commandProbe(nil) != nil {
		t.Error("a probe with no command")
	}
	p, err := commandProbe([]string{"sh", "-c", "echo mem - MemTotal 1000; echo mem - MemAvailable 250"})(context.Background())
	if err != nil || p.VM.AvailablePct != 25 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := commandProbe([]string{"sh", "-c", "echo no vm here >&2; exit 3"})(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "no vm here") {
		t.Fatalf("failing probe: %v", err)
	}
}

// TestProbeScript runs hack/density-probe.sh against a fake /proc and cgroup tree and parses what it prints, so the
// script and the parser are checked against each other without a VM.
func TestProbeScript(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	root := t.TempDir()
	write := func(path, s string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	smaps := func(rss, pss int) string {
		return fmt.Sprintf("aaaab0000000-ffffc0000000 ---p 00000000 00:00 0      [rollup]\nRss:    %d kB\nPss:    %d kB\n"+
			"Pss_Dirty:  7 kB\nPss_Anon:   %d kB\nPss_File:   %d kB\nPss_Shmem:  0 kB\nShared_Clean: 9 kB\n", rss, pss, pss/2, pss/2)
	}
	write("run/deskbox-deskboxd.pid", "42\n")
	write("proc/42/cmdline", "/var/lib/deskbox/bin/deskboxd\x00--runtime\x00runc\x00--cpus\x001.5\x00")
	write("proc/meminfo", "MemTotal:        6069460 kB\nMemFree:         3960000 kB\nMemAvailable:    5511000 kB\n"+
		"Buffers:           10000 kB\nCached:          1700000 kB\nShmem:              1000 kB\nHugePages_Total:       0\n")
	cg := "sys/fs/cgroup/deskbox/"
	write(cg+"dbx-a/memory.current", "212602880\n")
	write(cg+"dbx-a/memory.peak", "300003328\n")
	write(cg+"dbx-a/cpu.max", "150000 100000\n")
	write(cg+"dbx-a/memory.stat", "anon 150000000\nfile 50000000\nkernel 9000000\nshmem 40000000\nfile_mapped 1000\n")
	write(cg+"dbx-a/cpu.stat", "usage_usec 2500000\nuser_usec 2000000\nsystem_usec 500000\nnr_periods 40\n"+
		"nr_throttled 12\nthrottled_usec 380000\nnr_bursts 0\nburst_usec 0\n")
	write(cg+"dbx-a/cgroup.procs", "100\n101\n")
	write(cg+"dbx-a/sub/cgroup.procs", "102\n103\n") // a nested cgroup; 103 has exited
	write("proc/100/smaps_rollup", smaps(1000, 600))
	write("proc/101/smaps_rollup", smaps(2000, 800))
	write("proc/102/smaps_rollup", smaps(3000, 1000))
	// 101 is on 100's address space, as a gVisor stub thread is, so only 100's numbers count for it; 102 has its own.
	write("proc/100/mm", "space-1\n")
	write("proc/101/mm", "space-1\n")
	write("proc/102/mm", "space-2\n")
	write(cg+"dbx-b/memory.current", "4096\n")
	write(cg+"dbx-b/cpu.max", "max 100000\n")
	write(cg+"dbx-b/memory.stat", "anon 4096\n")
	write(cg+"dbx-b/cgroup.procs", "")
	write(cg+"t/memory.current", "999\n") // not a sandbox's
	cmd := exec.Command("bash", "../../hack/density-probe.sh")
	cmd.Env = append(os.Environ(), "DESKBOX_PROBE_ROOT="+root)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, stderr.String())
	}
	p, err := parseProbe(out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	vm := vmMem{Total: 6069460 << 10, Free: 3960000 << 10, Available: 5511000 << 10, Cached: 1700000 << 10, Shmem: 1000 << 10,
		AvailablePct: 100 * 5511000.0 / 6069460}
	if p.Deskboxd != "/var/lib/deskbox/bin/deskboxd --runtime runc --cpus 1.5" || p.VM != vm || len(p.Sandboxes) != 2 {
		t.Fatalf("%+v\n%s", p, out)
	}
	a := sandboxMem{Sandbox: "dbx-a", MemoryCurrent: 212602880, MemoryPeak: 300003328, Anon: 150000000, File: 50000000,
		Shmem: 40000000, CPUMax: "150000 100000", CPUUsageUsec: 2500000, NrThrottled: 12, ThrottledUsec: 380000,
		Procs: 3, AddressSpaces: 2, Rss: 4000 << 10, Pss: 1600 << 10, PssAnon: 800 << 10, PssFile: 800 << 10}
	b := sandboxMem{Sandbox: "dbx-b", MemoryCurrent: 4096, Anon: 4096, CPUMax: "max 100000"}
	if *p.Sandboxes["dbx-a"] != a || *p.Sandboxes["dbx-b"] != b {
		t.Errorf("sandboxes\n got %+v\n     %+v\nwant %+v\n     %+v\n%s", *p.Sandboxes["dbx-a"], *p.Sandboxes["dbx-b"], a, b, out)
	}
}

// Command deskbox drives a deskboxd from outside the VM. "demo" is the scripted computer-use driver (no model): it
// opens a page, clicks, types, takes screenshots, hits the egress policy and resets. "verify" runs the isolation
// checks (deskboxd needs --allow-exec). "bench" times session start and reset. "density" starts sessions one at a
// time and measures memory and load time at each step, through a probe command given after "--" that reads the VM's
// side (hack/density.sh passes hack/density-probe.sh). Each writes its evidence to --out.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"deskbox/internal/client"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: deskbox demo|verify|bench [flags], or deskbox density [flags] -- probe command...")
		os.Exit(2)
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	api := fs.String("api", "http://127.0.0.1:18170", "deskboxd API")
	out := fs.String("out", "results", "evidence directory")
	n := fs.Int("n", 10, "bench: runs per measurement")
	direct := fs.String("direct", "", "verify: an IP:port on the VM the sandbox must not reach directly")
	label := fs.String("label", "", "bench, density: label for this configuration, in the output file's name")
	sessions := fs.Int("sessions", maxDensity, fmt.Sprintf("density: most sessions to start (at most %d)", maxDensity))
	floor := fs.Float64("floor", 20, "density: stop before the VM's available memory falls under this percent")
	settle := fs.Duration("settle", 3*time.Second, "density: wait after each page paints, before measuring")
	fs.Parse(os.Args[2:])
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	c := client.New(*api)
	ctx := context.Background()
	var err error
	switch os.Args[1] {
	case "demo":
		err = demo(ctx, c, *out)
	case "verify":
		err = verify(ctx, c, *out, *direct)
	case "bench":
		err = bench(ctx, c, *out, *n, *label)
	case "density":
		err = density(ctx, c, *out, densityOpts{Sessions: *sessions, Floor: *floor, Settle: *settle,
			Load: 60 * time.Second, Label: *label, Probe: commandProbe(fs.Args())})
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatal(err)
	}
}

// report collects named checks and writes them as JSON.
type report struct {
	Started time.Time `json:"started"`
	Checks  []check   `json:"checks"`
	Pass    bool      `json:"pass"`
}

type check struct {
	Name   string `json:"name"`
	Pass   bool   `json:"pass"`
	Detail any    `json:"detail,omitempty"`
}

func (r *report) add(name string, pass bool, detail any) {
	r.Checks = append(r.Checks, check{name, pass, detail})
	mark := "PASS"
	if !pass {
		mark = "FAIL"
	}
	log.Printf("%s %s %v", mark, name, detail)
}

func (r *report) write(path string) error {
	r.Pass = true
	for _, c := range r.Checks {
		r.Pass = r.Pass && c.Pass
	}
	b, _ := json.MarshalIndent(r, "", "  ")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if !r.Pass {
		return fmt.Errorf("checks failed; see %s", path)
	}
	return nil
}

func save(dir, name string, img []byte) error {
	return os.WriteFile(filepath.Join(dir, name), img, 0o644)
}

// poll calls f every 50ms until it returns true or timeout passes.
func poll(timeout time.Duration, f func() bool) bool {
	end := time.Now().Add(timeout)
	for time.Now().Before(end) {
		if f() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return f()
}

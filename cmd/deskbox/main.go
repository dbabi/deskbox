// Command deskbox drives a deskboxd from outside the VM. "demo" is the scripted computer-use driver (no model): it
// opens a page, clicks, types, takes screenshots, hits the egress policy and resets; with --record it also keeps the
// session as an animated GIF and an action trace. "verify" runs the isolation checks (deskboxd needs --allow-exec).
// "bench" times session start and reset. Each writes its evidence to --out.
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
	"deskbox/internal/record"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: deskbox demo|verify|bench [flags]")
		os.Exit(2)
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	api := fs.String("api", "http://127.0.0.1:18170", "deskboxd API")
	out := fs.String("out", "results", "evidence directory")
	n := fs.Int("n", 10, "bench: runs per measurement")
	direct := fs.String("direct", "", "verify: an IP:port on the VM the sandbox must not reach directly")
	label := fs.String("label", "", "bench: label for this configuration")
	rec := fs.Bool("record", false, "demo: also write recording.gif and trace.jsonl to --out")
	fps := fs.Int("fps", record.DefaultFPS, fmt.Sprintf("demo --record: screenshots per second, at most %d", record.MaxFPS))
	fs.Parse(os.Args[2:])
	if err := os.MkdirAll(*out, 0o755); err != nil {
		log.Fatal(err)
	}
	c := client.New(*api)
	ctx := context.Background()
	var err error
	switch os.Args[1] {
	case "demo":
		rate := 0 // no recording
		if *rec {
			rate = max(*fps, 1)
		}
		err = demo(ctx, c, *out, rate)
	case "verify":
		err = verify(ctx, c, *out, *direct)
	case "bench":
		err = bench(ctx, c, *out, *n, *label)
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

// patience scales poll's timeouts. A test lowers it: a fake guest has no browser, so most polls can only time out.
var patience = 1.0

// poll calls f every 50ms until it returns true or timeout (times patience) passes.
func poll(timeout time.Duration, f func() bool) bool {
	end := time.Now().Add(time.Duration(float64(timeout) * patience))
	for time.Now().Before(end) {
		if f() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return f()
}

// Command deskboxd runs deskbox sessions: it serves the API on loopback, keeps a warm pool of sandboxes, and runs the
// stand-in upstream the sandboxes' browsers can reach. It runs as root inside the deskbox VM.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"deskbox/internal/api"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

// Stand-in hosts the sandboxes can be allowed to reach; both resolve to the stand-in on the VM's loopback.
var standinHosts = []string{"app.deskbox.test", "other.deskbox.test"}

func main() {
	listen := flag.String("listen", "127.0.0.1:18170", "API address (loopback only)")
	standinAddr := flag.String("standin", "127.0.0.1:18171", "stand-in upstream address (loopback only)")
	rt := flag.String("runtime", "runc", "OCI runtime: runc, crun or runsc")
	rootfs := flag.String("rootfs", "/var/lib/deskbox/images/base", "shared read-only rootfs")
	guest := flag.String("guest", "/var/lib/deskbox/bin/deskbox-guest", "deskbox-guest binary")
	state := flag.String("state", "/run/deskbox", "state directory")
	pool := flag.Int("pool", 1, "warm sandboxes to keep ready")
	refillDelay := flag.Duration("refill-delay", 0,
		"wait this long after a claim before refilling the pool (default 2s with runsc, 0 with runc and crun)")
	maxS := flag.Int("max", 4, "most live sessions")
	memMiB := flag.Int64("memory", 1024, "memory limit per sandbox, MiB")
	pids := flag.Int64("pids", 1024, "process limit per sandbox")
	width := flag.Int("width", 1280, "screen width")
	height := flag.Int("height", 800, "screen height")
	allowExec := flag.Bool("allow-exec", false, "enable POST /exec (isolation tests only)")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	for _, a := range []string{*listen, *standinAddr} {
		if err := loopback(a); err != nil {
			log.Fatal(err)
		}
	}
	runtimeRoot := filepath.Join(*state, *rt)
	o := session.OCI{Bin: *rt, Root: runtimeRoot}
	switch *rt {
	case "runc", "crun":
		o.ExecFlags = []string{"--no-new-privs"}
	case "runsc":
		// gVisor: its own netstack with loopback only, and leave to the host the Unix sockets we bind-mount in.
		o.Flags = []string{"--network=none", "--host-uds=open", "--platform=systrap", "--oci-seccomp"}
	default:
		log.Fatalf("unknown runtime %q", *rt)
	}
	given := false
	flag.Visit(func(f *flag.Flag) { given = given || f.Name == "refill-delay" })
	if !given {
		*refillDelay = defaultRefillDelay(*rt)
	}
	if _, err := exec.LookPath(*rt); err != nil {
		log.Fatal(err)
	}
	sandboxes := filepath.Join(*state, "s")
	const cgroupRoot = "/sys/fs/cgroup/deskbox"
	cleanup(o, sandboxes, cgroupRoot)

	static := map[string]string{}
	for _, h := range standinHosts {
		static[h] = *standinAddr
	}
	m, err := session.New(session.Config{
		Runtime: o, Rootfs: *rootfs, GuestBin: *guest, StateDir: sandboxes, Width: *width, Height: *height,
		PoolSize: *pool, MaxSessions: *maxS, MemoryBytes: *memMiB << 20, Pids: *pids, Static: static,
		AllowExec: *allowExec, Logf: log.Printf, CgroupRoot: cgroupRoot, RefillDelay: *refillDelay,
	})
	if err != nil {
		log.Fatal(err)
	}
	si := standin.New(m.Whose)
	srv := &http.Server{Addr: *listen, Handler: (&api.Server{M: m, S: si}).Handler(), ReadHeaderTimeout: 10 * time.Second}
	sis := &http.Server{Addr: *standinAddr, Handler: si, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 2)
	go func() { errc <- sis.ListenAndServe() }()
	go func() { errc <- srv.ListenAndServe() }()
	log.Printf("deskboxd: api %s, stand-in %s, runtime %s, pool %d, refill delay %v", *listen, *standinAddr, *rt, *pool,
		*refillDelay)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case s := <-sig:
		log.Printf("deskboxd: %v, shutting down", s)
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Printf("deskboxd: %v", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(ctx)
	sis.Shutdown(ctx)
	m.Close()
}

// defaultRefillDelay is how long the pool waits after a claim on runtime rt. A chromium booting under gVisor's systrap
// slowed the page a new session was loading (warm reset p95 7.3 s, results/runsc/bench-pool1.json). runc and crun
// showed no such contention (p95 347 and 264 ms), so there a refill starts at once, at the pool's low CPU weight.
func defaultRefillDelay(rt string) time.Duration {
	if rt == "runsc" {
		return 2 * time.Second
	}
	return 0
}

// loopback refuses any listen address that is not a loopback IP.
func loopback(addr string) error {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	ip, err := netip.ParseAddr(h)
	if err != nil || !ip.IsLoopback() {
		return fmt.Errorf("%s: deskboxd listens on loopback IPs only", addr)
	}
	return nil
}

// cleanup removes sandboxes a previous deskboxd left behind. The runtime root is deskboxd's own, so everything in it
// is ours.
func cleanup(o session.OCI, dir, cgroups string) {
	out, _ := exec.Command(o.Bin, append(append([]string{"--root", o.Root}, o.Flags...), "list", "-q")...).Output()
	for _, id := range strings.Fields(string(out)) {
		if strings.HasPrefix(id, "dbx-") {
			if err := o.Kill(id); err != nil {
				log.Printf("cleanup %s: %v", id, err)
			}
		}
	}
	os.RemoveAll(dir)
	// Empty cgroups of sandboxes that are gone. rmdir fails on one that still has processes, which is what we want.
	old, _ := filepath.Glob(filepath.Join(cgroups, "dbx-*"))
	for _, d := range old {
		if err := os.Remove(d); err != nil {
			log.Printf("cleanup %s: %v", d, err)
		}
	}
}

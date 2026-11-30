// Command deskboxd runs deskbox sessions: it serves the API on loopback (and with --socket on a Unix socket, to the
// callers it allows), keeps a warm pool of sandboxes, and runs the stand-in upstream the sandboxes' browsers can
// reach. It runs as root inside the deskbox VM.
package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"deskbox/internal/api"
	"deskbox/internal/egress"
	"deskbox/internal/firecracker"
	"deskbox/internal/session"
	"deskbox/internal/standin"
)

// Stand-in hosts the sandboxes can be allowed to reach; both resolve to the stand-in on the VM's loopback.
var standinHosts = []string{"app.deskbox.test", "other.deskbox.test"}

func main() {
	listen := flag.String("listen", "127.0.0.1:18170", "API address: loopback only, no authentication; empty for none")
	socket := flag.String("socket", "", "also serve the API on this Unix socket, to --allow-uid and --allow-gid only")
	var allowUID, allowGID ids
	flag.Var(&allowUID, "allow-uid", "numeric uid that may use --socket (repeatable); root too must be listed, and "+
		"any other uid opens the socket only as a member of --allow-gid")
	flag.Var(&allowGID, "allow-gid", "numeric gid whose members may use --socket; the socket belongs to this group")
	standinAddr := flag.String("standin", "127.0.0.1:18171", "stand-in upstream address (loopback only)")
	standinTLSAddr := flag.String("standin-tls", "127.0.0.1:18172", "stand-in HTTPS address (loopback only)")
	rt := flag.String("runtime", "runc", "sandbox runtime: runc, crun or runsc (containers), or firecracker (microVMs)")
	rootfs := flag.String("rootfs", "/var/lib/deskbox/images/base", "shared read-only rootfs")
	fcBin := flag.String("firecracker", "/usr/local/bin/firecracker", "firecracker: the VMM")
	kernel := flag.String("kernel", "/var/lib/deskbox/images/vmlinux", "firecracker: the guest kernel")
	image := flag.String("image", "/var/lib/deskbox/images/base.ext4",
		"firecracker: the rootfs as a read-only ext4 image (image/build-ext4.sh)")
	vcpus := flag.Int("vcpus", 2, "firecracker: vCPUs per microVM, 1 or 2")
	snapshot := flag.Bool("snapshot", false, "firecracker: boot one microVM, snapshot it once its guest says hello, and "+
		"restore every sandbox from the snapshot")
	guest := flag.String("guest", "/var/lib/deskbox/bin/deskbox-guest", "deskbox-guest binary")
	state := flag.String("state", "/run/deskbox", "state directory")
	pool := flag.Int("pool", 1, "warm sandboxes to keep ready")
	refillDelay := flag.Duration("refill-delay", 0,
		"wait this long after a claim before refilling the pool (default 2s with runsc, 0 with runc and crun)")
	maxS := flag.Int("max", 4, "most live sessions (default 3 with firecracker)")
	memMiB := flag.Int64("memory", 1024, "memory limit per sandbox, MiB")
	pids := flag.Int64("pids", 1024, "process limit per sandbox")
	cpus := flag.Float64("cpus", 0, "CPU cap per sandbox, in CPUs (1.5 is one and a half); 0 is no cap")
	// Sized for a browser: chromium opens at most 32 ordinary connections to a proxy, and 1 GiB is hundreds of pages.
	egressConns := flag.Int("egress-conns", 64, "requests and tunnels in flight per sandbox's egress proxy (0: no cap)")
	egressBytes := flag.Int64("egress-bytes", 1<<30, "bytes per session's egress, both ways, across resets (0: no cap)")
	width := flag.Int("width", 1280, "screen width")
	height := flag.Int("height", 800, "screen height")
	allowExec := flag.Bool("allow-exec", false, "enable POST /exec (isolation tests only)")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	if err := checkAPI(*listen, *socket, allowUID, allowGID); err != nil {
		log.Fatal(err)
	}
	for _, a := range []string{*standinAddr, *standinTLSAddr} {
		if err := loopback(a); err != nil {
			log.Fatal(err)
		}
	}
	if err := cpuCap(*cpus, runtime.NumCPU()); err != nil {
		log.Fatal(err)
	}
	snapDir, err := snapshotDir(*rt, *snapshot)
	if err != nil {
		log.Fatal(err)
	}
	given := map[string]bool{}
	flag.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if !given["refill-delay"] {
		*refillDelay = defaultRefillDelay(*rt)
	}
	if !given["max"] && *rt == "firecracker" {
		*maxS = 3
	}
	// Before the runtime first runs: runc and crun make their root's missing parents 0700, which would keep the
	// --allow-gid group from a socket in the state dir, and a VMM from its sandbox's dir. 0711 whatever the umask.
	if err := os.MkdirAll(*state, 0o711); err != nil {
		log.Fatal(err)
	}
	if err := os.Chmod(*state, 0o711); err != nil {
		log.Fatal(err)
	}
	sandboxes := filepath.Join(*state, "s")
	const cgroupRoot = "/sys/fs/cgroup/deskbox"
	var r session.Runtime
	var leftovers []string
	switch *rt {
	case "runc", "crun", "runsc":
		o := session.OCI{Bin: *rt, Root: filepath.Join(*state, *rt)}
		if *rt == "runsc" {
			// gVisor: its own netstack with loopback only, and leave to the host the Unix sockets we bind-mount in.
			o.Flags = []string{"--network=none", "--host-uds=open", "--platform=systrap", "--oci-seccomp"}
		} else {
			o.ExecFlags = []string{"--no-new-privs"}
		}
		if _, err := exec.LookPath(*rt); err != nil {
			log.Fatal(err)
		}
		r, leftovers = o, ociSandboxes(o)
	case "firecracker":
		total, err := memTotalMiB()
		if err != nil {
			log.Fatal(err)
		}
		if err := vmBudget(*maxS, *pool, *memMiB, total); err != nil {
			log.Fatal(err)
		}
		fc, err := firecracker.New(firecracker.Config{Bin: *fcBin, Kernel: *kernel, Image: *image, Guest: *guest,
			Dir: filepath.Join(*state, "firecracker"), VCPUs: *vcpus, Cgroups: cgroupRoot, AllowExec: *allowExec,
			SnapshotDir: snapDir, Logf: log.Printf})
		if err != nil {
			log.Fatal(err)
		}
		// A microVM is its VMM process, in its sandbox's cgroup: one a previous deskboxd left is in a dbx-* cgroup.
		old, _ := filepath.Glob(filepath.Join(cgroupRoot, "dbx-*"))
		for _, d := range old {
			leftovers = append(leftovers, filepath.Base(d))
		}
		r = fc
	default:
		log.Fatalf("unknown runtime %q", *rt)
	}
	cleanup(r, leftovers, sandboxes, cgroupRoot)
	// After cleanup, which empties the sandboxes dir, and before any sandbox boots, so a socket deskboxd can't make
	// stops it with nothing to undo.
	var sockL net.Listener
	if *socket != "" {
		gid := -1
		if len(allowGID) == 1 {
			gid = int(allowGID[0])
		}
		var err error
		if sockL, err = listenSocket(*socket, gid); err != nil {
			log.Fatal(err)
		}
	}

	// The stand-in's HTTPS certificates come from a CA of its own, made per run; the proxies trust it for the stand-in
	// names only, and nothing else does.
	standinCA, err := egress.NewCA("deskbox stand-in")
	if err != nil {
		log.Fatal(err)
	}
	m, err := session.New(session.Config{
		Runtime: r, Rootfs: *rootfs, GuestBin: *guest, StateDir: sandboxes, Width: *width, Height: *height,
		PoolSize: *pool, MaxSessions: *maxS, MemoryBytes: *memMiB << 20, Pids: *pids, CPUs: *cpus,
		Static: standinMap(*standinAddr, *standinTLSAddr), StaticRoots: roots(standinCA.Cert),
		AllowExec: *allowExec, Logf: log.Printf, CgroupRoot: cgroupRoot, EgressConns: *egressConns, EgressBytes: *egressBytes,
		RefillDelay: *refillDelay, Snapshot: *snapshot,
	})
	if err != nil {
		log.Fatal(err)
	}
	si := standin.New(m.Whose)
	h := (&api.Server{M: m, S: si}).Handler()
	sis := &http.Server{Addr: *standinAddr, Handler: si, ReadHeaderTimeout: 10 * time.Second}
	sts := &http.Server{Addr: *standinTLSAddr, Handler: si, ReadHeaderTimeout: 10 * time.Second,
		TLSConfig: standinTLS(standinCA, standinHosts)}
	errc := make(chan error, 4)
	go func() { errc <- sis.ListenAndServe() }()
	go func() { errc <- sts.ListenAndServeTLS("", "") }()
	var apis []string
	var srvs []*http.Server
	if *listen != "" {
		srv := &http.Server{Addr: *listen, Handler: h, ReadHeaderTimeout: 10 * time.Second}
		srvs = append(srvs, srv)
		go func() { errc <- srv.ListenAndServe() }()
		apis = append(apis, *listen+" (no auth)")
	}
	if sockL != nil {
		us := api.PeerServer(h, api.Allow{UIDs: allowUID, GIDs: allowGID}, log.Printf)
		srvs = append(srvs, us)
		go func() { errc <- us.Serve(sockL) }()
		apis = append(apis, fmt.Sprintf("unix:%s (uids %v, gid %v)", *socket, allowUID, allowGID))
	}
	log.Printf("deskboxd: api %s, stand-in %s and %s (https), runtime %s, pool %d, refill delay %v, cpus %g, snapshot %v",
		strings.Join(apis, " and "), *standinAddr, *standinTLSAddr, *rt, *pool, *refillDelay, *cpus, *snapshot)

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
	for _, s := range srvs {
		s.Shutdown(ctx) // closing the socket's listener removes the socket file
	}
	sis.Shutdown(ctx)
	sts.Shutdown(ctx)
	m.Close()
	if fc, ok := r.(*firecracker.Runtime); ok {
		fc.Close() // this run's snapshots: each memory file is a microVM's whole memory, on disk
	}
}

// The snapshot's files go on the VM's disk, beside the images, not in the state dir's tmpfs: the memory file is page
// cache there, which every clone maps and the kernel can reclaim.
const fcSnapshotDir = "/var/lib/deskbox/snapshot"

// snapshotDir is where runtime rt keeps its snapshot with --snapshot, or "" without; only Firecracker takes snapshots.
func snapshotDir(rt string, snapshot bool) (string, error) {
	switch {
	case !snapshot:
		return "", nil
	case rt != "firecracker":
		return "", fmt.Errorf("--snapshot is for --runtime firecracker, not %s", rt)
	}
	return fcSnapshotDir, nil
}

// standinMap sends every stand-in name to the plain stand-in, and its port 443 to the HTTPS one.
func standinMap(plain, https string) map[string]string {
	m := map[string]string{}
	for _, h := range standinHosts {
		m[h] = plain
		m[h+":443"] = https
	}
	return m
}

func roots(certs ...*x509.Certificate) *x509.CertPool {
	p := x509.NewCertPool()
	for _, c := range certs {
		p.AddCert(c)
	}
	return p
}

// standinTLS is the stand-in's HTTPS config: a certificate from ca for each stand-in name, and none for any other
// name, so a sandbox talking to it through a tunnel can't have deskboxd mint certificates for names it picks.
func standinTLS(ca *egress.CA, hosts []string) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := strings.TrimSuffix(strings.ToLower(h.ServerName), ".")
			if !slices.Contains(hosts, name) {
				return nil, fmt.Errorf("stand-in: no certificate for %q", h.ServerName)
			}
			return ca.Leaf(name)
		},
	}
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

// vmBudget refuses a firecracker setup whose microVMs, every session and the pool each at its full memory plus its
// VMM's, would not fit in this machine's memory with 1 GiB left for deskboxd, the page cache and the system. A
// microVM keeps the guest memory it has touched, and a guest's page cache fills it over time. It also refuses what
// would make the sum wrong, or every boot fail: --max 0, which the session manager takes as 8, a negative pool, and a
// microVM size the runtime refuses.
func vmBudget(sessions, pool int, memMiB, totalMiB int64) error {
	switch {
	case sessions < 1:
		return fmt.Errorf("--max %d: a microVM setup needs at least one session, counted in its memory", sessions)
	case pool < 0:
		return fmt.Errorf("--pool %d: a pool can't be negative", pool)
	case memMiB < firecracker.MinMemoryMiB || memMiB > firecracker.MaxMemoryMiB:
		return fmt.Errorf("--memory %d: a microVM gets %d to %d MiB", memMiB, firecracker.MinMemoryMiB,
			firecracker.MaxMemoryMiB)
	}
	need := int64(sessions+pool) * (memMiB + firecracker.VMMOverheadMiB)
	if need > totalMiB-1024 {
		return fmt.Errorf("%d sessions and a pool of %d at %d MiB each need %d MiB of this machine's %d: lower --max, "+
			"--pool or --memory", sessions, pool, memMiB, need, totalMiB)
	}
	return nil
}

// memTotalMiB is the machine's memory, from /proc/meminfo.
func memTotalMiB() (int64, error) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) == 3 && f[0] == "MemTotal:" && f[2] == "kB" {
			kb, err := strconv.ParseInt(f[1], 10, 64)
			return kb >> 10, err
		}
	}
	return 0, errors.New("/proc/meminfo: no MemTotal")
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

// cpuCap refuses a cap above the machine's CPU count: it could never throttle anything, so it is a mistake, not a
// setting. session.New checks the rest of the range.
func cpuCap(cpus float64, ncpu int) error {
	if cpus > float64(ncpu) {
		return fmt.Errorf("--cpus %g: this machine has %d CPUs", cpus, ncpu)
	}
	return nil
}

// checkAPI checks where the API is served: TCP on loopback with no authentication (the default), a Unix socket for
// the callers the kernel names as allowed, or both.
func checkAPI(listen, socket string, uids, gids ids) error {
	switch {
	case listen == "" && socket == "":
		return errors.New("no API: set --listen, --socket or both")
	case socket == "" && len(uids)+len(gids) > 0:
		return errors.New("--allow-uid and --allow-gid need --socket: the TCP API has no authentication")
	case socket != "" && len(uids)+len(gids) == 0:
		return errors.New("--socket needs --allow-uid or --allow-gid: it allows no caller by default")
	case len(gids) > 1:
		return errors.New("--allow-gid takes one group, the socket's own")
	case len(gids) == 0 && slices.ContainsFunc(uids, func(u uint32) bool { return u != 0 }):
		return errors.New("an --allow-uid other than 0 needs --allow-gid: only root and the socket's group can open it")
	}
	if listen != "" {
		if err := loopback(listen); err != nil {
			return err
		}
	}
	if socket != "" && !api.PeerCreds {
		return errors.New("--socket needs Linux, which names each caller (SO_PEERCRED)")
	}
	return nil
}

// ids is a repeatable numeric uid or gid flag.
type ids []uint32

func (s *ids) String() string {
	out := make([]string, len(*s))
	for i, v := range *s {
		out[i] = strconv.FormatUint(uint64(v), 10)
	}
	return strings.Join(out, ",")
}

func (s *ids) Set(v string) error {
	n, err := strconv.ParseUint(v, 10, 32)
	if err != nil {
		return errors.New("want a number")
	}
	// The kernel names a caller from a user namespace it can't map into deskboxd's by the overflow id 65534, so
	// allowing 65534 would allow every one of them. 2^32-1 is (uid_t)-1, which is no id at all.
	if n == 65534 || n == 1<<32-1 {
		return fmt.Errorf("%d is not one caller's id", n)
	}
	*s = append(*s, uint32(n))
	return nil
}

// listenSocket makes the API's Unix socket, mode 0660 with group gid (-1 keeps deskboxd's), in place of one a
// previous deskboxd left behind, after checkPath has checked the dirs on the way to it.
func listenSocket(path string, gid int) (net.Listener, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0o711); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if err := checkPath(dir, gid); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			return nil, fmt.Errorf("%s: another process is serving it", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	// Made 0660 by bind itself, so it is never wider and root chmods no path. The umask is the whole process's:
	// deskboxd calls this before it starts any goroutine that makes files.
	old := syscall.Umask(0o117)
	l, err := net.Listen("unix", path)
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	if gid >= 0 {
		if err := os.Lchown(path, -1, gid); err != nil {
			l.Close()
			return nil, err
		}
	}
	return l, nil
}

// checkPath checks every dir from dir up to /. Each must be a real dir, not a symlink, that only root or deskboxd's
// user can change: anyone else could swap in a dir or symlink of their own between this check and bind, then take
// the socket's place or point root's chown elsewhere. With a group (gid >= 0), each must also let the group's members
// through, or they can't reach the socket.
func checkPath(dir string, gid int) error {
	for d := dir; ; d = filepath.Dir(d) {
		fi, err := os.Lstat(d)
		if err != nil {
			return err
		}
		o, ok := fi.Sys().(*syscall.Stat_t)
		perm := fi.Mode().Perm()
		switch {
		case !ok || !fi.IsDir():
			return fmt.Errorf("%s: not a dir; the socket's path can't go through a symlink", d)
		case o.Uid != 0 && int(o.Uid) != os.Geteuid():
			return fmt.Errorf("%s: belongs to uid %d; the socket's path must belong to root or deskboxd's user", d,
				o.Uid)
		// Above the socket's own dir a sticky one like /tmp will do: others can add entries to it but not move ours.
		case perm&0o022 != 0 && (d == dir || fi.Mode()&os.ModeSticky == 0):
			return fmt.Errorf("%s: others can write it; only its owner may write a dir on the socket's path", d)
		case gid >= 0 && perm&0o001 == 0 && (int(o.Gid) != gid || perm&0o010 == 0):
			return fmt.Errorf("%s: mode %o keeps group %d out; the group must pass every dir on the socket's path", d,
				perm, gid)
		}
		if d == filepath.Dir(d) {
			return nil
		}
	}
}

// ociSandboxes are the sandboxes in an OCI runtime's state. The runtime root is deskboxd's own, so everything in it
// is ours.
func ociSandboxes(o session.OCI) []string {
	out, _ := exec.Command(o.Bin, append(append([]string{"--root", o.Root}, o.Flags...), "list", "-q")...).Output()
	return strings.Fields(string(out))
}

// cleanup removes sandboxes a previous deskboxd left behind: the runtime's, their dirs, and their empty cgroups.
func cleanup(r session.Runtime, leftovers []string, dir, cgroups string) {
	for _, id := range leftovers {
		if strings.HasPrefix(id, "dbx-") {
			if err := r.Kill(id); err != nil {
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

// Command deskboxd runs deskbox sessions: it serves the API on loopback (and with --socket on a Unix socket, to the
// callers it allows), keeps a warm pool of sandboxes, and runs the stand-in upstream the sandboxes' browsers can
// reach. It runs as root inside the deskbox VM.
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
	"strconv"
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
	listen := flag.String("listen", "127.0.0.1:18170", "API address: loopback only, no authentication; empty for none")
	socket := flag.String("socket", "", "also serve the API on this Unix socket, to --allow-uid and --allow-gid only")
	var allowUID, allowGID ids
	flag.Var(&allowUID, "allow-uid", "numeric uid that may use --socket (repeatable); root too must be listed")
	flag.Var(&allowGID, "allow-gid", "numeric gid whose members may use --socket; the socket belongs to this group")
	standinAddr := flag.String("standin", "127.0.0.1:18171", "stand-in upstream address (loopback only)")
	rt := flag.String("runtime", "runc", "OCI runtime: runc, crun or runsc")
	rootfs := flag.String("rootfs", "/var/lib/deskbox/images/base", "shared read-only rootfs")
	guest := flag.String("guest", "/var/lib/deskbox/bin/deskbox-guest", "deskbox-guest binary")
	state := flag.String("state", "/run/deskbox", "state directory")
	pool := flag.Int("pool", 1, "warm sandboxes to keep ready")
	maxS := flag.Int("max", 4, "most live sessions")
	memMiB := flag.Int64("memory", 1024, "memory limit per sandbox, MiB")
	pids := flag.Int64("pids", 1024, "process limit per sandbox")
	width := flag.Int("width", 1280, "screen width")
	height := flag.Int("height", 800, "screen height")
	allowExec := flag.Bool("allow-exec", false, "enable POST /exec (isolation tests only)")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)

	if err := checkAPI(*listen, *socket, allowUID, allowGID); err != nil {
		log.Fatal(err)
	}
	if err := loopback(*standinAddr); err != nil {
		log.Fatal(err)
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
	if _, err := exec.LookPath(*rt); err != nil {
		log.Fatal(err)
	}
	sandboxes := filepath.Join(*state, "s")
	const cgroupRoot = "/sys/fs/cgroup/deskbox"
	cleanup(o, sandboxes, cgroupRoot)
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

	static := map[string]string{}
	for _, h := range standinHosts {
		static[h] = *standinAddr
	}
	m, err := session.New(session.Config{
		Runtime: o, Rootfs: *rootfs, GuestBin: *guest, StateDir: sandboxes, Width: *width, Height: *height,
		PoolSize: *pool, MaxSessions: *maxS, MemoryBytes: *memMiB << 20, Pids: *pids, Static: static,
		AllowExec: *allowExec, Logf: log.Printf, CgroupRoot: cgroupRoot,
	})
	if err != nil {
		log.Fatal(err)
	}
	si := standin.New(m.Whose)
	h := (&api.Server{M: m, S: si}).Handler()
	sis := &http.Server{Addr: *standinAddr, Handler: si, ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 3)
	go func() { errc <- sis.ListenAndServe() }()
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
	log.Printf("deskboxd: api %s, stand-in %s, runtime %s, pool %d", strings.Join(apis, " and "), *standinAddr, *rt,
		*pool)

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
	m.Close()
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
// previous deskboxd left behind. Its dir must belong to root or deskboxd's user and be writable by its owner only:
// anyone else who could write there could swap the socket for a symlink between bind and chmod, and root's chmod
// would follow the link.
func listenSocket(path string, gid int) (net.Listener, error) {
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0o711); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	st, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	o, ok := st.Sys().(*syscall.Stat_t)
	if !ok || !st.IsDir() || st.Mode().Perm()&0o022 != 0 || (o.Uid != 0 && int(o.Uid) != os.Geteuid()) {
		return nil, fmt.Errorf("%s: the socket's dir must belong to root or deskboxd's user, and only its owner may "+
			"write it", dir)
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
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// Until the chmod the socket has the umask's mode; a caller who gets in then still meets the peer check.
	err = os.Chmod(path, 0o660)
	if err == nil && gid >= 0 {
		err = os.Lchown(path, -1, gid)
	}
	if err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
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

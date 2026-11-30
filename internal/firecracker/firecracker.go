// Package firecracker runs deskbox sandboxes as Firecracker microVMs. It is a session.Runtime: it takes the same OCI
// bundle runc does and boots a microVM from it with the guest's arguments and the bundle's limits. The VM is the
// boundary, so the bundle's mounts, namespaces, capabilities and seccomp filter are not used: deskbox-guest, as the
// VM's PID 1, mounts the same tmpfs dirs, drops to the session user and filters its own calls (cmd/deskbox-guest).
//
// A microVM has no network device. Its guest reaches deskboxd over vsock, which Firecracker maps onto Unix sockets:
// a guest connection to host port P goes to <uds_path>_P, so deskboxd listens on <sock dir>/v.sock_1024 (ctl) and
// v.sock_1025 (egress), and a host connection to <uds_path> that says "CONNECT P" reaches the guest's port P.
//
// The kernel boots an initrd that holds only deskbox-guest as /init, so the guest is always the one deskboxd was
// installed with; the root filesystem is the shared rootfs as a read-only ext4 image (image/build-ext4.sh). Each
// Firecracker process runs as the sandbox's own unprivileged host uid, in the sandbox's cgroup, in a network namespace
// of its own, with Firecracker's built-in seccomp filters.
//
// With a SnapshotDir the runtime is a session.Snapshotter: Snapshot pauses a booted microVM and saves its state and all
// of its memory to files on disk, and every later Start restores from them instead of booting. Firecracker maps the
// memory file copy-on-write, so clones share every page none of them has written. Restore resets a guest's vsock
// connections: the guest gets the host's clock, a seed and its sandbox's own CA on its restore port, then dials
// deskboxd again.
package firecracker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"deskbox/internal/oci"
	"deskbox/internal/proto"
)

// Limits per microVM: on a VM shared with other workloads, 1 or 2 vCPUs and 128 MiB to 1.5 GiB each.
const (
	MaxVCPUs     = 2
	MinMemoryMiB = 128
	MaxMemoryMiB = 1536
	// VMMOverheadMiB is what a Firecracker process may use besides its guest's memory, in its cgroup: the VMM itself
	// and the host page cache its reads of the root image are charged for, which the kernel reclaims first.
	VMMOverheadMiB = 128
)

// Socket names in a sandbox's sock dir, and file names in a snapshot's dir. The guest's ports are in internal/proto.
const (
	udsName   = "v.sock"
	cfgName   = "vm.json"
	apiName   = "api.sock"
	stateName = "vm.snap"
	memName   = "mem"
)

// How long a snapshot may take (its memory, written to the page cache), and a restore: the load, then the guest's swap
// of its CA, which runs certutil in a guest whose every page is still in the snapshot's file. The session manager
// gives a booting guest as long to say hello.
const (
	snapshotWait = 2 * time.Minute
	restoreWait  = 60 * time.Second
)

// kvmDevice is KVM's device node: each VMM opens it through its group, which also reads the snapshot's files.
var kvmDevice = "/dev/kvm"

// CtlSocket and EgressSocket are where deskboxd listens for a microVM's guest: Firecracker connects the guest's
// connections to host ports proto.CtlPort and proto.EgressPort there.
var (
	CtlSocket    = udsName + "_" + strconv.Itoa(proto.CtlPort)
	EgressSocket = udsName + "_" + strconv.Itoa(proto.EgressPort)
)

// maxCmdline is the arm64 kernel's COMMAND_LINE_SIZE, which Firecracker also enforces.
const maxCmdline = 2048

// Config is how deskboxd runs microVMs.
type Config struct {
	Bin    string // the firecracker binary
	Kernel string // the guest kernel (an uncompressed arm64 Image)
	Image  string // the read-only ext4 root image
	Guest  string // the deskbox-guest binary: the initrd's /init
	Dir    string // where the initrd is written
	VCPUs  int
	// Cgroups is the parent of every sandbox's cgroup: sandbox id's VMM runs in Cgroups/<id>, where the session
	// manager raises a claimed sandbox's CPU weight and removes the cgroup after Kill.
	Cgroups   string
	AllowExec bool // start guests with their exec port open (isolation tests only)
	// SnapshotDir is where Snapshot keeps its snapshots, in a dir of this Runtime's own that Close removes: a deskboxd
	// that is still shutting down when the next one starts removes only its own. New empties SnapshotDir first, since
	// an earlier deskboxd's snapshots may be of a guest that is no longer the installed one. On disk, not tmpfs, so the
	// memory file is page cache that clones share and the kernel can reclaim. Empty: no snapshots, and VMMs that boot
	// in full run without their API.
	SnapshotDir string
	Logf        func(format string, a ...any) // what each snapshot and restore took, if set
}

// Runtime is a session.Runtime that boots microVMs, and restores them from a snapshot once it has one.
type Runtime struct {
	cfg    Config
	initrd string
	snaps  string // this Runtime's dir under SnapshotDir; "" without one

	mu   sync.Mutex
	vms  map[string]*vm
	snap *snapshot // the one Start restores from; nil for none
}

// snapshot is a snapshot's dir and how many restores are loading from it: the files of one a newer snapshot has
// replaced go once none is.
type snapshot struct {
	dir     string
	loading int
}

type vm struct {
	sock string // the sandbox's sock dir: Firecracker's vsock and API sockets and deskboxd's listeners
	uid  uint32 // the VMM's
	stop func() error
	done chan struct{} // closed when the VMM has exited and been reaped
	err  error
}

// New checks cfg and writes the initrd from the guest binary.
func New(cfg Config) (*Runtime, error) {
	if cfg.VCPUs < 1 || cfg.VCPUs > MaxVCPUs {
		return nil, fmt.Errorf("firecracker: %d vCPUs: 1 to %d", cfg.VCPUs, MaxVCPUs)
	}
	for _, p := range []string{cfg.Bin, cfg.Kernel, cfg.Image} {
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("firecracker: %w", err)
		}
	}
	guest, err := os.ReadFile(cfg.Guest)
	if err != nil {
		return nil, fmt.Errorf("firecracker: %w", err)
	}
	// 0755 and 0644: the VMM reads the initrd as the sandbox's unprivileged uid. It holds nothing secret, only the
	// guest binary every sandbox already runs. Each mode is set again after the umask has had its say.
	if err := os.MkdirAll(cfg.Dir, 0o755); err != nil {
		return nil, err
	}
	if err := os.Chmod(cfg.Dir, 0o755); err != nil {
		return nil, err
	}
	r := &Runtime{cfg: cfg, initrd: filepath.Join(cfg.Dir, "initrd.cpio"), vms: map[string]*vm{}}
	tmp := r.initrd + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	err = writeInitrd(f, guest)
	if err == nil {
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, r.initrd)
	}
	if err != nil {
		return nil, fmt.Errorf("firecracker: initrd: %w", err)
	}
	if cfg.SnapshotDir != "" {
		if err := os.RemoveAll(cfg.SnapshotDir); err != nil {
			return nil, err
		}
		// Named for this process: the only other dirs under SnapshotDir are those of deskboxds still running.
		r.snaps = filepath.Join(cfg.SnapshotDir, "run-"+strconv.Itoa(os.Getpid()))
		if err := r.snapshotDirs(); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// snapshotDirs makes SnapshotDir and this Runtime's dir in it, again if a newer deskboxd has emptied it. 0711 whatever
// the umask: each VMM passes through both to its snapshot's dir.
func (r *Runtime) snapshotDirs() error {
	if err := os.MkdirAll(r.snaps, 0o711); err != nil {
		return err
	}
	for _, d := range []string{r.cfg.SnapshotDir, r.snaps} {
		if err := os.Chmod(d, 0o711); err != nil {
			return err
		}
	}
	return nil
}

// Close removes this Runtime's snapshots. Clones still running keep their memory: each VMM has its memory file mapped
// until it exits.
func (r *Runtime) Close() error {
	if r.snaps == "" {
		return nil
	}
	return os.RemoveAll(r.snaps)
}

func (r *Runtime) Name() string { return "firecracker" }

// SocketNames are where deskboxd's ctl and egress listeners go in a sandbox's sock dir (session.SocketNamer).
func (r *Runtime) SocketNames() (ctl, egress string) { return CtlSocket, EgressSocket }

// Start boots sandbox id from bundle and returns once Firecracker has its vsock socket up, so the guest can reach
// deskboxd from its first instruction; the session manager then waits for the guest's hello. Once the runtime has a
// snapshot, Start restores from it instead and returns once the guest has its sandbox's CA. The serial console (the
// guest kernel's and the guest's own output) and Firecracker's warnings go to log. bundle sits beside the sandbox's
// sock dir, which holds the session manager's listeners.
func (r *Runtime) Start(ctx context.Context, id, bundle string, log io.Writer) error {
	return r.start(ctx, id, bundle, log, false)
}

// StartTemplate boots sandbox id in full, as Start does without a snapshot, with its guest ready to be snapshotted
// (session.Snapshotter).
func (r *Runtime) StartTemplate(ctx context.Context, id, bundle string, log io.Writer) error {
	if r.snaps == "" {
		return errors.New("firecracker: snapshots need a snapshot dir")
	}
	return r.start(ctx, id, bundle, log, true)
}

func (r *Runtime) start(ctx context.Context, id, bundle string, log io.Writer, template bool) error {
	sb, err := readBundle(filepath.Join(bundle, "config.json"))
	if err != nil {
		return err
	}
	sock := filepath.Join(filepath.Dir(bundle), "sock")
	var snap *snapshot
	if !template {
		snap = r.hold()
	}
	if snap != nil {
		defer r.loaded(snap)
	}
	args, ca, err := r.vmm(id, sb, sock, snap, template)
	if err != nil {
		return err
	}
	cg := filepath.Join(r.cfg.Cgroups, id)
	if err := setupCgroup(r.cfg.Cgroups, cg, sb); err != nil {
		return fmt.Errorf("firecracker: cgroup: %w", err)
	}
	v := &vm{sock: sock, uid: sb.HostUID + oci.UID, done: make(chan struct{})}
	wait, stop, err := spawn(r.cfg.Bin, args, v.uid, cg, log)
	if err != nil {
		return fmt.Errorf("firecracker: start: %w", err)
	}
	v.stop = stop
	go func() { v.err = wait(); close(v.done) }()
	r.mu.Lock()
	r.vms[id] = v
	r.mu.Unlock()
	if snap != nil {
		return v.restore(ctx, snap.dir, ca, r.cfg.Logf)
	}
	return v.up(ctx, filepath.Join(sock, udsName), 10*time.Second)
}

// hold is the snapshot Start is to restore from, kept from removal until loaded; nil for none.
func (r *Runtime) hold() *snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.snap != nil {
		r.snap.loading++
	}
	return r.snap
}

// loaded ends a restore's hold on snap: if a newer snapshot has replaced it and no other restore is loading from it,
// its files go. A VMM that has loaded it keeps the memory file mapped.
func (r *Runtime) loaded(snap *snapshot) {
	r.mu.Lock()
	snap.loading--
	gone := snap.loading == 0 && r.snap != snap
	r.mu.Unlock()
	if gone {
		os.RemoveAll(snap.dir)
	}
}

// vmm is Firecracker's command line for sandbox sb as id, and the CA a guest restored from snap is to get. To boot in
// full (snap nil), the VMM reads the VM's config, which vmm writes into the sock dir, and the guest is ready to be
// snapshotted if template. To restore there is no config, and the CA is the one in sb's own arguments: the guest's
// are its template's. Only a VMM that takes a snapshot or loads one gets an API socket, in the sock dir, which is the
// VMM's uid's and mode 0700, so only the VMM and root can reach it.
func (r *Runtime) vmm(id string, sb sandbox, sock string, snap *snapshot, template bool) (args []string, ca []byte,
	err error) {
	args = []string{"--id", id, "--level", "Warning"}
	if snap != nil {
		if ca, err = caArg(sb.Args); err != nil {
			return nil, nil, err
		}
		return append(args, "--api-sock", filepath.Join(sock, apiName)), ca, nil
	}
	boot, err := bootArgs(sb, r.cfg.AllowExec, template)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := writeConfig(sock, r.vmConfig(sb, sock, boot))
	if err != nil {
		return nil, nil, err
	}
	if template {
		args = append(args, "--api-sock", filepath.Join(sock, apiName))
	} else {
		args = append(args, "--no-api")
	}
	return append(args, "--config-file", cfg), nil, nil
}

// restore loads the snapshot in dir snap into v's VMM and resumes it, with v's own vsock socket in place of the
// template's. Then, before the guest dials deskboxd, it gives the guest the host's clock and a seed for its kernel's
// random number generator, and swaps the guest's CA, its template's, for ca, the sandbox's. logf, if set, gets how
// long each step took.
func (v *vm) restore(ctx context.Context, snap string, ca []byte, logf func(string, ...any)) error {
	t0 := time.Now()
	api := filepath.Join(v.sock, apiName)
	if err := v.up(ctx, api, 10*time.Second); err != nil {
		return err
	}
	t1 := time.Now()
	ctx, cancel := context.WithTimeout(ctx, restoreWait)
	defer cancel()
	uds := filepath.Join(v.sock, udsName)
	load := loadParams(snap, uds)
	err := call(ctx, api, http.MethodPut, "/snapshot/load", load)
	// The socket's file appears at bind, a moment before Firecracker listens on it. A refused connection never reached
	// Firecracker, so the load can go again.
	for end := time.Now().Add(time.Second); errors.Is(err, syscall.ECONNREFUSED) && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
		err = call(ctx, api, http.MethodPut, "/snapshot/load", load)
	}
	if err != nil {
		return err
	}
	t2 := time.Now()
	c, err := new(net.Dialer).DialContext(ctx, "unix", uds)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if err := restoreOver(c, ca); err != nil {
		return fmt.Errorf("firecracker: restore: %w", err)
	}
	if logf != nil {
		r := func(d time.Duration) time.Duration { return d.Round(time.Millisecond) }
		logf("firecracker: %s restored: API up in %v, snapshot loaded in %v, the guest's clock, seed and CA in %v",
			filepath.Base(filepath.Dir(v.sock)), r(t1.Sub(t0)), r(t2.Sub(t1)), r(time.Since(t2)))
	}
	return nil
}

// loadParams is the body of Firecracker's snapshot load: the state, the memory as a file it maps copy-on-write, the
// VMM's own vsock socket, and run once loaded.
func loadParams(snap, uds string) map[string]any {
	return map[string]any{
		"snapshot_path":  filepath.Join(snap, stateName),
		"mem_backend":    map[string]string{"backend_type": "File", "backend_path": filepath.Join(snap, memName)},
		"vsock_override": map[string]string{"uds_path": uds},
		"resume_vm":      true,
	}
}

// caArg is the sandbox CA's certificate in the guest's arguments. A restored guest's own arguments are its
// template's, so it gets this one over its restore port instead.
func caArg(args []string) ([]byte, error) {
	for _, a := range args {
		if v, ok := strings.CutPrefix(a, "--ca="); ok {
			return base64.StdEncoding.DecodeString(v)
		}
	}
	return nil, errors.New("firecracker: the bundle gives the guest no CA")
}

// Snapshot pauses sandbox id's microVM, which StartTemplate booted, and saves its state and all of its memory to a
// dir of its own in this Runtime's dir under SnapshotDir. From then on Start restores from it, in place of the
// snapshot before, whose files go once no restore is loading from them. The VM stays paused.
func (r *Runtime) Snapshot(ctx context.Context, id string) error {
	if r.snaps == "" {
		return errors.New("firecracker: snapshots need a snapshot dir")
	}
	r.mu.Lock()
	v := r.vms[id]
	r.mu.Unlock()
	if v == nil {
		return fmt.Errorf("firecracker: no microVM %s", id)
	}
	ctx, cancel := context.WithTimeout(ctx, snapshotWait)
	defer cancel()
	cg := filepath.Join(r.cfg.Cgroups, id)
	// A guest says hello once its browser can navigate, while chromium is still starting. Snapshotted then, every
	// clone would finish that start again, and a clone pays a 4 KiB page fault for each page it touches, which under
	// nested virtualization costs tens to hundreds of µs (results/firecracker/snapshot/faults.txt).
	idle := quiesce(ctx, cg, quiesceEvery, quiesceMax)
	t0 := time.Now()
	// The memory file goes to the page cache, charged to the template's cgroup. Under the cgroup's limit it would be
	// written back and dropped as it is written, and the clones would read it from disk.
	if err := os.WriteFile(filepath.Join(cg, "memory.max"), []byte("max"), 0o644); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The VMM writes the files as the template's uid, into a dir only that uid and root can reach.
	if err := r.snapshotDirs(); err != nil {
		return err
	}
	dir := filepath.Join(r.snaps, id)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	api := filepath.Join(v.sock, apiName)
	err := os.Chown(dir, int(v.uid), -1)
	if err == nil {
		err = call(ctx, api, http.MethodPatch, "/vm", map[string]string{"state": "Paused"})
	}
	if err == nil {
		// No fsync: the snapshot lasts only as long as this deskboxd, and the page cache, which is what the clones
		// read, has every page either way.
		err = call(ctx, api, http.MethodPut, "/snapshot/create", map[string]any{"snapshot_type": "Full",
			"snapshot_path": filepath.Join(dir, stateName), "mem_file_path": filepath.Join(dir, memName),
			"sync_snapshot_files": false})
	}
	if err == nil {
		err = publish(dir)
	}
	if err != nil {
		os.RemoveAll(dir)
		return err
	}
	r.mu.Lock()
	old := r.snap
	r.snap = &snapshot{dir: dir}
	gone := old != nil && old.loading == 0 // else the last restore from it removes it
	r.mu.Unlock()
	if gone {
		os.RemoveAll(old.dir)
	}
	if r.cfg.Logf != nil {
		r.cfg.Logf("firecracker: %s idle after %v, paused and saved in %v", id, idle.Round(time.Millisecond),
			time.Since(t0).Round(time.Millisecond))
	}
	return nil
}

// A template is idle once it uses under a twentieth of a CPU for two quiesceEvery in a row. Past quiesceMax it is
// snapshotted anyway: clones of a busy template are slower, not wrong.
const (
	quiesceEvery = 250 * time.Millisecond
	quiesceMax   = 60 * time.Second
)

// quiesce waits until the processes in cgroup dir cg use under a twentieth of a CPU for two intervals of every in a
// row, or max has passed, and says how long it waited. A cgroup it can't read is no reason to wait.
func quiesce(ctx context.Context, cg string, every, max time.Duration) time.Duration {
	t0 := time.Now()
	last, err := cpuUsage(cg)
	calm := 0
	for err == nil && calm < 2 && time.Since(t0) < max {
		select {
		case <-ctx.Done():
			return time.Since(t0)
		case <-time.After(every):
		}
		var now time.Duration
		if now, err = cpuUsage(cg); err != nil {
			break
		}
		if now-last < every/20 {
			calm++
		} else {
			calm = 0
		}
		last = now
	}
	return time.Since(t0)
}

// cpuUsage is the CPU time cgroup dir cg's processes have used, from its cpu.stat.
func cpuUsage(cg string) (time.Duration, error) {
	b, err := os.ReadFile(filepath.Join(cg, "cpu.stat"))
	if err != nil {
		return 0, err
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "usage_usec "); ok {
			us, err := strconv.ParseInt(v, 10, 64)
			return time.Duration(us) * time.Microsecond, err
		}
	}
	return 0, fmt.Errorf("%s/cpu.stat: no usage_usec", cg)
}

// publish gives a snapshot's dir and files from the template's uid to deskboxd's, readable by /dev/kvm's group: every
// VMM reads them as a uid of its own that has that group. No session ever ran in the template, but its memory is the
// state every clone starts from, the random state its processes keep included (#6), so no one else may read it.
func publish(dir string) error {
	kvm, err := os.Stat(kvmDevice)
	if err != nil {
		return err
	}
	gid, err := kvmGroup(kvm)
	if err != nil {
		return err
	}
	for p, mode := range map[string]os.FileMode{filepath.Join(dir, stateName): 0o640, filepath.Join(dir, memName): 0o640,
		dir: 0o750} {
		if err := os.Chown(p, os.Geteuid(), int(gid)); err != nil {
			return err
		}
		if err := os.Chmod(p, mode); err != nil {
			return err
		}
	}
	return nil
}

// call sends one request to a VMM's API socket. Any answer but 204 is an error, with what the VMM said, cut short: the
// VMM runs as the sandbox's uid, so a guest that escaped into it could answer anything.
func call(ctx context.Context, sock, method, path string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", sock)
	}}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, method, "http://localhost"+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return fmt.Errorf("firecracker: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("firecracker: %s %s: %s: %s", method, path, resp.Status, bytes.TrimSpace(msg))
	}
	return nil
}

// writeConfig writes a VM's config into its sock dir, where the VMM can read it: it runs as the sandbox's uid, which
// owns that dir and nothing else of the sandbox's. 0644 whatever the umask: the file is root's.
func writeConfig(sock string, c vmConfig) (string, error) {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return "", err
	}
	p := filepath.Join(sock, cfgName)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		return "", err
	}
	return p, os.Chmod(p, 0o644)
}

// up waits for Firecracker's vsock socket, which it makes after reading its config and before it starts the vCPUs.
// If the VMM exits first, its error is the boot's.
func (v *vm) up(ctx context.Context, uds string, wait time.Duration) error {
	end := time.Now().Add(wait)
	for {
		if _, err := os.Stat(uds); err == nil {
			return nil
		}
		select {
		case <-v.done:
			return fmt.Errorf("firecracker exited before its vsock was up: %v", v.err)
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
		if time.Now().After(end) {
			return fmt.Errorf("firecracker: no vsock socket after %v", wait)
		}
	}
}

// Kill stops sandbox id's VMM, which ends the VM at once, and waits until it has exited. For an id this Runtime did
// not start, such as one a previous deskboxd left, it kills whatever is left in the sandbox's cgroup.
func (r *Runtime) Kill(id string) error {
	r.mu.Lock()
	v := r.vms[id]
	delete(r.vms, id)
	r.mu.Unlock()
	if v == nil {
		return killCgroup(filepath.Join(r.cfg.Cgroups, id), 5*time.Second)
	}
	if err := v.stop(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	<-v.done
	return nil
}

// maxExecOutput caps what deskboxd reads back from a guest's exec: the guest is untrusted.
const maxExecOutput = 4 << 20

// Exec runs argv in sandbox id's guest, as the session user, over the guest's exec port.
func (r *Runtime) Exec(ctx context.Context, id string, argv []string) ([]byte, error) {
	if !r.cfg.AllowExec {
		return nil, errors.New("firecracker: guests run without their exec port (deskboxd --allow-exec)")
	}
	r.mu.Lock()
	v := r.vms[id]
	r.mu.Unlock()
	if v == nil {
		return nil, fmt.Errorf("firecracker: no microVM %s", id)
	}
	c, err := new(net.Dialer).DialContext(ctx, "unix", filepath.Join(v.sock, udsName))
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if d, ok := ctx.Deadline(); ok {
		c.SetDeadline(d)
	}
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	res, err := execOver(c, argv)
	if err != nil {
		return nil, fmt.Errorf("firecracker: exec in %s: %w", id, err)
	}
	if res.ExitCode != 0 {
		return res.Output, exitError(res.ExitCode)
	}
	return res.Output, nil
}

// execOver asks Firecracker to connect c to the guest's exec port, then sends argv and reads the result.
func execOver(c io.ReadWriter, argv []string) (proto.ExecResult, error) {
	var res proto.ExecResult
	br, err := connect(c, proto.ExecPort, maxExecOutput+64<<10)
	if err != nil {
		return res, err
	}
	if err := proto.WriteMsg(c, proto.Exec{Argv: argv}); err != nil {
		return res, err
	}
	return res, proto.ReadMsg(br, &res, maxExecOutput)
}

// restoreOver asks Firecracker to connect c to a restored guest's restore port, then sends it ca, a fresh seed and the
// host's clock, read last, and reads the answer.
func restoreOver(c io.ReadWriter, ca []byte) error {
	br, err := connect(c, proto.RestorePort, 4096)
	if err != nil {
		return err
	}
	seed := make([]byte, proto.SeedSize)
	rand.Read(seed) // never fails: Go's crypto/rand ends the program rather than return short
	if err := proto.WriteMsg(c, proto.Restore{CA: ca, Seed: seed, Time: time.Now().UTC()}); err != nil {
		return err
	}
	var res proto.Restored
	if err := proto.ReadMsg(br, &res, 4000); err != nil {
		return err
	}
	if res.Error != "" {
		return fmt.Errorf("the guest: %s", res.Error)
	}
	return nil
}

// connect asks Firecracker, over c to its vsock socket, to connect c to the guest's port. It returns c's reader, which
// reads at most max bytes in all, its answer to CONNECT included.
func connect(c io.ReadWriter, port int, max int64) (*bufio.Reader, error) {
	if _, err := fmt.Fprintf(c, "CONNECT %d\n", port); err != nil {
		return nil, err
	}
	br := bufio.NewReader(io.LimitReader(c, max))
	line, err := br.ReadSlice('\n')
	if err != nil {
		return nil, fmt.Errorf("no answer to CONNECT: %w", err)
	}
	if !strings.HasPrefix(string(line), "OK ") {
		return nil, fmt.Errorf("CONNECT answered %q", strings.TrimSpace(string(line)))
	}
	return br, nil
}

// exitError is a command that ran and exited non-zero: the API reports its code, as it does os/exec's.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", int(e)) }
func (e exitError) ExitCode() int { return int(e) }

// sandbox is what a microVM takes from the OCI bundle.
type sandbox struct {
	Args    []string // the guest's flags, without the guest's own path
	MemMiB  int64
	Pids    int64
	Shares  uint64 // cgroup v1 units, as the spec has them
	Quota   int64  // CPU time per Period, µs; 0 is no cap
	Period  uint64
	HostUID uint32 // first host uid of the sandbox's range; the VMM runs as its session user's
}

func readBundle(path string) (sandbox, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return sandbox{}, err
	}
	var s struct {
		Process struct {
			Args []string `json:"args"`
		} `json:"process"`
		Linux struct {
			UIDMappings []struct {
				ContainerID uint32 `json:"containerID"`
				HostID      uint32 `json:"hostID"`
			} `json:"uidMappings"`
			Resources struct {
				Memory struct {
					Limit int64 `json:"limit"`
				} `json:"memory"`
				Pids struct {
					Limit int64 `json:"limit"`
				} `json:"pids"`
				CPU struct {
					Shares uint64 `json:"shares"`
					Quota  int64  `json:"quota"`
					Period uint64 `json:"period"`
				} `json:"cpu"`
			} `json:"resources"`
		} `json:"linux"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return sandbox{}, fmt.Errorf("firecracker: %s: %w", path, err)
	}
	r := s.Linux.Resources
	sb := sandbox{MemMiB: r.Memory.Limit >> 20, Pids: r.Pids.Limit, Shares: r.CPU.Shares, Quota: r.CPU.Quota,
		Period: r.CPU.Period}
	switch {
	case len(s.Process.Args) == 0 || s.Process.Args[0] != oci.GuestPath:
		return sandbox{}, fmt.Errorf("firecracker: the bundle runs %q, not deskbox-guest", s.Process.Args)
	case len(s.Linux.UIDMappings) == 0 || s.Linux.UIDMappings[0].ContainerID != 0 || s.Linux.UIDMappings[0].HostID == 0:
		return sandbox{}, errors.New("firecracker: the bundle maps no unprivileged host uid range")
	case r.Memory.Limit%(1<<20) != 0 || sb.MemMiB < MinMemoryMiB || sb.MemMiB > MaxMemoryMiB:
		return sandbox{}, fmt.Errorf("firecracker: memory %d bytes: whole MiB, %d to %d MiB", r.Memory.Limit,
			MinMemoryMiB, MaxMemoryMiB)
	}
	sb.Args = s.Process.Args[1:]
	sb.HostUID = s.Linux.UIDMappings[0].HostID
	return sb, nil
}

// The kernel's command line: the serial console for the log, a quiet boot (each console byte is a VM exit), and a
// reboot, which ends Firecracker, a second after a panic, such as the guest's exit. The guest's flags go after "--",
// which the kernel hands to init.
const kernelArgs = "console=ttyS0 reboot=k panic=1 quiet"

// bootArgs is the kernel command line for sandbox sb's guest: its arguments, and the limit its cgroup's pids.max
// would be in a container, which the guest sets as the session user's RLIMIT_NPROC. With snapshot, the guest is ready
// to be restored from a snapshot of it. The kernel splits its command line at spaces and treats quotes, so each
// argument must be printable ASCII with neither.
func bootArgs(sb sandbox, exec, snapshot bool) (string, error) {
	g := append([]string{"--microvm"}, sb.Args...)
	if sb.Pids > 0 {
		g = append(g, "--pids="+strconv.FormatInt(sb.Pids, 10))
	}
	if exec {
		g = append(g, "--allow-exec")
	}
	if snapshot {
		g = append(g, "--snapshot")
	}
	for _, a := range g {
		if a == "" || strings.ContainsFunc(a, func(r rune) bool { return r <= ' ' || r > '~' || r == '"' }) {
			return "", fmt.Errorf("firecracker: guest argument %q can't go on a kernel command line", a)
		}
	}
	s := kernelArgs + " -- " + strings.Join(g, " ")
	if len(s) >= maxCmdline {
		return "", fmt.Errorf("firecracker: kernel command line is %d bytes, the kernel takes %d", len(s), maxCmdline-1)
	}
	return s, nil
}

type vmConfig struct {
	BootSource struct {
		Kernel   string `json:"kernel_image_path"`
		Initrd   string `json:"initrd_path"`
		BootArgs string `json:"boot_args"`
	} `json:"boot-source"`
	Drives  []drive `json:"drives"`
	Machine struct {
		VCPUs  int   `json:"vcpu_count"`
		MemMiB int64 `json:"mem_size_mib"`
	} `json:"machine-config"`
	Vsock struct {
		CID uint32 `json:"guest_cid"`
		UDS string `json:"uds_path"`
	} `json:"vsock"`
}

type drive struct {
	ID       string `json:"drive_id"`
	Path     string `json:"path_on_host"`
	Root     bool   `json:"is_root_device"`
	ReadOnly bool   `json:"is_read_only"`
}

// guestCID is the microVM's vsock context id. Each VM has its own vsock device, so every VM can use the first id a
// guest may have (0-2 are reserved).
const guestCID = 3

// vmConfig is Firecracker's configuration: no network interface, the root image read-only, so neither the guest
// nor its root can change it, and vsock as the only way to the host. The guest mounts the image itself (/dev/vda), so
// it is not the kernel's root device: the kernel's root is the initrd.
func (r *Runtime) vmConfig(sb sandbox, sock, boot string) vmConfig {
	var c vmConfig
	c.BootSource.Kernel, c.BootSource.Initrd, c.BootSource.BootArgs = r.cfg.Kernel, r.initrd, boot
	c.Drives = []drive{{ID: "rootfs", Path: r.cfg.Image, ReadOnly: true}}
	c.Machine.VCPUs, c.Machine.MemMiB = r.cfg.VCPUs, sb.MemMiB
	c.Vsock.CID, c.Vsock.UDS = guestCID, filepath.Join(sock, udsName)
	return c
}

// setupCgroup makes sandbox cgroup dir under parent with the bundle's limits, as runc would from the same spec: memory
// (the guest's plus the VMM's own, and no swap), pids, and the CPU weight and cap. It turns on the controllers in
// parent first, which is a no-op once any sandbox has.
func setupCgroup(parent, dir string, sb sandbox) error {
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(parent, "cgroup.subtree_control"), []byte("+cpu +memory +pids"), 0o644); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	return writeLimits(dir, sb)
}

// writeLimits writes the bundle's limits into a cgroup dir.
func writeLimits(dir string, sb sandbox) error {
	files := [][2]string{{"memory.max", strconv.FormatInt((sb.MemMiB+VMMOverheadMiB)<<20, 10)}}
	if _, err := os.Stat(filepath.Join(dir, "memory.swap.max")); err == nil {
		files = append(files, [2]string{"memory.swap.max", "0"})
	}
	if sb.Pids > 0 {
		files = append(files, [2]string{"pids.max", strconv.FormatInt(sb.Pids, 10)})
	}
	if sb.Shares > 0 {
		// runc 1.1, crun and runsc's conversion, so 2 shares is the pool's weight of 1 here too.
		files = append(files, [2]string{"cpu.weight", strconv.FormatUint(1+(max(sb.Shares, 2)-2)*9999/262142, 10)})
	}
	if sb.Quota > 0 {
		files = append(files, [2]string{"cpu.max", fmt.Sprintf("%d %d", sb.Quota, sb.Period)})
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f[0]), []byte(f[1]), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// killCgroup kills everything in a sandbox's cgroup and waits until it is empty. A missing cgroup is nothing to kill.
func killCgroup(dir string, wait time.Duration) error {
	f, err := os.OpenFile(filepath.Join(dir, "cgroup.kill"), os.O_WRONLY, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString("1")
	f.Close()
	if err != nil {
		return err
	}
	for end := time.Now().Add(wait); ; time.Sleep(10 * time.Millisecond) {
		b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
		if err != nil || strings.Contains(string(b), "populated 0") {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("firecracker: cgroup %s still populated after %v", dir, wait)
		}
	}
}

// kvmGroup is the group the VMM opens /dev/kvm through, as a supplementary group. Never root's: with it the VMM, the
// sandbox's host-side process, could read whatever group root may read. And one that may open the device read-write.
func kvmGroup(kvm os.FileInfo) (uint32, error) {
	st, ok := kvm.Sys().(*syscall.Stat_t)
	switch {
	case !ok:
		return 0, errors.New("/dev/kvm: no owner")
	case st.Gid == 0:
		return 0, errors.New("/dev/kvm belongs to group root: give it a group of its own, such as kvm (a udev rule), " +
			"so the VMM need not run with gid 0")
	case kvm.Mode().Perm()&0o060 != 0o060:
		return 0, fmt.Errorf("/dev/kvm is mode %o: its group %d can't open it read-write", kvm.Mode().Perm(), st.Gid)
	}
	return st.Gid, nil
}

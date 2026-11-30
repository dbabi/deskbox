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
package firecracker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// Socket names in a sandbox's sock dir. The guest's ports are in internal/proto.
const (
	udsName = "v.sock"
	cfgName = "vm.json"
)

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
}

// Runtime is a session.Runtime that boots microVMs.
type Runtime struct {
	cfg    Config
	initrd string

	mu  sync.Mutex
	vms map[string]*vm
}

type vm struct {
	sock string // the sandbox's sock dir: Firecracker's vsock socket and deskboxd's listeners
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
	return r, nil
}

func (r *Runtime) Name() string { return "firecracker" }

// SocketNames are where deskboxd's ctl and egress listeners go in a sandbox's sock dir (session.SocketNamer).
func (r *Runtime) SocketNames() (ctl, egress string) { return CtlSocket, EgressSocket }

// Start boots sandbox id from bundle and returns once Firecracker has its vsock socket up, so the guest can reach
// deskboxd from its first instruction; the session manager then waits for the guest's hello. The serial console (the
// guest kernel's and the guest's own output) and Firecracker's warnings go to log. bundle sits beside the sandbox's
// sock dir, which holds the session manager's listeners.
func (r *Runtime) Start(ctx context.Context, id, bundle string, log io.Writer) error {
	sb, err := readBundle(filepath.Join(bundle, "config.json"))
	if err != nil {
		return err
	}
	sock := filepath.Join(filepath.Dir(bundle), "sock")
	boot, err := bootArgs(sb, r.cfg.AllowExec)
	if err != nil {
		return err
	}
	cfgPath, err := writeConfig(sock, r.vmConfig(sb, sock, boot))
	if err != nil {
		return err
	}
	cg := filepath.Join(r.cfg.Cgroups, id)
	if err := setupCgroup(r.cfg.Cgroups, cg, sb); err != nil {
		return fmt.Errorf("firecracker: cgroup: %w", err)
	}
	v := &vm{sock: sock, done: make(chan struct{})}
	wait, stop, err := spawn(r.cfg.Bin, []string{"--no-api", "--config-file", cfgPath, "--id", id, "--level", "Warning"},
		sb.HostUID+oci.UID, cg, log)
	if err != nil {
		return fmt.Errorf("firecracker: start: %w", err)
	}
	v.stop = stop
	go func() { v.err = wait(); close(v.done) }()
	r.mu.Lock()
	r.vms[id] = v
	r.mu.Unlock()
	return v.up(ctx, filepath.Join(sock, udsName), 10*time.Second)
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
	if _, err := fmt.Fprintf(c, "CONNECT %d\n", proto.ExecPort); err != nil {
		return res, err
	}
	br := bufio.NewReader(io.LimitReader(c, maxExecOutput+64<<10))
	line, err := br.ReadSlice('\n')
	if err != nil {
		return res, fmt.Errorf("no answer to CONNECT: %w", err)
	}
	if !strings.HasPrefix(string(line), "OK ") {
		return res, fmt.Errorf("CONNECT answered %q", strings.TrimSpace(string(line)))
	}
	if err := proto.WriteMsg(c, proto.Exec{Argv: argv}); err != nil {
		return res, err
	}
	return res, proto.ReadMsg(br, &res, maxExecOutput)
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
// would be in a container, which the guest sets as the session user's RLIMIT_NPROC. The kernel splits its command
// line at spaces and treats quotes, so each argument must be printable ASCII with neither.
func bootArgs(sb sandbox, exec bool) (string, error) {
	g := append([]string{"--microvm"}, sb.Args...)
	if sb.Pids > 0 {
		g = append(g, "--pids="+strconv.FormatInt(sb.Pids, 10))
	}
	if exec {
		g = append(g, "--allow-exec")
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

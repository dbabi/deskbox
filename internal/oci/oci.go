// Package oci writes the OCI runtime config for one deskbox sandbox. Every sandbox shares one read-only rootfs; all
// its writable state is tmpfs, so a fresh sandbox is a clean one. It gets its own user, network (loopback only),
// pid, ipc, uts, mount and cgroup namespaces, no capabilities, no new privileges, and deskbox's seccomp filter.
package oci

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"

	"deskbox/internal/seccomp"
)

// Options are one sandbox's settings.
type Options struct {
	Rootfs      string   // shared read-only rootfs
	SockDir     string   // host dir with ctl.sock and egress.sock, mounted at /run/deskbox
	GuestBin    string   // host path of deskbox-guest, mounted read-only
	HostUID     uint32   // first host uid of this sandbox's 65536-id range
	Args        []string // guest flags
	CgroupsPath string
	MemoryBytes int64
	Pids        int64
	// CPUShares is the spec's cpu.shares, in cgroup v1 units: on v2 the runtime converts it to cpu.weight. 0 sets
	// none, and the cgroup keeps the kernel's default weight.
	CPUShares uint64
	CPUs      float64 // CPU time cap in CPUs (1.5 is one and a half); 0 is no cap
	Seccomp   *seccomp.Seccomp
}

// CPUPeriod is the window a CPU cap is enforced over, in microseconds: the kernel's default CFS period, the one
// docker --cpus uses. A cap of 1.5 CPUs is 150 ms of CPU time in every 100 ms.
const CPUPeriod = 100000

// The kernel refuses a quota under 1 ms (so the smallest cap is 0.01 CPUs) or over 2^44-1 µs.
const (
	minQuota = 1000
	maxQuota = 1<<44 - 1
)

// CPUQuota is the CPU time per CPUPeriod, in microseconds, that a cap of cpus CPUs allows. 0 is no cap.
func CPUQuota(cpus float64) (int64, error) {
	if cpus == 0 {
		return 0, nil
	}
	q := math.Round(cpus * CPUPeriod)
	// Written so NaN fails too; the upper bound also keeps the conversion to int64 exact.
	if !(q >= minQuota && q <= maxQuota) {
		return 0, fmt.Errorf("oci: cpu cap %v out of range: 0 (no cap) or 0.01 to %.0f CPUs", cpus, float64(maxQuota)/CPUPeriod)
	}
	return int64(q), nil
}

// Guest paths and ids inside the sandbox.
const (
	GuestPath = "/opt/deskbox/deskbox-guest"
	SockMount = "/run/deskbox"
	UID       = 1000
	idRange   = 65536
)

// Mount is one mount in a sandbox.
type Mount struct {
	Destination string   `json:"destination"`
	Type        string   `json:"type,omitempty"`
	Source      string   `json:"source"`
	Options     []string `json:"options,omitempty"`
}

// Mounts are the sandbox's own filesystems, in mount order: proc, /dev and what is under it, sysfs, and the tmpfs dirs
// that hold all of its writable state. A Firecracker microVM's guest mounts the same ones itself, with the kernel's
// devtmpfs for /dev and without the container's cgroup view (cmd/deskbox-guest).
var Mounts = []Mount{
	{"/proc", "proc", "proc", []string{"nosuid", "noexec", "nodev"}},
	{"/dev", "tmpfs", "tmpfs", []string{"nosuid", "strictatime", "mode=755", "size=65536k"}},
	{"/dev/pts", "devpts", "devpts", []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
	{"/dev/shm", "tmpfs", "shm", []string{"nosuid", "noexec", "nodev", "mode=1777", "size=268435456"}},
	{"/dev/mqueue", "mqueue", "mqueue", []string{"nosuid", "noexec", "nodev"}},
	// A fresh sysfs, not a bind of the host's: sysfs shows the network devices of the netns that mounted it.
	{"/sys", "sysfs", "sysfs", []string{"nosuid", "noexec", "nodev", "ro"}},
	{"/sys/fs/cgroup", "cgroup", "cgroup", []string{"nosuid", "noexec", "nodev", "relatime", "ro"}},
	{"/tmp", "tmpfs", "tmpfs", []string{"nosuid", "nodev", "mode=1777", "size=268435456"}},
	{"/var/tmp", "tmpfs", "tmpfs", []string{"nosuid", "nodev", "mode=1777", "size=67108864"}},
	{"/run", "tmpfs", "tmpfs", []string{"nosuid", "nodev", "mode=755", "size=16777216"}},
	{Home, "tmpfs", "tmpfs", []string{"nosuid", "nodev", "mode=700", "uid=" + strconv.Itoa(UID), "gid=" + strconv.Itoa(UID), "size=536870912"}},
}

// The session user's process: its environment and dir, the sandbox's host name, and its open-file limit.
var Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=" + Home, "LANG=C.UTF-8", "TZ=UTC"}

const (
	Home     = "/home/desk"
	Hostname = "deskbox"
	NoFile   = 4096
)

type idMap struct {
	ContainerID uint32 `json:"containerID"`
	HostID      uint32 `json:"hostID"`
	Size        uint32 `json:"size"`
}

// Spec returns config.json.
func Spec(o Options) ([]byte, error) {
	if o.Rootfs == "" || o.SockDir == "" || o.GuestBin == "" {
		return nil, fmt.Errorf("oci: rootfs, sock dir and guest binary are required")
	}
	if o.HostUID == 0 {
		return nil, fmt.Errorf("oci: host uid 0 would map the sandbox to root")
	}
	if o.Seccomp == nil {
		return nil, fmt.Errorf("oci: seccomp profile required")
	}
	quota, err := CPUQuota(o.CPUs)
	if err != nil {
		return nil, err
	}
	cpu := map[string]any{}
	if o.CPUShares > 0 {
		cpu["shares"] = o.CPUShares
	}
	if quota > 0 {
		// The runtime writes these to the sandbox cgroup's cpu.max; no quota there means no cap.
		cpu["quota"], cpu["period"] = quota, uint64(CPUPeriod)
	}
	mounts := append(slices.Clone(Mounts),
		Mount{SockMount, "none", o.SockDir, []string{"bind", "nosuid", "nodev", "noexec"}},
		Mount{GuestPath, "none", o.GuestBin, []string{"bind", "ro", "nosuid", "nodev"}})
	resources := map[string]any{
		"memory": map[string]any{"limit": o.MemoryBytes, "swap": o.MemoryBytes},
		"pids":   map[string]any{"limit": o.Pids},
	}
	if len(cpu) > 0 {
		resources["cpu"] = cpu
	}
	spec := map[string]any{
		"ociVersion": "1.0.2",
		"process": map[string]any{
			"user":            map[string]any{"uid": UID, "gid": UID},
			"args":            append([]string{GuestPath}, o.Args...),
			"env":             Env,
			"cwd":             Home,
			"capabilities":    map[string]any{"bounding": []string{}, "effective": []string{}, "permitted": []string{}},
			"rlimits":         []map[string]any{{"type": "RLIMIT_NOFILE", "hard": NoFile, "soft": NoFile}},
			"noNewPrivileges": true,
		},
		"root":     map[string]any{"path": o.Rootfs, "readonly": true},
		"hostname": Hostname,
		"mounts":   mounts,
		"linux": map[string]any{
			"uidMappings": []idMap{{0, o.HostUID, idRange}},
			"gidMappings": []idMap{{0, o.HostUID, idRange}},
			"namespaces": []map[string]string{
				{"type": "pid"}, {"type": "network"}, {"type": "ipc"}, {"type": "uts"},
				{"type": "mount"}, {"type": "user"}, {"type": "cgroup"},
			},
			"cgroupsPath": o.CgroupsPath,
			"resources":   resources,
			"seccomp":     o.Seccomp,
			"maskedPaths": []string{"/proc/acpi", "/proc/asound", "/proc/kcore", "/proc/keys", "/proc/latency_stats",
				"/proc/timer_list", "/proc/timer_stats", "/proc/sched_debug", "/sys/firmware", "/proc/scsi", "/sys/kernel"},
			"readonlyPaths": []string{"/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger"},
		},
	}
	return json.MarshalIndent(spec, "", "  ")
}

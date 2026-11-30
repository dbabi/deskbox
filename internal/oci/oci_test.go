package oci

import (
	"encoding/json"
	"math"
	"testing"

	"deskbox/internal/seccomp"
)

func TestSpec(t *testing.T) {
	sc, err := seccomp.Profile("arm64")
	if err != nil {
		t.Fatal(err)
	}
	b, err := Spec(Options{Rootfs: "/r", SockDir: "/s", GuestBin: "/g", HostUID: 200000, Args: []string{"--url", "x"},
		CgroupsPath: "/deskbox/a", MemoryBytes: 1 << 30, Pids: 512, CPUShares: 2, Seccomp: sc})
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Process struct {
			User            struct{ UID, GID int }
			Args            []string
			Capabilities    map[string][]string
			NoNewPrivileges bool
		}
		Root struct {
			Path     string
			Readonly bool
		}
		Mounts []Mount
		Linux  struct {
			UIDMappings []idMap
			Namespaces  []map[string]string
			Seccomp     *seccomp.Seccomp
			Resources   resources
		}
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if s.Process.User.UID != UID || s.Process.Args[0] != GuestPath || s.Process.Args[2] != "x" || !s.Process.NoNewPrivileges {
		t.Errorf("process %+v", s.Process)
	}
	for k, v := range s.Process.Capabilities {
		if len(v) != 0 {
			t.Errorf("capability set %s = %v", k, v)
		}
	}
	if !s.Root.Readonly || s.Root.Path != "/r" {
		t.Errorf("root %+v", s.Root)
	}
	if m := s.Linux.UIDMappings; len(m) != 1 || m[0].HostID != 200000 || m[0].ContainerID != 0 || m[0].Size != idRange {
		t.Errorf("uid map %+v", m)
	}
	ns := map[string]bool{}
	for _, n := range s.Linux.Namespaces {
		ns[n["type"]] = true
		if n["path"] != "" {
			t.Errorf("namespace %v joins an existing one", n)
		}
	}
	for _, want := range []string{"network", "user", "pid", "mount", "ipc", "uts", "cgroup"} {
		if !ns[want] {
			t.Errorf("missing %s namespace", want)
		}
	}
	dst := map[string]Mount{}
	for _, m := range s.Mounts {
		dst[m.Destination] = m
	}
	if dst["/sys"].Type != "sysfs" {
		t.Errorf("/sys is %+v, want a fresh sysfs", dst["/sys"])
	}
	if dst[SockMount].Source != "/s" || dst[GuestPath].Source != "/g" || dst["/home/desk"].Type != "tmpfs" {
		t.Errorf("mounts %+v", dst)
	}
	if s.Linux.Seccomp == nil || len(s.Linux.Seccomp.Syscalls) == 0 {
		t.Error("no seccomp")
	}
	if r := s.Linux.Resources; r.Memory.Limit != 1<<30 || r.Pids.Limit != 512 || r.CPU == nil || r.CPU.Shares != 2 {
		t.Errorf("resources %+v", r)
	}
}

type resources struct {
	Memory struct{ Limit int64 }
	Pids   struct{ Limit int64 }
	CPU    *struct{ Shares uint64 }
}

// With no shares the spec has no cpu section at all: the runtime then leaves cpu.weight at the kernel's default.
func TestSpecNoCPUShares(t *testing.T) {
	sc, _ := seccomp.Profile("arm64")
	b, err := Spec(Options{Rootfs: "/r", SockDir: "/s", GuestBin: "/g", HostUID: 200000, MemoryBytes: 1 << 30,
		Pids: 512, Seccomp: sc})
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Linux struct{ Resources map[string]any }
	}
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Linux.Resources["cpu"]; ok || len(s.Linux.Resources) != 2 {
		t.Errorf("resources %v, want memory and pids only", s.Linux.Resources)
	}
}

func TestSpecErrors(t *testing.T) {
	sc, _ := seccomp.Profile("arm64")
	for _, o := range []Options{
		{SockDir: "/s", GuestBin: "/g", HostUID: 1, Seccomp: sc},
		{Rootfs: "/r", SockDir: "/s", GuestBin: "/g", Seccomp: sc},
		{Rootfs: "/r", SockDir: "/s", GuestBin: "/g", HostUID: 1},
		{Rootfs: "/r", SockDir: "/s", GuestBin: "/g", HostUID: 1, Seccomp: sc, CPUs: -1},
	} {
		if _, err := Spec(o); err == nil {
			t.Errorf("%+v: want error", o)
		}
	}
}

func TestSpecCPUCap(t *testing.T) {
	sc, err := seccomp.Profile("arm64")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		cpus   float64
		quota  int64 // 0: no quota and no period in the spec
		period uint64
	}{
		{0, 0, 0},
		{1.5, 150000, 100000},
		{1, 100000, 100000},
		{0.25, 25000, 100000},
		{4, 400000, 100000},
		{0.01, 1000, 100000}, // the kernel's smallest quota, 1 ms
		{1.0 / 3, 33333, 100000},
	}
	// A pool sandbox sets shares and a cold boot none; the cap is the same for both.
	for _, shares := range []uint64{2, 0} {
		for _, c := range cases {
			b, err := Spec(Options{Rootfs: "/r", SockDir: "/s", GuestBin: "/g", HostUID: 200000, CPUShares: shares,
				CPUs: c.cpus, Seccomp: sc})
			if err != nil {
				t.Fatalf("cpus %v: %v", c.cpus, err)
			}
			var s struct {
				Linux struct {
					Resources struct {
						CPU struct {
							Shares *uint64
							Quota  *int64
							Period *uint64
						}
					}
				}
			}
			if err := json.Unmarshal(b, &s); err != nil {
				t.Fatal(err)
			}
			cpu := s.Linux.Resources.CPU
			if shares == 0 && cpu.Shares != nil || shares != 0 && (cpu.Shares == nil || *cpu.Shares != shares) {
				t.Errorf("cpus %v: shares %v, want %d either way (0: none)", c.cpus, cpu.Shares, shares)
			}
			if c.quota == 0 {
				if cpu.Quota != nil || cpu.Period != nil {
					t.Errorf("cpus 0: quota %v period %v, want neither (no cap)", cpu.Quota, cpu.Period)
				}
				continue
			}
			if cpu.Quota == nil || cpu.Period == nil || *cpu.Quota != c.quota || *cpu.Period != c.period {
				t.Errorf("cpus %v: quota %v period %v, want %d %d", c.cpus, cpu.Quota, cpu.Period, c.quota, c.period)
			}
		}
	}
}

func TestCPUQuotaRange(t *testing.T) {
	for _, cpus := range []float64{-1, -0.5, 0.009, 0.004, math.NaN(), math.Inf(1), math.Inf(-1), 1e300} {
		if q, err := CPUQuota(cpus); err == nil {
			t.Errorf("cpus %v: quota %d, want error", cpus, q)
		}
	}
	if q, err := CPUQuota(0); q != 0 || err != nil {
		t.Errorf("cpus 0: %d %v, want no cap", q, err)
	}
	if q, err := CPUQuota(175921860); err != nil || q != 17592186000000 {
		t.Errorf("largest cap: %d %v", q, err)
	}
}

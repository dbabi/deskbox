package oci

import (
	"encoding/json"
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
		Mounts []mount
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
	dst := map[string]mount{}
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
	} {
		if _, err := Spec(o); err == nil {
			t.Errorf("%+v: want error", o)
		}
	}
}

package seccomp

import (
	"slices"
	"testing"
)

func rules(p *Seccomp, name string) []Syscall {
	var out []Syscall
	for _, s := range p.Syscalls {
		if slices.Contains(s.Names, name) {
			out = append(out, s)
		}
	}
	return out
}

func TestProfile(t *testing.T) {
	for _, arch := range []string{"arm64", "amd64"} {
		p, err := Profile(arch)
		if err != nil {
			t.Fatal(err)
		}
		if p.DefaultAction != "SCMP_ACT_ERRNO" || len(p.Architectures) != 1 {
			t.Fatalf("%s: default %s arches %v", arch, p.DefaultAction, p.Architectures)
		}
		// Capability-gated allows never apply without the capability. (podman allows mount; the kernel refuses it to a
		// process with no capabilities, and the profile stops it making a user namespace that would have them.)
		for _, name := range []string{"bpf", "perf_event_open", "setns", "kexec_load"} {
			for _, s := range rules(p, name) {
				if s.Action == "SCMP_ACT_ALLOW" {
					t.Errorf("%s: %s allowed: %+v", arch, name, s)
				}
			}
		}
		// keyctl is removed from the allowlist entirely (issue #15), so it has no rule and falls to the default
		// ENOSYS: a sandbox must not be able to create or join a kernel keyring.
		if r := rules(p, "keyctl"); len(r) != 0 {
			t.Errorf("%s: keyctl still has a rule, want none: %+v", arch, r)
		}
		// Every clone/unshare allow masks out the namespace flags.
		for _, name := range []string{"clone", "unshare"} {
			n := 0
			for _, s := range rules(p, name) {
				if s.Action == "SCMP_ACT_ALLOW" {
					n++
					if len(s.Args) != 1 || s.Args[0].ValueTwo != 0 || s.Args[0].Value&cloneNew != cloneNew {
						t.Errorf("%s: %s allow without the CLONE_NEW mask: %+v", arch, name, s)
					}
				}
			}
			if n != 1 {
				t.Errorf("%s: %d %s allows", arch, n, name)
			}
		}
		if r := rules(p, "clone3"); len(r) != 1 || *r[0].ErrnoRet != enosys {
			t.Errorf("%s: clone3 %+v", arch, r)
		}
		// socket is only allowed for the listed families.
		for _, s := range rules(p, "socket") {
			if s.Action == "SCMP_ACT_ALLOW" && (len(s.Args) == 0 || s.Args[0].Index != 0) {
				t.Errorf("%s: unconditional socket allow %+v", arch, s)
			}
		}
		if len(rules(p, "read")) == 0 {
			t.Errorf("%s: read missing", arch)
		}
	}
	if _, err := Profile("mips"); err == nil {
		t.Error("mips: want error")
	}
}

func TestApplies(t *testing.T) {
	if applies(dSyscall{Includes: cond{Caps: []string{"CAP_SYS_ADMIN"}}}, "arm64") {
		t.Error("cap include applied")
	}
	if !applies(dSyscall{Excludes: cond{Caps: []string{"CAP_SYS_ADMIN"}}}, "arm64") {
		t.Error("cap exclude not applied")
	}
	if applies(dSyscall{Includes: cond{Arches: []string{"amd64"}}}, "arm64") {
		t.Error("other arch applied")
	}
	if applies(dSyscall{Excludes: cond{Arches: []string{"arm64"}}}, "arm64") {
		t.Error("excluded arch applied")
	}
}

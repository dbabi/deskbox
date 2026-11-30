// Package seccomp builds the OCI seccomp filter every deskbox sandbox runs with.
//
// common.json is podman's default profile (common/pkg/seccomp/seccomp.json from
// github.com/podman-container-tools/container-libs at commit dadba8bfe851c24bc9ee712398fc3406a4e5673f, Apache-2.0),
// copied unchanged from agentbox's internal/seccomp (same owner, Apache-2.0). The tightening below follows agentbox's
// seccomp.Task: socket families become an allowlist, no CLONE_NEW* namespace flags, clone3 answers ENOSYS. deskbox
// then resolves the profile's capability and architecture conditions for a sandbox with no capabilities on the
// native architecture, and emits the linux.seccomp object of an OCI config.
package seccomp

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"runtime"
	"slices"
)

//go:embed common.json
var common []byte

const commonSHA256 = "8f3b8bd95844912349e9d82674ef52ffeaad5782b2c34de739a1010828c36e7c"

const (
	eperm  = 1
	enosys = 38
	// int arguments are compared on their low 32 bits: the kernel ignores the rest.
	low32 = 0xffffffff
	// CLONE_NEWTIME, NEWNS, NEWCGROUP, NEWUTS, NEWIPC, NEWUSER, NEWPID, NEWNET. clone(2) takes the exit signal in bits
	// 0-7, so it can't ask for CLONE_NEWTIME (0x80).
	cloneNew   = 0x7e020000
	unshareNew = cloneNew | 0x80
)

// Socket families a sandbox may open: AF_UNIX, AF_INET, AF_INET6, plus AF_NETLINK with NETLINK_ROUTE only.
var families = []uint64{1, 2, 10}

// Names taken out of the profile's unconditional allow rule. clone, clone3, setns, unshare, socketcall and ipc are
// given rules of their own below. keyctl is dropped entirely (issue #15): the escape-probe suite treats a sandbox
// that can create or join a kernel keyring as a capability it should not have, and no probe should pass only
// because a keyring call was allowed. With no rule left, keyctl falls to the default ENOSYS; request_key is
// already absent from the profile (also ENOSYS).
var plain = []string{"clone", "clone3", "setns", "unshare", "socketcall", "ipc", "keyctl"}

type docker struct {
	DefaultAction   string          `json:"defaultAction"`
	DefaultErrnoRet *uint           `json:"defaultErrnoRet,omitempty"`
	DefaultErrno    string          `json:"defaultErrno,omitempty"`
	ArchMap         json.RawMessage `json:"archMap,omitempty"`
	Syscalls        []dSyscall      `json:"syscalls"`
}

type cond struct {
	Caps      []string `json:"caps,omitempty"`
	Arches    []string `json:"arches,omitempty"`
	MinKernel string   `json:"minKernel,omitempty"`
}

type dSyscall struct {
	Names    []string `json:"names"`
	Action   string   `json:"action"`
	Args     []Arg    `json:"args"`
	Comment  string   `json:"comment"`
	Includes cond     `json:"includes"`
	Excludes cond     `json:"excludes"`
	ErrnoRet *uint    `json:"errnoRet,omitempty"`
	Errno    string   `json:"errno,omitempty"`
}

// Arg is one condition. For SCMP_CMP_MASKED_EQ, Value is the mask and ValueTwo the datum: (arg & Value) == ValueTwo.
type Arg struct {
	Index    uint   `json:"index"`
	Value    uint64 `json:"value"`
	ValueTwo uint64 `json:"valueTwo"`
	Op       string `json:"op"`
}

// Syscall is one OCI seccomp rule.
type Syscall struct {
	Names    []string `json:"names"`
	Action   string   `json:"action"`
	ErrnoRet *uint    `json:"errnoRet,omitempty"`
	Args     []Arg    `json:"args,omitempty"`
}

// Seccomp is the OCI linux.seccomp object.
type Seccomp struct {
	DefaultAction   string    `json:"defaultAction"`
	DefaultErrnoRet *uint     `json:"defaultErrnoRet,omitempty"`
	Architectures   []string  `json:"architectures"`
	Syscalls        []Syscall `json:"syscalls"`
}

var scmpArch = map[string]string{"arm64": "SCMP_ARCH_AARCH64", "amd64": "SCMP_ARCH_X86_64"}

// Profile is the sandbox filter for goarch ("arm64" or "amd64").
func Profile(goarch string) (*Seccomp, error) {
	arch, ok := scmpArch[goarch]
	if !ok {
		return nil, fmt.Errorf("seccomp: unsupported arch %q", goarch)
	}
	if h := sha256.Sum256(common); hex.EncodeToString(h[:]) != commonSHA256 {
		return nil, fmt.Errorf("seccomp: common.json does not match its pinned sha256")
	}
	var p docker
	d := json.NewDecoder(bytes.NewReader(common))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return nil, fmt.Errorf("common.json: %v", err)
	}
	for _, name := range plain {
		removed := 0
		for n, s := range p.Syscalls {
			i := slices.Index(s.Names, name)
			if i < 0 || !s.Includes.empty() || !s.Excludes.empty() {
				continue
			}
			if s.Action != "SCMP_ACT_ALLOW" || len(s.Args) > 0 {
				return nil, fmt.Errorf("common.json: a %s rule this package doesn't expect", name)
			}
			p.Syscalls[n].Names = slices.Delete(slices.Clone(s.Names), i, i+1)
			removed++
		}
		if removed != 1 {
			return nil, fmt.Errorf("common.json: %d unconditional %s rules, want 1", removed, name)
		}
	}
	sockets := 0
	p.Syscalls = slices.DeleteFunc(p.Syscalls, func(s dSyscall) bool {
		if slices.Contains(s.Names, "socket") || slices.Contains(s.Names, "socketpair") {
			sockets++
			return len(s.Names) == 1
		}
		return false
	})
	if sockets == 0 {
		return nil, fmt.Errorf("common.json: no socket rules")
	}

	out := &Seccomp{DefaultAction: p.DefaultAction, DefaultErrnoRet: p.DefaultErrnoRet, Architectures: []string{arch}}
	for _, s := range p.Syscalls {
		if !applies(s, goarch) {
			continue
		}
		out.Syscalls = append(out.Syscalls, Syscall{Names: s.Names, Action: s.Action, ErrnoRet: s.ErrnoRet, Args: s.Args})
	}
	for _, f := range families {
		out.Syscalls = append(out.Syscalls, allow("socket", Arg{Index: 0, Value: low32, ValueTwo: f, Op: "SCMP_CMP_MASKED_EQ"}))
	}
	out.Syscalls = append(out.Syscalls,
		allow("socket", Arg{Index: 0, Value: low32, ValueTwo: 16, Op: "SCMP_CMP_MASKED_EQ"},
			Arg{Index: 2, Value: low32, ValueTwo: 0, Op: "SCMP_CMP_MASKED_EQ"}),
		allow("socketpair", Arg{Index: 0, Value: low32, ValueTwo: 1, Op: "SCMP_CMP_MASKED_EQ"}),
		allow("clone", Arg{Index: 0, Value: cloneNew, ValueTwo: 0, Op: "SCMP_CMP_MASKED_EQ"}),
		allow("unshare", Arg{Index: 0, Value: unshareNew, ValueTwo: 0, Op: "SCMP_CMP_MASKED_EQ"}))
	for _, name := range []string{"clone", "unshare"} {
		m := uint64(cloneNew)
		if name == "unshare" {
			m = unshareNew
		}
		for bit := uint(0); bit < 32; bit++ {
			if f := uint64(1) << bit; m&f != 0 {
				out.Syscalls = append(out.Syscalls, deny(name, eperm, Arg{Index: 0, Value: f, ValueTwo: f, Op: "SCMP_CMP_MASKED_EQ"}))
			}
		}
	}
	out.Syscalls = append(out.Syscalls, deny("clone3", enosys))
	return out, nil
}

// Native is Profile for the running architecture.
func Native() (*Seccomp, error) { return Profile(runtime.GOARCH) }

func (c cond) empty() bool { return len(c.Caps) == 0 && len(c.Arches) == 0 && c.MinKernel == "" }

// applies resolves a rule's conditions for a sandbox with no capabilities on goarch. A rule that needs a capability
// never applies; one excluded for a capability always does. minKernel is ignored: deskbox needs a newer kernel than
// any minKernel in the profile.
func applies(s dSyscall, goarch string) bool {
	if len(s.Includes.Caps) > 0 {
		return false
	}
	if len(s.Includes.Arches) > 0 && !slices.Contains(s.Includes.Arches, goarch) {
		return false
	}
	return !slices.Contains(s.Excludes.Arches, goarch)
}

func allow(name string, args ...Arg) Syscall {
	return Syscall{Names: []string{name}, Action: "SCMP_ACT_ALLOW", Args: args}
}

func deny(name string, errno uint, args ...Arg) Syscall {
	return Syscall{Names: []string{name}, Action: "SCMP_ACT_ERRNO", ErrnoRet: &errno, Args: args}
}

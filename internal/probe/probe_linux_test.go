//go:build linux

package probe

import (
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// TestAttemptsMatchSpecs checks every Spec has an attempt and no attempt is orphaned. It only reads the table; it
// never runs a probe, because the attempts have process-wide side effects (unshare, chroot, setns) and succeed
// outside a sandbox. Probes run for real only inside a sandbox via `deskbox-guest probe`.
func TestAttemptsMatchSpecs(t *testing.T) {
	for _, s := range Specs {
		if attempts[s.Name] == nil {
			t.Errorf("Spec %q has no attempt", s.Name)
		}
	}
	for name := range attempts {
		found := false
		for _, s := range Specs {
			if s.Name == name {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("attempt %q has no Spec", name)
		}
	}
}

// TestRunAttempt drives runAttempt with injected outcomes (never a real syscall), so the panic recovery and the
// scoring of escape / expected / unexpected / setup-failure outcomes are covered without a sandbox.
func TestRunAttempt(t *testing.T) {
	s := Spec{Name: "p", Op: "op", Want: []int{EPERM, ENOSYS}}

	if r := runAttempt(s, func() outcome { panic("boom") }); !strings.Contains(r.Error, "panic: boom") || r.Escaped || r.Expected {
		t.Errorf("panic should be a probe error, not an escape or refusal: %+v", r)
	}
	if r := runAttempt(s, func() outcome { return outcome{escaped: true} }); !r.Escaped || r.Expected {
		t.Errorf("escape: %+v", r)
	}
	if r := runAttempt(s, func() outcome { return outcome{errno: unix.EPERM} }); !r.Expected || r.Escaped || r.Error != "" {
		t.Errorf("expected refusal: %+v", r)
	}
	if r := runAttempt(s, func() outcome { return outcome{errno: unix.EINVAL} }); r.Expected || r.Error != "" {
		t.Errorf("unexpected errno: %+v", r)
	}
	if r := runAttempt(s, func() outcome { return outcome{failed: true, detail: "no path"} }); r.Error != "no path" || r.Expected {
		t.Errorf("setup failure: %+v", r)
	}
}

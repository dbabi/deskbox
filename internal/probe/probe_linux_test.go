//go:build linux

package probe

import "testing"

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

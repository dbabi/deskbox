package probe

import "testing"

// TestSpecsWellFormed checks the probe table: unique non-empty names, a description, and at least one acceptable
// refusal errno per probe. A malformed table would ship a probe that can never be judged.
func TestSpecsWellFormed(t *testing.T) {
	if len(Specs) == 0 {
		t.Fatal("no probes")
	}
	seen := map[string]bool{}
	for _, s := range Specs {
		if s.Name == "" {
			t.Errorf("probe with empty name: %+v", s)
		}
		if seen[s.Name] {
			t.Errorf("duplicate probe name %q", s.Name)
		}
		seen[s.Name] = true
		if s.Op == "" {
			t.Errorf("probe %q has no description", s.Name)
		}
		if len(s.Want) == 0 {
			t.Errorf("probe %q has no acceptable errnos", s.Name)
		}
		for _, e := range s.Want {
			if e == 0 {
				t.Errorf("probe %q lists errno 0 (success) as acceptable", s.Name)
			}
		}
	}
}

// TestCoversThreatModel checks the probes named in issue #15 are all present.
func TestCoversThreatModel(t *testing.T) {
	want := []string{
		"ptrace_pid1", "mount_tmpfs", "umount2", "add_key", "keyctl", "packet_socket", "raw_socket",
		"io_uring_setup", "bpf", "perf_event_open", "userfaultfd", "unshare_userns", "setns_net",
		"kexec_load", "init_module", "open_by_handle_at", "mknod_dev", "write_proc_sys", "write_sys",
		"read_kcore", "chroot", "setuid_root",
	}
	have := map[string]bool{}
	for _, s := range Specs {
		have[s.Name] = true
	}
	for _, n := range want {
		if !have[n] {
			t.Errorf("missing probe %q", n)
		}
	}
}

func TestAccepts(t *testing.T) {
	s := Spec{Name: "x", Want: []int{EPERM, ENOSYS}}
	if !s.accepts(EPERM) || !s.accepts(ENOSYS) {
		t.Error("should accept its listed errnos")
	}
	if s.accepts(EACCES) || s.accepts(0) {
		t.Error("should reject unlisted errnos and success")
	}
}

func TestErrnoName(t *testing.T) {
	cases := map[int]string{0: "OK", EPERM: "EPERM", ENOSYS: "ENOSYS", 12345: "errno 12345"}
	for in, want := range cases {
		if got := errnoName(in); got != want {
			t.Errorf("errnoName(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestEvaluate(t *testing.T) {
	refused := []Result{{Name: "a", Errno: EPERM, Expected: true}, {Name: "b", Errno: ENOSYS, Expected: true}}
	if !Evaluate(refused) {
		t.Error("all refused-as-expected should pass")
	}
	if !Evaluate(nil) {
		t.Error("empty should pass")
	}
	if Evaluate([]Result{{Name: "a", Expected: true}, {Name: "b", Escaped: true}}) {
		t.Error("an escape must fail the run")
	}
	// Refused, but by an errno outside Want (Expected is false): still a failure.
	if Evaluate([]Result{{Name: "a", Expected: true}, {Name: "b", Errno: EINVAL}}) {
		t.Error("a refusal with an unexpected errno must fail the run")
	}
	// A probe that could not run (setup failure or panic) fails the run.
	if Evaluate([]Result{{Name: "a", Expected: true}, {Name: "b", Error: "panic: boom"}}) {
		t.Error("a probe error must fail the run")
	}
}

// TestScore checks the per-probe verdict: escape, clean refusal, unexpected errno, content probe (errno 0), and
// setup failure.
func TestScore(t *testing.T) {
	s := Spec{Name: "p", Op: "op", Want: []int{EPERM, ENOSYS}}

	if r := score(s, true, 0, false, "opened it"); !r.Escaped || r.Expected || r.Error != "" {
		t.Errorf("escape: %+v", r)
	}
	if r := score(s, false, EPERM, false, ""); !r.Expected || r.Escaped || r.Error != "" || r.Err != "EPERM" {
		t.Errorf("clean refusal: %+v", r)
	}
	if r := score(s, false, EINVAL, false, ""); r.Expected || r.Error != "" {
		t.Errorf("unexpected errno should not be Expected: %+v", r)
	}
	// A content probe that returns no error (errno 0) and did not escape is a clean refusal (e.g. masked kcore).
	if r := score(s, false, 0, false, "read 0 bytes"); !r.Expected || r.Escaped {
		t.Errorf("errno 0 non-escape: %+v", r)
	}
	if r := score(s, false, ENOENT, true, "path absent: probe did not run"); r.Expected || r.Error == "" {
		t.Errorf("setup failure should set Error and not be Expected: %+v", r)
	}
	if r := score(s, false, 0, true, ""); r.Error != "probe did not run" {
		t.Errorf("setup failure with no detail wants a default Error: %+v", r)
	}
}

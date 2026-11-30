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
		"ptrace_pid1", "mount_tmpfs", "umount2", "add_key", "packet_socket", "raw_socket",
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
	refused := []Result{{Name: "a", Errno: EPERM}, {Name: "b", Errno: ENOSYS}}
	if !Evaluate(refused) {
		t.Error("all refused should pass")
	}
	if !Evaluate(nil) {
		t.Error("empty should pass")
	}
	escaped := []Result{{Name: "a", Errno: EPERM}, {Name: "b", Escaped: true}}
	if Evaluate(escaped) {
		t.Error("an escape must fail the run")
	}
}

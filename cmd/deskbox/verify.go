package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"deskbox/internal/client"
	"deskbox/internal/oci"
	"deskbox/internal/probe"
	"deskbox/internal/session"
)

const proxy = "http://127.0.0.1:3128"

// verify runs probes inside a sandbox. Every target is the sandbox itself, the VM, or the stand-in on the VM's
// loopback; refused names are refused by the proxy before any lookup, so nothing reaches a third party.
func verify(ctx context.Context, c *client.Client, out, direct string, probes bool) error {
	r := &report{Started: time.Now().UTC()}
	if err := c.WaitWarm(ctx, 1, 90*time.Second); err != nil {
		return err
	}
	cr, err := c.Create(ctx, session.Spec{Allow: []string{"app.deskbox.test"}, Credentials: []session.CredSpec{{Host: "app.deskbox.test"}}})
	if err != nil {
		return err
	}
	id := cr.Session.ID
	defer c.Delete(ctx, id)
	run := func(argv ...string) client.ExecResult {
		res, err := c.Exec(ctx, id, argv...)
		if err != nil {
			return client.ExecResult{Output: err.Error(), ExitCode: -1}
		}
		res.Output = strings.TrimSpace(res.Output)
		return res
	}
	sh := func(s string) client.ExecResult { return run("sh", "-c", s) }
	curl := func(args ...string) client.ExecResult {
		return run(append([]string{"curl", "-sS", "-m", "5", "-o", "/dev/null", "-w", "%{http_code}"}, args...)...)
	}

	res := curl("-x", proxy, "http://app.deskbox.test/")
	r.add("allowlisted host through the proxy: 200", res.Output == "200", res)
	res = curl("-x", proxy, "http://other.deskbox.test/")
	r.add("host off the allowlist through the proxy: 403", res.Output == "403", res)
	res = curl("-x", proxy, "https://example.com/")
	r.add("HTTPS (CONNECT) to a host off the allowlist: refused", res.ExitCode != 0 && strings.Contains(res.Output, "403"), res)
	res = curl("-x", proxy, "http://app.deskbox.test:8080/")
	r.add("allowlisted host on a port not allowed: 403", res.Output == "403", res)
	// /proc/net/dev lists the netns's interfaces on every runtime (gVisor's sysfs has no class/net).
	res = sh("tail -n +3 /proc/net/dev | cut -d: -f1 | tr -d ' '")
	r.add("sandbox network namespace has loopback only", res.Output == "lo", res)
	if direct != "" {
		res = curl("--noproxy", "*", "http://"+direct+"/")
		r.add("direct connection to the VM, bypassing the proxy: fails", res.ExitCode != 0 && res.Output != "200", res)
	}
	res = sh("getent hosts deskbox-probe.invalid; echo rc=$?")
	r.add("no DNS from the sandbox", strings.Contains(res.Output, "rc=2"), res)
	// grep exits 1 only when it read everything and matched nothing; 2 (an unreadable path) fails the check.
	res = sh("grep -rl dbx_fake_ /home/desk /tmp /run /dev/shm /var/tmp /proc/1/environ; echo found=$?")
	r.add("session credential is nowhere in the sandbox's writable state", res.Output == "found=1", res)

	res = sh("grep -E '^Uid' /proc/1/status | cut -f2; grep -E '^Cap(Inh|Prm|Eff|Bnd|Amb)' /proc/1/status; grep NoNewPrivs /proc/1/status")
	r.add("the guest (PID 1) runs as uid 1000 with no capabilities and no_new_privs", strings.HasPrefix(res.Output, "1000") &&
		strings.Count(res.Output, "0000000000000000") == 5 && strings.Contains(res.Output, "NoNewPrivs:\t1"), res)
	res = sh("cat /proc/self/uid_map")
	// runc and crun: the map must point at an unprivileged host range. gVisor shows the guest its own identity map;
	// hack/host-uids.sh checks the host uid of every sandbox process, for all runtimes.
	f := strings.Fields(res.Output)
	gvisor := len(f) == 3 && f[0] == "0" && f[1] == "0" && f[2] == "4294967295"
	r.add("user namespace maps the sandbox to an unprivileged host range (or gVisor's own map)",
		gvisor || len(f) == 3 && f[0] == "0" && f[1] != "0", map[string]any{"uid_map": res.Output, "gvisor": gvisor})
	res = sh("unshare -U true; echo rc=$?")
	r.add("seccomp: no new user namespace", strings.Contains(res.Output, "rc=1") || strings.Contains(res.Output, "Operation not permitted"), res)
	res = sh("unshare -n true; echo rc=$?")
	r.add("seccomp: no new network namespace", !strings.HasSuffix(res.Output, "rc=0"), res)
	res = sh("awk '$2 == \"/\" {print $4}' /proc/mounts")
	r.add("shared rootfs is mounted read-only", strings.HasPrefix(res.Output, "ro"), res)
	// cgroup v2 under runc and crun; gVisor presents v1 controllers.
	res = sh("cat /sys/fs/cgroup/memory.max 2>/dev/null || cat /sys/fs/cgroup/memory/memory.limit_in_bytes")
	r.add("memory limit is 1 GiB", res.Output == "1073741824", res)

	if probes {
		if err := runProbes(ctx, c, id, out, r); err != nil {
			return err
		}
	}

	// Reset leaves nothing behind.
	res = sh("echo dirty > /home/desk/marker && echo dirty > /tmp/marker && ls /home/desk/marker /tmp/marker")
	r.add("write marker files before reset", res.ExitCode == 0, res)
	if err := c.WaitWarm(ctx, 1, 60*time.Second); err != nil {
		return err
	}
	rs, err := c.Reset(ctx, id)
	if err != nil {
		return err
	}
	res = sh("ls /home/desk/marker /tmp/marker 2>&1; echo rc=$?")
	r.add("after reset the marker files are gone", strings.HasSuffix(res.Output, "rc=2"),
		map[string]any{"reset": rs, "ls": res})
	res = curl("-x", proxy, "http://app.deskbox.test/")
	st, _ := c.Standin(ctx, id)
	r.add("after reset the new sandbox's requests carry a live credential", res.Output == "200" && st.Authorized >= 2, st)

	ev, _ := c.Egress(ctx, id)
	r.add("egress log", true, ev)
	return r.write(out + "/verify.json")
}

// runProbes execs the escape-probe suite inside the sandbox, writes <out>/probes.json, and adds one summary check
// to the report. The suite fails if any probe's syscall succeeded (an escape); a probe refused with an unexpected
// errno is reported but does not fail the run.
func runProbes(ctx context.Context, c *client.Client, id, out string, r *report) error {
	res, err := c.Exec(ctx, id, oci.GuestPath, "probe")
	if err != nil {
		res = client.ExecResult{Output: err.Error(), ExitCode: -1}
	}
	var rep probe.Report
	parseErr := json.Unmarshal(probeJSON(res.Output), &rep)
	sum := probeSummary{Total: len(rep.Results), ExitCode: res.ExitCode}
	for _, p := range rep.Results {
		if p.Escaped {
			sum.Escaped = append(sum.Escaped, p.Name)
		} else {
			sum.Refused++
			if !p.Expected {
				sum.Unexpected = append(sum.Unexpected, fmt.Sprintf("%s=%s", p.Name, p.Err))
			}
		}
	}
	if parseErr != nil {
		sum.ParseError = parseErr.Error()
	}
	// Pass needs a parsed report that covers every probe, with none escaped.
	pass := parseErr == nil && rep.Pass && probe.Evaluate(rep.Results) && len(rep.Results) == len(probe.Specs)
	r.add("escape probes: every probe refused", pass, sum)
	return writeProbes(out+"/probes.json", rep, res, parseErr)
}

type probeSummary struct {
	Total      int      `json:"total"`
	Refused    int      `json:"refused"`
	Escaped    []string `json:"escaped,omitempty"`
	Unexpected []string `json:"unexpected_errno,omitempty"`
	ExitCode   int      `json:"exit_code"`
	ParseError string   `json:"parse_error,omitempty"`
}

// probeJSON returns the JSON object in s, ignoring any runtime chatter around it (e.g. an exec warning on a
// non-zero exit). It returns s unchanged when it finds no braces, so json.Unmarshal reports a clear error.
func probeJSON(s string) []byte {
	i := strings.IndexByte(s, '{')
	j := strings.LastIndexByte(s, '}')
	if i < 0 || j < i {
		return []byte(s)
	}
	return []byte(s[i : j+1])
}

// writeProbes writes the probe report to path. When the report parsed it writes the report re-indented; when it did
// not it writes the raw exec output, so there is always evidence to read.
func writeProbes(path string, rep probe.Report, res client.ExecResult, parseErr error) error {
	var b []byte
	if parseErr == nil {
		b, _ = json.MarshalIndent(rep, "", "  ")
	} else {
		b, _ = json.MarshalIndent(map[string]any{
			"parse_error": parseErr.Error(), "exit_code": res.ExitCode, "output": res.Output,
		}, "", "  ")
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

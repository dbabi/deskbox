package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"deskbox/internal/client"
	"deskbox/internal/oci"
	"deskbox/internal/probe"
	"deskbox/internal/session"
)

const proxy = "http://127.0.0.1:3128"

// The browser's certificate store in the sandbox, the sandbox CA's name in it, and the restore message a microVM's
// guest keeps once restored from a snapshot (cmd/deskbox-guest).
const (
	nssdb         = "sql:/home/desk/.pki/nssdb"
	nssNick       = "deskbox"
	restoreRecord = "/home/desk/.pki/deskbox-restore.json"
)

// verify runs probes inside a sandbox. Every target is the sandbox itself, the VM, or the stand-in on the VM's
// loopback; refused names are refused by the proxy before any lookup, so nothing reaches a third party.
func verify(ctx context.Context, c *client.Client, out, direct string, probes bool) error {
	r := &report{Started: time.Now().UTC()}
	if err := c.WaitWarm(ctx, 1, 90*time.Second); err != nil {
		return err
	}
	h, err := c.Health(ctx)
	if err != nil {
		return err
	}
	// A Firecracker microVM is a VM, not a container: no user namespace, no cgroup inside, and a PID 1 that dropped
	// from root, which leaves it non-dumpable, so the session user can't read its /proc files. Its environment is the
	// kernel's, made from the boot command line, and /proc/cmdline shows that whole.
	fc := h.Runtime == "firecracker"
	pid1Env := "/proc/1/environ"
	if fc {
		pid1Env = "/proc/cmdline"
	}
	cr, err := c.Create(ctx, session.Spec{Allow: []string{"app.deskbox.test"}, Credentials: []session.CredSpec{{Host: "app.deskbox.test"}}})
	if err != nil {
		return err
	}
	id := cr.Session.ID
	defer c.Delete(ctx, id)
	runIn := func(id string, argv ...string) client.ExecResult {
		res, err := c.Exec(ctx, id, argv...)
		if err != nil {
			return client.ExecResult{Output: err.Error(), ExitCode: -1}
		}
		res.Output = strings.TrimSpace(res.Output)
		return res
	}
	run := func(argv ...string) client.ExecResult { return runIn(id, argv...) }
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
	res = sh("grep -rl dbx_fake_ /home/desk /tmp /run /dev/shm /var/tmp " + pid1Env + "; echo found=$?")
	r.add("session credential is nowhere in the sandbox's writable state", res.Output == "found=1", res)

	// HTTPS to a credential host. The proxy terminates TLS with a certificate from the sandbox's own CA; the guest
	// put that CA's certificate, given to it as an argument, in the browser's NSS store. curl is pointed at the same
	// certificate, taken from the store.
	res = sh("certutil -L -d " + nssdb)
	r.add("the sandbox's NSS store trusts its deskbox CA to issue TLS server certificates", nssTrusts(res.Output), res)
	stored := sh("certutil -L -d " + nssdb + " -n " + nssNick + " -a")
	args := sh(`tr '\0' '\n' </proc/1/cmdline`)
	given, kind := caArg(args.Output)
	// A clone of a snapshot: its arguments are its template's, and their CA went with the template.
	clone := fc && slices.Contains(strings.Split(args.Output, "\n"), "--snapshot")
	var first cloneState
	if clone {
		// Its own CA came on its restore port, and the guest kept that message as it came, but for its seed.
		rec, okind := restored(sh("cat " + restoreRecord).Output)
		r.add("the guest was given its CA's certificate on restore, no key, and it is the one in the NSS store; its "+
			"snapshot's, in its arguments, holds no key either and is not",
			rec.CA != nil && given != nil && bytes.Equal(rec.CA.Raw, pemDER(stored.Output)) && !bytes.Equal(given.Raw, rec.CA.Raw),
			map[string]any{"restore_message": okind, "ca_argument": kind, "nss": stored})
		first = readClone(ctx, c, sh)
	} else {
		r.add("the guest was given its CA's certificate, no key, and it is the one in the NSS store",
			given != nil && bytes.Equal(given.Raw, pemDER(stored.Output)), map[string]any{"ca_argument": kind, "nss": stored})
	}
	res = sh("certutil -L -d " + nssdb + " -n " + nssNick + " -a >/tmp/deskbox-ca.pem && " +
		"curl -sS -m 5 -o /dev/null -w '%{http_code}' -x " + proxy + " --cacert /tmp/deskbox-ca.pem https://app.deskbox.test/")
	st, _ := c.Standin(ctx, id)
	r.add("HTTPS to the credential host: the proxy's certificate chains to the sandbox's CA and the request carries a live credential",
		res.Output == "200" && st.HTTPSAuthorized >= 1, map[string]any{"curl": res, "standin": st})
	res = sh("certutil -K -d " + nssdb + "; grep -rl 'PRIVATE KEY' /home/desk /tmp /run /dev/shm /var/tmp /proc/1/cmdline " + pid1Env + "; echo found=$?")
	r.add("no private key in the sandbox: none in its NSS store, no PEM key in its writable state, arguments or environment",
		strings.Contains(res.Output, "no keys found") && strings.HasSuffix(res.Output, "found=1"), res)

	// HTTPS to an allowlisted host without a credential stays an opaque tunnel: the sandbox sees the stand-in's own
	// certificate, which its CA did not issue.
	opaque, err := c.Create(ctx, session.Spec{Allow: []string{"other.deskbox.test:443"}})
	if err != nil {
		return err
	}
	shIn := func(id string) func(string) client.ExecResult {
		return func(s string) client.ExecResult { return runIn(id, "sh", "-c", s) }
	}
	var clones []cloneState
	if clone {
		clones = []cloneState{first, readClone(ctx, c, shIn(opaque.Session.ID))}
	}
	own := runIn(opaque.Session.ID, "sh", "-c", "certutil -L -d "+nssdb+" -n "+nssNick+" -a >/tmp/deskbox-ca.pem && "+
		"curl -sS -m 5 -o /dev/null -w '%{http_code}' -x "+proxy+" --cacert /tmp/deskbox-ca.pem https://other.deskbox.test/")
	insecure := runIn(opaque.Session.ID, "curl", "-sS", "-m", "5", "-o", "/dev/null", "-w", "%{http_code}", "-k", "-x", proxy,
		"https://other.deskbox.test/")
	oev, _ := c.Egress(ctx, opaque.Session.ID)
	c.Delete(ctx, opaque.Session.ID)
	if clone {
		// Two clones of one snapshot, whose PID 1s have the same arguments: what must be each one's own, they have.
		clones, err = enoughClones(clones, func() (cloneState, error) {
			more, err := c.Create(ctx, session.Spec{})
			if err != nil {
				return cloneState{}, err
			}
			defer c.Delete(ctx, more.Session.ID)
			return readClone(ctx, c, shIn(more.Session.ID)), nil
		})
		if err != nil {
			return err
		}
		cloneChecks(r, clones)
	}
	tunnels, intercepted := 0, 0
	for _, e := range oev {
		if e.Method == "CONNECT" && e.Host == "other.deskbox.test" && e.Allowed {
			tunnels++
		}
		if e.Intercepted {
			intercepted++
		}
	}
	r.add("HTTPS to an allowlisted host without a credential is an opaque tunnel: its certificate is not from the sandbox's CA",
		(own.ExitCode == 60 || strings.Contains(own.Output, "SSL certificate problem")) && insecure.Output == "200" &&
			tunnels >= 1 && intercepted == 0,
		map[string]any{"with_sandbox_ca": own, "insecure": insecure, "egress": oev})

	res = sh("grep -E '^Uid' /proc/1/status | cut -f2; grep -E '^Cap(Inh|Prm|Eff|Bnd|Amb)' /proc/1/status; grep NoNewPrivs /proc/1/status")
	r.add("the guest (PID 1) runs as uid 1000 with no capabilities and no_new_privs", strings.HasPrefix(res.Output, "1000") &&
		strings.Count(res.Output, "0000000000000000") == 5 && strings.Contains(res.Output, "NoNewPrivs:\t1"), res)
	res = sh("cat /proc/self/uid_map")
	// runc and crun: the map must point at an unprivileged host range. gVisor shows the guest its own identity map;
	// hack/host-uids.sh checks the host uid of every sandbox process, for all runtimes.
	f := strings.Fields(res.Output)
	identity := len(f) == 3 && f[0] == "0" && f[1] == "0" && f[2] == "4294967295"
	if fc {
		// A microVM's kernel is its own, so the sandbox is in that kernel's first user namespace; on the host its VMM
		// runs as the sandbox's unprivileged uid (host-uids.txt).
		boot := sh("cat /proc/cmdline; uname -r")
		r.add("a microVM: a kernel of its own, booted with deskbox-guest as init, the sandbox in its first user namespace",
			identity && strings.Contains(boot.Output, " -- --microvm "), map[string]any{"uid_map": res.Output, "boot": boot})
	} else {
		r.add("user namespace maps the sandbox to an unprivileged host range (or gVisor's own map)",
			identity || len(f) == 3 && f[0] == "0" && f[1] != "0", map[string]any{"uid_map": res.Output, "gvisor": identity})
	}
	res = sh("unshare -U true; echo rc=$?")
	r.add("seccomp: no new user namespace", strings.Contains(res.Output, "rc=1") || strings.Contains(res.Output, "Operation not permitted"), res)
	res = sh("unshare -n true; echo rc=$?")
	r.add("seccomp: no new network namespace", !strings.HasSuffix(res.Output, "rc=0"), res)
	res = sh("awk '$2 == \"/\" {print $4}' /proc/mounts")
	if fc {
		// The drive too: Firecracker opens the image read-only, so not even the guest's root could write it.
		drive := sh("cat /sys/block/vda/ro")
		r.add("shared rootfs is mounted read-only, from a read-only drive", strings.HasPrefix(res.Output, "ro") &&
			drive.Output == "1", map[string]any{"mount": res, "vda_ro": drive})
		// The VM's memory is the limit: 1 GiB, less what the kernel keeps for itself.
		res = sh("awk '/^MemTotal:/ {print $2}' /proc/meminfo")
		kb, _ := strconv.Atoi(res.Output)
		r.add("memory limit is 1 GiB: the microVM's own memory", kb > 7<<17 && kb <= 1<<20, res)
	} else {
		r.add("shared rootfs is mounted read-only", strings.HasPrefix(res.Output, "ro"), res)
		// cgroup v2 under runc and crun; gVisor presents v1 controllers.
		res = sh("cat /sys/fs/cgroup/memory.max 2>/dev/null || cat /sys/fs/cgroup/memory/memory.limit_in_bytes")
		r.add("memory limit is 1 GiB", res.Output == "1073741824", res)
	}
	if fc {
		// A container's pids limit is its cgroup's, which the runtime sets. A microVM's cgroup holds only the VMM, so
		// the guest sets the session user's RLIMIT_NPROC instead: that user owns every task of the sandbox.
		res = sh("grep '^Max processes' /proc/self/limits")
		r.add("pids limit is 1024: the session user's RLIMIT_NPROC", strings.Join(strings.Fields(res.Output), " ") ==
			"Max processes 1024 1024 processes", res)
	}
	// Scope 1: the VM's kernel has it for runc and crun (DECISIONS.md 21), gVisor has it of its own, and a microVM's
	// guest sets it in its kernel.
	res = sh("cat /proc/sys/kernel/yama/ptrace_scope")
	r.add("ptrace: Yama scope 1, so a process may trace only its own descendants", res.Output == "1", res)

	if probes {
		if err := runProbes(ctx, c, id, out, r); err != nil {
			return err
		}
	}

	// Reset leaves nothing behind.
	res = sh("echo dirty > /home/desk/marker && echo dirty > /tmp/marker && ls /home/desk/marker /tmp/marker")
	r.add("write marker files before reset", res.ExitCode == 0, res)
	st, _ = c.Standin(ctx, id)
	authorized := st.Authorized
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
	st, _ = c.Standin(ctx, id)
	r.add("after reset the new sandbox's requests carry a live credential", res.Output == "200" && st.Authorized > authorized, st)
	fresh := sh("certutil -L -d " + nssdb + " -n " + nssNick + " -a")
	before, after := pemDER(stored.Output), pemDER(fresh.Output)
	r.add("after reset the sandbox has a new CA", before != nil && after != nil && !bytes.Equal(before, after),
		map[string]any{"before": stored.Output, "after": fresh.Output})

	ev, _ := c.Egress(ctx, id)
	r.add("egress log", true, ev)
	return r.write(out + "/verify.json")
}

// nssTrusts is whether certutil -L output lists the deskbox CA as trusted for TLS servers (trust flags C,,).
func nssTrusts(list string) bool {
	for _, l := range strings.Split(list, "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == nssNick && f[1] == "C,," {
			return true
		}
	}
	return false
}

// pemDER is the first certificate in PEM text, or nil.
func pemDER(s string) []byte {
	b, _ := pem.Decode([]byte(s))
	if b == nil || b.Type != "CERTIFICATE" {
		return nil
	}
	return b.Bytes
}

// caArg is the certificate in the guest's --ca argument (one argument per line), and what the argument held. A
// private key in any encoding Go reads is refused, even if a certificate came with it.
func caArg(cmdline string) (*x509.Certificate, string) {
	for _, a := range strings.Split(cmdline, "\n") {
		if v, ok := strings.CutPrefix(a, "--ca="); ok {
			return caCert(v)
		}
	}
	return nil, "no --ca argument"
}

// cloneRecord is what a clone kept of its restore message (cmd/deskbox-guest): its CA's certificate, the host's clock,
// to which it set its own, and the clock it resumed with, its snapshot's. The seed stays out of it.
type cloneRecord struct {
	CA       *x509.Certificate
	Time     time.Time
	ClockWas time.Time
}

// restored reads the record a clone kept, and says what it held. It must hold the CA's certificate and the two times,
// and nothing else: no key, and no seed.
func restored(record string) (cloneRecord, string) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(record), &m); err != nil {
		return cloneRecord{}, "no restore message"
	}
	var rec cloneRecord
	var ca string
	if len(m) != 3 || json.Unmarshal(m["ca"], &ca) != nil || json.Unmarshal(m["time"], &rec.Time) != nil ||
		json.Unmarshal(m["clock_was"], &rec.ClockWas) != nil {
		return cloneRecord{}, fmt.Sprintf("a restore message with fields %v", slices.Sorted(maps.Keys(m)))
	}
	var kind string
	if rec.CA, kind = caCert(ca); rec.CA == nil {
		return cloneRecord{}, kind
	}
	return rec, kind
}

// vmFork is what a guest kernel logs when it reseeds its random number generator at a new VM generation ID, which
// Firecracker gives each restored VM (VMGenID).
const vmFork = "crng reseeded due to virtual machine fork"

// cloneScript prints, one key=value a line, what verify compares between two clones of one snapshot: PID 1's
// arguments, which are its template's; the kernel's random output, boot ID and reseeds at a new VM generation ID;
// chromium's browser process, its PID and start in clock ticks since boot; the session user's try at setting the
// clock; and the clock, last, so that deskboxd's clock, read as the exec returns, is close to it.
const cloneScript = `echo "template=$(tr '\0' ' ' </proc/1/cmdline | sha256sum | cut -c1-16)"
echo "uuid=$(cat /proc/sys/kernel/random/uuid)"
echo "boot_id=$(cat /proc/sys/kernel/random/boot_id)"
echo "urandom=$(head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n')"
echo "vm_forks=$(dmesg | grep -c '` + vmFork + `')"
p=$(pgrep -o -x chromium); echo "browser=$p $(cut -d' ' -f22 /proc/$p/stat)"
s=$(date -s "@$(date +%s)" 2>&1 >/dev/null); echo "set_clock=rc=$? $s"
echo "clock=$(date +%s.%N)"`

// cloneState is what verify reads in a clone: cloneScript's output, deskboxd's clock just after, and the clock the
// clone resumed with and the host's it was set to, from its restore record.
type cloneState struct {
	Template      string    `json:"template"`
	UUID          string    `json:"uuid"`
	BootID        string    `json:"boot_id"`
	Random        string    `json:"urandom"`
	VMForks       int       `json:"vm_forks"`
	Browser       string    `json:"browser"`
	SetClock      string    `json:"set_clock"`
	Clock         time.Time `json:"clock"`
	Deskboxd      time.Time `json:"deskboxd_clock"` // to the second, from an HTTP Date
	Resumed       time.Time `json:"resumed_at"`
	Set           time.Time `json:"set_to"`
	ResumedBehind string    `json:"resumed_behind"`
}

// parseClone reads cloneScript's output. What it can't read stays empty, and fails the checks.
func parseClone(out string) cloneState {
	var x cloneState
	for _, l := range strings.Split(out, "\n") {
		k, v, _ := strings.Cut(l, "=")
		switch k {
		case "template":
			x.Template = v
		case "uuid":
			x.UUID = v
		case "boot_id":
			x.BootID = v
		case "urandom":
			x.Random = v
		case "vm_forks":
			x.VMForks, _ = strconv.Atoi(v)
		case "browser":
			x.Browser = v
		case "set_clock":
			x.SetClock = v
		case "clock":
			sec, ns, _ := strings.Cut(v, ".")
			s, err := strconv.ParseInt(sec, 10, 64)
			n, nerr := strconv.ParseInt(ns, 10, 64)
			if err == nil && nerr == nil && len(ns) == 9 {
				x.Clock = time.Unix(s, n).UTC()
			}
		}
	}
	return x
}

// readClone reads a clone's state with sh, which runs a shell command in it.
func readClone(ctx context.Context, c *client.Client, sh func(string) client.ExecResult) cloneState {
	x := parseClone(sh(cloneScript).Output)
	x.Deskboxd, _ = c.Clock(ctx)
	rec, _ := restored(sh("cat " + restoreRecord).Output)
	x.Resumed, x.Set = rec.ClockWas, rec.Time
	x.ResumedBehind = rec.Time.Sub(rec.ClockWas).Round(time.Millisecond).String()
	return x
}

// clockSkew is how far a clone's clock may read from deskboxd's: the exec's way back, and a Date's lost fraction.
const clockSkew = 5 * time.Second

// oneSnapshot is whether two of clones come from one snapshot: their PID 1s have the same arguments, which hold their
// template's own CA.
func oneSnapshot(clones []cloneState) bool {
	for i, a := range clones {
		for _, b := range clones[i+1:] {
			if a.Template != "" && a.Template == b.Template {
				return true
			}
		}
	}
	return false
}

// enoughClones is clones, and one more from more unless two of them come from one snapshot already. A pool sandbox
// waits for its claim however long, while deskboxd retakes the snapshot every 15 minutes: the first session's clone
// can be from the snapshot before, and the next session's from the new one, as is one more.
func enoughClones(clones []cloneState, more func() (cloneState, error)) ([]cloneState, error) {
	if oneSnapshot(clones) {
		return clones, nil
	}
	x, err := more()
	if err != nil {
		return nil, err
	}
	return append(clones, x), nil
}

// cloneChecks adds what clones must show: two of them from one snapshot, and randomness from the kernel of each one's
// own, from kernels that each reseeded at its restore; and each the host's clock, which the session user can't set.
// What their processes made before the snapshot stays the template's, chromium's among it (SECURITY.md).
func cloneChecks(r *report, clones []cloneState) {
	random := oneSnapshot(clones)
	for i, a := range clones {
		random = random && len(a.UUID) == 36 && len(a.BootID) == 36 && len(a.Random) == 64 && a.VMForks == 1
		for _, b := range clones[i+1:] {
			random = random && a.UUID != b.UUID && a.BootID != b.BootID && a.Random != b.Random
		}
	}
	r.add("two clones of one snapshot draw their own randomness from the kernel: each kernel reseeded at its restore "+
		"(VMGenID), and their random UUIDs, boot IDs and urandom bytes differ", random, clones)
	clock := len(clones) > 0
	for _, x := range clones {
		clock = clock && !x.Set.IsZero() && !x.Resumed.IsZero() && !x.Clock.IsZero() && !x.Deskboxd.IsZero() &&
			x.Clock.Sub(x.Deskboxd).Abs() <= clockSkew && strings.HasPrefix(x.SetClock, "rc=1 ") &&
			strings.Contains(x.SetClock, "not permitted")
	}
	r.add(fmt.Sprintf("each clone's clock is deskboxd's, set at its restore, not its snapshot's: within %v of "+
		"deskboxd's, and the session user can't set it", clockSkew), clock, clones)
}

// caCert is the CA certificate in b64, base64 DER, and what b64 held.
func caCert(b64 string) (*x509.Certificate, string) {
	der, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, "not base64"
	}
	if _, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		return nil, "a private key"
	}
	if _, err := x509.ParseECPrivateKey(der); err == nil {
		return nil, "a private key"
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil || !cert.IsCA {
		return nil, "not a CA certificate"
	}
	return cert, "CA certificate " + cert.Subject.CommonName
}

// runProbes execs the escape-probe suite inside the sandbox, writes <out>/probes.json, and adds one summary check
// to the report. The check fails if any probe escaped, could not run, or was refused by an errno outside its Want.
func runProbes(ctx context.Context, c *client.Client, id, out string, r *report) error {
	res, err := c.Exec(ctx, id, oci.GuestPath, "probe")
	if err != nil {
		res = client.ExecResult{Output: err.Error(), ExitCode: -1}
	}
	var rep probe.Report
	parseErr := json.Unmarshal(probeJSON(res.Output), &rep)
	sum := probeSummarize(rep, res.ExitCode, parseErr)
	r.add("escape probes: every probe refused as expected", probeVerdict(rep, parseErr, len(probe.Specs)), sum)
	return writeProbes(out+"/probes.json", rep, res, parseErr)
}

// probeVerdict is the host's pass rule for a probe run: the report parsed, it covers every probe in the table, and
// Evaluate passes (no escape, no probe error, and every probe refused by an errno in its Want).
func probeVerdict(rep probe.Report, parseErr error, nSpecs int) bool {
	return parseErr == nil && len(rep.Results) == nSpecs && probe.Evaluate(rep.Results)
}

// probeSummarize classifies each probe result for the verify report: escaped, errored (could not run), refused
// with an unexpected errno, or a clean refusal (counted).
func probeSummarize(rep probe.Report, exitCode int, parseErr error) probeSummary {
	sum := probeSummary{Total: len(rep.Results), ExitCode: exitCode}
	for _, p := range rep.Results {
		switch {
		case p.Escaped:
			sum.Escaped = append(sum.Escaped, p.Name)
		case p.Error != "":
			sum.Errored = append(sum.Errored, fmt.Sprintf("%s: %s", p.Name, p.Error))
		case !p.Expected:
			sum.Unexpected = append(sum.Unexpected, fmt.Sprintf("%s=%s", p.Name, p.Err))
		default:
			sum.Refused++
		}
	}
	if parseErr != nil {
		sum.ParseError = parseErr.Error()
	}
	return sum
}

type probeSummary struct {
	Total      int      `json:"total"`
	Refused    int      `json:"refused"`
	Escaped    []string `json:"escaped,omitempty"`
	Unexpected []string `json:"unexpected_errno,omitempty"`
	Errored    []string `json:"errored,omitempty"`
	ExitCode   int      `json:"exit_code"`
	ParseError string   `json:"parse_error,omitempty"`
}

// probeJSON returns the probe report object from s. The guest prints the report as one compact JSON line, so take
// the last line that is itself a JSON object and ignore exec chatter on other lines (e.g. an exec warning on a
// non-zero exit, which may itself contain braces). It returns s unchanged when no such line is found, so
// json.Unmarshal reports a clear error on truncated or empty output.
func probeJSON(s string) []byte {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if len(t) >= 2 && t[0] == '{' && t[len(t)-1] == '}' {
			return []byte(t)
		}
	}
	return []byte(s)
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

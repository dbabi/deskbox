package main

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"deskbox/internal/egress"
	"deskbox/internal/probe"
)

// TestProbeJSON checks the report is pulled out of untrusted combined exec output: chatter before or after the
// object is dropped, and malformed output is returned unchanged so json.Unmarshal reports a clear error.
func TestProbeJSON(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"plain", `{"pass":true}`, `{"pass":true}`},
		{"leading chatter", "exec warning\n{\"pass\":true}", `{"pass":true}`},
		{"trailing chatter", "{\"pass\":true}\nWARN later", `{"pass":true}`},
		{"both sides", "note {x}\n{\"a\":{\"b\":1}}\ntail", `{"a":{"b":1}}`},
		{"no braces", "command not found", "command not found"},
		{"truncated: no closing brace", `{"pass":tr`, `{"pass":tr`},
	}
	for _, c := range cases {
		if got := string(probeJSON(c.in)); got != c.want {
			t.Errorf("%s: probeJSON(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

func TestProbeVerdict(t *testing.T) {
	good := []probe.Result{{Name: "a", Expected: true}, {Name: "b", Expected: true}}

	if !probeVerdict(probe.Report{Results: good}, nil, len(good)) {
		t.Error("parsed, full coverage, all refused-as-expected should pass")
	}
	if probeVerdict(probe.Report{Results: good}, errParse, len(good)) {
		t.Error("a parse error must fail")
	}
	if probeVerdict(probe.Report{Results: good}, nil, len(good)+1) {
		t.Error("a report missing a probe (short coverage) must fail")
	}
	escaped := []probe.Result{{Name: "a", Expected: true}, {Name: "b", Escaped: true}}
	if probeVerdict(probe.Report{Results: escaped}, nil, len(escaped)) {
		t.Error("an escape must fail")
	}
	errored := []probe.Result{{Name: "a", Expected: true}, {Name: "b", Error: "panic: x"}}
	if probeVerdict(probe.Report{Results: errored}, nil, len(errored)) {
		t.Error("a probe error must fail")
	}
	unexpected := []probe.Result{{Name: "a", Expected: true}, {Name: "b", Errno: probe.EINVAL}}
	if probeVerdict(probe.Report{Results: unexpected}, nil, len(unexpected)) {
		t.Error("a refusal with an unexpected errno must fail")
	}
}

func TestProbeSummarize(t *testing.T) {
	rep := probe.Report{Results: []probe.Result{
		{Name: "ok", Expected: true},
		{Name: "esc", Escaped: true},
		{Name: "err", Error: "no path"},
		{Name: "weird", Err: "EINVAL"},
	}}
	sum := probeSummarize(rep, 1, nil)
	if sum.Total != 4 || sum.Refused != 1 {
		t.Errorf("total/refused: %+v", sum)
	}
	if len(sum.Escaped) != 1 || sum.Escaped[0] != "esc" {
		t.Errorf("escaped: %+v", sum.Escaped)
	}
	if len(sum.Errored) != 1 || sum.Errored[0] != "err: no path" {
		t.Errorf("errored: %+v", sum.Errored)
	}
	if len(sum.Unexpected) != 1 || sum.Unexpected[0] != "weird=EINVAL" {
		t.Errorf("unexpected: %+v", sum.Unexpected)
	}
	if sum := probeSummarize(probe.Report{}, -1, errParse); sum.ParseError == "" {
		t.Error("a parse error should be recorded in the summary")
	}
}

// errParse stands in for a json.Unmarshal error.
var errParse = errors.New("unexpected end of JSON input")

func TestNSSTrusts(t *testing.T) {
	list := "\nCertificate Nickname                                         Trust Attributes\n" +
		"                                                             SSL,S/MIME,JAR/XPI\n\n" +
		"deskbox                                                      C,,  \n"
	if !nssTrusts(list) {
		t.Error("deskbox C,, not seen")
	}
	for _, l := range []string{"deskbox   ,,", "deskbox   c,,", "other   C,,", "", "certutil: function failed"} {
		if nssTrusts(l) {
			t.Errorf("%q read as trusted", l)
		}
	}
}

func TestCAArg(t *testing.T) {
	ca, err := egress.NewCA("deskbox dbx-1")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Leaf("app.test")
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString
	args := func(ca string) string { return "/opt/deskbox/deskbox-guest\n--width=1280\n--height=800\n--ca=" + ca }
	if c, kind := caArg(args(b64(ca.Cert.Raw))); c == nil || !c.Equal(ca.Cert) || !strings.Contains(kind, "dbx-1") {
		t.Fatalf("certificate: %v %q", c, kind)
	}
	for name, cmdline := range map[string]string{
		"key": args(b64(key)), "leaf": args(b64(leaf.Certificate[0])), "junk": args("!!"), "none": "/opt/deskbox/deskbox-guest",
	} {
		if c, kind := caArg(cmdline); c != nil {
			t.Errorf("%s: accepted (%s)", name, kind)
		}
	}
	if c, kind := caArg(args(b64(key))); c != nil || kind != "a private key" {
		t.Errorf("key read as %q", kind)
	}
}

// A clone's record of its restore message must hold its CA's certificate and the two times, and nothing else: no key,
// no seed.
func TestRestored(t *testing.T) {
	ca, err := egress.NewCA("deskbox dbx-2")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := ca.Leaf("app.test")
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(leaf.PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString
	times := `,"time":"2026-11-30T22:51:12.019876547Z","clock_was":"2026-11-30T22:44:32.653054586Z"`
	rec, kind := restored(`{"ca":"` + b64(ca.Cert.Raw) + `"` + times + `}`)
	if rec.CA == nil || !rec.CA.Equal(ca.Cert) || !strings.Contains(kind, "dbx-2") ||
		rec.Time.Sub(rec.ClockWas) != 6*time.Minute+39*time.Second+366821961*time.Nanosecond {
		t.Fatalf("record: %+v %q", rec, kind)
	}
	for name, record := range map[string]string{
		"key":       `{"ca":"` + b64(key) + `"` + times + `}`,
		"a key too": `{"ca":"` + b64(ca.Cert.Raw) + `","key":"` + b64(key) + `"` + times + `}`,
		"the seed":  `{"ca":"` + b64(ca.Cert.Raw) + `","seed":"AQI="` + times + `}`,
		"leaf":      `{"ca":"` + b64(leaf.Certificate[0]) + `"` + times + `}`,
		"no times":  `{"ca":"` + b64(ca.Cert.Raw) + `"}`,
		"a seed, not a time": `{"ca":"` + b64(ca.Cert.Raw) + `","seed":"AQI=",` +
			`"clock_was":"2026-11-30T22:44:32.653054586Z"}`,
		"not a time":   `{"ca":"` + b64(ca.Cert.Raw) + `","time":1,"clock_was":"2026-11-30T22:44:32Z"}`,
		"no CA":        `{}`,
		"not a string": `{"ca":1` + times + `}`,
		"no message":   "cat: /home/desk/.pki/deskbox-restore.json: No such file or directory",
	} {
		if rec, kind := restored(record); rec.CA != nil || !rec.Time.IsZero() {
			t.Errorf("%s: accepted (%s)", name, kind)
		}
	}
}

// What cloneScript prints in a clone, as the deskbox VM's showed it.
const cloneOut = `template=5f0c1d2e3a4b5c6d
uuid=c5459adc-2232-4cb8-9034-c3647b835dc7
boot_id=3b23f6ae-a126-4249-89aa-7381af87e2fd
urandom=894eb8e487efc1913eb841632652da34894eb8e487efc1913eb841632652da34
vm_forks=1
browser=214 196
set_clock=rc=1 date: cannot set date: Operation not permitted
clock=1796079072.019876547`

func TestParseClone(t *testing.T) {
	x := parseClone(cloneOut)
	if x.Template != "5f0c1d2e3a4b5c6d" || x.UUID != "c5459adc-2232-4cb8-9034-c3647b835dc7" || len(x.Random) != 64 ||
		x.BootID != "3b23f6ae-a126-4249-89aa-7381af87e2fd" || x.VMForks != 1 || x.Browser != "214 196" ||
		!strings.HasPrefix(x.SetClock, "rc=1 ") || !x.Clock.Equal(time.Unix(1796079072, 19876547)) {
		t.Errorf("%+v", x)
	}
	// A clock that is not seconds and nanoseconds is none; so is a failed exec's output.
	for _, out := range []string{"clock=1796079072.0198", "clock=now", "deskbox: exec: no session"} {
		if x := parseClone(out); !x.Clock.IsZero() || x.UUID != "" {
			t.Errorf("%q: %+v", out, x)
		}
	}
}

// testClone is a clone as cloneScript showed it in the deskbox VM, its clock set a minute after its snapshot and read
// 6 minutes later, then changed by edit.
func testClone(edit func(*cloneState)) cloneState {
	x := parseClone(cloneOut)
	x.Deskboxd = x.Clock.Truncate(time.Second)
	x.Set, x.Resumed = x.Clock.Add(-time.Minute), x.Clock.Add(-7*time.Minute)
	if edit != nil {
		edit(&x)
	}
	return x
}

// otherRandom gives a clone randomness of its own.
func otherRandom(x *cloneState) {
	x.UUID, x.BootID = "91ea6459-8d0a-4e7d-9273-f92a9a6312d7", "e47fa3f7-eb37-4f3c-b490-c70042ffda8b"
	x.Random = strings.Repeat("1c", 32)
}

// ofSecond and alsoOfSecond make two clones, each with randomness of its own, of a snapshot other than cloneOut's.
func ofSecond(x *cloneState) { otherRandom(x); x.Template = "77d0c1d2e3a4b5c6" }

func alsoOfSecond(x *cloneState) {
	x.Template, x.UUID, x.BootID = "77d0c1d2e3a4b5c6", "0b9e2f4c-3d6a-4a8e-9c1b-5f7d2e8a6b40", "6a1c9e3b-7f2d-4b5e-8a0c-2d4f6b8e1a3c"
	x.Random = strings.Repeat("2d", 32)
}

// passes is how cloneChecks judges clones, check by check.
func passes(clones ...cloneState) []bool {
	r := &report{}
	cloneChecks(r, clones)
	var got []bool
	for _, c := range r.Checks {
		got = append(got, c.Pass)
	}
	return got
}

// Clones pass only if two of them come from one snapshot, each draws randomness of its own from a kernel that
// reseeded at its restore, and each has the host's clock, which the session user could not set.
func TestCloneChecks(t *testing.T) {
	if got := passes(testClone(nil), testClone(otherRandom)); !slices.Equal(got, []bool{true, true}) {
		t.Fatalf("two clones of their own: %v", got)
	}
	for name, c := range map[string]struct {
		edit func(*cloneState)
		want []bool
	}{
		"the same uuid":    {func(x *cloneState) { otherRandom(x); x.UUID = "c5459adc-2232-4cb8-9034-c3647b835dc7" }, []bool{false, true}},
		"the same boot id": {func(x *cloneState) { otherRandom(x); x.BootID = "3b23f6ae-a126-4249-89aa-7381af87e2fd" }, []bool{false, true}},
		"the same bytes":   {func(x *cloneState) { otherRandom(x); x.Random = parseClone(cloneOut).Random }, []bool{false, true}},
		"no reseed":        {func(x *cloneState) { otherRandom(x); x.VMForks = 0 }, []bool{false, true}},
		// Clones of two snapshots alone: nothing shows that one snapshot's clones draw randomness of their own.
		"another snapshot":    {func(x *cloneState) { otherRandom(x); x.Template = "0000000000000000" }, []bool{false, true}},
		"nothing read":        {func(x *cloneState) { *x = cloneState{} }, []bool{false, false}},
		"the snapshot's time": {func(x *cloneState) { otherRandom(x); x.Clock = x.Clock.Add(-6 * time.Minute) }, []bool{true, false}},
		"never set":           {func(x *cloneState) { otherRandom(x); x.Set = time.Time{} }, []bool{true, false}},
		"no deskboxd clock":   {func(x *cloneState) { otherRandom(x); x.Deskboxd = time.Time{} }, []bool{true, false}},
		"the user set it":     {func(x *cloneState) { otherRandom(x); x.SetClock = "rc=0 " }, []bool{true, false}},
	} {
		if got := passes(testClone(nil), testClone(c.edit)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	// A third clone, from the second one's snapshot: those two must differ, and so must every other pair.
	for name, c := range map[string]struct {
		edit func(*cloneState)
		want []bool
	}{
		"of the second's snapshot":       {alsoOfSecond, []bool{true, true}},
		"with the second's bytes":        {func(x *cloneState) { alsoOfSecond(x); x.Random = strings.Repeat("1c", 32) }, []bool{false, true}},
		"with the first's uuid":          {func(x *cloneState) { alsoOfSecond(x); x.UUID = "c5459adc-2232-4cb8-9034-c3647b835dc7" }, []bool{false, true}},
		"of a third snapshot":            {func(x *cloneState) { alsoOfSecond(x); x.Template = "1111111111111111" }, []bool{false, true}},
		"of the second's, clock not set": {func(x *cloneState) { alsoOfSecond(x); x.Set = time.Time{} }, []bool{true, false}},
	} {
		if got := passes(testClone(nil), testClone(ofSecond), testClone(c.edit)); !slices.Equal(got, c.want) {
			t.Errorf("a third clone %s: %v, want %v", name, got, c.want)
		}
	}
}

// verify takes one more clone when its first two come from two snapshots, as the pool's and the next session's do once
// the snapshot was retaken while the pool's waited, and only then; a clone it can't have fails verify.
func TestEnoughClones(t *testing.T) {
	s1, s2, extra := testClone(nil), testClone(ofSecond), testClone(alsoOfSecond)
	calls := 0
	more := func(x cloneState, err error) func() (cloneState, error) {
		return func() (cloneState, error) { calls++; return x, err }
	}
	got, err := enoughClones([]cloneState{s1, testClone(otherRandom)}, more(extra, nil))
	if err != nil || len(got) != 2 || calls != 0 {
		t.Errorf("clones of one snapshot: %d clones, %d more, %v", len(got), calls, err)
	}
	if got := passes(s1, s2); !slices.Equal(got, []bool{false, true}) {
		t.Fatalf("clones of two snapshots, without one more: %v", got)
	}
	got, err = enoughClones([]cloneState{s1, s2}, more(extra, nil))
	if err != nil || len(got) != 3 || calls != 1 || !slices.Equal(passes(got...), []bool{true, true}) {
		t.Errorf("clones of two snapshots: %d clones, %d more, %v; checks %v", len(got), calls, err, passes(got...))
	}
	if _, err := enoughClones([]cloneState{s1, s2}, more(cloneState{}, errors.New("session: too many sessions"))); err == nil {
		t.Error("a clone verify could not have passed")
	}
}

func TestPEMDER(t *testing.T) {
	ca, err := egress.NewCA("deskbox test")
	if err != nil {
		t.Fatal(err)
	}
	p := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw})
	if got := pemDER(string(p)); string(got) != string(ca.Cert.Raw) {
		t.Error("certificate not read")
	}
	if pemDER("certutil: could not find certificate") != nil || pemDER(string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1}}))) != nil {
		t.Error("read something that is not a certificate")
	}
}

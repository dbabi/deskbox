package main

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"strings"
	"testing"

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

// A clone's restore message must hold its CA's certificate and nothing else.
func TestRestoredCA(t *testing.T) {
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
	if c, kind := restoredCA(`{"ca":"` + b64(ca.Cert.Raw) + `"}`); c == nil || !c.Equal(ca.Cert) || !strings.Contains(kind, "dbx-2") {
		t.Fatalf("certificate: %v %q", c, kind)
	}
	for name, record := range map[string]string{
		"key":          `{"ca":"` + b64(key) + `"}`,
		"a key too":    `{"ca":"` + b64(ca.Cert.Raw) + `","key":"` + b64(key) + `"}`,
		"leaf":         `{"ca":"` + b64(leaf.Certificate[0]) + `"}`,
		"no CA":        `{}`,
		"not a string": `{"ca":1}`,
		"no message":   "cat: /home/desk/.pki/deskbox-restore.json: No such file or directory",
	} {
		if c, kind := restoredCA(record); c != nil {
			t.Errorf("%s: accepted (%s)", name, kind)
		}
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

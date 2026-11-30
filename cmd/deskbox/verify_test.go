package main

import (
	"errors"
	"testing"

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

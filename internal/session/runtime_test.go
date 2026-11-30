package session

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeBin writes a stand-in runtime CLI that logs its args and fails on demand.
func fakeBin(t *testing.T, script string) (OCI, string) {
	t.Helper()
	dir := t.TempDir()
	logf := filepath.Join(dir, "args")
	bin := filepath.Join(dir, "rt")
	body := "#!/bin/sh\necho \"$@\" >> " + logf + "\n" + script + "\n"
	if err := os.WriteFile(bin, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return OCI{Bin: bin, Root: "/state", Flags: []string{"--g"}, ExecFlags: []string{"--no-new-privs"}}, logf
}

func lines(t *testing.T, p string) []string {
	b, _ := os.ReadFile(p)
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestOCIStart(t *testing.T) {
	o, logf := fakeBin(t, "exit 0")
	var out bytes.Buffer
	if err := o.Start(context.Background(), "dbx-1", "/b", &out); err != nil {
		t.Fatal(err)
	}
	got := lines(t, logf)
	if len(got) != 2 || got[0] != "--root /state --g create --bundle /b dbx-1" || got[1] != "--root /state --g start dbx-1" {
		t.Fatalf("calls %q", got)
	}
}

func TestOCIStartFailCleansUp(t *testing.T) {
	o, logf := fakeBin(t, `case "$4" in start) echo nope >&2; exit 1;; esac`)
	err := o.Start(context.Background(), "dbx-1", "/b", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err %v", err)
	}
	got := lines(t, logf)
	if got[len(got)-1] != "--root /state --g delete --force dbx-1" {
		t.Fatalf("no cleanup after failed start: %q", got)
	}
}

func TestOCIKillGone(t *testing.T) {
	o, _ := fakeBin(t, `echo "container does not exist" >&2; exit 1`)
	if err := o.Kill("dbx-1"); err != nil {
		t.Fatalf("kill of a gone sandbox: %v", err)
	}
	o, _ = fakeBin(t, `echo "disk on fire" >&2; exit 1`)
	if err := o.Kill("dbx-1"); err == nil {
		t.Fatal("real delete failure hidden")
	}
}

func TestOCIExec(t *testing.T) {
	o, logf := fakeBin(t, "echo out; exit 3")
	out, err := o.Exec(context.Background(), "dbx-1", []string{"id", "-u"})
	if err == nil || string(out) != "out\n" {
		t.Fatalf("exec %q %v", out, err)
	}
	if got := lines(t, logf); got[0] != "--root /state --g exec --user 1000:1000 --no-new-privs dbx-1 id -u" {
		t.Fatalf("args %q", got)
	}
}

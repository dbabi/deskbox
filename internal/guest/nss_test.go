package guest

import (
	"bytes"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deskbox/internal/egress"
)

func testCA(t *testing.T) *egress.CA {
	t.Helper()
	ca, err := egress.NewCA("deskbox test")
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func TestTrustCA(t *testing.T) {
	ca := testCA(t)
	home := t.TempDir()
	var calls [][]string
	var added []byte
	err := TrustCA(home, ca.Cert.Raw, func(args ...string) error {
		calls = append(calls, args)
		if args[0] == "-A" {
			added, _ = os.ReadFile(args[len(args)-1])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	db := "sql:" + filepath.Join(home, ".pki", "nssdb")
	if len(calls) != 2 || !slices.Equal(calls[0], []string{"-N", "-d", db, "--empty-password"}) ||
		!slices.Equal(calls[1][:7], []string{"-A", "-d", db, "-n", "deskbox", "-t", "C,,"}) || calls[1][7] != "-i" {
		t.Fatalf("certutil calls %q", calls)
	}
	if !bytes.Equal(added, ca.Cert.Raw) {
		t.Fatal("certutil -A read something other than the CA certificate")
	}
	if _, err := os.Stat(calls[1][8]); !os.IsNotExist(err) {
		t.Errorf("temporary certificate file left behind: %v", err)
	}
	if st, err := os.Stat(filepath.Join(home, ".pki", "nssdb")); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("nssdb dir %v %v", st, err)
	}
}

// A restored microVM's store already holds its snapshot's CA: ReplaceCA deletes that one and adds the sandbox's.
func TestReplaceCA(t *testing.T) {
	ca := testCA(t)
	home := t.TempDir()
	var calls [][]string
	err := ReplaceCA(home, ca.Cert.Raw, func(args ...string) error { calls = append(calls, args); return nil })
	if err != nil {
		t.Fatal(err)
	}
	db := NSSDB(home)
	if len(calls) != 2 || !slices.Equal(calls[0], []string{"-D", "-d", db, "-n", "deskbox"}) ||
		!slices.Equal(calls[1][:7], []string{"-A", "-d", db, "-n", "deskbox", "-t", "C,,"}) {
		t.Fatalf("certutil calls %q", calls)
	}
	if err := ReplaceCA(home, []byte("junk"), func(...string) error { t.Error("certutil ran"); return nil }); err == nil {
		t.Error("not a certificate: replaced")
	}
}

func TestTrustCARefuses(t *testing.T) {
	ca := testCA(t)
	leaf, err := ca.Leaf("app.test")
	if err != nil {
		t.Fatal(err)
	}
	never := func(...string) error { t.Error("certutil ran"); return nil }
	for name, der := range map[string][]byte{"not a certificate": []byte("junk"), "a leaf": leaf.Certificate[0]} {
		if err := TrustCA(t.TempDir(), der, never); err == nil {
			t.Errorf("%s: trusted", name)
		}
	}
	if err := TrustCA("", ca.Cert.Raw, never); err == nil {
		t.Error("no home: trusted")
	}
	boom := errors.New("boom")
	if err := TrustCA(t.TempDir(), ca.Cert.Raw, func(...string) error { return boom }); !errors.Is(err, boom) {
		t.Errorf("certutil failure: %v", err)
	}
}

// With the real certutil (Debian's libnss3-tools, as in the sandbox image), the store ends up holding the CA as a
// trusted TLS issuer and no key. CI installs it; elsewhere the test skips.
func TestTrustCAWithCertutil(t *testing.T) {
	bin, err := exec.LookPath("certutil")
	if err != nil {
		t.Skip("certutil not installed (libnss3-tools)")
	}
	ca := testCA(t)
	home := t.TempDir()
	certutil := func(args ...string) ([]byte, error) {
		out, err := exec.Command(bin, args...).CombinedOutput()
		if err != nil {
			return out, fmt.Errorf("certutil %s: %v: %s", args[0], err, out)
		}
		return out, nil
	}
	if err := TrustCA(home, ca.Cert.Raw, func(args ...string) error { _, err := certutil(args...); return err }); err != nil {
		t.Fatal(err)
	}
	out, err := certutil("-L", "-d", NSSDB(home))
	if err != nil {
		t.Fatal(err)
	}
	trusted := false
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == NSSNick && f[1] == "C,," {
			trusted = true
		}
	}
	if !trusted {
		t.Fatalf("certutil -L:\n%s", out)
	}
	out, err = certutil("-L", "-d", NSSDB(home), "-n", NSSNick, "-a")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := pem.Decode(out); b == nil || !bytes.Equal(b.Bytes, ca.Cert.Raw) {
		t.Fatalf("stored certificate differs:\n%s", out)
	}
	// deskbox verify reads the same message in the sandbox.
	out, _ = exec.Command(bin, "-K", "-d", NSSDB(home)).CombinedOutput()
	if !strings.Contains(string(out), "no keys found") {
		t.Fatalf("certutil -K:\n%s", out)
	}
	// A restore swaps in another CA: the store then holds that one alone.
	next := testCA(t)
	if err := ReplaceCA(home, next.Cert.Raw, func(args ...string) error { _, err := certutil(args...); return err }); err != nil {
		t.Fatal(err)
	}
	out, err = certutil("-L", "-d", NSSDB(home), "-n", NSSNick, "-a")
	if err != nil {
		t.Fatal(err)
	}
	if b, rest := pem.Decode(out); b == nil || !bytes.Equal(b.Bytes, next.Cert.Raw) || bytes.Contains(rest, []byte("BEGIN")) {
		t.Fatalf("after ReplaceCA the store holds:\n%s", out)
	}
}

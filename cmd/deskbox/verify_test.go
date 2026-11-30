package main

import (
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"strings"
	"testing"

	"deskbox/internal/egress"
)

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

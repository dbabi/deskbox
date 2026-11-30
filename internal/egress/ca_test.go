package egress

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"testing"
	"time"
)

func pool(certs ...*x509.Certificate) *x509.CertPool {
	p := x509.NewCertPool()
	for _, c := range certs {
		p.AddCert(c)
	}
	return p
}

func TestCA(t *testing.T) {
	ca, err := NewCA("deskbox test")
	if err != nil {
		t.Fatal(err)
	}
	c := ca.Cert
	if !c.IsCA || c.MaxPathLen != 0 || !c.MaxPathLenZero || c.KeyUsage&x509.KeyUsageCertSign == 0 {
		t.Errorf("not a leaf-only CA: ca %v pathlen %d/%v usage %v", c.IsCA, c.MaxPathLen, c.MaxPathLenZero, c.KeyUsage)
	}
	if pub, ok := c.PublicKey.(*ecdsa.PublicKey); !ok || pub.Curve != elliptic.P256() {
		t.Errorf("key %T, want ECDSA P-256", c.PublicKey)
	}
	if d := c.NotAfter.Sub(c.NotBefore); d > 398*24*time.Hour || !c.NotBefore.Before(time.Now()) {
		t.Errorf("validity %v from %v", d, c.NotBefore)
	}

	l, err := ca.Leaf("app.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Leaf.Verify(x509.VerifyOptions{Roots: pool(c), DNSName: "app.test"}); err != nil {
		t.Fatalf("leaf does not chain to its CA: %v", err)
	}
	if _, err := l.Leaf.Verify(x509.VerifyOptions{Roots: pool(c), DNSName: "other.test"}); err == nil {
		t.Error("leaf for app.test verified for other.test")
	}
	if l.Leaf.IsCA || len(l.Leaf.ExtKeyUsage) != 1 || l.Leaf.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth {
		t.Errorf("leaf is CA %v, ext usage %v", l.Leaf.IsCA, l.Leaf.ExtKeyUsage)
	}
	if again, _ := ca.Leaf("app.test"); again != l {
		t.Error("leaf not reused")
	}
	other, err := ca.Leaf("other.test")
	if err != nil {
		t.Fatal(err)
	}
	if other.Leaf.PublicKey.(*ecdsa.PublicKey).Equal(l.Leaf.PublicKey) || ca.key.PublicKey.Equal(l.Leaf.PublicKey) {
		t.Error("leaves share a key")
	}

	ca2, err := NewCA("deskbox test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Leaf.Verify(x509.VerifyOptions{Roots: pool(ca2.Cert), DNSName: "app.test"}); err == nil {
		t.Error("another CA vouches for this CA's leaf")
	}
	for _, bad := range []string{"", "1.2.3.4", "*.app.test", "a..test", "App.Test"} {
		if _, err := ca.Leaf(bad); err == nil {
			t.Errorf("leaf for %q", bad)
		}
	}
}

// The certificate is all a sandbox gets; it must not carry the key in any encoding.
func TestCACertHasNoKey(t *testing.T) {
	ca, err := NewCA("deskbox test")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ca.key.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(ca.key)
	if err != nil {
		t.Fatal(err)
	}
	sec1, err := x509.MarshalECPrivateKey(ca.key)
	if err != nil {
		t.Fatal(err)
	}
	b64 := []byte(base64.StdEncoding.EncodeToString(ca.Cert.Raw))
	for name, secret := range map[string][]byte{"scalar": raw, "pkcs8": pkcs8, "sec1": sec1} {
		if bytes.Contains(ca.Cert.Raw, secret) || bytes.Contains(b64, []byte(base64.StdEncoding.EncodeToString(secret))) {
			t.Errorf("certificate carries the key (%s)", name)
		}
	}
}

func TestLeafCacheCapped(t *testing.T) {
	ca, err := NewCA("deskbox test")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= maxLeaves; i++ {
		if _, err := ca.Leaf(fmt.Sprintf("h%d.test", i)); err != nil {
			t.Fatal(err)
		}
	}
	ca.mu.Lock()
	n := len(ca.leaves)
	ca.mu.Unlock()
	if n > maxLeaves {
		t.Fatalf("%d cached leaves, cap %d", n, maxLeaves)
	}
}

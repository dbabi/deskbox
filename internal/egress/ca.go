package egress

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"fmt"
	"sync"
	"time"
)

// caValidity is how long a CA and its leaves are valid. A CA lives only as long as its sandbox; a year is longer than
// that and keeps leaves under the 398 days browsers accept.
const caValidity = 365 * 24 * time.Hour

// maxLeaves caps the leaf cache. A sandbox needs one leaf per credential host, and a session has at most 64 hosts.
const maxLeaves = 256

// CA signs the certificates the proxy shows a sandbox when it terminates TLS to a credential host. deskboxd makes one
// per sandbox with a fresh ECDSA P-256 key, which never leaves this process: the sandbox gets Cert and trusts it.
type CA struct {
	Cert *x509.Certificate
	key  *ecdsa.PrivateKey

	mu     sync.Mutex
	leaves map[string]*tls.Certificate
}

// NewCA makes a CA named name.
func NewCA(name string) (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	// No serial number: CreateCertificate picks a random one.
	tmpl := &x509.Certificate{
		Subject:   pkix.Name{Organization: []string{"deskbox"}, CommonName: name},
		NotBefore: now.Add(-time.Hour), // slack for a clock that steps back
		NotAfter:  now.Add(caValidity),
		KeyUsage:  x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		// Path length 0: the CA signs leaves, never another CA.
		BasicConstraintsValid: true, IsCA: true, MaxPathLenZero: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &CA{Cert: cert, key: key, leaves: map[string]*tls.Certificate{}}, nil
}

// Leaf is a TLS server certificate for host, with a key of its own, signed by the CA. It is made on first use and
// kept for the CA's life.
func (c *CA) Leaf(host string) (*tls.Certificate, error) {
	if !validName(host) {
		return nil, fmt.Errorf("egress: no certificate for %q", host)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if l, ok := c.leaves[host]; ok {
		return l, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		Subject:               pkix.Name{CommonName: host},
		DNSNames:              []string{host},
		NotBefore:             c.Cert.NotBefore,
		NotAfter:              c.Cert.NotAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.Cert, &key.PublicKey, c.key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	l := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
	if len(c.leaves) >= maxLeaves {
		clear(c.leaves)
	}
	c.leaves[host] = l
	return l, nil
}

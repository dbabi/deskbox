package guest

import (
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// NSSNick is the sandbox CA's name in the browser's certificate store.
const NSSNick = "deskbox"

// NSSDB is the certificate store under home that chromium on Linux reads locally trusted roots from.
func NSSDB(home string) string { return "sql:" + filepath.Join(home, ".pki", "nssdb") }

// TrustCA makes the NSS store under home and adds der, the sandbox CA's certificate, as trusted to issue TLS server
// certificates. The certificate is all the sandbox gets: the CA's key stays in deskboxd. certutil runs one certutil
// command with args.
func TrustCA(home string, der []byte, certutil func(args ...string) error) error {
	c, err := x509.ParseCertificate(der)
	if err != nil {
		return fmt.Errorf("ca: %w", err)
	}
	if !c.IsCA {
		return errors.New("ca: not a CA certificate")
	}
	if home == "" {
		return errors.New("ca: no home directory")
	}
	if err := os.MkdirAll(filepath.Join(home, ".pki", "nssdb"), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp("", "deskbox-ca-*.der")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(der)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	db := NSSDB(home)
	if err := certutil("-N", "-d", db, "--empty-password"); err != nil {
		return fmt.Errorf("nss: create %s: %w", db, err)
	}
	// "C,,": a CA for TLS servers, and not for email or code signing.
	if err := certutil("-A", "-d", db, "-n", NSSNick, "-t", "C,,", "-i", f.Name()); err != nil {
		return fmt.Errorf("nss: add CA: %w", err)
	}
	return nil
}

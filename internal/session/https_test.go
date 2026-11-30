package session

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deskbox/internal/egress"
)

// bootCA is the CA certificate sandbox sb was booted with: the guest's --ca argument in its config.json, which holds
// everything the sandbox is given.
func bootCA(t *testing.T, m *Manager, sb string) (*x509.Certificate, []byte) {
	t.Helper()
	cfg, err := os.ReadFile(filepath.Join(m.cfg.StateDir, sb, "bundle", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct{ Process struct{ Args []string } }
	if err := json.Unmarshal(cfg, &spec); err != nil {
		t.Fatal(err)
	}
	for _, a := range spec.Process.Args {
		if v, ok := strings.CutPrefix(a, "--ca="); ok {
			der, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				t.Fatal(err)
			}
			c, err := x509.ParseCertificate(der)
			if err != nil {
				t.Fatalf("--ca is not a certificate: %v", err)
			}
			return c, cfg
		}
	}
	t.Fatalf("no --ca in %q", spec.Process.Args)
	return nil, nil
}

func TestHTTPSCredential(t *testing.T) {
	standin, err := egress.NewCA("stand-in")
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := standin.Leaf("app.test")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []string
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		fmt.Fprint(w, "secure")
	}))
	up.TLS = &tls.Config{Certificates: []tls.Certificate{*leaf}}
	up.StartTLS()
	defer up.Close()
	m, f := newManager(t, 0, map[string]string{"app.test:443": up.Listener.Addr().String()})
	m.cfg.StaticRoots = x509.NewCertPool() // no pool, so no filler reads cfg yet
	m.cfg.StaticRoots.AddCert(standin.Cert)

	s, _, err := m.Create(context.Background(), Spec{Allow: []string{"app.test"}, Credentials: []CredSpec{{Host: "app.test"}}})
	if err != nil {
		t.Fatal(err)
	}
	in, _ := m.Info(s.ID)
	ca, cfg := bootCA(t, m, in.Sandbox)
	s.mu.Lock()
	signer := s.sb.proxy.CA.Cert
	s.mu.Unlock()
	if !ca.Equal(signer) || !ca.IsCA {
		t.Fatal("the guest was not given its proxy's CA certificate")
	}
	if bytes.Contains(cfg, []byte("PRIVATE KEY")) {
		t.Fatal("the sandbox's config holds a private key")
	}

	get := func(sb string, trust *x509.Certificate) (string, error) {
		roots := x509.NewCertPool()
		roots.AddCert(trust)
		resp, err := f.Client(sb, roots).Get("https://app.test/")
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b), nil
	}
	last := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.TrimPrefix(seen[len(seen)-1], "Bearer ")
	}
	if body, err := get(in.Sandbox, ca); err != nil || body != "secure" {
		t.Fatalf("HTTPS through the sandbox's proxy: %q %v", body, err)
	}
	tok := last()
	if id, ok := m.Whose(tok); !ok || id != s.ID {
		t.Fatalf("token %q -> %q %v", tok, id, ok)
	}

	// Reset: a new sandbox, a new CA and a new credential. The old CA vouches for nothing the new proxy shows.
	if _, err := m.Reset(context.Background(), s.ID); err != nil {
		t.Fatal(err)
	}
	in2, _ := m.Info(s.ID)
	ca2, _ := bootCA(t, m, in2.Sandbox)
	if ca2.Equal(ca) {
		t.Fatal("reset kept the CA")
	}
	if _, err := get(in2.Sandbox, ca); err == nil {
		t.Fatal("the old sandbox's CA vouches for the new sandbox's proxy")
	}
	if body, err := get(in2.Sandbox, ca2); err != nil || body != "secure" {
		t.Fatalf("HTTPS after reset: %q %v", body, err)
	}
	tok2 := last()
	if id, ok := m.Whose(tok2); tok2 == tok || !ok || id != s.ID {
		t.Fatalf("after reset the upstream saw %q (before %q)", tok2, tok)
	}
	ev, _, _ := m.Events(s.ID)
	injected := map[int]bool{}
	for _, e := range ev {
		if e.Intercepted && e.Injected == "Authorization" && e.Port == 443 {
			injected[e.Generation] = true
		}
	}
	if !injected[1] || !injected[2] {
		t.Fatalf("events %+v", ev)
	}
}

// mute is a runtime whose guest dies before it says hello, as one does on a rootfs without certutil.
type mute struct{}

func (mute) Name() string { return "mute" }
func (mute) Start(_ context.Context, _, _ string, log io.Writer) error {
	_, err := io.WriteString(log, "deskbox-guest: /usr/bin/certutil: no such file or directory\n")
	return err
}
func (mute) Kill(string) error                                      { return nil }
func (mute) Exec(context.Context, string, []string) ([]byte, error) { return nil, nil }

func TestBootFailureShowsGuestLog(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "deskbox-test-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	m, err := New(Config{Runtime: mute{}, Rootfs: "/r", GuestBin: "/g", StateDir: dir, ReadyWait: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, _, err := m.Create(context.Background(), Spec{}); err == nil || !strings.Contains(err.Error(), "certutil: no such file") {
		t.Fatalf("boot error %v", err)
	}
}

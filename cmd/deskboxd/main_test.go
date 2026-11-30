package main

import (
	"crypto/tls"
	"testing"

	"deskbox/internal/egress"
)

func TestLoopback(t *testing.T) {
	for a, ok := range map[string]bool{"127.0.0.1:1": true, "[::1]:1": true, "0.0.0.0:1": false, ":1": false,
		"192.168.1.2:1": false, "localhost:1": false, "[::]:1": false} {
		if (loopback(a) == nil) != ok {
			t.Errorf("%s: want ok=%v", a, ok)
		}
	}
}

func TestStandinMap(t *testing.T) {
	m := standinMap("127.0.0.1:18171", "127.0.0.1:18172")
	for k, want := range map[string]string{"app.deskbox.test": "127.0.0.1:18171", "app.deskbox.test:443": "127.0.0.1:18172",
		"other.deskbox.test": "127.0.0.1:18171", "other.deskbox.test:443": "127.0.0.1:18172"} {
		if m[k] != want {
			t.Errorf("%s -> %q, want %q", k, m[k], want)
		}
	}
	if len(m) != 4 {
		t.Errorf("map %v", m)
	}
}

func TestStandinTLS(t *testing.T) {
	ca, err := egress.NewCA("deskbox stand-in")
	if err != nil {
		t.Fatal(err)
	}
	l, err := tls.Listen("tcp", "127.0.0.1:0", standinTLS(ca, standinHosts))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { c.(*tls.Conn).Handshake(); c.Close() }()
		}
	}()
	shake := func(name string) error {
		c, err := tls.Dial("tcp", l.Addr().String(), &tls.Config{ServerName: name, RootCAs: roots(ca.Cert)})
		if err != nil {
			return err
		}
		return c.Close()
	}
	for _, name := range []string{"app.deskbox.test", "other.deskbox.test", "APP.deskbox.test"} {
		if err := shake(name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A name the sandbox picks gets no certificate minted for it.
	if err := shake("evil.test"); err == nil {
		t.Error("stand-in served a certificate for evil.test")
	}
}

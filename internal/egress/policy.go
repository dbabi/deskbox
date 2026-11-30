// Package egress is a sandbox's only way out: an HTTP proxy on the sandbox's egress.sock that lets a request through
// only when its host:port is on the session's allowlist. It resolves names itself, refuses any non-public answer, and
// dials exactly the addresses it checked (pinned dialing, as agentbox's brokers do). For requests to a host with a
// credential rule it adds the session's credential, so the secret never enters the sandbox: on plain HTTP as the
// request passes, and on HTTPS by terminating the sandbox's TLS to that host with a certificate from the sandbox's own
// CA. CONNECT to any other host stays an opaque tunnel. It also caps the requests and tunnels in flight and the bytes
// each session moves.
package egress

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
)

// Special-purpose ranges no allowlisted name may resolve to. Copied from agentbox internal/fw (Private4, Private6),
// Apache-2.0, same owner.
var (
	private4 = prefixes("0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3")
	private6 = prefixes("::/127", "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32",
		"3fff::/20", "5f00::/16", "fc00::/7", "fe80::/10", "fec0::/10", "ff00::/8")
)

func prefixes(s ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(s))
	for i, v := range s {
		out[i] = netip.MustParsePrefix(v)
	}
	return out
}

// Public is whether a may be dialed for an allowlisted name.
func Public(a netip.Addr) bool {
	if a.Zone() != "" {
		return false
	}
	a = a.Unmap()
	ps := private6
	if a.Is4() {
		ps = private4
	}
	for _, p := range ps {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// Rule is one allowlist entry: an exact host or "*.suffix" (subdomains only), and a port; Port 0 means 80 and 443.
type Rule struct {
	Host string
	Port uint16
}

// ParseRule reads "host", "*.host" or either with ":port".
func ParseRule(s string) (Rule, error) {
	h, p := s, ""
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		h, p = s[:i], s[i+1:]
	}
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	var r Rule
	if p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return r, fmt.Errorf("egress: bad port in %q", s)
		}
		r.Port = uint16(n)
	}
	name := strings.TrimPrefix(h, "*.")
	if !validName(name) {
		return r, fmt.Errorf("egress: bad host in %q", s)
	}
	r.Host = h
	return r, nil
}

// validName is whether h is a host name: dot-separated labels of lower-case letters, digits and inner hyphens.
func validName(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for l := range strings.SplitSeq(h, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	// No top-level domain is all digits (RFC 3696, section 2). This is also what keeps IP addresses out: rules name
	// hosts, an IP rule would skip the resolve check, and "*.4" would match 1.2.3.4.
	return strings.Trim(h[strings.LastIndexByte(h, '.')+1:], "0123456789") != ""
}

// Match is whether r allows host:port. host must be lower case without a trailing dot: anything that is not a host
// name, such as ".example.com" or an IP address, matches nothing.
func (r Rule) Match(host string, port uint16) bool {
	if r.Port == 0 && port != 80 && port != 443 || r.Port != 0 && r.Port != port || !validName(host) {
		return false
	}
	if s, ok := strings.CutPrefix(r.Host, "*."); ok {
		return strings.HasSuffix(host, "."+s)
	}
	return host == r.Host
}

// Cred is a header the proxy adds to requests for Host: plain HTTP, and HTTPS when the proxy has a CA to terminate the
// sandbox's TLS with.
type Cred struct {
	Host   string `json:"host"`
	Header string `json:"header"`
	Value  string `json:"-"`
}

// Policy is one session's egress policy.
type Policy struct {
	Allow []Rule
	// Static maps "host:port", or "host" for any port, to a fixed address, skipping DNS and the public check. deskbox
	// uses it only for its own stand-in upstreams on the VM's loopback; a session request can't set it.
	Static map[string]string
	// StaticRoots are the only roots the proxy trusts for its own TLS to a Static host: the stand-ins' certificate.
	// nil trusts none.
	StaticRoots *x509.CertPool
	Creds       []Cred
	// Budget is the session's byte cap. Every policy a session has shares one, so a reset doesn't refill it.
	Budget *Budget
}

// static is the fixed address for host:port, if any: an entry for "host:port" first, then one for "host".
func (p *Policy) static(host string, port uint16) (string, bool) {
	if a, ok := p.Static[net.JoinHostPort(host, strconv.Itoa(int(port)))]; ok {
		return a, true
	}
	a, ok := p.Static[host]
	return a, ok
}

// upstreamTLS is the client config for the proxy's own TLS to host:port: the system roots, or StaticRoots alone for
// a stand-in, so no public root vouches for a stand-in name.
func (p *Policy) upstreamTLS(host string, port uint16) *tls.Config {
	c := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if _, ok := p.static(host, port); ok {
		c.RootCAs = p.StaticRoots
		if c.RootCAs == nil {
			c.RootCAs = x509.NewCertPool()
		}
	}
	return c
}

// Allowed is whether p lets host:port through.
func (p *Policy) Allowed(host string, port uint16) bool {
	for _, r := range p.Allow {
		if r.Match(host, port) {
			return true
		}
	}
	return false
}

// CredFor is the credential for host, if any.
func (p *Policy) CredFor(host string) (Cred, bool) {
	for _, c := range p.Creds {
		if c.Host == host {
			return c, true
		}
	}
	return Cred{}, false
}

// Package hosts refuses a request whose Host header names a host that
// karukan is not served as. A web page that DNS rebinding pointed at
// karukan's address sends its own name as Host, and its browser treats
// karukan's answers as the page's own: no CORS check stops it, and a GET
// carries no Origin header. A Host check is what tells it apart, as Vite's
// server.allowedHosts and Rails' config.hosts do.
//
// An IP address, localhost, a name under .localhost, and no Host at all
// (HTTP/1.0; browsers always send one) are always allowed: DNS rebinding
// needs a name that the attacker's DNS answers, and browsers resolve
// localhost themselves. Over HTTPS the check is not needed: the rebound
// name does not match karukan's certificate, unless the certificate also
// covers names that others control, such as a wildcard over a shared
// domain.
package hosts

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Allowed are the names that a request's Host may name, besides an IP
// address and localhost.
type Allowed struct {
	names map[string]bool
	// domains are the names written with a leading dot, without it: each
	// allows itself and the names under it.
	domains []string
}

// Parse reads a list of names separated by commas, with spaces around them
// or not: example.com allows that name, and .example.com that name and
// every name under it. An empty list allows no name: Allowed{}.
func Parse(raw string) (Allowed, error) {
	var a Allowed
	if strings.TrimSpace(raw) == "" {
		return a, nil
	}
	for entry := range strings.SplitSeq(raw, ",") {
		name := strings.ToLower(strings.TrimSpace(entry))
		domain, isDomain := strings.CutPrefix(name, ".")
		if !validName(domain) {
			return Allowed{}, fmt.Errorf("%q is not a host name: write a name without a scheme or a port, or .example.com for a domain and the names under it", strings.TrimSpace(entry))
		}
		if isDomain {
			a.domains = append(a.domains, domain)
			continue
		}
		if a.names == nil {
			a.names = map[string]bool{}
		}
		a.names[name] = true
	}
	return a, nil
}

// validName says whether s is a host name: labels of letters, digits,
// hyphens and underscores, separated by single dots.
func validName(s string) bool {
	for label := range strings.SplitSeq(s, ".") {
		if label == "" || strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return false
		}
	}
	return true
}

// Allows says whether a request whose Host header is host may be answered:
// it is empty, or its name, without the port, case, or a final dot, is an
// IP address, localhost, a name under .localhost, or a name a allows.
func (a Allowed) Allows(host string) bool {
	if host == "" {
		return true
	}
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.TrimSuffix(strings.ToLower(strings.Trim(name, "[]")), ".")
	if _, err := netip.ParseAddr(name); err == nil {
		return true
	}
	if a.names[name] || name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return true
	}
	for _, d := range a.domains {
		if name == d || strings.HasSuffix(name, "."+d) {
			return true
		}
	}
	return false
}

// Handler answers 403 to a request that a does not allow, and passes any
// other to next.
func (a Allowed) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.Allows(r.Host) {
			http.Error(w, "Forbidden: karukan is not served as the host this request names; add the name to KARUKAN_ALLOWED_HOSTS", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

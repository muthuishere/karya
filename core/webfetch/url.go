package webfetch

import (
	"context"
	"errors"
	"net"
	"net/url"
	"strings"
)

// MaxURL is the longest URL web_fetch accepts.
const MaxURL = 2000

// Validation error codes (stable; tests and the model see them).
var (
	ErrURLTooLong   = errors.New("web-fetch-url-too-long: URL is longer than 2000 characters")
	ErrURLParse     = errors.New("web-fetch-bad-url: not a valid absolute http(s) URL")
	ErrCredentials  = errors.New("web-fetch-credentials: URLs with a username or password are not fetched")
	ErrDotlessHost  = errors.New("web-fetch-dotless-host: the host has no dot; use a full public hostname")
	ErrSchemeNotWeb = errors.New("web-fetch-scheme: only http and https URLs are fetched")
	ErrBlockedAddr  = errors.New("web-fetch-blocked-address: the host resolves to a loopback, private, link-local or other non-public address; only a URL whose host is that IP itself is fetched")
)

var nonPublic = []*net.IPNet{
	mustCIDR("0.0.0.0/8"),     // "this network"
	mustCIDR("100.64.0.0/10"), // carrier-grade NAT (IsPrivate leaves it out)
}

func mustCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic(err)
	}
	return n
}

// blockedIP: loopback, private (RFC 1918, ULA), link-local (169.254.0.0/16
// holds cloud metadata), unspecified, CGNAT and multicast addresses are not
// fetched. An IPv4 address mapped into IPv6 is judged as IPv4.
func blockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, n := range nonPublic {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// lookupIPAddr resolves a hostname for the address checks. Tests replace it.
var lookupIPAddr = net.DefaultResolver.LookupIPAddr

// allowLoopback lets tests reach an httptest server through a hostname.
// Never set outside tests.
var allowLoopback bool

// literalIP is u's host when it is an IP literal, else nil. The permission
// gate asked the user about that exact address, so it may be fetched even
// when it is not public.
func literalIP(u *url.URL) net.IP { return net.ParseIP(u.Hostname()) }

// addrAllowed says whether ip may be connected to; lit is the URL's own IP
// literal host (nil for a hostname).
func addrAllowed(ip, lit net.IP) bool {
	if lit != nil && lit.Equal(ip) {
		return true
	}
	if allowLoopback && ip != nil && ip.IsLoopback() {
		return true
	}
	return !blockedIP(ip)
}

// checkHost refuses a hostname that resolves to any address that is not
// public. It runs before every transport; the HTTP transport checks again
// at connect time, and the browser transports run only for allowlisted
// hosts (Browser).
// A lookup that fails is left to the transport to report.
func checkHost(ctx context.Context, u *url.URL) error {
	if literalIP(u) != nil {
		return nil
	}
	addrs, err := lookupIPAddr(ctx, u.Hostname())
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if !addrAllowed(a.IP, nil) {
			return ErrBlockedAddr
		}
	}
	return nil
}

// Validate checks raw and returns it normalised: http is upgraded to https,
// except for loopback addresses (a local dev server rarely speaks TLS).
func Validate(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) > MaxURL {
		return nil, ErrURLTooLong
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, ErrURLParse
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return nil, ErrSchemeNotWeb
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.User != nil {
		return nil, ErrCredentials
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if ip == nil && !strings.Contains(strings.Trim(host, "."), ".") {
		return nil, ErrDotlessHost
	}
	if u.Scheme == "http" && (ip == nil || !ip.IsLoopback()) {
		u.Scheme = "https"
	}
	u.Fragment = ""
	return u, nil
}

// Domain is the permission key of a web_fetch call: the lowercased
// hostname of its url argument, without a leading "www.", plus ":port"
// unless the fetch goes to port 443. The port is the one really dialled,
// after Validate (http is upgraded to https on the port it names, loopback
// keeps http on 80), so "https://x" and "https://x:443" share a key and every
// other port has its own. "" when the url is missing or unparseable. A rule
// web_fetch(domain:example.com) should match Domain(args) == "example.com"
// or a subdomain of it, and never another port of it.
func Domain(args map[string]any) string {
	s, _ := args["url"].(string)
	u, err := Validate(s)
	if err != nil { // not fetchable as given; still a key for the ask
		if u, err = url.Parse(strings.TrimSpace(s)); err != nil {
			return ""
		}
	}
	host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	port := u.Port()
	if port == "" {
		port = defaultPorts[strings.ToLower(u.Scheme)]
	}
	if host == "" || port == "" || port == "443" {
		return host
	}
	return net.JoinHostPort(host, port)
}

var defaultPorts = map[string]string{"http": "80", "https": "443"}

// preHosts are documentation hosts web_fetch reads without asking and
// returns verbatim (no summarizing pass). Karya's own list.
var preHosts = map[string]bool{
	"go.dev": true, "pkg.go.dev": true, "golang.org": true,
	"docs.python.org": true, "peps.python.org": true, "pypi.org": true,
	"developer.mozilla.org": true, "nodejs.org": true, "www.typescriptlang.org": true,
	"react.dev": true, "vuejs.org": true, "svelte.dev": true, "nextjs.org": true,
	"doc.rust-lang.org": true, "docs.rs": true, "crates.io": true,
	"docs.oracle.com": true, "kotlinlang.org": true, "learn.microsoft.com": true,
	"docs.github.com": true, "git-scm.com": true, "docs.docker.com": true,
	"kubernetes.io": true, "www.postgresql.org": true, "sqlite.org": true, "www.sqlite.org": true,
	"redis.io": true, "docs.djangoproject.com": true, "flask.palletsprojects.com": true,
	"fastapi.tiangolo.com": true, "tailwindcss.com": true, "www.npmjs.com": true,
	"modelcontextprotocol.io": true, "agentclientprotocol.com": true,
}

// prePaths are host+path prefixes for hosts that are only partly docs.
var prePaths = []string{
	"github.com/golang/go/wiki",
	"github.com/muthuishere/",
}

// Preapproved reports whether u is on the documentation allowlist. Only
// https URLs qualify.
func Preapproved(u *url.URL) bool {
	if u == nil || u.Scheme != "https" {
		return false
	}
	h := strings.ToLower(u.Hostname())
	if preHosts[h] {
		return true
	}
	// Dot segments (also %2e-encoded) would let a path walk out of an
	// allowed prefix once the server normalises it.
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	hp := h + u.EscapedPath()
	for _, p := range prePaths {
		if strings.HasPrefix(hp, p) || hp+"/" == p {
			return true
		}
	}
	return false
}

// searchHosts are the search endpoints a browser may render for
// web_search. They are not preapproved: web_fetch still asks for them.
var searchHosts = map[string]bool{"html.duckduckgo.com": true}

// BrowserAllowed reports whether a browser transport may load u: the
// documentation allowlist plus the search endpoints. Everything else goes
// through the checked HTTP transport.
func BrowserAllowed(u *url.URL) bool {
	return Preapproved(u) || u != nil && u.Scheme == "https" && searchHosts[strings.ToLower(u.Hostname())]
}

// PreapprovedArgs is Preapproved on a web_fetch call's arguments, after
// validation (so http:// on a docs host counts, as it is upgraded).
func PreapprovedArgs(args map[string]any) bool {
	s, _ := args["url"].(string)
	u, err := Validate(s)
	return err == nil && Preapproved(u)
}

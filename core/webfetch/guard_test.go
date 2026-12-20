package webfetch

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// Address checks: no fetch reaches a non-public address unless the URL's
// host is that IP literal.

// stubDNS answers lookups from answers in turn (the last one repeats) and
// counts them.
func stubDNS(t *testing.T, answers ...string) *atomic.Int32 {
	t.Helper()
	var n atomic.Int32
	old := lookupIPAddr
	lookupIPAddr = func(_ context.Context, host string) ([]net.IPAddr, error) {
		i := int(n.Add(1)) - 1
		if i >= len(answers) {
			i = len(answers) - 1
		}
		return []net.IPAddr{{IP: net.ParseIP(answers[i])}}, nil
	}
	t.Cleanup(func() { lookupIPAddr = old })
	return &n
}

func TestBlockedIPTable(t *testing.T) {
	for ip, want := range map[string]bool{
		"127.0.0.1": true, "127.8.9.10": true, "::1": true,
		"10.1.2.3": true, "172.16.0.1": true, "172.31.255.255": true, "192.168.1.1": true, "fd00::1": true,
		"169.254.169.254": true, "fe80::1": true, "0.0.0.0": true, "0.1.2.3": true, "::": true,
		"100.64.0.1": true, "100.127.255.254": true, "224.0.0.1": true, "239.1.1.1": true, "ff02::1": true,
		"::ffff:127.0.0.1": true, "::ffff:169.254.169.254": true, "::ffff:10.0.0.1": true,
		"8.8.8.8": false, "203.0.113.7": false, "172.32.0.1": false, "100.128.0.1": false, "2606:4700::1111": false,
	} {
		if got := blockedIP(net.ParseIP(ip)); got != want {
			t.Errorf("blockedIP(%s) = %v, want %v", ip, got, want)
		}
	}
	if !blockedIP(nil) {
		t.Error("an unparsable address must be blocked")
	}
}

// DNS rebinding: the first answer (the pre-check) is public, the one at
// connect time is loopback. The connection is refused and nothing is hit.
func TestRebindingRefusedAtConnect(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	lookups := stubDNS(t, "203.0.113.7", "127.0.0.1")
	f := New([]Transport{HTTP{}}, nil, t.TempDir())
	out := f.Fetch(context.Background(), Input{URL: "https://rebind.example:" + port + "/"})
	if !out.IsError || !strings.Contains(out.Result, "web-fetch-blocked-address") {
		t.Fatalf("rebinding not refused: %+v", out)
	}
	if lookups.Load() != 2 || hits.Load() != 0 {
		t.Fatalf("lookups=%d hits=%d, want 2 and 0", lookups.Load(), hits.Load())
	}
	// Plain HTTP straight to the transport, too.
	_, err := HTTP{}.Fetch(context.Background(), mustURL(t, "http://rebind.example:"+port+"/"))
	if !errors.Is(err, ErrBlockedAddr) || hits.Load() != 0 {
		t.Fatalf("transport: err=%v hits=%d", err, hits.Load())
	}
}

// The pre-check covers every transport, also ones that connect by
// themselves (browsers): none runs for a host that resolves privately.
func TestPrivateHostRefusedBeforeAnyTransport(t *testing.T) {
	for _, ip := range []string{"169.254.169.254", "10.0.0.5", "127.0.0.1", "100.64.1.1", "fd12::1"} {
		stubDNS(t, ip)
		var ran atomic.Int32
		tr := Func{N: "browser", F: func(context.Context, *url.URL) (*Page, error) {
			ran.Add(1)
			return &Page{Status: 200, Body: []byte("secret")}, nil
		}}
		out := New([]Transport{tr}, nil, t.TempDir()).Fetch(context.Background(), Input{URL: "https://metadata.example/latest/"})
		if !out.IsError || !strings.Contains(out.Result, "web-fetch-blocked-address") || ran.Load() != 0 {
			t.Fatalf("%s: transport ran=%d: %+v", ip, ran.Load(), out)
		}
	}
}

// A same-host redirect is followed through a new connection, which is
// checked again: the second answer (metadata) is refused.
func TestRedirectRecheckedAtConnect(t *testing.T) {
	allowLoopback = true
	defer func() { allowLoopback = false }()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Connection", "close")
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	stubDNS(t, "127.0.0.1", "169.254.169.254")
	_, err := HTTP{}.Fetch(context.Background(), mustURL(t, "http://hop.example:"+port+"/"))
	if !errors.Is(err, ErrBlockedAddr) || hits.Load() != 1 {
		t.Fatalf("redirect: err=%v hits=%d", err, hits.Load())
	}
}

// The approved exception: the URL's host is the IP literal itself. A
// hostname resolving to that same address is still refused.
func TestIPLiteralHostIsTheOnlyException(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	defer srv.Close()
	p, err := HTTP{}.Fetch(context.Background(), mustURL(t, srv.URL))
	if err != nil || string(p.Body) != "ok" {
		t.Fatalf("literal host: %v", err)
	}
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	stubDNS(t, "127.0.0.1")
	_, err = HTTP{}.Fetch(context.Background(), mustURL(t, "http://local.example:"+port+"/"))
	if !errors.Is(err, ErrBlockedAddr) {
		t.Fatalf("hostname to loopback: %v", err)
	}
	// A literal only vouches for itself, not for other addresses.
	ctx := context.WithValue(context.Background(), literalKey{}, net.ParseIP("10.0.0.1"))
	if _, err := guardedDial(ctx, "tcp", "169.254.169.254:80"); !errors.Is(err, ErrBlockedAddr) {
		t.Fatalf("other address under a literal: %v", err)
	}
}

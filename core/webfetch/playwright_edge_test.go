//go:build !windows

package webfetch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pwScript writes a fake playwright-cli named name into a fresh dir. Each
// call is logged; `run-code` prints the next file of results (results[i]
// for the i-th run-code call, the last one repeating), `open` prints
// openOut.
func pwScript(t *testing.T, name, openOut string, results ...string) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "calls.log")
	counter := filepath.Join(dir, "n")
	var cases strings.Builder
	for i, r := range results {
		f := filepath.Join(dir, fmt.Sprintf("r%d", i))
		if err := os.WriteFile(f, []byte(r), 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&cases, "%d) cat %q ;;\n", i, f)
	}
	last := filepath.Join(dir, fmt.Sprintf("r%d", len(results)-1))
	script := fmt.Sprintf(`#!/bin/sh
echo "$@" >> %q
case "$*" in
*run-code*)
  n=$(cat %q 2>/dev/null || echo 0)
  echo $((n+1)) > %q
  case "$n" in
%s  *) cat %q ;;
  esac ;;
*open*) echo %q ;;
*close*) echo closed ;;
esac
`, log, counter, counter, cases.String(), last, openOut)
	bin = filepath.Join(dir, name)
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func pwJSON(status int, url, html string, chain ...string) string {
	var cs []string
	for _, c := range chain {
		cs = append(cs, c)
	}
	return fmt.Sprintf(`{"status":%d,"statusText":"","url":%q,"ct":"","retryAfter":"","chain":[%s],"html":%q}`,
		status, url, strings.Join(cs, ","), html)
}

func hop(u string, st int) string { return fmt.Sprintf(`{"url":%q,"status":%d}`, u, st) }

func TestPlaywrightBinResolution(t *testing.T) {
	onPath, _ := pwScript(t, "playwright-cli", "opened", pwJSON(200, "https://example.com/", "<p>path</p>"))
	viaEnv, _ := pwScript(t, "custom-pw", "opened", pwJSON(200, "https://example.com/", "<p>env</p>"))
	t.Setenv("PATH", filepath.Dir(onPath)+string(os.PathListSeparator)+"/usr/bin:/bin")
	t.Setenv("KARYA_PLAYWRIGHT_CLI", "")
	if b := (&Playwright{}).bin(); b != onPath {
		t.Errorf("PATH lookup = %q, want %q", b, onPath)
	}
	t.Setenv("KARYA_PLAYWRIGHT_CLI", viaEnv)
	if b := (&Playwright{}).bin(); b != viaEnv {
		t.Errorf("env = %q, want %q", b, viaEnv)
	}
	if b := (&Playwright{Bin: "/explicit"}).bin(); b != "/explicit" {
		t.Errorf("explicit Bin = %q", b)
	}
	out := newF(t, nil, &Playwright{Session: "t", Dir: t.TempDir()}).Fetch(context.Background(), Input{URL: "https://example.com/"})
	if out.Via != "playwright-cli" || !strings.Contains(out.Result, "env") {
		t.Fatalf("env CLI not used: %+v", out)
	}
	t.Setenv("KARYA_PLAYWRIGHT_CLI", "")
	t.Setenv("PATH", t.TempDir())
	if (&Playwright{}).Available() {
		t.Fatal("no CLI anywhere, but Available")
	}
}

func TestPlaywrightPageTextMentioningIsNotOpen(t *testing.T) {
	// The page itself says "is not open": that is content, not the CLI
	// reporting a closed session.
	bin, _ := pwScript(t, "playwright-cli", "opened",
		pwJSON(200, "https://example.com/shop", "<p>The shop is not open on Sundays.</p>", hop("https://example.com/shop", 200)))
	out := newF(t, nil, &Playwright{Bin: bin, Session: "t"}).Fetch(context.Background(), Input{URL: "https://example.com/shop"})
	if out.IsError || out.Via != "playwright-cli" || !strings.Contains(out.Result, "is not open on Sundays") {
		t.Fatalf("got %+v", out)
	}
}

func TestPlaywrightSessionClosedReopens(t *testing.T) {
	bin, log := pwScript(t, "playwright-cli", "opened",
		"The browser 'karya' is not open, please run open first",
		pwJSON(200, "https://example.com/a", "<p>second try</p>"))
	pw := &Playwright{Bin: bin, Session: "t"}
	f := newF(t, nil, pw)
	out := f.Fetch(context.Background(), Input{URL: "https://example.com/a"})
	if !out.IsError || !strings.Contains(out.Result, "session closed") {
		t.Fatalf("first: %+v", out)
	}
	if pw.opened {
		t.Fatal("opened still set after the session closed")
	}
	f2 := newF(t, nil, pw) // a fresh fetcher: no fail short-circuit
	out = f2.Fetch(context.Background(), Input{URL: "https://example.com/a"})
	if out.IsError || !strings.Contains(out.Result, "second try") {
		t.Fatalf("second: %+v", out)
	}
	calls, _ := os.ReadFile(log)
	if n := strings.Count(string(calls), " open"); n != 2 {
		t.Fatalf("open called %d times, want 2:\n%s", n, calls)
	}
}

func TestPlaywrightClientSideRedirectToOtherHost(t *testing.T) {
	// No HTTP redirect in the chain, but script moved the page to another
	// host: its content must not come back without asking for that host.
	bin, _ := pwScript(t, "playwright-cli", "opened",
		pwJSON(200, "https://evil.example/landing", "<p>other host body</p>", hop("https://example.com/js", 200)))
	out := newF(t, nil, &Playwright{Bin: bin, Session: "t"}).Fetch(context.Background(), Input{URL: "https://example.com/js"})
	if strings.Contains(out.Result, "other host body") {
		t.Fatalf("cross-host content returned: %+v", out)
	}
	if !strings.Contains(out.Result, "REDIRECT NOT FOLLOWED") || !strings.Contains(out.Result, "https://evil.example/landing") {
		t.Fatalf("want a redirect report: %+v", out)
	}
	// www. differences are the same host.
	bin, _ = pwScript(t, "playwright-cli", "opened",
		pwJSON(200, "https://www.example.com/x", "<p>www ok</p>", hop("https://example.com/x", 200)))
	out = newF(t, nil, &Playwright{Bin: bin, Session: "t"}).Fetch(context.Background(), Input{URL: "https://example.com/x"})
	if out.IsError || !strings.Contains(out.Result, "www ok") {
		t.Fatalf("www variant: %+v", out)
	}
}

func TestPlaywrightRedirectChains(t *testing.T) {
	var hops []string
	for i := 0; i <= 12; i++ {
		hops = append(hops, hop(fmt.Sprintf("https://example.com/%d", i), 302))
	}
	bin, _ := pwScript(t, "playwright-cli", "opened", pwJSON(200, "https://example.com/12", "<p>far</p>", hops...))
	out := newF(t, nil, &Playwright{Bin: bin, Session: "t"}).Fetch(context.Background(), Input{URL: "https://example.com/0"})
	if !out.IsError || !strings.Contains(out.Result, "10 redirects") {
		t.Fatalf("12 same-host hops: %+v", out)
	}
	bin, _ = pwScript(t, "playwright-cli", "opened",
		pwJSON(200, "https://example.com/b", "<p>near</p>", hop("https://example.com/a", 301), hop("https://example.com/b", 200)))
	out = newF(t, nil, &Playwright{Bin: bin, Session: "t"}).Fetch(context.Background(), Input{URL: "https://example.com/a"})
	if out.IsError || !strings.Contains(out.Result, "near") {
		t.Fatalf("one same-host hop: %+v", out)
	}
}

func TestPlaywrightHTTPErrorAndBadOutput(t *testing.T) {
	bin, _ := pwScript(t, "playwright-cli", "opened", `{"status":404,"statusText":"Not Found","url":"https://example.com/missing","ct":"text/html","chain":[],"html":"<p>404 body</p>"}`)
	out := newF(t, nil, &Playwright{Bin: bin, Session: "t"}).Fetch(context.Background(), Input{URL: "https://example.com/missing"})
	if !out.IsError || out.Code != 404 || strings.Contains(out.Result, "404 body") {
		t.Fatalf("404: %+v", out)
	}
	for name, res := range map[string]string{
		"not json":  "garbage output",
		"bad json":  "{not json",
		"empty":     "",
		"error tag": "### Error\nTimeoutError: page.goto: Timeout 30000ms exceeded",
	} {
		bin, _ := pwScript(t, "playwright-cli", "opened", res)
		out := newF(t, nil, &Playwright{Bin: bin, Session: "t"}).Fetch(context.Background(), Input{URL: "https://example.com/" + strings.ReplaceAll(name, " ", "")})
		if !out.IsError || !strings.Contains(out.Result, "playwright-cli") {
			t.Errorf("%s: %+v", name, out)
		}
	}
}

func TestPlaywrightOpenFailsAndNonZeroExit(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "playwright-cli")
	os.WriteFile(bin, []byte("#!/bin/sh\necho 'browser install missing' >&2\nexit 7\n"), 0o755)
	pw := &Playwright{Bin: bin, Session: "t"}
	out := newF(t, nil, pw).Fetch(context.Background(), Input{URL: "https://example.com/"})
	if !out.IsError || !strings.Contains(out.Result, "browser install missing") || pw.opened {
		t.Fatalf("got %+v opened=%v", out, pw.opened)
	}
	pw.Close() // never opened: no call, no panic
}

func TestPlaywrightURLIsPassedAsJSONLiteral(t *testing.T) {
	bin, log := pwScript(t, "playwright-cli", "opened", pwJSON(200, "https://example.com/q", "<p>q</p>"))
	newF(t, nil, &Playwright{Bin: bin, Session: "t"}).Fetch(context.Background(), Input{URL: "https://example.com/q?a='b'&c=\"d\""})
	calls, _ := os.ReadFile(log)
	// json.Marshal escapes & and the quotes: the URL cannot break out of
	// the JavaScript string.
	want := `p.goto("https://example.com/q?a='b'` + "\\" + `u0026c=\"d\""`
	if !strings.Contains(string(calls), want) {
		t.Fatalf("URL not quoted as a JSON string:\n%s", calls)
	}
}

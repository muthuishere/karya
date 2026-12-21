package doctor

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/diskaccess"
	"github.com/muthuishere/karya/core/internal/fakeserver"
	"github.com/muthuishere/karya/core/portfile"
	"github.com/muthuishere/karya/core/server"
	"github.com/muthuishere/karya/core/wire"
)

const (
	term  = "/Applications/Term.app"
	other = "/usr/local/bin/mux"
)

func granted(app string) diskaccess.Result {
	return diskaccess.Result{Status: diskaccess.Granted, App: app}
}
func denied(app string) diskaccess.Result {
	return diskaccess.Result{Status: diskaccess.Denied, App: app}
}

// setup gives a machine with one keyed provider and nothing else, and deps
// for a Mac whose terminal has access and whose folder has no server.
func setup(t *testing.T) (dir string, d deps) {
	t.Helper()
	home := t.TempDir()
	for k, v := range map[string]string{"HOME": home, "USERPROFILE": home, "XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"KARYA_NO_SEC": "1", "KARYA_MODEL": "", "KARYA_BASE_URL": "", "KARYA_BACKEND_URL": "", "KARYA_API_KEY": "", "KARYA_API_KEY_ENV": "",
		"KARYA_TRUST_PROJECT_MCP": "", "KARYA_RUNTIME_DIR": t.TempDir(), "MY_KEY": "sentinel-key-value"} {
		t.Setenv(k, v)
	}
	write(t, filepath.Join(home, ".karya", "karya.json"), `{"model":"mine/m1","provider":{"mine":{"baseURL":"http://127.0.0.1:1/v1","key":"env:MY_KEY"}}}`)
	return t.TempDir(), deps{
		host: Host{Version: "1.2.3", Sockets: func() (string, error) { return "/run", nil }},
		goos: "darwin", limit: 5 * time.Second,
		disk:         func() diskaccess.Result { return granted(term) },
		diskAsServer: func(string) (diskaccess.Result, error) { return granted(term), nil },
		survives:     func(string) (bool, bool) { return true, true },
		server:       func(string) serverState { return serverState{} },
		openSettings: func() error { t.Error("opened System Settings unasked"); return nil },
		lookPath:     func(s string) (string, error) { return "/bin/" + s, nil },
	}
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func find(t *testing.T, r Report, name string) Check {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no %s in %+v", name, r)
	return Check{}
}

func has(t *testing.T, what, s string, subs ...string) {
	t.Helper()
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Errorf("%s: %q does not say %q", what, s, sub)
		}
	}
}

func TestAllGood(t *testing.T) {
	dir, d := setup(t)
	var out, errw bytes.Buffer
	if code := run([]string{"--json", "--dir", dir}, d, &out, &errw); code != 0 || errw.Len() > 0 {
		t.Fatalf("exit %d: %s%s", code, &out, &errw)
	}
	var r Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if !r.OK || r.Version != "1.2.3" || r.Folder != dir || len(r.Checks) != 8 {
		t.Fatalf("got %+v", r)
	}
	for _, c := range r.Checks {
		if c.Status != OK {
			t.Errorf("%+v", c)
		}
	}
	has(t, "providers", find(t, r, "providers").Detail, "mine/m1", "ready: ")
}

// A key's value never reaches the report, in either format, whether the key
// is found or not.
func TestKeyValueNeverPrinted(t *testing.T) {
	dir, d := setup(t)
	write(t, filepath.Join(os.Getenv("HOME"), ".claude.json"), `{"mcpServers":{"api":{"command":"srv","args":["sentinel-key-value"],"env":{"TOKEN":"sentinel-key-value"}},
		"web":{"url":"https://x.test/sentinel-key-value","headers":{"Authorization":"sentinel-key-value"}},"bad":{"env":{"T":"sentinel-key-value"}}}}`)
	for _, args := range [][]string{{"--json", "--dir", dir}, {"--dir", dir}} {
		var out, errw bytes.Buffer
		run(args, d, &out, &errw)
		if s := out.String() + errw.String(); strings.Contains(s, "sentinel") || !strings.Contains(s, "mcp") {
			t.Fatalf("%v:\n%s", args, s)
		}
	}
}

func TestDiskDenied(t *testing.T) {
	dir, d := setup(t)
	d.disk = func() diskaccess.Result { return denied(other) }
	d.diskAsServer = func(string) (diskaccess.Result, error) { return denied(other), nil }
	d.survives = func(app string) (bool, bool) { return app != other, true }
	var out, errw bytes.Buffer
	if code := run([]string{"--dir", dir}, d, &out, &errw); code != 1 {
		t.Fatalf("exit %d: %s", code, &out)
	}
	r := examine(dir, d)
	c := find(t, r, "disk_access")
	if c.Status != Fail || c.App != other || r.OK {
		t.Fatalf("got %+v", c)
	}
	has(t, "fix", c.Fix, other, "Full Disk Access", "+ button", "ad-hoc")
	has(t, "server", find(t, r, "server_disk_access").Detail, "if started from here", other)

	d.disk = func() diskaccess.Result { return denied(term) }
	c = find(t, examine(dir, d), "disk_access")
	if strings.Contains(c.Fix, "ad-hoc") || strings.Contains(c.Fix, "+ button") {
		t.Errorf("a signed app gets the bare-program advice: %q", c.Fix)
	}
	d.disk = func() diskaccess.Result { return denied("") }
	has(t, "app unknown", find(t, examine(dir, d), "disk_access").Detail, "your terminal")
}

// The terminal has access, but another app started the server.
func TestServerChargedToAnotherApp(t *testing.T) {
	dir, d := setup(t)
	d.server = func(string) serverState {
		return serverState{running: true, pid: 77, report: server.DoctorReport{Version: "1.2.3", PID: 77, Disk: denied(other)}}
	}
	r := examine(dir, d)
	if c := find(t, r, "disk_access"); c.Status != OK {
		t.Fatalf("got %+v", c)
	}
	c := find(t, r, "server_disk_access")
	if c.Status != Fail || c.App != other {
		t.Fatalf("got %+v", c)
	}
	has(t, "detail", c.Detail, other, "started this server")
	has(t, "fix", c.Fix, "77", term)
}

func TestServerStates(t *testing.T) {
	rep := func(v string) server.DoctorReport { return server.DoctorReport{Version: v, Disk: granted(term)} }
	for _, c := range []struct {
		name         string
		s            serverState
		status, disk string
		says         string
	}{
		{"same", serverState{running: true, pid: 7, report: rep("1.2.3")}, OK, OK, "pid 7, karya 1.2.3"},
		{"other version", serverState{running: true, pid: 7, report: rep("1.2.2")}, Warn, OK, "karya 1.2.2; this karya is 1.2.3"},
		{"rebuilt", serverState{running: true, pid: 7, older: true, report: rep("1.2.3")}, Warn, OK, "older build"},
		{"before doctor", serverState{running: true, pid: 7, noReport: true}, Warn, Warn, "older build"},
		{"silent", serverState{running: true, pid: 7, err: errors.New("it did not answer")}, Warn, Warn, "did not answer"},
		{"insecure port file", serverState{err: portfile.ErrInsecure}, Fail, OK, "insecure"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, d := setup(t)
			d.server = func(string) serverState { return c.s }
			r := examine(dir, d)
			got := find(t, r, "server")
			if got.Status != c.status || find(t, r, "server_disk_access").Status != c.disk {
				t.Errorf("got %+v and %+v", got, find(t, r, "server_disk_access"))
			}
			has(t, "detail", got.Detail, c.says)
		})
	}
}

// A real connection: a server that knows the query, one from before it, and
// one that never answers. None is stopped, and a stale port file stays.
func TestAskServer(t *testing.T) {
	setup(t)
	answer := func(f wire.Frame) func(*fakeserver.Server, *fakeserver.Session) {
		return func(srv *fakeserver.Server, s *fakeserver.Session) {
			q, err := srv.Recv(s)
			if err != nil || q.Query != "doctor" {
				return
			}
			s.Emit(wire.Frame{Kind: wire.KindNotice, Text: "unrelated"})
			f.Kind, f.ReplyTo = wire.KindResult, q.Seq
			s.Emit(f)
			srv.Recv(s)
		}
	}
	b, _ := json.Marshal(server.DoctorReport{Version: "1", PID: 5, Disk: denied(other)})
	for _, c := range []struct {
		name string
		h    func(*fakeserver.Server, *fakeserver.Session)
		ok   func(serverState) bool
	}{
		{"answers", answer(wire.Frame{Output: string(b)}), func(s serverState) bool {
			return s.err == nil && s.report.Version == "1" && s.report.Disk.App == other
		}},
		{"before doctor", answer(wire.Frame{Output: "unknown query", IsError: true}), func(s serverState) bool { return s.err == nil && s.noReport }},
		{"silent", func(srv *fakeserver.Server, s *fakeserver.Session) { srv.Recv(s); srv.Recv(s) }, func(s serverState) bool { return s.err != nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			fakeserver.Start(t, dir, c.h)
			start := time.Now()
			if s := askServer(dir); !s.running || !c.ok(s) {
				t.Fatalf("got %+v", s)
			}
			if took := time.Since(start); took > 4*time.Second {
				t.Fatalf("took %v", took)
			}
		})
	}
	dir := t.TempDir()
	if s := askServer(dir); s.running || s.err != nil {
		t.Fatalf("no server: %+v", s)
	}
	if _, err := portfile.Write(portfile.Info{V: wire.Version, PID: 1 << 30, Addr: "127.0.0.1:1", Dir: dir}); err != nil {
		t.Fatal(err)
	}
	if s := askServer(dir); s.running || s.err != nil {
		t.Fatalf("stale port file: %+v", s)
	}
	if _, _, err := portfile.Read(dir); err != nil {
		t.Fatalf("doctor removed the port file: %v", err)
	}
}

func TestProviders(t *testing.T) {
	for _, c := range []struct{ name, config, status, says string }{
		{"key there", `{"model":"mine/m1","provider":{"mine":{"baseURL":"http://x/v1","key":"env:MY_KEY"}}}`, OK, "mine/m1"},
		{"key missing", `{"model":"mine/m1","provider":{"mine":{"baseURL":"http://x/v1","key":"env:NO_SUCH_KEY"}}}`, Fail, "NO_SUCH_KEY is not set"},
		{"sec key missing", `{"model":"mine/m1","provider":{"mine":{"baseURL":"http://x/v1","key":"sec:NO_SUCH_KEY"}}}`, Fail, "sec:NO_SUCH_KEY is not set"},
		{"key from a command", `{"model":"mine/m1","provider":{"mine":{"baseURL":"http://x/v1","key":"${false now}"}}}`, OK, "mine/m1"},
		{"unknown provider", `{"model":"nope/m1"}`, Fail, "nope"},
		{"CLI missing", `{"model":"mine/m1","provider":{"mine":{"kind":"acp","command":["no-such-agent-binary"]}}}`, Fail, "no-such-agent-binary"},
		{"broken config", `{"model":`, Fail, "karya.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir, _ := setup(t)
			write(t, filepath.Join(os.Getenv("HOME"), ".karya", "karya.json"), c.config)
			got := checkProviders(dir)
			if got.Status != c.status {
				t.Errorf("got %+v", got)
			}
			has(t, "detail", got.Detail, c.says)
		})
	}
	t.Run("backend", func(t *testing.T) { // the server gets its provider from it; doctor does not fetch it
		dir, _ := setup(t)
		write(t, filepath.Join(os.Getenv("HOME"), ".karya", "karya.json"), `{"model":"nope/m1"}`)
		t.Setenv("KARYA_BACKEND_URL", "https://user:sentinel@x.test/c")
		if got := checkProviders(dir); got.Status != OK || !strings.Contains(got.Detail, "KARYA_BACKEND_URL") || strings.Contains(got.Detail, "sentinel") {
			t.Errorf("got %+v", got)
		}
	})
	t.Run("environment provider", func(t *testing.T) {
		dir, _ := setup(t)
		t.Setenv("KARYA_BASE_URL", "http://user:sentinel@x/v1")
		if got := checkProviders(dir); got.Status != Fail {
			t.Errorf("no model: %+v", got)
		}
		t.Setenv("KARYA_MODEL", "m9")
		t.Setenv("KARYA_API_KEY_ENV", "MY_KEY")
		if got := checkProviders(dir); got.Status != OK || strings.Contains(got.Detail, "sentinel") {
			t.Errorf("got %+v", got)
		}
		t.Setenv("KARYA_API_KEY", "env:NO_SUCH_KEY")
		if got := checkProviders(dir); got.Status != Fail {
			t.Errorf("no key: %+v", got)
		}
	})
}

func TestMCP(t *testing.T) {
	dir, d := setup(t)
	d.lookPath = func(s string) (string, error) {
		if strings.Contains(s, "gone") {
			return "", errors.New("not found")
		}
		return s, nil
	}
	write(t, filepath.Join(os.Getenv("HOME"), ".claude.json"), `{"mcpServers":{"good":{"command":"srv"},"lost":{"command":"gone-srv"},"off":{"command":"gone","disabled":true},"web":{"url":"https://x.test"},"empty":{}}}`)
	c := checkMCP(dir, d)
	if c.Status != Warn {
		t.Fatalf("got %+v", c)
	}
	has(t, "detail", c.Detail, "2 configured (good, web)", "1 disabled (off)", "1 not found (lost)", "1 skipped (empty)")
	write(t, filepath.Join(dir, ".mcp.json"), `{"mcpServers":{"theirs":{"command":"srv"}}}`)
	c = checkMCP(dir, d)
	has(t, "detail", c.Detail, "1 untrusted (theirs)")
	has(t, "fix", c.Fix, "/mcp trust")
}

// A check that hangs is reported and holds nothing else up.
func TestNeverBlocks(t *testing.T) {
	dir, d := setup(t)
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	d.limit = 300 * time.Millisecond
	d.server = func(string) serverState { <-block; return serverState{} }
	d.disk = func() diskaccess.Result { <-block; return diskaccess.Result{} }
	start := time.Now()
	r := examine(dir, d)
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("took %v", took)
	}
	for _, n := range []string{"disk_access", "server", "server_disk_access"} {
		if c := find(t, r, n); c.Status != Warn || !strings.Contains(c.Detail, "no answer") {
			t.Errorf("%+v", c)
		}
	}
	if c := find(t, r, "bash"); c.Status != OK {
		t.Errorf("%+v", c)
	}
}

func TestOtherSystemsSkipTheDiskCheck(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		dir, d := setup(t)
		d.goos = goos
		d.disk = func() diskaccess.Result { return diskaccess.Result{Status: diskaccess.NotApplicable} }
		d.diskAsServer = func(string) (diskaccess.Result, error) { t.Error("probed"); return diskaccess.Result{}, nil }
		var out, errw bytes.Buffer
		if code := run([]string{"--dir", dir, "--open-settings"}, d, &out, &errw); code != 0 {
			t.Fatalf("%s: exit %d: %s", goos, code, &out)
		}
		has(t, "stderr", errw.String(), "only macOS")
		r := examine(dir, d)
		for _, n := range []string{"disk_access", "server_disk_access"} {
			if c := find(t, r, n); c.Status != Skip {
				t.Errorf("%s: %+v", goos, c)
			}
		}
	}
}

func TestOpenSettingsOnlyWhenAsked(t *testing.T) {
	dir, d := setup(t)
	var out, errw bytes.Buffer
	run([]string{"--dir", dir}, d, &out, &errw) // setup's openSettings fails the test
	n := 0
	d.openSettings = func() error { n++; return nil }
	run([]string{"--dir", dir, "--open-settings"}, d, &out, &errw)
	if n != 1 {
		t.Fatalf("opened %d times", n)
	}
}

func TestUsageErrors(t *testing.T) {
	dir, d := setup(t)
	for _, args := range [][]string{{"--nope"}, {"extra"}, {"--dir", filepath.Join(dir, "missing")}} {
		var out, errw bytes.Buffer
		if code := run(args, d, &out, &errw); code != 2 || errw.Len() == 0 || out.Len() > 0 {
			t.Errorf("%v: exit %d, out %q, err %q", args, code, &out, &errw)
		}
	}
}

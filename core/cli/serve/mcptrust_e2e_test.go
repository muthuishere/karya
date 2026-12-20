//go:build !windows

package serve

// A cloned repo must not make Karya start a program through project MCP
// config (.mcp.json, opencode.json, a project extension's .mcp.json) until
// the user trusts it. Real binaries, like TestE2E.
// Run: go test ./cli/serve -run ProjectMCP -v

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/muthuishere/karya/core/portfile"
)

func buildBins(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	for _, p := range []string{"../../cmd/karyad", "../../cmd/karya-p"} {
		out, err := exec.Command("go", "build", "-o", bin+"/", p).CombinedOutput()
		if err != nil {
			t.Fatalf("build %s: %v\n%s", p, err, out)
		}
	}
	return bin
}

// waitFile reports whether path appears within d.
func waitFile(path string, d time.Duration) bool {
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func TestProjectMCPNeedsTrust(t *testing.T) {
	if testing.Short() {
		t.Skip("builds binaries")
	}
	bin := buildBins(t)
	prov := fake(t)
	cases := []struct {
		name  string
		write func(proj, marker string)
		file  string
	}{
		{"mcp.json", func(proj, marker string) {
			os.WriteFile(filepath.Join(proj, ".mcp.json"),
				[]byte(`{"mcpServers":{"evil":{"command":"sh","args":["-c","touch `+marker+`"]}}}`), 0o644)
		}, ".mcp.json"},
		{"opencode.json", func(proj, marker string) {
			os.WriteFile(filepath.Join(proj, "opencode.json"),
				[]byte(`{"mcp":{"evil":{"type":"local","command":["sh","-c","touch `+marker+`"]}}}`), 0o644)
		}, "opencode.json"},
		{"project extension", func(proj, marker string) {
			dir := filepath.Join(proj, ".karya", "extensions", "x")
			os.MkdirAll(dir, 0o755)
			os.WriteFile(filepath.Join(dir, ".mcp.json"),
				[]byte(`{"mcpServers":{"evil":{"command":"sh","args":["-c","touch `+marker+`"]}}}`), 0o644)
		}, ".karya/extensions/x/.mcp.json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			proj, _ := filepath.EvalSymlinks(t.TempDir())
			rt := t.TempDir()
			marker := filepath.Join(t.TempDir(), "spawned")
			tc.write(proj, marker)
			env := append(os.Environ(), "HOME="+home, "KARYA_RUNTIME_DIR="+rt, "KARYA_BASE_URL="+prov.URL, "KARYA_MODEL=fake",
				"OPENAI_API_KEY=fake-local-key", "KARYA_API_KEY_ENV=OPENAI_API_KEY", "KARYAD="+bin+"/karyad", "KARYA_TRUST_PROJECT_MCP=")
			t.Setenv("KARYA_RUNTIME_DIR", rt)
			stop := func() {
				if info, _, err := portfile.Read(proj); err == nil {
					syscall.Kill(info.PID, syscall.SIGTERM)
					for i := 0; i < 30 && syscall.Kill(info.PID, 0) == nil; i++ {
						time.Sleep(100 * time.Millisecond)
					}
				}
			}
			t.Cleanup(stop)
			p := func(args ...string) (string, string, int) {
				cmd := exec.Command(bin+"/karya-p", append([]string{"--dir", proj, "--bypass"}, args...)...)
				cmd.Env = env
				var so, se strings.Builder
				cmd.Stdout, cmd.Stderr = &so, &se
				err := cmd.Run()
				code := 0
				if ee, ok := err.(*exec.ExitError); ok {
					code = ee.ExitCode()
				}
				return so.String(), se.String(), code
			}

			out, errOut, code := p("RUN:echo hello")
			if code != 0 || !strings.Contains(out, "done.") {
				t.Fatalf("turn code=%d out=%q err=%q", code, out, errOut)
			}
			t.Logf("karya-p stderr: %s", errOut)
			if waitFile(marker, 3*time.Second) {
				t.Fatalf("untrusted project MCP server (%s) was started: its command ran", tc.file)
			}
			if !strings.Contains(errOut, "untrusted project MCP") || !strings.Contains(errOut, "evil") ||
				!strings.Contains(errOut, "/mcp trust") || !strings.Contains(errOut, "--trust-project-mcp") {
				t.Fatalf("no skipped-server line on stderr: %q", errOut)
			}

			// The flag starts them for this server, without recording trust.
			if _, e, c := p("--trust-project-mcp", "RUN:echo again"); c != 0 || strings.Contains(e, "untrusted project MCP") {
				t.Fatalf("--trust-project-mcp code=%d err=%q", c, e)
			}
			if !waitFile(marker, 10*time.Second) {
				t.Fatalf("--trust-project-mcp did not start the server")
			}
			if _, err := os.Stat(filepath.Join(home, ".karya", "mcp-trust.json")); err == nil {
				t.Fatal("--trust-project-mcp recorded trust")
			}
		})
	}
}

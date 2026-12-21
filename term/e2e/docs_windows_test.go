package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The PowerShell example in docs/ctl.md, run as it is written there against a
// fake model. (It opens a console window for the UI it drives.)
func TestPowerShellExampleInDocs(t *testing.T) {
	doc, err := os.ReadFile("../../docs/ctl.md")
	if err != nil {
		t.Skip("docs/ctl.md is not here:", err)
	}
	_, code, _ := strings.Cut(strings.ReplaceAll(string(doc), "\r\n", "\n"), "```powershell\n")
	code, _, ok := strings.Cut(code, "```")
	if !ok {
		t.Fatal("no PowerShell example in docs/ctl.md")
	}
	api := newFakeAPI(t, "openai", echoThenDone(toolCall{"bash", map[string]any{"command": "echo hi> hello.txt"}}))
	e := newEnv(t, configJSON(map[string]*fakeAPI{"fake": api}, nil))
	bin := tempDir(t)
	b, err := os.ReadFile(e.bin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "karya.exe"), b, 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(bin, "example.ps1")
	writeFile(t, script, code)
	temp := tempDir(t)
	cmd := exec.Command("powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script)
	cmd.Env = append(append([]string{}, e.vars...), "KARYA_MODEL=fake/m1", "PATH="+bin+";"+os.Getenv("PATH"), "TEMP="+temp, "TMP="+temp)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "done.") {
		t.Fatalf("%v\n%s", err, out)
	}
	made, _ := filepath.Glob(filepath.Join(temp, "karya-e2e-*", "hello.txt"))
	if len(made) != 1 {
		t.Fatalf("hello.txt: %v\n%s", made, out)
	}
}

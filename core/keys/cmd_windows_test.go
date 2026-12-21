package keys

import (
	"os"
	"path/filepath"
	"testing"
)

// A ${command} key reference runs in cmd.exe where there is no sh.
func TestCommandRefWithoutSh(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my keys")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, "k.txt")
	os.WriteFile(f, []byte("fake-local-key\r\n"), 0o600)
	t.Setenv("PATH", filepath.Join(os.Getenv("SystemRoot"), "System32"))
	if v, err := runCommandRef("${type \"" + f + "\"}"); err != nil || v != "fake-local-key" {
		t.Fatalf("%q %v", v, err)
	}
}

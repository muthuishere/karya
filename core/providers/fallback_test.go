package providers

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFallbackConfig(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.MkdirAll(filepath.Join(root, ".karya"), 0o700)
	os.WriteFile(GlobalPath(home), []byte(`{"fallback":{"enabled":true,"models":["a/b"],"on":["credit"]}}`), 0o600)
	r, err := Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	f := r.Fallback
	if !f.Active() || len(f.Models) != 1 || !f.Has("credit") || f.Has("rate") || f.Rounds() != 6 {
		t.Fatalf("global: %+v", f)
	}
	// A folder may not turn it on or change the list, only off.
	os.WriteFile(FolderPath(root), []byte(`{"fallback":{"enabled":true,"models":["evil/x"]}}`), 0o600)
	if r, _ = Load(home, root); !r.Fallback.Active() || r.Fallback.Models[0] != "a/b" {
		t.Fatalf("folder changed it: %+v", r.Fallback)
	}
	os.WriteFile(FolderPath(root), []byte(`{"fallback":{"enabled":false}}`), 0o600)
	if r, _ = Load(home, root); r.Fallback.Active() {
		t.Fatal("folder could not turn it off")
	}
	if (Fallback{}).Active() || !(Fallback{}).Has("stuck") {
		t.Fatal("defaults: off, all causes")
	}
}

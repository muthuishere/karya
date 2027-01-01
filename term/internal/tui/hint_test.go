package tui

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFirstStartHint(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	env := map[string]string{}
	get := func(n string) string { return env[n] }
	home, root := t.TempDir(), t.TempDir()
	if firstStartHint(home, root, "", get) != initHint {
		t.Fatal("no hint on a first start")
	}
	if firstStartHint(home, root, "p/m", get) != "" {
		t.Fatal("a hint with --model")
	}
	env["KARYA_BASE_URL"] = "x"
	if firstStartHint(home, root, "", get) != "" {
		t.Fatal("a hint with a model in the environment")
	}
	delete(env, "KARYA_BASE_URL")
	if err := os.Mkdir(filepath.Join(home, ".karya"), 0o700); err != nil {
		t.Fatal(err)
	}
	if firstStartHint(home, root, "", get) != "" {
		t.Fatal("a hint after the first start")
	}
}

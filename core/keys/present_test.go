package keys

import (
	"os"
	"path/filepath"
	"testing"
)

// Present answers from names alone: a command is never run.
func TestPresent(t *testing.T) {
	t.Setenv("KARYA_NO_SEC", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.WriteFile(filepath.Join(home, ".karya", ".env"), []byte("FROM_DOTENV=v\nEMPTY=\n"), 0o600)
	t.Setenv("FROM_ENV", "v")
	ran := filepath.Join(home, "ran")
	SetAliases(map[string]string{"ALIASED": "env:FROM_ENV", "BY_COMMAND": "${touch " + ran + "}"})
	t.Cleanup(func() { SetAliases(nil) })

	for ref, want := range map[string][2]bool{
		"env:FROM_ENV":         {true, true},
		"${FROM_ENV}":          {true, true},
		"env:FROM_DOTENV":      {true, true},
		"dotenv:FROM_DOTENV":   {true, true},
		"dotenv:EMPTY":         {false, true},
		"env:ALIASED":          {true, true},
		"env:NOPE":             {false, true},
		"sec:NOPE":             {false, true},
		"":                     {false, true},
		"${touch " + ran + "}": {false, false},
		"env:BY_COMMAND":       {false, false},
	} {
		if p, k := Present(ref); p != want[0] || k != want[1] {
			t.Errorf("Present(%q) = %v %v, want %v", ref, p, k, want)
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("Present ran the command")
	}
}

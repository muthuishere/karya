package importer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/providers"
)

func TestInitWritesADefaultModelOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", "")
	env := Env{Home: home, Root: t.TempDir(), Getenv: func(string) string { return "" },
		LookPath: func(string) (string, error) { return "", errors.New("no") },
		HasKey:   func(string) bool { return false }, Reachable: func(string) bool { return false },
		AutoModel: func(*providers.Registry) string { return "claude/default" }}
	path := providers.GlobalPath(home)
	put := func(s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	apply := func() (*Report, error) {
		t.Helper()
		r, err := Scan(env)
		if err != nil {
			t.Fatal(err)
		}
		return r, Apply(env, r)
	}
	// no file, then a file with other settings
	for _, before := range []string{"", `{"smallModel":"openai/x"}`} {
		if before != "" {
			put(before)
		}
		r, err := apply()
		if err != nil || r.Model != "claude/default" || !strings.Contains(r.Text(), "claude/default") {
			t.Fatalf("%q: %v %+v", before, err, r)
		}
		reg, err := providers.Load(home, env.Root)
		if err != nil || reg.Model != "claude/default" || (before != "" && reg.SmallModel != "openai/x") {
			t.Fatalf("%q: config not read back: %v %+v", before, err, reg)
		}
	}
	// a model the user set stays
	put(`{"model":"openai/mine"}`)
	if r, err := apply(); err != nil || r.Model != "" || r.Changes() {
		t.Fatalf("a set model was planned over: %v %+v", err, r)
	}
	// comments are not lost
	commented := "{\n  // mine\n  \"smallModel\": \"openai/x\"\n}"
	put(commented)
	r, err := apply()
	b, _ := os.ReadFile(path)
	if string(b) != commented {
		t.Fatalf("a commented file was rewritten (%v, %+v): %s", err, r, b)
	}
}

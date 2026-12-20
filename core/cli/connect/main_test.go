package connect

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetKeyRefKeepsOtherSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".karya", "karya.json")
	os.MkdirAll(filepath.Dir(path), 0o700)
	os.WriteFile(path, []byte(`{"model":"groq/x","provider":{"groq":{"baseURL":"https://g/v1"}}}`), 0o600)
	if err := setKeyRef(path, "groq", "sec:G"); err != nil {
		t.Fatal(err)
	}
	if err := setKeyRef(path, "openai", "env:OPENAI_API_KEY"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	s := string(b)
	for _, want := range []string{`"model": "groq/x"`, `"baseURL": "https://g/v1"`, `"key": "sec:G"`, `"key": "env:OPENAI_API_KEY"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
}

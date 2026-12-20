package keys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEnvRefs(t *testing.T) {
	for ref, env := range map[string]string{"env:GROQ_API_KEY": "GROQ_API_KEY", "MY_KEY": "MY_KEY"} {
		k, err := Resolve(ref)
		if err != nil || k.Env != env || k.Value != "" {
			t.Fatalf("%s -> %+v %v", ref, k, err)
		}
	}
	if k, err := Resolve(""); err != nil || k != (Key{}) {
		t.Fatalf("empty -> %+v %v", k, err)
	}
}

func TestRedact(t *testing.T) {
	secret := "sk-test-0123456789abcdef"
	out := string(Redact([]byte("token="+secret+" done"), map[string]string{"KEY": secret}))
	if strings.Contains(out, secret) || !strings.Contains(out, "done") {
		t.Fatalf("redact: %q", out)
	}
}

func TestAliasResolvesBareName(t *testing.T) {
	t.Setenv("KARYA_NO_SEC", "1")
	t.Setenv("REAL_KEY", "sk-real")
	t.Setenv("ANTHROPIC_API_KEY", "")
	SetAliases(map[string]string{"ANTHROPIC_API_KEY": "env:REAL_KEY"})
	defer SetAliases(nil)
	k, err := Resolve("env:ANTHROPIC_API_KEY")
	if err != nil || k.Env != "REAL_KEY" {
		t.Fatalf("got %+v %v", k, err)
	}
	if !Has("ANTHROPIC_API_KEY") {
		t.Fatal("Has should follow the alias")
	}
}

func TestCommandRef(t *testing.T) {
	t.Setenv("KARYA_NO_SEC", "1")
	k, err := Resolve("${printf sk-from-cmd}")
	if err != nil || k.Value != "sk-from-cmd" {
		t.Fatalf("%+v %v", k, err)
	}
	SetAliases(map[string]string{"ANTHROPIC_API_KEY": "${echo via-alias}"})
	defer SetAliases(nil)
	if k, err := Resolve("ANTHROPIC_API_KEY"); err != nil || k.Value != "via-alias" {
		t.Fatalf("%+v %v", k, err)
	}
	t.Setenv("BRACED", "b-val")
	if k, err := Resolve("${env:BRACED}"); err != nil || k.Env != "BRACED" {
		t.Fatalf("braced ref: %+v %v", k, err)
	}
	if _, err := Resolve("${exit 1}"); err == nil {
		t.Fatal("failing command must error")
	}
}

func TestCommandRefExpires(t *testing.T) {
	dir := t.TempDir()
	counter := filepath.Join(dir, "n")
	os.WriteFile(counter, []byte("0"), 0o600)
	// Each run prints a new number: the file is bumped before it is printed.
	ref := "${n=$(cat " + counter + "); n=$((n+1)); echo $n > " + counter + "; echo tok$n}"
	t0 := time.Now()
	cmdMu.Lock()
	cmdCache = map[string]cmdEntry{}
	now = func() time.Time { return t0 }
	cmdMu.Unlock()
	defer func() { cmdMu.Lock(); now = time.Now; cmdMu.Unlock() }()
	a, err := runCommandRef(ref)
	b, _ := runCommandRef(ref)
	if err != nil || a != "tok1" || b != "tok1" {
		t.Fatalf("within the TTL the value is reused: %q %q %v", a, b, err)
	}
	cmdMu.Lock()
	now = func() time.Time { return t0.Add(CommandTTL + time.Minute) }
	cmdMu.Unlock()
	if c, _ := runCommandRef(ref); c != "tok2" {
		t.Fatalf("after the TTL the command runs again: %q", c)
	}
}

func TestHasCommand(t *testing.T) {
	for s, want := range map[string]bool{
		"${gcloud auth print-access-token}":        true,
		"Bearer ${gcloud auth print-access-token}": true,
		"Bearer ${TOKEN}":                          false,
		"${A} and ${op read op://x/y}":             true,
		"plain":                                    false,
		"${unterminated cmd":                       false,
	} {
		if HasCommand(s) != want {
			t.Errorf("HasCommand(%q) = %v", s, !want)
		}
	}
}

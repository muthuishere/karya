package codemode

import (
	"os"
	"path/filepath"
	"testing"
)

func writeJSON(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

type fixture struct{ home, root, policy string }

func newFixture(t *testing.T) fixture {
	t.Setenv("KARYA_CODE_MODE", "")
	t.Setenv("KARYA_SETTINGS", "")
	d := t.TempDir()
	return fixture{home: filepath.Join(d, "home"), root: filepath.Join(d, "proj"), policy: filepath.Join(d, "policy.json")}
}

func (f fixture) load() Config { return Load(DefaultPaths(f.home, f.root, f.policy)) }

func TestDefaultIsOff(t *testing.T) {
	f := newFixture(t)
	if on, _ := f.load().Decide(Inputs{Ref: "p/m"}); on {
		t.Fatal("code mode is on with no config")
	}
}

func TestProjectConfigCannotEnable(t *testing.T) {
	f := newFixture(t)
	writeJSON(t, filepath.Join(f.root, ".karya", "karya.json"), `{"code_mode":{"enabled":true}}`)
	writeJSON(t, filepath.Join(f.root, ".karya", "karya.local.json"), `{"code_mode":{"enabled":true}}`)
	c := f.load()
	if on, why := c.Decide(Inputs{Ref: "p/m"}); on {
		t.Fatalf("a folder switched code mode on: %s", why)
	}
	if len(c.Warnings) != 2 {
		t.Fatalf("warnings = %v", c.Warnings)
	}
}

func TestUserEnablesFolderAndPolicyDisable(t *testing.T) {
	f := newFixture(t)
	writeJSON(t, filepath.Join(f.home, ".karya", "karya.json"), `{"code_mode":{"enabled":true,"fallback_after":5,"models":{"a/x":"off","a/y":"on","a/z":"bogus"}}}`)
	c := f.load()
	if c.FallbackAfter != 5 || len(c.Warnings) != 1 {
		t.Fatalf("config = %+v", c)
	}
	if on, _ := c.Decide(Inputs{Ref: "a/m"}); !on {
		t.Fatal("user enabled, still off")
	}
	if on, _ := c.Decide(Inputs{Ref: "a/x"}); on {
		t.Fatal("model rule off ignored")
	}
	if on, _ := c.Decide(Inputs{Ref: "a/y", Fallbacks: 9}); !on {
		t.Fatal("model rule on must ignore the fallback record")
	}
	if on, _ := c.Decide(Inputs{Ref: "a/m", Fallbacks: AutoOffAfter}); on {
		t.Fatal("auto model with 3 fallbacks starts in code mode")
	}
	if on, _ := c.Decide(Inputs{Ref: "a/m", OwnTools: true}); on {
		t.Fatal("ACP/exec provider got code mode")
	}

	writeJSON(t, filepath.Join(f.root, ".karya", "karya.json"), `{"code_mode":{"enabled":false}}`)
	if on, _ := f.load().Decide(Inputs{Ref: "a/m"}); on {
		t.Fatal("folder enabled:false ignored")
	}

	t.Setenv("KARYA_CODE_MODE", "on") // env beats the folder
	if on, _ := f.load().Decide(Inputs{Ref: "a/m"}); !on {
		t.Fatal("KARYA_CODE_MODE=on ignored")
	}
	yes := true
	writeJSON(t, f.policy, `{"code_mode":{"enabled":false}}`)
	c = f.load()
	if on, _ := c.Decide(Inputs{Ref: "a/m", Session: &yes}); on {
		t.Fatal("policy off must beat env and /codemode on")
	}
}

func TestEnvAndSessionOverride(t *testing.T) {
	f := newFixture(t)
	t.Setenv("KARYA_CODE_MODE", "on")
	c := f.load()
	if on, _ := c.Decide(Inputs{Ref: "a/m"}); !on {
		t.Fatal("env on ignored")
	}
	no := false
	if on, _ := c.Decide(Inputs{Ref: "a/m", Session: &no}); on {
		t.Fatal("/codemode off ignored")
	}
	yes := true
	if on, _ := c.Decide(Inputs{Ref: "a/m", Session: &yes, FellBack: true}); on {
		t.Fatal("a fallen-back session stays off")
	}
	t.Setenv("KARYA_CODE_MODE", "off")
	writeJSON(t, filepath.Join(f.home, ".karya", "karya.json"), `{"code_mode":{"enabled":true}}`)
	if on, _ := f.load().Decide(Inputs{Ref: "a/m"}); on {
		t.Fatal("env off ignored")
	}
}

func TestFallbackRecord(t *testing.T) {
	p := filepath.Join(t.TempDir(), "cache", "codemode-models.json")
	for i := 1; i <= 3; i++ {
		n, err := AddFallback(p, "a/m", "2026-11-24")
		if err != nil || n != i {
			t.Fatalf("n=%d err=%v", n, err)
		}
	}
	AddFallback(p, "b/m", "2026-11-24")
	if r := LoadRecord(p); r["a/m"].Fallbacks != 3 || r["a/m"].Last != "2026-11-24" || r["b/m"].Fallbacks != 1 {
		t.Fatalf("record = %+v", r)
	}
	if err := ClearRecord(p, "a/m"); err != nil {
		t.Fatal(err)
	}
	if r := LoadRecord(p); r["a/m"].Fallbacks != 0 || r["b/m"].Fallbacks != 1 {
		t.Fatalf("after clear = %+v", r)
	}
}

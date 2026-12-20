package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/muthuishere/karya/core/providers"
)

// A picked model is the default for new sessions, also after a restart; a
// session that already ran keeps the model it ran on.
func TestPickedModelSticksForNewSessions(t *testing.T) {
	t.Setenv("KARYA_WEB", "off")
	t.Setenv("FAKE_KEY", "fake-local-key")
	t.Setenv("HOME", t.TempDir())
	home, root := t.TempDir(), t.TempDir()
	cfg := `{"model":"one/m1","provider":{"one":{"baseURL":"http://127.0.0.1:9/v1","key":"env:FAKE_KEY"}}}`
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600)
	start := func() *Toolnexus {
		reg, err := providers.Load(home, root)
		if err != nil {
			t.Fatal(err)
		}
		e := &Toolnexus{root: root}
		if err := e.UseRegistry(reg, ""); err != nil {
			t.Fatal(err)
		}
		return e
	}
	ref := func(e *Toolnexus, s string) string {
		p, err := e.ProviderFor(s)
		if err != nil {
			t.Fatal(err)
		}
		return p.Ref
	}
	e := start()
	if got := ref(e, "old"); got != "one/m1" { // old runs on the config default
		t.Fatalf("old = %q", got)
	}
	if _, err := e.SetModel("a", "one/m2"); err != nil {
		t.Fatal(err)
	}
	if got := ref(e, "new1"); got != "one/m2" {
		t.Fatalf("new session after pick = %q", got)
	}
	e = start() // server restart
	if got := ref(e, "new2"); got != "one/m2" {
		t.Fatalf("new session after restart = %q", got)
	}
	if got := ref(e, "old"); got != "one/m1" {
		t.Fatalf("continued session moved to %q", got)
	}
}

package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Hook processes must not inherit credentials. Only variable names are
// compared or printed: the test shell may hold real keys.

func envNames(env []string) map[string]bool {
	m := map[string]bool{}
	for _, kv := range env {
		if i := strings.Index(kv[1:], "="); i >= 0 {
			m[kv[:i+1]] = true
		}
	}
	return m
}

func TestHookEnvTable(t *testing.T) {
	in := []string{
		"PATH=/usr/bin", "HOME=/home/u", "LANG=C", "PWD=/x", "OLDPWD=/y", "EDITOR=vi",
		"FAKE_API_KEY=fake-key-value", "my_token=fake-key-value", "Db_Password=fake-key-value",
		"CLIENT_SECRET=fake-key-value", "SMTP_PW=fake-key-value", "SSH_KEYPATH=/k",
		"FAKE_PROVIDER_CRED=fake-key-value", "fake_provider_cred2=fake-key-value",
		"PASSED_TOKEN=fake-key-value", "=C:=C:\\work",
	}
	got := envNames(hookEnv(in, []string{"FAKE_PROVIDER_CRED", "FAKE_PROVIDER_CRED2"}, []string{"passed_token"}))
	for _, keep := range []string{"PATH", "HOME", "LANG", "PWD", "OLDPWD", "EDITOR", "PASSED_TOKEN", "=C:"} {
		if !got[keep] {
			t.Errorf("%s was dropped", keep)
		}
	}
	for _, drop := range []string{"FAKE_API_KEY", "my_token", "Db_Password", "CLIENT_SECRET", "SMTP_PW", "SSH_KEYPATH",
		"FAKE_PROVIDER_CRED", "fake_provider_cred2"} {
		if got[drop] {
			t.Errorf("%s reached the hook", drop)
		}
	}
}

func TestPassEnvGuards(t *testing.T) {
	d := &Dispatcher{}
	h := &Hook{AllowedEnvVars: []string{"A_TOKEN", "B_TOKEN"}}
	if got := d.passEnv(h, &Config{}); len(got) != 2 {
		t.Fatalf("user hook: %v", got)
	}
	if got := d.passEnv(h, &Config{allowedEnv: []string{"B_TOKEN"}}); len(got) != 1 || got[0] != "B_TOKEN" {
		t.Fatalf("policy narrows: %v", got)
	}
	for _, src := range []Source{SourceProject, SourceLocal} {
		h.src = src
		if got := d.passEnv(h, &Config{}); got != nil {
			t.Fatalf("%s hook got %v", src, got)
		}
	}
}

// A real command hook: provider key variables (also ones the keyLike rule
// would miss) and key-shaped ones are gone; ordinary ones and allowedEnvVars
// opt-ins remain.
func TestCommandHookEnvHasNoKeys(t *testing.T) {
	unixOnly(t)
	t.Setenv("FAKE_PROVIDER_CRED", "fake-key-value")
	t.Setenv("FAKE_HEADER_CRED", "fake-key-value")
	t.Setenv("FAKE_ALIAS_CRED", "fake-key-value")
	t.Setenv("FAKE_VENDOR_API_KEY", "fake-key-value")
	t.Setenv("FAKE_OPTIN_TOKEN", "fake-key-value")
	t.Setenv("KARYA_TEST_PLAIN", "plain")
	dump := `awk 'BEGIN{for (k in ENVIRON) print k}' > "$KARYA_PROJECT_DIR/names"`
	// Provider entries live in the same user settings file as the hooks.
	settings := strings.TrimSuffix(hooksJSON("PreToolUse", "", cmd(dump, `,"allowedEnvVars":["FAKE_OPTIN_TOKEN"]`)), "}") +
		`,"secrets":{"FAKE_ALIAS_CRED":"sec:SOMEWHERE"}` +
		`,"provider":{"fakeco":{"style":"openai","baseURL":"https://llm.example.com/v1","key":"env:FAKE_PROVIDER_CRED","headers":{"X-Extra":"Bearer ${FAKE_HEADER_CRED}"}}}}`
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	d, _, root := setup(t, settings, "")
	if r := d.Fire(context.Background(), toolCall("bash", "ls")); r.Ran != 1 || len(r.Errors) > 0 {
		t.Fatalf("hook did not run: ran=%d errors=%d", r.Ran, len(r.Errors))
	}
	b, err := os.ReadFile(filepath.Join(root, "names"))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, n := range strings.Fields(string(b)) {
		names[n] = true
	}
	for _, keep := range []string{"PATH", "HOME", "KARYA_TEST_PLAIN", "KARYA_PROJECT_DIR", "FAKE_OPTIN_TOKEN"} {
		if !names[keep] {
			t.Errorf("%s missing from the hook env", keep)
		}
	}
	for _, drop := range []string{"FAKE_PROVIDER_CRED", "FAKE_HEADER_CRED", "FAKE_ALIAS_CRED", "FAKE_VENDOR_API_KEY"} {
		if names[drop] {
			t.Errorf("%s reached the hook", drop)
		}
	}
	for n := range names {
		if hasKeyPart(strings.ToUpper(n)) && n != "FAKE_OPTIN_TOKEN" {
			t.Errorf("key-shaped %s reached the hook", n)
		}
	}
}

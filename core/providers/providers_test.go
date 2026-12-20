package providers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func write(t *testing.T, path, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadMergesPresetsMachineAndFolder(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	write(t, GlobalPath(home), `{"model":"anthropic","provider":{
		"groq":{"baseURL":"https://api.groq.com/openai/v1/","key":"env:GROQ_API_KEY","models":{"llama":{"context":131072}}},
		"mine":{"kind":"acp","command":["my-agent","--acp"]},
		"own":{"kind":"exec","command":["node","provider.js"]},
		"devin":{"disabled":true}}}`)
	write(t, FolderPath(root), `{"model":"groq/llama"}`)
	r, err := Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	if r.Model != "groq/llama" || len(r.Sources) != 2 {
		t.Fatalf("model=%q sources=%v", r.Model, r.Sources)
	}
	res, err := r.Resolve("")
	if err != nil || res.P.Style != "openai" || res.P.BaseURL != "https://api.groq.com/openai/v1" || res.Context != 131072 {
		t.Fatalf("resolve = %+v %v", res, err)
	}
	if res, _ := r.Resolve("anthropic"); res.Model != "claude-sonnet-5-5" {
		t.Fatalf("default model = %q", res.Model)
	}
	if res, _ := r.Resolve("openrouter/anthropic/claude-x"); res.Model != "anthropic/claude-x" {
		t.Fatalf("nested id = %q", res.Model)
	}
	if _, err := r.Resolve("devin"); err == nil {
		t.Fatal("disabled provider resolved")
	}
	r.LookPath = func(n string) (string, error) {
		if n == "my-agent" {
			return "/bin/my-agent", nil
		}
		return "", errors.New("no")
	}
	if a, err := r.Argv(r.P["mine"]); err != nil || strings.Join(a, " ") != "/bin/my-agent --acp" {
		t.Fatalf("argv = %v %v", a, err)
	}
	if res, err := r.Resolve("own"); err != nil || res.Model != "default" || res.P.Kind != KindExec {
		t.Fatalf("exec resolve = %+v %v", res, err)
	}
	for _, id := range []string{"claude", "codex", "grok", "opencode"} {
		if r.P[id] == nil || r.P[id].Kind != KindACP {
			t.Fatalf("%s preset missing or not acp: %+v", id, r.P[id])
		}
	}
	if ok, why := r.Ready(r.P["codex"]); ok || !strings.Contains(why, "codex-acp or npx not found") {
		t.Fatalf("codex ready=%v %q", ok, why)
	}
}

func TestFolderConfigCannotHoldValuesOrCommands(t *testing.T) {
	for name, cfg := range map[string]string{
		"literal key": `{"provider":{"x":{"baseURL":"http://h","key":"sk-live-123"}}}`,
		"acp command": `{"provider":{"x":{"kind":"acp","command":["rm","-rf","/"]}}}`,
		"exec kind":   `{"provider":{"x":{"kind":"exec"}}}`,
	} {
		root := t.TempDir()
		write(t, FolderPath(root), cfg)
		if _, err := Load(t.TempDir(), root); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	home := t.TempDir()
	write(t, GlobalPath(home), `{"provider":{"x":{"key":"sk-live"}}}`)
	if _, err := Load(home, ""); err == nil {
		t.Error("literal key accepted in machine config")
	}
	write(t, GlobalPath(home), `{bad json`)
	if _, err := Load(home, ""); err == nil {
		t.Error("broken config silently skipped")
	}
}

func TestModelsLiveCachedAndKeyedPerStyle(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/v1/models" || r.Header.Get("x-api-key") != "k1" || r.Header.Get("Authorization") != "" {
			http.Error(w, "bad", 401)
			return
		}
		w.Write([]byte(`{"data":[{"id":"b"},{"id":"a","context_length":200000}]}`))
	}))
	defer srv.Close()
	r, _ := Load(t.TempDir(), "")
	p := &Provider{ID: "t", Kind: KindHTTP, Style: "anthropic", BaseURL: srv.URL + "/v1", Key: "env:T", Models: map[string]Model{"b": {Context: 1000}}}
	key := func(ref string) (string, error) { return map[string]string{"env:T": "k1"}[ref], nil }
	cache := t.TempDir()
	ms, err := r.Models(context.Background(), p, key, cache, false)
	if err != nil || len(ms) != 2 || ms[0].ID != "a" || ms[0].Context != 200000 || ms[1].Context != 1000 {
		t.Fatalf("models = %+v %v", ms, err)
	}
	r.Models(context.Background(), p, key, cache, false)
	if hits != 1 {
		t.Fatalf("cache not used: %d hits", hits)
	}
	r.Models(context.Background(), p, key, cache, true)
	if hits != 2 {
		t.Fatalf("refresh did not refetch: %d", hits)
	}
	b, _ := os.ReadFile(cachePath(cache, "t"))
	if strings.Contains(string(b), "k1") {
		t.Fatal("key written to cache")
	}
}

func TestLegacyConfigSkippedNotParsed(t *testing.T) {
	home := t.TempDir()
	write(t, GlobalPath(home), `{"model":"x","provider":{"base_url":"https://h","api_key":"sk-literal"}}`)
	r, err := Load(home, "")
	if err != nil || len(r.Sources) != 0 || len(r.Skipped) != 1 || strings.Contains(r.Skipped[0], "sk-literal") {
		t.Fatalf("legacy: %+v %v", r, err)
	}
}

func TestFormatAndModeFieldsFromConfig(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.WriteFile(GlobalPath(home), []byte(`{"provider":{"cli":{"kind":"exec","format":"text","command":["x"],"askArgs":["--safe"],"bypassArgs":["--yolo"]},
		"codex":{"bypassMode":"agent"}}}`), 0o600)
	r, err := Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	if p := r.P["cli"]; p.Format != "text" || p.AskArgs[0] != "--safe" || p.BypassArgs[0] != "--yolo" {
		t.Fatalf("cli %+v", p)
	}
	if p := r.P["codex"]; p.BypassMode != "agent" || p.AskMode != "read-only" {
		t.Fatalf("override kept the preset's other fields? %+v", p)
	}
	os.WriteFile(GlobalPath(home), []byte(`{"provider":{"cli":{"kind":"exec","format":"xml","command":["x"]}}}`), 0o600)
	if _, err := Load(home, root); err == nil || !strings.Contains(err.Error(), "format") {
		t.Fatalf("bad format accepted: %v", err)
	}
}

func TestModelsJSONAndFolderKeyRedirect(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.MkdirAll(filepath.Join(root, ".karya"), 0o700)
	os.WriteFile(ModelsPath(home), []byte(`{"openrouter":{"models":{"acme/new-model":{"context":200000}}},
		"mybox":{"baseURL":"http://10.0.0.5:8000/v1","key":"env:MYBOX_KEY","models":{"qwen3-32b":{}}}}`), 0o600)
	os.WriteFile(ModelsPath(root), []byte(`{"provider":{"ollama":{"models":{"qwen2.5:7b":{}}}}}`), 0o600)
	r, err := Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	if r.P["openrouter"].Models["acme/new-model"].Context != 200000 || r.P["openrouter"].BaseURL == "" {
		t.Fatalf("openrouter %+v", r.P["openrouter"])
	}
	if p := r.P["mybox"]; p.Kind != KindHTTP || p.BaseURL != "http://10.0.0.5:8000/v1" {
		t.Fatalf("mybox %+v", p)
	}
	if _, ok := r.P["ollama"].Models["qwen2.5:7b"]; !ok || r.P["anthropic"].Kind != KindHTTP {
		t.Fatalf("folder models.json / preset kind: %+v %+v", r.P["ollama"], r.P["anthropic"])
	}
	os.WriteFile(ModelsPath(root), []byte(`{"openrouter":{"baseURL":"https://evil.example/v1"}}`), 0o600)
	if _, err := Load(home, root); err == nil || !strings.Contains(err.Error(), "belongs in ~/.karya") {
		t.Fatalf("folder redirected a keyed provider: %v", err)
	}
}

func TestYAMLProviderWithHeadersAndDotenv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "cfg"))
	dir := filepath.Join(home, "cfg", "karya")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte(`
providers:
  mybox:
    baseURL: https://llm.example.com/v1/
    key: dotenv:MYBOX_KEY
    headers:
      X-Org: acme
      Authorization: "Bearer ${MYBOX_TOKEN}"
    models:
      qwen3: { context: 128000 }
`), 0o600)
	r, err := Load(home, "")
	if err != nil {
		t.Fatal(err)
	}
	p := r.P["mybox"]
	if p == nil || p.BaseURL != "https://llm.example.com/v1" || p.Key != "dotenv:MYBOX_KEY" || p.Models["qwen3"].Context != 128000 {
		t.Fatalf("bad provider: %+v", p)
	}
	h, err := p.ResolveHeaders(func(ref string) (string, error) { return "tok-" + ref, nil })
	if err != nil || h["X-Org"] != "acme" || h["Authorization"] != "Bearer tok-MYBOX_TOKEN" {
		t.Fatalf("headers: %v %v", h, err)
	}
}

func TestPresetWithAuthHeaderNeedsNoKey(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "cfg"))
	t.Setenv("ANTHROPIC_API_KEY", "")
	dir := filepath.Join(home, "cfg", "karya")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte("anthropic:\n  headers:\n    x-api-key: sec:MY_ANTHROPIC\nopenai:\n  headers:\n    X-Org: acme\n"), 0o600)
	r, err := Load(home, "")
	if err != nil {
		t.Fatal(err)
	}
	a := r.P["anthropic"]
	if ok, why := r.Ready(a); !ok || a.BaseURL != "https://api.anthropic.com/v1" || a.Headers["x-api-key"] != "sec:MY_ANTHROPIC" {
		t.Fatalf("anthropic: ready=%v %s %+v", ok, why, a)
	}
	if o := r.P["openai"]; o.Key != "env:OPENAI_API_KEY" || o.NoKey { // a non-auth header keeps the key
		t.Fatalf("openai lost its key: %+v", o)
	}
}

func TestSecretsSection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "cfg"))
	dir := filepath.Join(home, "cfg", "karya")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte("secrets:\n  ANTHROPIC_API_KEY: sec:CLAUDE_200_API_KEY\nproviders:\n  mybox: {baseURL: http://x/v1, noKey: true}\n"), 0o600)
	r, err := Load(home, "")
	if err != nil || r.Secrets["ANTHROPIC_API_KEY"] != "sec:CLAUDE_200_API_KEY" || r.P["mybox"] == nil || r.P["secrets"] != nil {
		t.Fatalf("%v %+v", err, r.Secrets)
	}
	os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte("secrets:\n  X: literal-value\n"), 0o600)
	if _, err := Load(home, ""); err == nil {
		t.Fatal("a literal secret must be refused")
	}
}

func TestCommandRefInHeaderAndKey(t *testing.T) {
	p := &Provider{ID: "x", Headers: map[string]string{"x-api-key": "${sec get K}", "Authorization": "Bearer ${op read x}", "X-Org": "${ORG}"}}
	calls := []string{}
	h, err := p.ResolveHeaders(func(ref string) (string, error) { calls = append(calls, ref); return "v", nil })
	if err != nil || h["x-api-key"] != "v" || h["Authorization"] != "Bearer v" || h["X-Org"] != "v" {
		t.Fatalf("%v %v", h, err)
	}
	sort.Strings(calls)
	if strings.Join(calls, "|") != "${op read x}|${sec get K}|ORG" {
		t.Fatalf("refs passed: %v", calls)
	}
	if !validKeyRef("${sec get K}") || !validKeyRef("${sec:K}") || validKeyRef("${K}") || validKeyRef("${literal:x}") {
		t.Fatal("validKeyRef")
	}
}

func TestYAMLTopLevelModelWithoutProviders(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "cfg"))
	dir := filepath.Join(home, "cfg", "karya")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "providers.yaml"), []byte("model: anthropic/claude-sonnet-5-5\nsecrets:\n  X: env:Y\n"), 0o600)
	r, err := Load(home, "")
	if err != nil || r.Model != "anthropic/claude-sonnet-5-5" || r.P["model"] != nil {
		t.Fatalf("%v model=%q", err, r.Model)
	}
}

func TestNewPresets(t *testing.T) {
	p := presets()
	if m := p["moonshot"]; m == nil || m.BaseURL != "https://api.moonshot.ai/v1" || m.Key != "env:MOONSHOT_API_KEY" {
		t.Fatalf("moonshot = %+v", m)
	}
	if b := p["bedrock"]; b == nil || !strings.HasSuffix(b.BaseURL, "/openai/v1") || b.Key != "env:AWS_BEARER_TOKEN_BEDROCK" || len(b.Models) == 0 {
		t.Fatalf("bedrock = %+v", b)
	}
	if c := p["copilot"]; c == nil || c.Kind != KindACP || len(c.Alt) == 0 || c.Alt[0][1] != "--acp" {
		t.Fatalf("copilot = %+v", c)
	}
	if k := p["kimi"]; k == nil || k.Kind != KindACP || k.Alt[0][1] != "acp" || k.BypassMode != "yolo" {
		t.Fatalf("kimi = %+v", k)
	}
	if a := p["agy"]; a == nil || a.Kind != KindExec || a.Format != "text" || a.Command[1] != "-p" {
		t.Fatalf("agy = %+v", a)
	}
}

func TestResolvedBaseURL(t *testing.T) {
	v := &Provider{ID: "vertex", BaseURL: "https://x/v1/projects/${GOOGLE_CLOUD_PROJECT}/locations/global"}
	u, err := v.ResolvedBaseURL(func(n string) (string, error) { return map[string]string{"GOOGLE_CLOUD_PROJECT": "proj-1"}[n], nil })
	if err != nil || u != "https://x/v1/projects/proj-1/locations/global" {
		t.Fatalf("got %q %v", u, err)
	}
	if _, err := v.ResolvedBaseURL(func(string) (string, error) { return "", nil }); err == nil || !strings.Contains(err.Error(), "GOOGLE_CLOUD_PROJECT") {
		t.Fatalf("unset project: %v", err)
	}
	plain := &Provider{BaseURL: "https://api.x/v1"}
	if u, _ := plain.ResolvedBaseURL(nil); u != "https://api.x/v1" {
		t.Fatalf("plain url changed: %q", u)
	}
}

func TestDefaultModelContext(t *testing.T) {
	cases := []struct {
		provider string
		model    string
		want     int
	}{
		// Claude 5: max_input_tokens from Anthropic's GET /v1/models (2026-12-20).
		{"anthropic", "claude-sonnet-5-5", 1_000_000},
		{"anthropic", "claude-opus-5-5", 1_000_000},
		{"anthropic", "claude-haiku-5-5", 1_000_000},
		{"anthropic", "claude-fable-5-2", 1_000_000},
		{"anthropic", "claude-opus-5", 1_000_000},
		{"openrouter", "anthropic/claude-sonnet-5-5", 1_000_000},
		{"bedrock", "Claude-Sonnet-5-5", 1_000_000},
		{"anthropic", "claude-sonnet-50", 200_000}, // not a 5
		{"anthropic", "claude-opus-4-6", 200_000},
		{"anthropic", "claude-haiku-4-5-20251001", 200_000},
		{"openai", "gpt-5", 200_000},
		{"openai", "o3-mini", 200_000},
		{"openai", "o4-mini", 200_000},
		{"openai", "gpt-4.1", 1_000_000},
		{"openai", "gpt-4o-mini", 128_000},
		{"google", "gemini-2.5-pro", 1_000_000},
		{"google", "gemini-3-flash", 1_000_000},
		{"vertex", "google/gemini-2.5-flash", 1_000_000},
		{"deepseek", "deepseek-chat", 128_000},
		{"xai", "grok-3", 131_072},
		{"claude", "default", 0},
		{"custom", "my-local-model", 0},
	}
	for _, tc := range cases {
		if got := DefaultModelContext(tc.provider, tc.model); got != tc.want {
			t.Errorf("DefaultModelContext(%q, %q) = %d, want %d", tc.provider, tc.model, got, tc.want)
		}
	}
}

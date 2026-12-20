package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/providers"
)

func TestAdvisorTypeIsReadOnlyOnConfiguredModel(t *testing.T) {
	t.Setenv("KARYA_ADVISOR_MODEL", "one/strong")
	all := []tn.Tool{
		{Name: "read", Hints: &tn.ToolHints{ReadOnly: true}},
		{Name: "bash"},
		{Name: "edit"},
	}
	find := func(types []subagentType) subagentType {
		for _, ty := range types {
			if ty.Name == advisorName {
				return ty
			}
		}
		t.Fatal("no advisor type")
		return subagentType{}
	}
	ad := find(subagentTypes(all, nil))
	if ad.Model != "one/strong" || len(ad.Tools) != 1 || ad.Tools[0].Name != "read" {
		t.Fatalf("advisor %+v", ad)
	}
	// An advisor.md with its own instructions but no model keeps the configured one.
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "advisor.md"), []byte("---\ntools: read\n---\nBe terse."), 0o600)
	ad = find(subagentTypes(all, []string{dir}))
	if ad.Model != "one/strong" || ad.Soul != "Be terse." {
		t.Fatalf("advisor from file %+v", ad)
	}
	os.WriteFile(filepath.Join(dir, "advisor.md"), []byte("---\nmodel: two/other\n---\nBe terse."), 0o600)
	if ad = find(subagentTypes(all, []string{dir})); ad.Model != "two/other" {
		t.Fatalf("model: in the file should win: %+v", ad)
	}
}

func TestAdvisorPromptCarriesTranscript(t *testing.T) {
	store := tn.NewInMemoryConversationStore()
	store.Save("s1", jsonMsgs(t, `[
	 {"role":"system","content":"SYSTEM-PROMPT"},
	 {"role":"user","content":"fix the login bug"},
	 {"role":"assistant","content":[{"type":"text","text":"looking"},{"type":"tool_use","id":"t1","name":"read","input":{"path":"auth.go"}}]},
	 {"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"`+strings.Repeat("x", 2000)+`"}]},
	 {"role":"user","content":[{"type":"image","source":{"data":"AAAA"}}]}
	]`))
	e := &Toolnexus{store: store}
	ctx := context.WithValue(context.Background(), turnKey{}, &turnInfo{session: "s1"})
	got := e.advisorPrompt(&tn.ToolContext{Ctx: ctx}, "is my plan sound?")
	for _, want := range []string{"fix the login bug", "[assistant] looking", `calls read] {"path":"auth.go"}`, "attached image", "is my plan sound?"} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "SYSTEM-PROMPT") || strings.Contains(got, "AAAA") || strings.Contains(got, strings.Repeat("x", 700)) {
		t.Fatalf("system prompt, attachment data or an unclipped tool result leaked:\n%.400s", got)
	}
	// No turn (or no session): the question goes alone.
	if got := e.advisorPrompt(nil, "q"); got != "q" {
		t.Fatalf("got %q", got)
	}
}

func TestAdvisorRunsOnItsOwnModel(t *testing.T) {
	t.Setenv("KARYA_WEB", "off")
	t.Setenv("FAKE_KEY", "fake-local-key")
	t.Setenv("HOME", t.TempDir())
	home, root := t.TempDir(), t.TempDir()
	cfg := `{"model":"one/m1","provider":{"one":{"baseURL":"http://127.0.0.1:9/v1","key":"env:FAKE_KEY"}}}`
	os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
	os.WriteFile(providers.GlobalPath(home), []byte(cfg), 0o600)
	reg, err := providers.Load(home, root)
	if err != nil {
		t.Fatal(err)
	}
	e := &Toolnexus{root: root}
	if err := e.UseRegistry(reg, ""); err != nil {
		t.Fatal(err)
	}
	if o := e.optionsFor(subagentType{Name: advisorName, Model: "one/strong"})(nil); o.LLM == nil || o.LLM.Model != "strong" {
		t.Fatalf("advisor LLM %+v", o.LLM)
	}
	// A model that does not resolve falls back to the turn's.
	if o := e.optionsFor(subagentType{Name: advisorName, Model: "nope/x"})(nil); o.LLM == nil || o.LLM.Model == "x" {
		t.Fatalf("fallback LLM %+v", o.LLM)
	}
}

// The advisor sees the running turn: the messages of its newest model call
// win over the store, which holds only finished turns.
func TestAdvisorPromptSeesRunningTurn(t *testing.T) {
	store := tn.NewInMemoryConversationStore()
	store.Save("s1", jsonMsgs(t, `[{"role":"user","content":"an earlier turn"}]`))
	e := &Toolnexus{store: store}
	ti := &turnInfo{session: "s1"}
	hk := &tn.Hooks{}
	ti.watchMessages(hk)
	ctx := context.WithValue(context.Background(), turnKey{}, ti)
	if got := e.advisorPrompt(&tn.ToolContext{Ctx: ctx}, "q"); !strings.Contains(got, "an earlier turn") {
		t.Fatalf("before any model call the store is used: %q", got)
	}
	live := jsonMsgs(t, `[{"role":"user","content":"an earlier turn"},{"role":"assistant","content":"ok"},{"role":"user","content":"the request in flight"}]`)
	if ov, err := hk.BeforeLLM(context.Background(), tn.BeforeLLMEvent{Messages: live}); ov != nil || err != nil {
		t.Fatalf("watching changed the call: %v %v", ov, err)
	}
	if got := e.advisorPrompt(&tn.ToolContext{Ctx: ctx}, "q"); !strings.Contains(got, "the request in flight") || !strings.Contains(got, "an earlier turn") {
		t.Fatalf("the running turn is missing: %q", got)
	}
}

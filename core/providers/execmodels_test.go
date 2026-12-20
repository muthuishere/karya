package providers

import (
	"context"
	"testing"
)

const agyModelsSample = "Fetching available models...\n" +
	"gemini-4-neon-high\tGemini 4 Neon (High)\n" +
	"gemini-4-neon-low\tGemini 4 Neon (Low)\n" +
	"gemini-3.8-flash-low  Gemini 3.8 Flash (Low)\n" +
	"\n" +
	"gpt-oss-120b-medium\tGPT-OSS 120B (Medium)\n"

func TestParseModelLines(t *testing.T) {
	got := ParseModelLines(agyModelsSample)
	want := []string{"gemini-4-neon-high", "gemini-4-neon-low", "gemini-3.8-flash-low", "gpt-oss-120b-medium"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i, w := range want {
		if got[i].ID != w {
			t.Fatalf("got[%d] = %q, want %q", i, got[i].ID, w)
		}
	}
}

func TestExecModelsCmdListsAndCaches(t *testing.T) {
	r, err := Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := *r.P["agy"]
	p.ModelsCmd = []string{"printf", agyModelsSample}
	cache := t.TempDir()
	ls, err := r.Models(context.Background(), &p, nil, cache, false)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, l := range ls {
		ids[l.ID] = true
	}
	if !ids["default"] || !ids["gemini-4-neon-high"] || !ids["gpt-oss-120b-medium"] || ids["Fetching"] {
		t.Fatalf("models = %v", ls)
	}
	// cached: a broken command still answers from the cache unless refresh
	p.ModelsCmd = []string{"false"}
	if ls, err := r.Models(context.Background(), &p, nil, cache, false); err != nil || len(ls) != 5 {
		t.Fatalf("cached: %v %v", ls, err)
	}
	if _, err := r.Models(context.Background(), &p, nil, cache, true); err == nil {
		t.Fatal("refresh should re-run the command and report its failure")
	}
}

func TestExecModelsCmdFailureKeepsDefault(t *testing.T) {
	r, err := Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := *r.P["agy"]
	p.ModelsCmd = []string{"false"}
	ls, err := r.Models(context.Background(), &p, nil, t.TempDir(), true)
	if err == nil {
		t.Fatal("want the command's error")
	}
	if len(ls) != 1 || ls[0].ID != "default" {
		t.Fatalf("models = %v, want just default", ls)
	}
}

package tui

import (
	"flag"
	"slices"
	"testing"
)

func TestSubcommandWords(t *testing.T) {
	parse := func(args ...string) ([]string, string) {
		fl := flag.NewFlagSet("t", flag.ContinueOnError)
		bypass := fl.Bool("bypass", false, "")
		model := fl.String("model", "", "")
		words, err := parseInterleaved(fl, args)
		if err != nil {
			t.Fatal(err)
		}
		_ = bypass
		return words, *model
	}
	words, model := parse("fix it", "--model", "a/b", "--bypass")
	if !slices.Equal(words, []string{"fix it"}) || model != "a/b" {
		t.Fatalf("%q %q", words, model)
	}
	if words, _ := parse("--", "--model", "x"); !slices.Equal(words, []string{"--model", "x"}) {
		t.Fatalf("after --: %q", words)
	}
}

// A word karya does not know is an error, never a silent new session.
func TestStrayWordsAreRefused(t *testing.T) {
	for _, c := range []struct {
		sub   string
		words []string
	}{{"", []string{"contniue"}}, {"continue", []string{"fix", "it"}}, {"resume", []string{"a", "b"}}} {
		if _, _, err := subcommandWords(c.sub, c.words); err == nil {
			t.Errorf("%s %q accepted", c.sub, c.words)
		}
	}
	if p, id, err := subcommandWords("continue", []string{"go on"}); err != nil || p != "go on" || id != "" {
		t.Fatal(p, id, err)
	}
	if p, id, err := subcommandWords("resume", []string{"abc"}); err != nil || p != "" || id != "abc" {
		t.Fatal(p, id, err)
	}
	if sub, rest := commandWord([]string{"continue", "go on"}); sub != "continue" || len(rest) != 1 {
		t.Fatal(sub, rest)
	}
	if code := Main([]string{"contniue"}); code != 2 {
		t.Fatalf("exit %d", code)
	}
}

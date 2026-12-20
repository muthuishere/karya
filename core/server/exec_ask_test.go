package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/wire"
)

// An exec adapter asks before it runs something. Only a choice it offered
// (or a plain yes) approves; anything else the user types goes back as
// ok:false with their words, so the adapter does not run the command.
func TestExecAskTypedTextIsNotApproval(t *testing.T) {
	cases := []struct {
		options string // JSON array, or "" for an open question
		answer  string
		ok      bool
	}{
		{`["yes","no"]`, "yes", true},
		{`["yes","no"]`, " Y ", true},
		{`["Run it","Skip"]`, "run it", true},
		{`["Run it","Skip"]`, "Skip", true}, // a choice the adapter offered is the adapter's to read
		{`["yes","no"]`, "no", false},
		{`["yes","no"]`, "", false},
		{`["yes","no"]`, "do not run this, list the files instead", false},
		{`["yes","no"]`, "yes but only in a temp folder", false},
		{``, "call it report.md", true}, // an open question takes any text
		{``, "no", false},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%s %q", tc.options, tc.answer), func(t *testing.T) {
			dir := t.TempDir()
			got := filepath.Join(dir, "answer.json")
			opts := ""
			if tc.options != "" {
				opts = `,"options":` + tc.options
			}
			adapter := filepath.Join(dir, "adapter.sh")
			script := "#!/bin/sh\nread turn\n" +
				`echo '{"type":"ask","id":"q1","question":"Run rm -rf build?"` + opts + `}'` + "\n" +
				"read answer\nprintf '%s' \"$answer\" > " + got + "\n" +
				`echo '{"type":"text","text":"done"}'` + "\n" + `echo '{"type":"done"}'` + "\n"
			if err := os.WriteFile(adapter, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			h := start(t, reply{}, reply{})
			h.srv.engine.(*Toolnexus).provider.Exec = []string{"sh", adapter}
			c := h.dial(t)
			c.send(wire.Frame{Kind: wire.KindSubmit, Prompt: "clean"})
			var ask wire.Frame
			for ask.Kind != wire.KindAsk {
				ask = c.recv()
			}
			c.send(wire.Frame{Kind: wire.KindAnswer, Session: ask.Session, Turn: ask.Turn, ID: ask.ID, Answer: tc.answer})
			c.until(wire.KindDone)
			raw, err := os.ReadFile(got)
			if err != nil {
				t.Fatal(err)
			}
			if ok := strings.Contains(string(raw), `"ok":true`); ok != tc.ok {
				t.Fatalf("adapter got %s, want ok=%v", raw, tc.ok)
			}
			if want := strings.TrimSpace(tc.answer); want != "" && !strings.Contains(string(raw), want) {
				t.Fatalf("the user's words did not reach the adapter: %s", raw)
			}
		})
	}
}

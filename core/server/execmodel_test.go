package server

import (
	"strings"
	"testing"
)

func TestExecArgvModelArgs(t *testing.T) {
	p := Provider{Exec: []string{"agy", "-p", "{prompt}"}, ExecModelArgs: []string{"--model", "{model}"}}
	p.Model = "gemini-4-neon-high"
	got := strings.Join(execArgv(p, ""), " ")
	if !strings.HasSuffix(got, "--model gemini-4-neon-high") {
		t.Fatalf("argv = %q", got)
	}
	p.Model = "default"
	if got := strings.Join(execArgv(p, ""), " "); strings.Contains(got, "--model") {
		t.Fatalf("default argv = %q", got)
	}
}

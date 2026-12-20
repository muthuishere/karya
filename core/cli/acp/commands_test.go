package acp

import (
	"encoding/json"
	"testing"
)

func TestAvailableCommands(t *testing.T) {
	raw := `{"commands":[{"name":"review","description":"review a PR","argument_hint":"<pr>","user_invocable":true},
	{"name":"plain","description":"no args","user_invocable":true},
	{"name":"auto","description":"model only","user_invocable":false}]}`
	got := availableCommands(raw)
	b, _ := json.Marshal(got)
	if len(got) != 2 || got[0]["name"] != "review" || got[0]["input"].(map[string]any)["hint"] != "<pr>" || got[1]["input"] != nil {
		t.Fatalf("got %s", b)
	}
	if availableCommands("not json") != nil {
		t.Fatal("bad json must give nothing")
	}
}

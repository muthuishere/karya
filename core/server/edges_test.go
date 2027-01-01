package server

import (
	"context"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// A wrapped call of a sub-agent is not refused for not fitting the parent's
// tool of the same name: its own tool may take other arguments.
func TestWrappedCallOfASubAgentIsNotJudgedByTheParentsTool(t *testing.T) {
	e, _ := cmEngine(t, nil)
	_, _ = cmTurn(t, e, "s1", bypass())
	gate := e.toolGate("s1", Provider{}, bypass())
	ev := tn.BeforeToolEvent{Name: "bash", Args: map[string]any{"arguments": `{"script": "ls"}`}}
	ov, err := gate(context.Background(), ev)
	if err != nil || ov == nil || ov.Result == nil || !strings.Contains(ov.Result.Output, "nothing ran") {
		t.Fatalf("the parent's own call: %+v %v", ov, err)
	}
	ov, err = gate(withAgentIdentity(context.Background(), "a1", "general"), ev)
	if err != nil || ov == nil || ov.Result != nil || ov.Args["script"] != "ls" {
		t.Fatalf("the sub-agent's call: %+v %v", ov, err)
	}
}

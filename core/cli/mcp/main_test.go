package mcp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/server"
)

func TestMCPToolSchemaParityAndCallRoundTrip(t *testing.T) {
	agents := []string{"general", "explore"}
	expectedSpecs := server.ThreadToolSpecs(agents)

	// 1. initialize
	initResp, send := HandleRequest(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`), "s1", agents, nil)
	if !send || initResp.Error != nil {
		t.Fatalf("initialize: %+v", initResp)
	}

	// 2. tools/list must match server.ThreadToolSpecs byte-for-byte.
	listResp, send := HandleRequest(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`), "s1", agents, nil)
	if !send || listResp.Error != nil {
		t.Fatalf("tools/list: %+v", listResp)
	}
	gotTools := listResp.Result.(map[string]any)["tools"].([]map[string]any)
	if len(gotTools) != len(expectedSpecs) {
		t.Fatalf("got %d tools, want %d", len(gotTools), len(expectedSpecs))
	}
	for i, spec := range expectedSpecs {
		if gotTools[i]["name"] != spec.Name {
			t.Fatalf("tool[%d] name = %v, want %s", i, gotTools[i]["name"], spec.Name)
		}
		if gotTools[i]["description"] != spec.Description {
			t.Fatalf("tool[%d] description mismatch", i)
		}
		gotSchema, _ := json.Marshal(gotTools[i]["inputSchema"])
		wantSchema, _ := json.Marshal(spec.InputSchema)
		if string(gotSchema) != string(wantSchema) {
			t.Fatalf("tool[%d] schema mismatch:\ngot:  %s\nwant: %s", i, gotSchema, wantSchema)
		}
	}

	// 3. tools/call dispatches through CallFunc with default background preserved.
	var sawReq server.ThreadOpRequest
	call := func(_ context.Context, sess string, req server.ThreadOpRequest) (server.ThreadOpResponse, error) {
		sawReq = req
		if req.Op == "thread_read" && req.Args["thread"] == "missing" {
			return server.ThreadOpResponse{OK: false, Error: "unknown thread \"missing\""}, nil
		}
		return server.ThreadOpResponse{OK: true, Output: "Started thread thr-1 in background."}, nil
	}
	callResp, send := HandleRequest(context.Background(), []byte(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"thread_spawn","arguments":{"prompt":"audit"}}}`), "s1", agents, call)
	if !send || callResp.Error != nil {
		t.Fatalf("tools/call: %+v", callResp)
	}
	if sawReq.Op != "thread_spawn" || sawReq.Args["prompt"] != "audit" {
		t.Fatalf("dispatched req = %+v", sawReq)
	}
	if _, explicitBg := sawReq.Args["background"]; explicitBg {
		t.Fatalf("MCP must not override omitted background default: %+v", sawReq.Args)
	}

	// 4. Unknown thread returns MCP isError: true with clear message.
	errResp, _ := HandleRequest(context.Background(), []byte(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"thread_read","arguments":{"thread":"missing"}}}`), "s1", agents, call)
	resMap := errResp.Result.(map[string]any)
	if isErr, _ := resMap["isError"].(bool); !isErr {
		t.Fatalf("expected isError=true for unknown thread, got %+v", resMap)
	}
	b, _ := json.Marshal(resMap)
	if !strings.Contains(string(b), "unknown thread") {
		t.Fatalf("expected clear unknown thread message, got %s", b)
	}
}

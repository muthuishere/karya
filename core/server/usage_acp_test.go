package server

import (
	"context"
	"os"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func acpProvider(env ...string) Provider {
	return Provider{Ref: "opencode/default", Model: "default", ACP: []string{os.Args[0]},
		ACPEnv: append([]string{"KARYA_FAKE_ACP=1"}, env...)}
}

// An ACP agent reports no tokens through ToolNexus: its turn is a row that says
// so, never zeros that read as a measurement.
func TestLedgerRecordsACPTurns(t *testing.T) {
	for _, c := range []struct {
		name string
		env  []string
		ok   bool
	}{{name: "answered", ok: true}, {name: "agent died", env: []string{"KARYA_FAKE_ACP_EXIT=1"}}} {
		t.Run(c.name, func(t *testing.T) {
			isolate(t)
			e, root, _ := newEngine(t, acpProvider(c.env...))
			ch, err := e.Stream(t.Context(), "s1", "hi", TurnHooks{Mode: ModeBypass})
			if err != nil {
				t.Fatal(err)
			}
			for range ch {
			}
			rows := rawLedger(t)
			if len(rows) != 1 {
				t.Fatalf("rows = %v", rows)
			}
			r := rows[0]
			if r["ok"] != c.ok || r["unknown"] != true || r["provider"] != "opencode" || r["model"] != "default" ||
				r["role"] != roleMain || r["session"] != "s1" || r["folder"] != root || r["input"] != 0.0 {
				t.Fatalf("row = %v", r)
			}
			rep := usageQuery(t)
			if rep["unknown"] != 1.0 || rep["cost_status"] == "estimated" {
				t.Fatalf("report = %v", rep)
			}
		})
	}
}

func TestLedgerRecordsACPThreadTurns(t *testing.T) {
	isolate(t)
	r := newMailRig(t, nil)
	r.e.provider = acpProvider()
	id := r.spawn(map[string]any{})
	eventually(t, "the thread to rest", func() bool { return r.meta(id).Status == ThreadStatusIdle })
	var got []map[string]any
	for _, row := range rawLedger(t) {
		if row["role"] == roleThread {
			got = append(got, row)
		}
	}
	if len(got) != 1 || got[0]["unknown"] != true || got[0]["provider"] != "opencode" {
		t.Fatalf("thread rows = %v", got)
	}
}

// An agent that does report tokens has them recorded as known.
func TestLedgerRecordsReportedACPUsage(t *testing.T) {
	isolate(t)
	e := newTestEngineBare()
	_, stream := e.meterACP("s1", roleMain, acpProvider(), func(context.Context, tn.InProcessRequest, func(tn.StreamEvent)) (tn.InProcessResponse, error) {
		return tn.InProcessResponse{Usage: &tn.InProcessUsage{PromptTokens: 9, CompletionTokens: 4}}, nil
	})
	if _, err := stream(t.Context(), tn.InProcessRequest{}, nil); err != nil {
		t.Fatal(err)
	}
	if rows := rawLedger(t); len(rows) != 1 || rows[0]["input"] != 9.0 || rows[0]["output"] != 4.0 || rows[0]["unknown"] != nil {
		t.Fatalf("rows = %v", rows)
	}
}

package server

import (
	"context"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

type generateStream = func(context.Context, tn.InProcessRequest, func(tn.StreamEvent)) (tn.InProcessResponse, error)

// meterACP is an ACP agent's model source with each prompt written to the usage
// ledger. The agent makes its own model calls, so a row is one prompt. Its
// tokens are what the response reports; ToolNexus reports none for ACP today,
// and the row then says they are unknown.
func (e *Toolnexus) meterACP(session, role string, p Provider, gen generateStream) (func(tn.InProcessRequest) (tn.InProcessResponse, error), generateStream) {
	stream := func(ctx context.Context, req tn.InProcessRequest, emit func(tn.StreamEvent)) (tn.InProcessResponse, error) {
		resp, err := gen(ctx, req, emit)
		prov, mod := p.called("")
		row := UsageLedgerEntry{At: time.Now().UTC(), Session: session, Folder: e.root, Role: role,
			Provider: prov, Model: mod, OK: err == nil, Unknown: resp.Usage == nil}
		if u := resp.Usage; u != nil {
			row.Input, row.Output = int64(u.PromptTokens), int64(u.CompletionTokens)
		}
		_ = appendUsageLedger(row)
		return resp, err
	}
	return func(req tn.InProcessRequest) (tn.InProcessResponse, error) {
		return stream(context.Background(), req, nil)
	}, stream
}

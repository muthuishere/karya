package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// rawLedger reads the ledger as written, so a test sees the fields on disk.
func rawLedger(t *testing.T) []map[string]any {
	t.Helper()
	dir, err := usageLedgerDir()
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	var out []map[string]any
	for _, p := range files {
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			var m map[string]any
			if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
				t.Fatal(err)
			}
			out = append(out, m)
		}
		f.Close()
	}
	return out
}

// post makes one metered model call and reads as much of the answer as there is.
func post(t *testing.T, ctx context.Context, e *Toolnexus, url string) {
	t.Helper()
	p := Provider{Ref: "fake/m1", Model: "m1"}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"model":"m1","messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := e.oneShot("s1", roleMain, p).Do(req)
	if err != nil {
		return
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
}

func sse(w http.ResponseWriter, lines ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, l := range lines {
		io.WriteString(w, "data: "+l+"\n\n")
	}
	w.(http.Flusher).Flush()
}

func TestLedgerRecordsFailedCalls(t *testing.T) {
	cases := []struct {
		name  string
		serve http.HandlerFunc // nil = nothing listens
		input float64
		ok    bool
	}{
		{name: "no response"},
		{name: "overloaded", serve: func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(529) }},
		{name: "anthropic stream cut", input: 100, serve: func(w http.ResponseWriter, r *http.Request) {
			sse(w, `{"type":"message_start","message":{"usage":{"input_tokens":100}}}`)
			panic(http.ErrAbortHandler)
		}},
		{name: "openai stream cut", serve: func(w http.ResponseWriter, r *http.Request) {
			sse(w, `{"choices":[{"delta":{"content":"a"}}]}`)
			panic(http.ErrAbortHandler)
		}},
		{name: "error in the stream", input: 7, serve: func(w http.ResponseWriter, r *http.Request) {
			sse(w, `{"type":"message_start","message":{"usage":{"input_tokens":7}}}`, `{"type":"error","error":{"type":"overloaded_error"}}`)
		}},
		{name: "error without usage", serve: func(w http.ResponseWriter, r *http.Request) {
			sse(w, `{"error":{"message":"upstream"}}`)
		}},
		{name: "error as a 200 body", serve: func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"error":{"message":"upstream"}}`)
		}},
		{name: "complete, then the connection drops", input: 5, ok: true, serve: func(w http.ResponseWriter, r *http.Request) {
			sse(w, `{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`, "[DONE]")
			panic(http.ErrAbortHandler)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			isolate(t)
			e := newTestEngineBare()
			e.root = t.TempDir()
			serve := c.serve
			if serve == nil {
				serve = func(http.ResponseWriter, *http.Request) {}
			}
			srv := httptest.NewServer(serve)
			defer srv.Close()
			if c.serve == nil {
				srv.Close()
			}
			post(t, t.Context(), e, srv.URL)
			rows := rawLedger(t)
			if len(rows) != 1 || rows[0]["ok"] != c.ok || rows[0]["input"] != c.input || rows[0]["provider"] != "fake" || rows[0]["model"] != "m1" {
				t.Fatalf("rows = %v; want one with ok=%v input=%v", rows, c.ok, c.input)
			}
		})
	}
}

func TestLedgerRecordsCancelledCallAsFailed(t *testing.T) {
	isolate(t)
	e := newTestEngineBare()
	e.root = t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sse(w, `{"choices":[{"delta":{"content":"a"}}]}`)
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	post(t, ctx, e, srv.URL)
	if rows := rawLedger(t); len(rows) != 1 || rows[0]["ok"] != false {
		t.Fatalf("rows = %v; want one failed", rows)
	}
}

// A retried call is a failed row for each refused attempt and one ok row: the
// tokens of the answer are counted once.
func TestLedgerRetriedCall(t *testing.T) {
	for _, style := range bothStyles {
		t.Run(string(style), func(t *testing.T) {
			isolate(t)
			t.Setenv("FAKE_KEY", "fake-local-key")
			good := newScriptedLLM(t, style, func(llmCall, int) llmReply { return llmReply{text: "ok", in: 5, out: 1} })
			var n atomic.Int32
			front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if n.Add(1) == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(529)
					return
				}
				good.Config.Handler.ServeHTTP(w, r)
			}))
			defer front.Close()
			p := good.provider()
			p.BaseURL = strings.Replace(p.BaseURL, good.URL, front.URL, 1)
			e, root, _ := newEngine(t, p)
			runTurn(t, e, "s1", "hi")

			rows, err := readUsageLedger(time.Time{}, root)
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 2 || rows[0].OK || rows[0].Input != 0 || !rows[1].OK || rows[1].Input != 5 {
				t.Fatalf("rows = %+v", rows)
			}
		})
	}
}

// Failed calls are counted apart, add only what was reported, and do not turn
// the cost of an aggregate unknown. Rows written by older versions read as ok.
func TestUsageQueryFailedCalls(t *testing.T) {
	isolate(t)
	now := time.Now().UTC()
	old := `{"at":"` + now.Format(time.RFC3339) + `","session":"s","folder":"/w","role":"main","model":"claude-sonnet-5-5","provider":"anthropic","input":10,"output":2,"cache_read":0,"cache_write":0,"ok":true}`
	dir, _ := usageLedgerDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, now.Format("2006-01")+".jsonl"), []byte(old+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appendUsageLedger(UsageLedgerEntry{Role: roleMain, Provider: "nobody", Model: "unpriced"}); err != nil {
		t.Fatal(err)
	}
	r := usageQuery(t)
	if r["calls"] != 1.0 || r["failed"] != 1.0 || r["input"] != 10.0 || r["cost_status"] != "estimated" {
		t.Fatalf("report = %v", r)
	}
}

func usageQuery(t *testing.T) map[string]any {
	t.Helper()
	out, err := queryUsage(New("tok", nil), t.Context(), "", "today all")
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

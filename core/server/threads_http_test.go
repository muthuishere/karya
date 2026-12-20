package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

func TestPhase2HTTPAllVerbsAuthSSEAndErrors(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.Unmarshal(body, &req)
		last := ""
		if len(req.Messages) > 0 {
			last, _ = req.Messages[len(req.Messages)-1]["content"].(string)
		}
		writeSSEText(w, "fake-m", "echo:"+last, 20, 8)
	}))
	defer llm.Close()

	store := tn.NewInMemoryConversationStore()
	eng := &Toolnexus{
		root:     t.TempDir(),
		store:    store,
		provider: Provider{Style: tn.StyleOpenAI, BaseURL: llm.URL, Model: "fake-m", KeyValue: "k"},
		maxTurns: 4,
		clients:  map[string]*sessClient{},
	}
	srv := New("secret-tok", MemorySessions(store))
	srv.SetEngine(eng, nil)

	httpSrv := httptest.NewServer(srv.HTTPHandler())
	defer httpSrv.Close()

	doReq := func(method, path, token string, body any) (*http.Response, ThreadOpResponse) {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, httpSrv.URL+path, rdr)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out ThreadOpResponse
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp, out
	}

	// 1. Unauthorized without token.
	r401, _ := doReq(http.MethodGet, "/v1/sessions/s1/threads", "", nil)
	if r401.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", r401.StatusCode)
	}

	// 2. Spawn default background=true.
	rBg, bgOut := doReq(http.MethodPost, "/v1/sessions/s1/threads", "secret-tok", map[string]any{
		"name":   "bg-http",
		"prompt": "bg task",
	})
	if rBg.StatusCode != http.StatusOK || !bgOut.OK || !strings.Contains(bgOut.Output, "in background") {
		t.Fatalf("default bg spawn: status=%d out=%+v", rBg.StatusCode, bgOut)
	}
	// Wait briefly for bg turn to finish.
	time.Sleep(150 * time.Millisecond)

	// 3. Spawn explicit foreground (background:false).
	rFg, fgOut := doReq(http.MethodPost, "/v1/sessions/s1/threads", "secret-tok", map[string]any{
		"name":       "fg-http",
		"background": false,
		"prompt":     "hello-http",
	})
	if rFg.StatusCode != http.StatusOK || !fgOut.OK || fgOut.Thread == nil || !strings.Contains(fgOut.Output, "echo:hello-http") {
		t.Fatalf("fg spawn: status=%d out=%+v", rFg.StatusCode, fgOut)
	}
	tid := fgOut.Thread.ID

	// 4. List threads.
	rList, listOut := doReq(http.MethodGet, "/v1/sessions/s1/threads", "secret-tok", nil)
	if rList.StatusCode != http.StatusOK || !listOut.OK || len(listOut.Threads) != 2 {
		t.Fatalf("list: status=%d out=%+v", rList.StatusCode, listOut)
	}

	// 5. Send follow-up (explicit foreground).
	rSend, sendOut := doReq(http.MethodPost, "/v1/sessions/s1/threads/"+tid+"/messages", "secret-tok", map[string]any{
		"background": false,
		"prompt":     "second-msg",
	})
	if rSend.StatusCode != http.StatusOK || !sendOut.OK || !strings.Contains(sendOut.Output, "echo:second-msg") {
		t.Fatalf("send: status=%d out=%+v", rSend.StatusCode, sendOut)
	}

	// 6. Read thread.
	rRead, readOut := doReq(http.MethodGet, "/v1/sessions/s1/threads/"+tid+"?tail=4", "secret-tok", nil)
	if rRead.StatusCode != http.StatusOK || !readOut.OK || !strings.Contains(readOut.Output, "echo:second-msg") {
		t.Fatalf("read: status=%d out=%+v", rRead.StatusCode, readOut)
	}

	// 7. Archive preserves transcript.
	rArch, archOut := doReq(http.MethodPost, "/v1/sessions/s1/threads/"+tid+"/archive", "secret-tok", nil)
	if rArch.StatusCode != http.StatusOK || !archOut.OK {
		t.Fatalf("archive: status=%d out=%+v", rArch.StatusCode, archOut)
	}
	_, readAfter := doReq(http.MethodGet, "/v1/sessions/s1/threads/"+tid, "secret-tok", nil)
	if !readAfter.OK || !strings.Contains(readAfter.Output, "status=archived") || !strings.Contains(readAfter.Output, "echo:second-msg") {
		t.Fatalf("read after archive should preserve transcript: %+v", readAfter)
	}

	// 8. Unknown thread gives 404 with clear error.
	r404, errOut := doReq(http.MethodGet, "/v1/sessions/s1/threads/no-such-thread", "secret-tok", nil)
	if r404.StatusCode != http.StatusNotFound || errOut.OK || errOut.Error == "" {
		t.Fatalf("expected 404 for unknown thread, got status=%d out=%+v", r404.StatusCode, errOut)
	}

	// 9. SSE events filtered by ThreadID carry thread_created & thread_archived.
	sseReq, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, httpSrv.URL+"/v1/sessions/s1/threads/"+tid+"/events", nil)
	sseReq.Header.Set("Authorization", "Bearer secret-tok")
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatal(err)
	}
	sseBody, _ := io.ReadAll(sseResp.Body)
	sseResp.Body.Close()
	if !strings.Contains(string(sseBody), "thread_created") || !strings.Contains(string(sseBody), "thread_archived") {
		t.Fatalf("expected thread lifecycle events in SSE, got:\n%s", sseBody)
	}
}

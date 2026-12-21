package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

// logLines collects what the test logs from here on.
func logLines(t *testing.T) func() []string {
	t.Helper()
	b := &lockedBuffer{}
	old := log.Writer()
	log.SetOutput(b)
	t.Cleanup(func() { log.SetOutput(old) })
	return func() []string { return strings.Split(strings.TrimSpace(b.String()), "\n") }
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// aPrompt holds what a user may paste: a password, a PIN, a token, file names.
var aPrompt = "my password is hunter2, the pin is 4711 and token ghp_" + strings.Repeat("aB3", 12) +
	". fix the login test in billing_notes.go, the image is not valid"

// leaked reports the parts of aPrompt that line has, in any obvious form.
func leaked(line string) (out []string) {
	for _, w := range []string{"hunt", "password", "4711", "ghp_", "aB3", "login", "billing", "the image is not", base64.StdEncoding.EncodeToString([]byte("hunter2"))} {
		if strings.Contains(line, w) {
			out = append(out, w)
		}
	}
	return out
}

// A refused request is logged in one short line: the session, the model, the
// status, the provider's type and code, the field and the message, but nothing
// of the prompt and no key, however the provider words it.
func TestRefusalIsLoggedWithoutThePrompt(t *testing.T) {
	const key, org = "fake-local-key-0123456789", "fake-org-secret"
	anthropic := func(msg string) string {
		return `{"type":"error","error":{"type":"invalid_request_error","message":` + js(msg) + `}}`
	}
	for name, tc := range map[string]struct{ body, want string }{
		"a field and a reason":    {anthropic("messages.2.content.0.text: text content blocks must be non-empty"), "(400 invalid_request_error, at messages.2.content.0.text: text content blocks must be non-empty)"},
		"limits":                  {anthropic("max_tokens: 64000 > 32000, which is the maximum allowed number of output tokens"), "which is the maximum allowed number of output tokens)"},
		"param and code":          {`{"error":{"message":"Invalid value: 'hunter2'. Supported values are: 'text' and 'image_url'.","type":"invalid_request_error","param":"messages[0].content[1].type","code":"invalid_value"}}`, "(400 invalid_request_error invalid_value, at messages[0].content[1].type: Invalid value: […] Supported values are: […] and […])"},
		"google":                  {`{"error":{"code":400,"message":"Request contains an invalid argument.","status":"INVALID_ARGUMENT"}}`, "(400 INVALID_ARGUMENT: Request contains an invalid argument.)"},
		"plain text":              {"model does not support image input", "(400: model does not support image input)"},
		"the prompt as it is":     {anthropic("Invalid prompt: " + aPrompt), "(400 invalid_request_error, its message ("},
		"without its token":       {anthropic("Invalid prompt: my password is hunter2, the pin is 4711"), " is left out)"},
		"one word of it":          {anthropic("messages.0.content: invalid value hunter2 is not supported"), "at messages.0.content: invalid value […] is not supported)"},
		"in quotes, cut off":      {anthropic("messages.0: could not process \"my password is hun"), ", at messages.0: could not process […])"},
		"cut off, no quotes":      {anthropic("messages.0: the value is not valid: my password is hunt"), "at messages.0: "},
		"encoded":                 {anthropic("the document is not valid base64: aHVudGVyMg=="), "the document is not valid base64: […])"},
		"its number":              {anthropic("value 4711 is too large, the maximum is 8191"), "value […] is too large, the maximum is "},
		"its plain words":         {anthropic("messages.0: the image is not valid"), "at messages.0, its message ("},
		"a tool's argument names": {anthropic("tools.3.input_schema.properties.billing_notes.type: value is not valid"), "at tools.3.input_schema.properties"},
		"the key as a code":       {`{"error":{"message":"bad request","code":"` + key + `"}}`, "(400: bad request)"},
		"the prompt as a code":    {`{"error":{"message":"bad request","code":"hunter2","type":"login","param":"billing_notes"}}`, "(400: bad request)"},
		"keys in the text":        {anthropic("invalid request for " + org + " with " + key), "invalid_request_error"},
		"a page":                  {"<html>\r\n<b>nginx \x1b[31mgateway</b>", "(400, its message ("},
		"other JSON":              {`{"detail":[{"input":"hunter2"}]}`, "(400, no reason given)"},
		"nothing":                 {"", "(400, no reason given)"},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			t.Setenv("FAKE_ENV_KEY", key) // the key is known by the variable's name only
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(400)
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			e, _, _ := newEngine(t, Provider{Ref: "fake/model-a", BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "model-a", KeyEnv: "FAKE_ENV_KEY", Headers: map[string]string{"X-Org": org}})
			lines := logLines(t)
			failTurn(t, e, "sess-42", aPrompt)
			got := refusalLines(lines())
			if len(got) != 1 {
				t.Fatalf("%d lines about the refusal: %q", len(got), lines())
			}
			for _, w := range []string{tc.want, "session sess-42: fake/model-a rejected", "removed the failed turn"} {
				if !strings.Contains(got[0], w) {
					t.Errorf("the line lacks %q: %s", w, got[0])
				}
			}
			for _, l := range lines() {
				if bad := leaked(l); bad != nil || strings.Contains(l, key) || strings.Contains(l, org) || strings.Contains(l, "\x1b") {
					t.Errorf("a line has %q or a key: %s", bad, l)
				}
			}
			if len(got[0]) > 600 {
				t.Errorf("a line of %d bytes", len(got[0]))
			}
			if _, kept := e.refused.Load("sess-42"); kept {
				t.Error("the refused request is still held")
			}
		})
	}
}

func failTurn(t *testing.T, e *Toolnexus, session, prompt string) {
	t.Helper()
	ch, err := e.Stream(t.Context(), session, prompt, TurnHooks{Mode: ModeBypass})
	if err != nil {
		t.Fatal(err)
	}
	failed := false
	for ev := range ch {
		failed = failed || ev.Type == "error"
	}
	if !failed {
		t.Fatal("the turn did not fail; the test proves nothing")
	}
}

func refusalLines(lines []string) (out []string) {
	for _, l := range lines {
		if strings.Contains(l, "rejected the request") {
			out = append(out, l)
		}
	}
	return out
}

// The model that refused is the one named, and its provider's key the one
// removed, also when it took over from another in the same call or turn.
func TestRefusalNamesTheFallbackThatRefused(t *testing.T) {
	refuse := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		fmt.Fprintf(w, `{"error":{"message":"bad request","type":"invalid_request_error","code":%s}}`, js(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
	}
	t.Run("in the call", func(t *testing.T) {
		isolate(t)
		t.Setenv("KARYA_FALLBACK_MODELS", "model-b")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if strings.Contains(string(b), `"model":"model-a"`) {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(529)
				return
			}
			refuse(w, r)
		}))
		t.Cleanup(srv.Close)
		e, _, _ := newEngine(t, Provider{Ref: "fake/model-a", BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "model-a", KeyValue: "fake-local-key-a"})
		lines := logLines(t)
		failTurn(t, e, "s1", "hello")
		got := refusalLines(lines())
		if len(got) != 1 || !strings.Contains(got[0], "fake/model-b rejected the request (400 invalid_request_error: bad request)") || strings.Contains(got[0], "fake-local-key") {
			t.Fatalf("lines = %q", got)
		}
	})
	t.Run("in the turn", func(t *testing.T) {
		env := newFallbackEnv(t, `{"enabled":true,"models":["p1/m2"]}`,
			func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(402) }, refuse)
		lines := logLines(t)
		env.turn("", "hello")
		got := refusalLines(lines())
		if len(got) != 1 || !strings.Contains(got[0], "p1/m2 rejected the request (400 invalid_request_error: bad request)") || strings.Contains(got[0], "fake-token") {
			t.Fatalf("lines = %q", got)
		}
	})
}

// A number stays, such as a limit, unless the request has it, also as a part of
// a longer one: the provider may have cut it.
func TestRefusalNumbers(t *testing.T) {
	sent := []byte(`{"messages":[{"role":"user","content":"card 4111111111111111, pin 4711"}],"max_tokens":64000}`)
	for msg, want := range map[string]string{
		"max_tokens: 64000 > 32000, which is the maximum allowed": "400, at max_tokens: 64000 > 32000, which is the maximum allowed",
		"value 4711 is too large, the maximum is 8191":            "400: value […] is too large, the maximum is 8191",
		"value 4111111 is too large, the maximum is 8191":         "400: value […] is too large, the maximum is 8191",
		"value 12345678 is too large":                             "400: value […] is too large", // longer than a limit is
	} {
		if got := refusalReason(Provider{}, 400, msg, sent); got != want {
			t.Errorf("%q is logged as %q, want %q", msg, got, want)
		}
	}
}

// An error is made safe for the log also where the provider that was called
// isn't known (a dream), and stays what it was for errors.As.
func TestLogSafeWithoutTheProvider(t *testing.T) {
	refused := &tn.ProviderError{Status: 400, Body: `{"error":{"type":"invalid_request_error","code":"hunter2","message":"my password is hunter2"}}`}
	for want, err := range map[string]error{
		"the provider refused: 400 invalid_request_error, its message (22 characters) is left out": fmt.Errorf("dream: %w", refused),
		"dream: the provider answered 400, its message is left out":                                errors.New("dream: LLM 400: my password is hunter2"),
		"disk full": errors.New("disk full"),
	} {
		got := logSafe(Provider{}, err)
		if got.Error() != want {
			t.Errorf("logged %q, want %q", got, want)
		}
		if !errors.Is(got, err) {
			t.Errorf("%q lost its cause", got)
		}
	}
}

// Other lines that print a provider's error leave its text out too.
func TestOtherLogLinesLeaveProviderTextOut(t *testing.T) {
	isolate(t)
	quote := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "You condense an agent's working history") || strings.Contains(string(b), "HOOK-CHECK") {
			quote = true
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"type":"invalid_request_error","code":"hunter2","message":`+js("cannot accept: "+aPrompt)+`}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%s},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":9000,\"completion_tokens\":9}}\n\ndata: [DONE]\n\n", js(strings.Repeat("a long answer line. ", 300)))
	}))
	t.Cleanup(srv.Close)
	e, _, _ := newEngine(t, Provider{Ref: "fake/model-a", BaseURL: srv.URL, Style: tn.StyleOpenAI, Model: "model-a", KeyValue: "fake-local-key", ContextWindow: 10_000, CompactFraction: 0.5})
	lines := logLines(t)
	runTurn(t, e, "s1", aPrompt)
	runTurn(t, e, "s1", "go on")
	var found bool
	for _, l := range lines() {
		found = found || strings.Contains(l, "no compaction") && strings.Contains(l, "400 invalid_request_error")
		if bad := leaked(l); bad != nil {
			t.Errorf("a line has %q: %s", bad, l)
		}
	}
	if !quote || !found {
		t.Errorf("no line names the refused summary: %q", lines())
	}
	for name, call := range map[string]func(context.Context) (string, error){
		"prompt": func(ctx context.Context) (string, error) {
			return hookRuntime{e}.Prompt(ctx, "s1", "", "HOOK-CHECK", "ok?")
		},
		"agent": func(ctx context.Context) (string, error) { return hookRuntime{e}.Agent(ctx, "s1", "", "HOOK-CHECK") },
	} {
		if _, err := call(t.Context()); err == nil || leaked(err.Error()) != nil || !strings.Contains(err.Error(), "400") {
			t.Errorf("%s hook error = %v", name, err)
		}
	}
}

// Skills that share a name, and descriptions over the limit, are one line per
// start however many there are; nothing at all when there are none.
func TestSkillWarningsAreOneLine(t *testing.T) {
	isolate(t)
	skill := func(dir, name, desc string) {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: "+desc+"\n---\nbody\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	one, two, clean := t.TempDir(), t.TempDir(), t.TempDir()
	for i := range 13 {
		skill(one, fmt.Sprintf("dup-%02d", i), "does things")
		skill(two, fmt.Sprintf("dup-%02d", i), "does things")
	}
	skill(one, "wordy-1", strings.Repeat("w", 1100))
	skill(one, "wordy-2", strings.Repeat("w", 1200))
	skill(clean, "fine", "does things")

	lines := logLines(t)
	if c := loadSkillCatalog([]string{clean}, nil, nil); !c.has("fine") {
		t.Fatal("the skill is not loaded")
	}
	if got := lines(); len(got) != 1 || got[0] != "" {
		t.Errorf("a clean start logged %q", got)
	}
	if c := loadSkillCatalog([]string{one, two}, nil, nil); !c.has("dup-07") || !c.has("wordy-1") {
		t.Fatal("the skills are not loaded")
	}
	got := lines()
	if len(got) != 1 {
		t.Fatalf("%d lines: %s", len(got), strings.Join(got, "\n"))
	}
	for _, w := range []string{"13 ", "dup-00", "and 8 more", "2 ", "wordy-1", "wordy-2"} {
		if !strings.Contains(got[0], w) {
			t.Errorf("the line lacks %q: %s", w, got[0])
		}
	}
	// What others log meanwhile still gets through.
	log.Print("still here")
	if got := lines(); len(got) != 2 || !strings.HasSuffix(got[1], "still here") {
		t.Errorf("lines = %q", got)
	}
}

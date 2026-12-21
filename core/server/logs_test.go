package server

import (
	"bytes"
	"encoding/base64"
	"fmt"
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

// A rejected request is logged with the provider's reason: one short line, with
// the session, and without the key in any form or the end of a long prompt.
func TestRejectionReasonIsLogged(t *testing.T) {
	const key, org = "fake-local-key-0123456789", "fake-org-secret"
	for name, tc := range map[string]struct {
		body       string
		want, lack []string
	}{
		"anthropic": {fmt.Sprintf(`{"type":"error","error":{"type":"invalid_request_error","message":"tools.3.name: too long\nkey %s, %s"}}`, key, base64.StdEncoding.EncodeToString([]byte(key))),
			[]string{"tools.3.name: too long key [REDACTED"}, nil},
		"openai":    {`{"error":{"message":"Invalid 'messages[1].content'","code":null}}`, []string{"Invalid 'messages[1].content'"}, []string{"code"}},
		"text":      {`{"error":"model not loaded"}`, []string{": model not loaded)"}, nil},
		"not json":  {"<html>\r\n<b>bad \x1b[31mgateway</b>", []string{"<html> <b>bad [31mgateway</b>"}, []string{"\x1b"}},
		"empty":     {"", []string{"no reason given"}, nil},
		"header":    {"unknown org " + org, []string{"unknown org [REDACTED"}, nil},
		"quotes it": {`{"error":{"message":"bad prompt: ` + strings.Repeat("blah ", 200) + key + ` THE-END"}}`, []string{"bad prompt: blah", "…)"}, []string{"THE-END"}},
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
			ch, err := e.Stream(t.Context(), "sess-42", "hello", TurnHooks{Mode: ModeBypass})
			if err != nil {
				t.Fatal(err)
			}
			for range ch {
			}
			var got []string
			for _, l := range lines() {
				if strings.Contains(l, "rejected the request") {
					got = append(got, l)
				}
			}
			if len(got) != 1 {
				t.Fatalf("%d lines about the rejection: %q", len(got), lines())
			}
			for _, w := range append(tc.want, "session sess-42:", "fake/model-a", "400", "removed the failed turn") {
				if !strings.Contains(got[0], w) {
					t.Errorf("the line lacks %q: %s", w, got[0])
				}
			}
			for _, w := range append(tc.lack, key, base64.StdEncoding.EncodeToString([]byte(key)), org) {
				if strings.Contains(got[0], w) {
					t.Errorf("the line has %q: %s", w, got[0])
				}
			}
			if len(got[0]) > 600 {
				t.Errorf("a line of %d bytes", len(got[0]))
			}
		})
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

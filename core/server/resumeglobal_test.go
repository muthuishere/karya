package server

import (
	"context"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

const qaFixture = `{"sessionId":"s1","q":"first question","a":"first answer","time":"2026-11-20T10:00:00Z"}
{"sessionId":"other","q":"not mine","a":"nope","time":"2026-11-20T10:01:00Z"}
{"sessionId":"s1","q":"second question","a":"second answer","time":"2026-11-20T10:02:00Z"}
{"sessionId":"s1","q":"unanswered","a":"","time":"2026-11-20T10:03:00Z"}
not json
`

func TestImportMessagesKeepsOnlyThatSessionAndMarksIt(t *testing.T) {
	msgs, err := importMessages([]byte(qaFixture), "s1")
	if err == nil {
		msgs, _ = capImport(msgs, 1000, "claude", "s1")
	}
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 4 {
		t.Fatalf("want 2 question/answer pairs, got %d messages: %v", len(msgs), msgs)
	}
	first := msgs[0].(map[string]any)
	if first["role"] != "user" || !strings.HasPrefix(first["content"].(string), "[imported from claude session s1.") {
		t.Fatalf("first message not marked as an import: %v", first)
	}
	if !strings.HasSuffix(first["content"].(string), "first question") {
		t.Fatalf("first question lost: %v", first)
	}
	second := msgs[2].(map[string]any)
	if second["content"] != "second question" {
		t.Fatalf("later question should be unmarked: %v", second)
	}
	if last := msgs[3].(map[string]any); last["role"] != "assistant" || last["content"] != "second answer" {
		t.Fatalf("answer: %v", last)
	}
}

func TestImportMessagesNoTranscript(t *testing.T) {
	if _, err := importMessages([]byte(qaFixture), "missing"); err == nil {
		t.Fatal("a session crossmem does not have must be an error, not an empty history")
	}
}

func TestQueryImportRejectsBadArgs(t *testing.T) {
	for _, arg := range []string{"", "claude", "../etc ../x", "Cla/ude s1", "claude ../s1"} {
		if _, err := queryImport(&Server{}, context.Background(), "", arg); err == nil {
			t.Errorf("arg %q: want an error", arg)
		}
	}
}

func TestKaryaRowsGiveFirstLastQuestionAndStart(t *testing.T) {
	st := tn.NewInMemoryConversationStore()
	id := "20261120-100000-abcd1234"
	st.Save(id, []any{
		map[string]any{"role": "user", "content": "first"},
		map[string]any{"role": "assistant", "content": "ok"},
		map[string]any{"role": "user", "content": "latest"},
	})
	rows := karyaRows([]string{id, "not-a-time"}, st)
	if rows[0].ID != id || rows[0].First != "first" || rows[0].Last != "latest" || rows[0].Started != "2026-11-20T10:00:00Z" {
		t.Fatalf("row %+v", rows[0])
	}
	if rows[1].Started != "" || rows[1].First != "" {
		t.Fatalf("an id without a timestamp or transcript gives no detail: %+v", rows[1])
	}
	if ids := karyaRows([]string{id}, nil); ids[0].First != "" || ids[0].Started == "" {
		t.Fatalf("nil store: %+v", ids[0])
	}
}

func TestCapImportKeepsNewestAndMarks(t *testing.T) {
	var msgs []any
	for i := 0; i < 5; i++ {
		msgs = append(msgs, map[string]any{"role": "user", "content": strings.Repeat("q", 400)}, map[string]any{"role": "assistant", "content": strings.Repeat("a", 400)})
	}
	out, dropped := capImport(msgs, 450, "codex", "r1") // each pair is 200 tokens: two fit
	if dropped != 3 || len(out) != 4 {
		t.Fatalf("dropped %d, kept %d messages", dropped, len(out))
	}
	first := out[0].(map[string]any)["content"].(string)
	for _, want := range []string{"[imported from codex session r1; the oldest 3 exchanges were left out to fit.", "another agent's transcript", "unverified"} {
		if !strings.Contains(first, want) {
			t.Fatalf("marker lacks %q: %.200s", want, first)
		}
	}
	if all, d := capImport(msgs, 1<<20, "codex", "r1"); d != 0 || len(all) != 10 || strings.Contains(all[0].(map[string]any)["content"].(string), "left out") {
		t.Fatalf("everything fits: dropped %d", d)
	}
	if one, d := capImport(msgs, 1, "codex", "r1"); d != 4 || len(one) != 2 {
		t.Fatalf("the newest pair is always kept: dropped %d kept %d", d, len(one))
	}
}

func TestImportClipsHugeAnswer(t *testing.T) {
	qa := `{"sessionId":"s","q":"big","a":"` + strings.Repeat("x", 100000) + `"}`
	msgs, err := importMessages([]byte(qa), "s")
	if err != nil {
		t.Fatal(err)
	}
	a := msgs[1].(map[string]any)["content"].(string)
	if est(a) > importAnswerTokens+10 || !strings.HasSuffix(a, "…(truncated)") {
		t.Fatalf("answer not clipped: %d tokens", est(a))
	}
}

func TestImportIDs(t *testing.T) {
	for _, id := range []string{"b17d8dbb-2c96-4675-9581-e7fda44689cc", "rollout-2026-11-15T12-20-54-01a1ddf9-23f2-7a10-8527-ec4a1f9af04f", "ses_2f1a9c0d3ffeQxYz", "9f1c2d3e:4"} {
		if !importIDRe.MatchString(id) {
			t.Errorf("%q rejected", id)
		}
	}
	for _, id := range []string{"", "../x", "a b", "-x", strings.Repeat("a", 129)} {
		if importIDRe.MatchString(id) {
			t.Errorf("%q accepted", id)
		}
	}
}

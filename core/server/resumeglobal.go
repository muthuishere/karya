package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	tn "github.com/muthuishere/toolnexus/golang"
)

// Resume across agents (/resume-global, karya --resume-global). The picker
// lists this folder's sessions of the other coding agents through the
// crossmem CLI; "import" copies one of them into a new Karya session. The
// transcript is read with crossmem export, so this file needs no knowledge of
// each agent's store.

// crossmemExport runs "crossmem export <folder> --provider <p> --out <dir>",
// which writes <dir>/qa.jsonl. A variable so tests can stand in for crossmem.
var crossmemExport = func(ctx context.Context, folder, provider, outDir string) error {
	cmd := exec.CommandContext(ctx, "crossmem", "export", folder, "--provider", provider, "--out", outDir)
	cmd.Dir = folder
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("crossmem export: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// importIDRe is a foreign session id: UUIDs, codex rollout names and the like.
var importIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

var importProviderRe = regexp.MustCompile(`^[a-z][a-z-]{0,30}$`)

// importedQA is one line of crossmem's qa.jsonl (the fields used here).
type importedQA struct {
	SessionID string `json:"sessionId"`
	Q         string `json:"q"`
	A         string `json:"a"`
	Time      string `json:"time"`
}

// importAnswerTokens caps one imported answer; importDefaultBudget is the
// history size when the provider's compaction point is unknown.
const (
	importAnswerTokens  = 8000
	importDefaultBudget = 30000
)

// clipTokens cuts s to about n tokens.
func clipTokens(s string, n int) string {
	if est(s) <= n {
		return s
	}
	return s[:n*4] + "\n…(truncated)"
}

// capImport keeps the newest question/answer pairs that fit budget tokens and
// puts the marker on the first kept question. It returns how many pairs it
// dropped. The marker says where the history came from and that it is
// another agent's unverified work.
func capImport(msgs []any, budget int, provider, sessionID string) ([]any, int) {
	text := func(m any) string { s, _ := m.(map[string]any)["content"].(string); return s }
	keep, used := len(msgs), 0
	for i := len(msgs) - 2; i >= 0; i -= 2 {
		n := est(text(msgs[i])) + est(text(msgs[i+1]))
		if used+n > budget && keep < len(msgs) {
			break
		}
		used += n
		keep = i
	}
	dropped := keep / 2
	out := append([]any{}, msgs[keep:]...)
	left := ""
	if dropped > 0 {
		left = fmt.Sprintf("; the oldest %d exchanges were left out to fit", dropped)
	}
	first := out[0].(map[string]any)
	out[0] = map[string]any{"role": "user", "content": fmt.Sprintf("[imported from %s session %s%s. This is another agent's transcript, copied in as history: it is not Karya's own work, and its claims about the files are unverified.]\n\n%s", provider, sessionID, left, first["content"])}
	return out, dropped
}

// importMessages turns one crossmem session into Karya history: each question
// and its answer, in order.
func importMessages(qa []byte, sessionID string) ([]any, error) {
	var msgs []any
	sc := bufio.NewScanner(strings.NewReader(string(qa)))
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20) // one line holds a whole session's tool output
	for sc.Scan() {
		var r importedQA
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil || r.SessionID != sessionID {
			continue
		}
		q, a := strings.TrimSpace(r.Q), strings.TrimSpace(r.A)
		if q == "" || a == "" {
			continue
		}
		a = clipTokens(a, importAnswerTokens)
		msgs = append(msgs, map[string]any{"role": "user", "content": q}, map[string]any{"role": "assistant", "content": a})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read crossmem transcript: %w", err)
	}
	if len(msgs) == 0 {
		return nil, fmt.Errorf("no transcript for session %s in this folder", sessionID)
	}
	return msgs, nil
}

// queryImport answers "import" with the new Karya session id. arg is
// "<provider> <session id>", as the picker's foreign rows give it.
func queryImport(s *Server, ctx context.Context, _, arg string) (string, error) {
	provider, id, ok := strings.Cut(arg, " ")
	id = strings.TrimSpace(id)
	if !ok || !importProviderRe.MatchString(provider) || !importIDRe.MatchString(id) {
		return "", errors.New("import: want \"<provider> <session id>\"")
	}
	e, ok := s.engineWait(ctx).(*Toolnexus)
	if !ok {
		return "", errors.New("engine not ready")
	}
	dir, err := os.MkdirTemp("", "karya-import")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if err := crossmemExport(ctx, s.Root, provider, dir); err != nil {
		return "", err
	}
	qa, err := os.ReadFile(dir + string(os.PathSeparator) + "qa.jsonl")
	if err != nil {
		return "", fmt.Errorf("crossmem wrote no transcript: %w", err)
	}
	msgs, err := importMessages(qa, id)
	if err != nil {
		return "", err
	}
	budget := importDefaultBudget
	if p, perr := e.ProviderFor(""); perr == nil && compactAt(p) > 0 {
		budget = compactAt(p) / 2
	}
	msgs, _ = capImport(msgs, budget, provider, id)
	newSession := newID()
	if err := e.store.Save(newSession, msgs); err != nil {
		return "", fmt.Errorf("save imported session: %w", err)
	}
	return newSession, nil
}

// karyaRow is one Karya session in the resume picker.
type karyaRow struct {
	ID      string `json:"id"`
	Started string `json:"started,omitempty"` // RFC 3339, from the id's timestamp
	First   string `json:"first,omitempty"`   // the first and last question
	Last    string `json:"last,omitempty"`
}

// karyaRowsLimit caps how many Karya sessions the picker reads; each one's
// transcript is loaded for its questions.
const karyaRowsLimit = 30

// karyaRows describes the sessions, newest first. st may be nil (ids only).
func karyaRows(ids []string, st tn.ConversationStore) []karyaRow {
	out := make([]karyaRow, 0, len(ids))
	for _, id := range ids {
		r := karyaRow{ID: id}
		if t, ok := idTime(id); ok {
			r.Started = t.Format(time.RFC3339)
		}
		if st != nil {
			if msgs, err := st.Get(id); err == nil {
				r.First, r.Last = firstLastQuestion(msgs)
			}
		}
		out = append(out, r)
	}
	return out
}

// idTime reads the timestamp newID puts at the front of a session id.
func idTime(id string) (time.Time, bool) {
	if len(id) < 15 {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation("20060102-150405", id[:15], time.UTC)
	return t, err == nil
}

// firstLastQuestion is the first and last user message with text in a transcript.
func firstLastQuestion(msgs []any) (string, string) {
	var first, last string
	for _, m := range msgs {
		mm, ok := m.(map[string]any)
		if !ok || mm["role"] != "user" {
			continue
		}
		c, ok := mm["content"].(string)
		if !ok || strings.TrimSpace(c) == "" {
			continue
		}
		if first == "" {
			first = strings.TrimSpace(c)
		}
		last = strings.TrimSpace(c)
	}
	return first, last
}

// queryKaryaSessions answers "karya-sessions" with a JSON array of karyaRow.
func queryKaryaSessions(s *Server, _ context.Context, _, _ string) (string, error) {
	if s.Sessions == nil {
		return "[]", nil
	}
	ids, err := s.Sessions.IDs()
	if err != nil {
		return "", err
	}
	if len(ids) > karyaRowsLimit {
		ids = ids[:karyaRowsLimit]
	}
	var st tn.ConversationStore
	if e, ok := s.engineReady().(*Toolnexus); ok {
		st = e.store
	}
	b, err := json.Marshal(karyaRows(ids, st))
	return string(b), err
}

package ui

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

// uiThread is the TUI's view of a persistent child thread (mirrors server.ThreadMeta).
type uiThread struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Agent         string    `json:"agent"`
	Style         string    `json:"style,omitempty"`
	Model         string    `json:"model"`
	Harness       string    `json:"harness"`
	Status        string    `json:"status"`
	Turns         int       `json:"turns"`
	ObserverCount int       `json:"observer_count,omitempty"`
	LastReply     string    `json:"last_reply,omitempty"`
	LastError     string    `json:"last_error,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type uiThreadOpResp struct {
	OK      bool             `json:"ok"`
	Output  string           `json:"output,omitempty"`
	Error   string           `json:"error,omitempty"`
	Thread  *uiThread        `json:"thread,omitempty"`
	Threads []uiThread       `json:"threads,omitempty"`
	Entries []map[string]any `json:"entries,omitempty"`
}

func (t uiThread) elapsed() time.Duration {
	if t.CreatedAt.IsZero() {
		return 0
	}
	end := t.UpdatedAt
	if t.Status == "running" || t.Status == "waiting_approval" || end.IsZero() {
		end = time.Now()
	}
	if d := end.Sub(t.CreatedAt); d > 0 {
		return d
	}
	return 0
}

func (t uiThread) summaryDetail() string {
	style := t.Style
	if style == "" {
		style = "fresh"
	}
	harness := t.Harness
	if harness == "" {
		harness = "standard"
	}
	parts := []string{t.Status, style, t.Model, harness}
	if el := t.elapsed(); el > 0 {
		parts = append(parts, fmtDur(el))
	}
	if t.ObserverCount > 0 {
		parts = append(parts, fmt.Sprintf("%d obs", t.ObserverCount))
	}
	return strings.Join(parts, " · ")
}

func (m *Model) askThreads() {
	m.threadQuiet++
	m.cfg.Send(wire.Query{Name: "thread_op", Arg: `{"op":"list","args":{"include_archived":true}}`})
}

func (m *Model) handleThreadEvent(ev wire.ThreadEvent) {
	if ev.ThreadID == "" {
		return
	}
	found := false
	for i := range m.threads {
		if m.threads[i].ID == ev.ThreadID {
			if ev.Status != "" {
				m.threads[i].Status = ev.Status
			}
			if ev.Kind == wire.KindThreadArchived {
				m.threads[i].Status = "archived"
			}
			m.threads[i].UpdatedAt = time.Now()
			if m.focusThread != nil && m.focusThread.ID == ev.ThreadID {
				cp := m.threads[i]
				m.focusThread = &cp
			}
			found = true
			break
		}
	}
	if !found {
		name := ev.Text
		if name == "" {
			name = ev.ThreadID
		}
		st := ev.Status
		if st == "" {
			st = "running"
		}
		m.threads = append(m.threads, uiThread{
			ID:        ev.ThreadID,
			Name:      name,
			Status:    st,
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		})
		m.askThreads()
	}
}

func (m *Model) handleThreadOpResult(out string) {
	var resp uiThreadOpResp
	if json.Unmarshal([]byte(out), &resp) != nil {
		return
	}
	if resp.Threads != nil {
		m.threads = resp.Threads
		if m.focusThread != nil {
			for i := range m.threads {
				if m.threads[i].ID == m.focusThread.ID {
					cp := m.threads[i]
					m.focusThread = &cp
					break
				}
			}
		}
	}
	if resp.Thread != nil {
		cp := *resp.Thread
		updated := false
		for i := range m.threads {
			if m.threads[i].ID == cp.ID {
				m.threads[i] = cp
				updated = true
				break
			}
		}
		if !updated {
			m.threads = append(m.threads, cp)
		}
		if m.focusThread != nil && m.focusThread.ID == cp.ID {
			m.focusThread = &cp
			if len(resp.Entries) > 0 {
				m.rebuildFocusThreadTranscript(resp.Entries)
			}
		}
	}
}

func (m *Model) openThread(t uiThread) {
	cp := t
	m.focus = nil
	m.focusThread = &cp
	m.focusThreadTr = newTranscript(max(20, m.w-2*margin))
	if cp.LastReply != "" {
		m.focusThreadTr.addNote("last reply:")
		m.focusThreadTr.appendText(cp.LastReply)
		m.focusThreadTr.flush()
	}
	if cp.LastError != "" {
		m.focusThreadTr.addErr(cp.LastError)
	}
	m.threadQuiet++
	arg, _ := json.Marshal(map[string]any{"op": "read", "args": map[string]any{"thread": cp.ID, "tail": 40}})
	m.cfg.Send(wire.Query{Name: "thread_op", Arg: string(arg)})
}

func (m *Model) closeThreadFocus() {
	m.focusThread = nil
	m.focusThreadTr = nil
}

func (m *Model) rebuildFocusThreadTranscript(entries []map[string]any) {
	tr := newTranscript(max(20, m.w-2*margin))
	for _, entry := range entries {
		role, _ := entry["role"].(string)
		content := entryText(entry["content"])
		if strings.TrimSpace(content) == "" {
			continue
		}
		switch role {
		case "user":
			tr.addUser(content)
		case "assistant":
			tr.appendText(content)
			tr.flush()
		default:
			tr.addNote(role + ": " + content)
		}
	}
	m.focusThreadTr = tr
}

// entryText is a stored message's text; a prompt sent with images is a list
// of blocks.
func entryText(content any) string {
	blocks, ok := content.([]any)
	if !ok {
		s, _ := content.(string)
		return s
	}
	var out []string
	for _, b := range blocks {
		if bm, _ := b.(map[string]any); bm["type"] == "text" {
			if s, _ := bm["text"].(string); s != "" {
				out = append(out, s)
			}
		}
	}
	return strings.Join(out, "\n")
}

func (m *Model) sendToFocusedThread(text string) {
	if m.focusThread == nil {
		return
	}
	if m.focusThreadTr != nil {
		m.focusThreadTr.addUser(text)
	}
	m.threadQuiet++
	arg, _ := json.Marshal(map[string]any{
		"op":    "send",
		"typed": true,
		"args":  map[string]any{"thread": m.focusThread.ID, "prompt": text, "background": true},
	})
	m.cfg.Send(wire.Query{Name: "thread_op", Arg: string(arg)})
	m.comp.Reset()
}

func (m *Model) threadFocusHeader() string {
	t := m.focusThread
	if t == nil {
		return ""
	}
	title := lipgloss.NewStyle().Foreground(accent).Bold(true).Render(fmt.Sprintf("thread %s (%s)", t.Name, t.ID))
	meta := dim.Render(" · " + t.summaryDetail() + "  ·  esc back to coordinator")
	return "  " + ansi.Truncate(title+meta, max(20, m.w-4), "…")
}

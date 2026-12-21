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
	Question      string    `json:"question,omitempty"` // what it asks while input_needed
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type uiThreadOpResp struct {
	OK       bool             `json:"ok"`
	Output   string           `json:"output,omitempty"`
	Error    string           `json:"error,omitempty"`
	Thread   *uiThread        `json:"thread,omitempty"`
	Threads  []uiThread       `json:"threads,omitempty"`
	Entries  []map[string]any `json:"entries,omitempty"`
	Delivery string           `json:"delivery,omitempty"` // set on a send's answer: queued, delivered or answered
}

func (t uiThread) elapsed() time.Duration {
	if t.CreatedAt.IsZero() {
		return 0
	}
	end := t.UpdatedAt
	if t.Status == "running" || t.Status == "waiting_approval" || t.Status == "input_needed" || end.IsZero() {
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
			if m.threads[i].Status != "input_needed" {
				m.threads[i].Question = ""
			}
			m.threads[i].UpdatedAt = time.Now()
			if m.focusThread != nil && m.focusThread.ID == ev.ThreadID {
				cp := m.threads[i]
				m.focusThread = &cp
			}
			found = true
			switch {
			case m.threads[i].Status == "input_needed": // the event has no question: get it
				m.askThreads()
			case m.threads[i].Status == "running" || m.threads[i].Status == "waiting_approval":
			case m.focusThread != nil && m.focusThread.ID == ev.ThreadID: // its turn ended: show what it said
				m.readThread(ev.ThreadID)
			}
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
	if resp.Delivery != "" { // the answer to a send: say what became of the message
		m.tellPending = max(0, m.tellPending-1)
		m.tellTr().addNote(firstLine(resp.Output))
		if m.focusThreadTr != nil {
			m.threadNotes = append(m.threadNotes, firstLine(resp.Output))
		}
	}
	if resp.Threads != nil {
		m.threads = resp.Threads
		if m.focusThread != nil {
			for i := range m.threads {
				if m.threads[i].ID == m.focusThread.ID {
					cp := m.threads[i]
					if cp.Question != m.focusThread.Question {
						m.showQuestion(cp)
					}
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
				m.showQuestion(cp)
			}
		}
	}
}

func (m *Model) openThread(t uiThread) {
	cp := t
	m.focus = nil
	m.focusThread = &cp
	m.threadNotes = nil
	m.focusThreadTr = newTranscript(max(20, m.w-2*margin))
	if cp.LastReply != "" {
		m.focusThreadTr.addNote("last reply:")
		m.focusThreadTr.appendText(cp.LastReply)
		m.focusThreadTr.flush()
	}
	if cp.LastError != "" {
		m.focusThreadTr.addErr(cp.LastError)
	}
	m.showQuestion(cp)
	m.readThread(cp.ID)
}

func (m *Model) readThread(id string) {
	m.threadQuiet++
	arg, _ := json.Marshal(map[string]any{"op": "read", "args": map[string]any{"thread": id, "tail": 40}})
	m.cfg.Send(wire.Query{Name: "thread_op", Arg: string(arg)})
}

func (m *Model) closeThreadFocus() {
	m.focusThread = nil
	m.focusThreadTr = nil
}

func (m *Model) rebuildFocusThreadTranscript(entries []map[string]any) {
	tr := newTranscript(max(20, m.w-2*margin))
	notes := func() {
		for _, n := range m.threadNotes {
			tr.addNote(n)
		}
	}
	answered := false
	for i, entry := range entries {
		role, _ := entry["role"].(string)
		content := entryText(entry["content"])
		if strings.TrimSpace(content) == "" {
			continue
		}
		switch role {
		case "user":
			tr.addUser(content)
		case "assistant":
			if answered = i == len(entries)-1; answered {
				notes()
			}
			tr.appendText(content)
			tr.flush()
		default:
			tr.addNote(role + ": " + content)
		}
	}
	if !answered {
		notes()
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
	m.threadNotes = nil
	m.tell(m.focusThread.ID, text)
	m.comp.Reset()
}

// tell sends the user's message to a thread or a running sub-agent. One that
// works reads it before its next model call; nothing is interrupted.
func (m *Model) tell(agent, text string) {
	m.tellPending++
	arg, _ := json.Marshal(map[string]any{
		"op":    "send",
		"from":  "user",
		"typed": true,
		"args":  map[string]any{"thread": agent, "prompt": text, "background": true},
	})
	m.cfg.Send(wire.Query{Name: "thread_op", Arg: string(arg)})
}

// tellTr is where the outcome of a send is shown.
func (m *Model) tellTr() *transcript {
	if m.focusThread != nil && m.focusThreadTr != nil {
		return m.focusThreadTr
	}
	return m.tr
}

// showQuestion shows what the thread waits for; the next message answers it.
func (m *Model) showQuestion(t uiThread) {
	if t.Question != "" && m.focusThreadTr != nil {
		m.focusThreadTr.addNote("asks: " + t.Question + "  (your next message is the answer)")
	}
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

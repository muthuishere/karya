package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/muthuishere/karya/term/internal/wire"
)

// /resume-global (karya --resume-global): this folder's sessions across Karya
// and the other coding agents. Karya rows resume as /resume does. A foreign
// row is imported by the server (queryImport) into a new Karya session, then
// resumed. The crossmem list loads in the background.

// globalRow is one foreign session from "crossmem list <folder> --json".
type globalRow struct {
	Provider, ID, Ago, First, Last string
}

type crossmemRow struct {
	Provider      string `json:"provider"`
	ID            string `json:"id"`
	Ref           string `json:"ref"`
	Path          string `json:"path"`
	Ago           string `json:"ago"`
	FirstQuestion string `json:"firstQuestion"`
	LastQuestion  string `json:"lastQuestion"`
}

// parseGlobalRows reads crossmem's JSON list and drops subagent rows: they are
// the agents' own helper runs, not sessions a person resumes.
func parseGlobalRows(b []byte) ([]globalRow, error) {
	var in []crossmemRow
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, fmt.Errorf("crossmem list: %w", err)
	}
	out := make([]globalRow, 0, len(in))
	for _, r := range in {
		if isSubagent(r) || r.ID == "" || r.Provider == "" {
			continue
		}
		out = append(out, globalRow{Provider: r.Provider, ID: r.ID, Ago: r.Ago, First: r.FirstQuestion, Last: r.LastQuestion})
		if len(out) == globalRowsLimit {
			break
		}
	}
	return out, nil
}

// isSubagent: an agent's helper run, by its id or by where its transcript lives
// (either separator, so a windows path counts).
func isSubagent(r crossmemRow) bool {
	for _, p := range []string{r.Ref, r.Path} {
		if strings.Contains(strings.ReplaceAll(p, "\\", "/"), "/subagents/") {
			return true
		}
	}
	return strings.HasPrefix(r.ID, "agent-")
}

// importedFrom splits an imported session's first question into the agent it
// came from and the question itself ("" agent when it is not an import).
func importedFrom(first string) (agent, question string) {
	rest, ok := strings.CutPrefix(first, "[imported from ")
	if !ok {
		return "", first
	}
	agent, _, _ = strings.Cut(rest, " ")
	if _, q, ok := strings.Cut(rest, "]\n\n"); ok {
		return agent, q
	}
	return agent, ""
}

// globalRowsLimit caps the foreign rows shown. crossmem is asked for more than
// this, because its --limit counts subagent rows that are then dropped.
const globalRowsLimit = 50

// globalListMsg is the crossmem list, loaded in the background.
type globalListMsg struct {
	rows []globalRow
	err  error
}

// crossmemList runs crossmem for folder; the picker waits on its message.
func crossmemList(folder string) tea.Cmd {
	return func() tea.Msg {
		if _, err := exec.LookPath("crossmem"); err != nil {
			return globalListMsg{err: errors.New("crossmem is not installed, so only Karya sessions are listed")}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, "crossmem", "list", folder, "--json", "--limit", "200").Output()
		if err != nil {
			return globalListMsg{err: fmt.Errorf("crossmem list: %w", err)}
		}
		rows, err := parseGlobalRows(out)
		return globalListMsg{rows: rows, err: err}
	}
}

// globalResume is the picker's state until both lists have arrived. Karya
// rows show as soon as the server answers; foreign rows join when crossmem does.
type globalResume struct {
	pick      *picker
	karya     []karyaRow
	karyaDone bool
	rows      []globalRow
	rowsDone  bool
	err       string
}

// karyaRow mirrors the server's "karya-sessions" answer (core/server/resumeglobal.go).
type karyaRow struct {
	ID      string `json:"id"`
	Started string `json:"started,omitempty"`
	First   string `json:"first,omitempty"`
	Last    string `json:"last,omitempty"`
}

// openGlobalResume opens the picker and starts both lists loading.
func (m *Model) openGlobalResume() tea.Cmd {
	p := &picker{title: "Resume · this folder", loading: true}
	p.onPick = func(m *Model, it pickItem) tea.Cmd { return m.pickGlobal(it) }
	m.pick = p
	m.pickQuery = ""
	m.gres = &globalResume{pick: p}
	m.cfg.Send(wire.Query{Name: "karya-sessions"})
	return crossmemList(m.cfg.Dir)
}

// gotKaryaSessions takes the server's Karya sessions for the picker.
func (m *Model) gotKaryaSessions(v wire.Result) {
	if m.gres == nil {
		return
	}
	m.gres.karyaDone = true
	var rows []karyaRow
	if v.Error {
		m.gres.err = v.Output
	} else if err := json.Unmarshal([]byte(v.Output), &rows); err != nil {
		m.gres.err = "karya sessions: " + err.Error()
	}
	m.gres.karya = rows
	m.fillGlobal()
}

// gotGlobalRows takes the crossmem list.
func (m *Model) gotGlobalRows(v globalListMsg) {
	if m.gres == nil {
		return
	}
	m.gres.rowsDone = true
	m.gres.rows = v.rows
	if v.err != nil {
		m.gres.err = v.err.Error()
	}
	m.fillGlobal()
}

// fillGlobal shows what has arrived. The picker stops loading once crossmem
// has answered (it is the slow one); Karya rows are shown before then.
func (m *Model) fillGlobal() {
	g := m.gres
	if g == nil || !g.karyaDone {
		return
	}
	var items []pickItem
	for _, k := range g.karya {
		if k.ID == "" {
			continue
		}
		group := "karya"
		first := k.First
		if agent, q := importedFrom(first); agent != "" {
			group, first = "karya (from "+agent+")", q
		}
		label := first
		if label == "" {
			label = k.ID
		}
		detail := "Karya"
		if t, err := time.Parse(time.RFC3339, k.Started); err == nil {
			detail += " · " + agoText(time.Since(t))
		}
		if k.Last != "" {
			detail += " · last: " + truncateRunes(k.Last, 60)
		}
		items = append(items, pickItem{label: truncateRunes(label, 70), detail: detail, group: group, value: "karya " + k.ID})
	}
	for _, r := range g.rows {
		label := r.First
		if label == "" {
			label = r.ID
		}
		items = append(items, pickItem{label: truncateRunes(label, 70), detail: strings.TrimSpace(r.Ago + " · last: " + truncateRunes(r.Last, 60)), group: r.Provider, value: r.Provider + " " + r.ID})
	}
	if g.err != "" {
		m.tr.addNote(g.err)
	}
	if m.pick == g.pick {
		g.pick.items = items
		g.pick.loading = !g.rowsDone
	}
	if g.rowsDone {
		m.gres = nil
	}
}

// agoText is a short "how long ago" for a Karya row.
func agoText(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d hours ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%d days ago", int(d.Hours()/24))
	}
}

// pickGlobal resumes a Karya row, or asks the server to import a foreign one.
func (m *Model) pickGlobal(it pickItem) tea.Cmd {
	provider, id, _ := strings.Cut(it.value, " ")
	if provider == "karya" {
		m.switchSession(id, "resumed "+id)
		return nil
	}
	m.importName = provider + ": " + truncateRunes(strings.Join(strings.Fields(it.label), " "), 40)
	m.tr.addNote("importing the " + provider + " session " + id + " into a new Karya session…")
	m.cfg.Send(wire.Query{Name: "import", Arg: it.value})
	return nil
}

// finishImport resumes the session the server made from a foreign one.
func (m *Model) finishImport(v wire.Result) {
	if v.Error {
		m.tr.addErr("import: " + v.Output)
		return
	}
	m.switchSession(v.Output, "resumed an imported session (new Karya session "+v.Output+")")
	if m.importName != "" {
		m.claimName(m.importName, true) // tab titles show where it came from
		m.importName = ""
	}
}

// switchSession makes id the current session: /resume and the picker share it.
func (m *Model) switchSession(id, note string) {
	if id == m.session { // the link has nothing to switch: keep the screen
		m.tr.addNote("already in this session")
		return
	}
	m.cfg.Send(wire.Resume{ID: id})
	m.session = id
	m.tr.reset()
	m.todos, m.ask, m.busy = nil, nil, false
	m.ctlQueue, m.ctlErr = nil, ""
	m.resetCounts() // the footer's numbers were the old session's
	m.tr.addNote(note)
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

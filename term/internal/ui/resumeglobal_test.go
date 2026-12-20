package ui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/muthuishere/karya/term/internal/wire"
)

func TestParseGlobalRowsDropsSubagents(t *testing.T) {
	in := `[
	 {"provider":"claude","id":"b17d","ref":"/p/b17d.jsonl","ago":"1 min ago","firstQuestion":"first","lastQuestion":"last"},
	 {"provider":"claude","id":"agent-ac6","ref":"/p/b17d/subagents/agent-ac6.jsonl","firstQuestion":"helper"},
	 {"provider":"codex","id":"agent-x","ref":"/codex/agent-x.jsonl","firstQuestion":"kept: a codex id can start with agent-"},
	 {"provider":"devin","id":"d1","path":"C:\\u\\p\\subagents\\a.jsonl"},
	 {"provider":"","id":"no-provider"}
	]`
	rows, err := parseGlobalRows([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "b17d" || rows[0].Provider != "claude" || rows[0].First != "first" {
		t.Fatalf("rows %+v", rows)
	}
}

func TestParseGlobalRowsBadJSON(t *testing.T) {
	if _, err := parseGlobalRows([]byte("not json")); err == nil {
		t.Fatal("want an error")
	}
}

func TestResumeGlobalPickerOrdersKaryaFirstAndRoutesRows(t *testing.T) {
	var sent []wire.Out
	m := New(Config{Send: func(o wire.Out) { sent = append(sent, o) }, Dir: t.TempDir()})
	m.openGlobalResume()
	if m.pick == nil || !m.pick.loading {
		t.Fatalf("picker should be open and loading: %+v", m.pick)
	}
	p := m.pick

	// Karya rows show as soon as the server answers, while crossmem still loads.
	m.gotKaryaSessions(wire.Result{Query: "karya-sessions", Output: `[{"id":"k1","started":"2026-11-20T10:00:00Z","first":"first q","last":"last q"},{"id":"k2"}]`})
	if !p.loading || len(p.items) != 2 || p.items[0].value != "karya k1" {
		t.Fatalf("Karya rows should show before crossmem: loading %v items %+v", p.loading, p.items)
	}
	if !strings.Contains(p.items[0].detail, "last: last q") || p.items[0].label != "first q" {
		t.Fatalf("Karya row lacks its questions: %+v", p.items[0])
	}

	// Then the foreign rows join, and the picker stops loading.
	m.gotGlobalRows(globalListMsg{rows: []globalRow{{Provider: "claude", ID: "c1", Ago: "2 hours ago", First: "fix the build", Last: "thanks"}}})
	if p.loading || len(p.items) != 3 {
		t.Fatalf("loading %v items %+v", p.loading, p.items)
	}
	if p.items[0].value != "karya k1" || p.items[1].value != "karya k2" || p.items[2].value != "claude c1" {
		t.Fatalf("order and values: %+v", p.items)
	}

	m.pickGlobal(p.items[1])
	m.pickGlobal(p.items[2])
	var query *wire.Query
	var res *wire.Resume
	for _, o := range sent {
		switch v := o.(type) {
		case wire.Resume:
			res = &v
		case wire.Query:
			if v.Name == "import" {
				query = &v
			}
		}
	}
	if res == nil || res.ID != "k2" {
		t.Fatalf("Karya row should resume k2, sent %+v", sent)
	}
	if query == nil || query.Arg != "claude c1" {
		t.Fatalf("foreign row should ask for an import, sent %+v", sent)
	}
}

func TestResumeGlobalSurvivesMissingCrossmem(t *testing.T) {
	m := New(Config{Send: func(wire.Out) {}, Dir: t.TempDir()})
	m.openGlobalResume()
	p := m.pick
	m.gotGlobalRows(globalListMsg{err: errors.New("crossmem is not installed")})
	m.gotKaryaSessions(wire.Result{Query: "karya-sessions", Output: `[{"id":"k1"}]`})
	if p.loading || len(p.items) != 1 || p.items[0].value != "karya k1" {
		t.Fatalf("Karya rows should still show: %+v", p.items)
	}
}

func TestFinishImportResumesTheNewSession(t *testing.T) {
	var sent []wire.Out
	m := New(Config{Send: func(o wire.Out) { sent = append(sent, o) }, Dir: t.TempDir()})
	m.finishImport(wire.Result{Query: "import", Output: "20261127-120000-abcd1234"})
	if r, ok := sent[len(sent)-1].(wire.Resume); !ok || r.ID != "20261127-120000-abcd1234" || m.session != r.ID {
		t.Fatalf("import should resume the new session: %+v session %q", sent, m.session)
	}
	before := len(sent)
	m.finishImport(wire.Result{Query: "import", Output: "no transcript", Error: true})
	if len(sent) != before {
		t.Fatal("a failed import must not resume anything")
	}
}

func TestImportedKaryaRowShowsItsAgent(t *testing.T) {
	m := New(Config{Send: func(wire.Out) {}, Dir: t.TempDir()})
	m.openGlobalResume()
	first := "[imported from claude session s1. This is another agent's transcript.]\n\nfix the build"
	b, _ := json.Marshal([]karyaRow{{ID: "k1", First: first}})
	m.gotKaryaSessions(wire.Result{Query: "karya-sessions", Output: string(b)})
	it := m.pick.items[0]
	if it.group != "karya (from claude)" || it.label != "fix the build" {
		t.Fatalf("row %+v", it)
	}
}

func TestLateCrossmemAfterEscIsIgnored(t *testing.T) {
	m := New(Config{Send: func(wire.Out) {}, Dir: t.TempDir()})
	m.openGlobalResume()
	p := m.pick
	m.pick = nil // esc
	m.gotKaryaSessions(wire.Result{Query: "karya-sessions", Output: "[]"})
	m.gotGlobalRows(globalListMsg{rows: []globalRow{{Provider: "claude", ID: "c1", First: "x"}}})
	if m.pick != nil || len(p.items) != 0 {
		t.Fatalf("late rows reached a closed picker: %+v", p.items)
	}
}

func TestImportNamesTheSession(t *testing.T) {
	m := New(Config{Send: func(wire.Out) {}, Dir: t.TempDir()})
	m.pickGlobal(pickItem{label: "fix the build", value: "claude c1"})
	m.finishImport(wire.Result{Query: "import", Output: "20261127-120000-abcd1234"})
	if m.sessName != "claude: fix the build" {
		t.Fatalf("name %q", m.sessName)
	}
}

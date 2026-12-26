package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/muthuishere/karya/term/internal/wire"
)

// stats is this session's usage, gathered from the events the terminal sees.
type stats struct {
	in, out, cacheRead, cacheWrite, calls int
	models                                map[string]*modelStat
	tools                                 map[string]*toolStat
	toolName                              map[string]string // call id -> name, for results
	turns                                 []turnStat
	turnStart                             time.Time
	turnPrompt                            string
	turnTools                             int
}

type modelStat struct{ in, out, cacheRead, cacheWrite, calls int }

type toolStat struct {
	n, fails int
	ms       int64
}

type turnStat struct {
	prompt      string
	dur         time.Duration
	tools       int
	in, out     int
	ok          bool
	inAt, outAt int // totals when the turn started, to get its share
}

func newStats() *stats {
	return &stats{models: map[string]*modelStat{}, tools: map[string]*toolStat{}, toolName: map[string]string{}}
}

func (s *stats) usage(model string, u wire.Usage) {
	s.in += u.Input
	s.out += u.Output
	s.cacheRead += u.CacheRead
	s.cacheWrite += u.CacheWrite
	s.calls++
	ms := s.models[model]
	if ms == nil {
		ms = &modelStat{}
		s.models[model] = ms
	}
	ms.in += u.Input
	ms.out += u.Output
	ms.cacheRead += u.CacheRead
	ms.cacheWrite += u.CacheWrite
	ms.calls++
}

func (s *stats) toolCall(c wire.ToolCall) {
	s.toolName[c.ID] = c.Name
	t := s.tools[c.Name]
	if t == nil {
		t = &toolStat{}
		s.tools[c.Name] = t
	}
	t.n++
	s.turnTools++
}

func (s *stats) toolResult(r wire.ToolResult) {
	if t := s.tools[s.toolName[r.ID]]; t != nil {
		t.ms += r.Elapsed
		if !r.OK {
			t.fails++
		}
	}
	delete(s.toolName, r.ID)
}

func (s *stats) start(prompt string) {
	s.turnStart, s.turnPrompt, s.turnTools = time.Now(), prompt, 0
	s.turns = append(s.turns, turnStat{prompt: prompt, inAt: s.in, outAt: s.out})
}

func (s *stats) done(reason string) {
	if s.turnStart.IsZero() || len(s.turns) == 0 {
		return
	}
	t := &s.turns[len(s.turns)-1]
	t.dur, t.tools = time.Since(s.turnStart), s.turnTools
	t.in, t.out = s.in-t.inAt, s.out-t.outAt
	t.ok = reason == "" || strings.HasPrefix(reason, "ok")
	s.turnStart = time.Time{}
}

// usageReport mirrors the server's "usage" query JSON payload.
type usageReport struct {
	Period        string             `json:"period"`
	Scope         string             `json:"scope"`
	Since         string             `json:"since"`
	PricesUpdated string             `json:"prices_updated"`
	PricesFile    string             `json:"prices_file"`
	Input         int                `json:"input"`
	Output        int                `json:"output"`
	CacheRead     int                `json:"cache_read"`
	CacheWrite    int                `json:"cache_write"`
	Calls         int                `json:"calls"`
	Failed        int                `json:"failed"`
	Unknown       int                `json:"unknown"`
	CostUSD       float64            `json:"cost_usd"`
	CostStatus    string             `json:"cost_status"`
	ByModel       usageBreakdownList `json:"by_model"`
	ByRole        usageBreakdownList `json:"by_role"`
}

type usageBreakdown struct {
	Name       string  `json:"name"`
	Model      string  `json:"model"`
	Role       string  `json:"role"`
	Input      int     `json:"input"`
	Output     int     `json:"output"`
	CacheRead  int     `json:"cache_read"`
	CacheWrite int     `json:"cache_write"`
	Calls      int     `json:"calls"`
	Failed     int     `json:"failed"`
	Unknown    int     `json:"unknown"`
	CostUSD    float64 `json:"cost_usd"`
	CostStatus string  `json:"cost_status"`
}

func (b usageBreakdown) key() string {
	switch {
	case b.Model != "":
		return b.Model
	case b.Role != "":
		return b.Role
	case b.Name != "":
		return b.Name
	default:
		return "(unknown)"
	}
}

// usageBreakdownList accepts either a JSON array of breakdown objects or a
// JSON object keyed by model/role name.
type usageBreakdownList []usageBreakdown

func (l *usageBreakdownList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*l = nil
		return nil
	}
	if trimmed[0] == '[' {
		var slice []usageBreakdown
		if err := json.Unmarshal(trimmed, &slice); err != nil {
			return err
		}
		*l = slice
		return nil
	}
	var m map[string]usageBreakdown
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return err
	}
	out := make([]usageBreakdown, 0, len(m))
	for k, v := range m {
		if v.Model == "" && v.Role == "" && v.Name == "" {
			v.Name = k
		}
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Calls != out[j].Calls {
			return out[i].Calls > out[j].Calls
		}
		if out[i].Input != out[j].Input {
			return out[i].Input > out[j].Input
		}
		return out[i].key() < out[j].key()
	})
	*l = out
	return nil
}

// openUsage shows the session's analytics in a tabbed panel and asks the
// server for aggregated usage (period/scope + cost) when supported.
func (m *Model) openUsage(arg string) {
	p := m.localUsagePicker()
	m.pick = p
	m.pickQuery = "usage"
	m.cfg.Send(wire.Query{Name: "usage", Arg: strings.TrimSpace(arg)})
}

func (m *Model) localUsagePicker() *picker {
	s := m.stats
	var total time.Duration
	for _, t := range s.turns {
		total += t.dur
	}
	header := func(w int) []string {
		avg := time.Duration(0)
		if n := len(s.turns); n > 0 {
			avg = total / time.Duration(n)
		}
		bold := lipgloss.NewStyle().Bold(true)
		return []string{
			bold.Render("Session ") + dim.Render(fmtDur(time.Since(m.since))) + dim.Render(fmt.Sprintf("  ·  %d turns · avg %s · working %s", len(s.turns), fmtDur(avg), fmtDur(total))),
			bold.Render("Tokens  ") + inOut(s.in, s.out, s.calls > 0) + dim.Render(fmt.Sprintf("  ·  %d model calls", s.calls)),
			bold.Render("Cache   ") + cacheLine(s.in, s.cacheRead, s.cacheWrite),
			bold.Render("Tools   ") + fmt.Sprintf("%d runs", m.toolRuns) + dim.Render(fmt.Sprintf("  ·  %d kinds · %d failed", len(s.tools), s.fails())),
		}
	}
	tools, turns := m.sessionToolsAndTurns()
	var models []pickItem
	modelNames := make([]string, 0, len(s.models))
	for k := range s.models {
		modelNames = append(modelNames, k)
	}
	sort.Strings(modelNames)
	for _, k := range modelNames {
		v := s.models[k]
		label := k
		if label == "" {
			label = "(model not reported)"
		}
		d := fmt.Sprintf("%d calls · %s", v.calls, inOut(v.in, v.out, v.calls > 0))
		if v.cacheRead > 0 || v.cacheWrite > 0 {
			d += fmt.Sprintf(" · %s cache read · %s cache write", short(v.cacheRead), short(v.cacheWrite))
		}
		models = append(models, pickItem{label: label, detail: d})
	}
	over := []pickItem{
		{label: "context now", detail: ctxText(m.usage), group: "Now"},
		{label: "model", detail: m.usage.Model, group: "Now"},
		{label: "folder", detail: m.cfg.Folder, group: "Now"},
	}
	if len(s.turns) == 0 {
		over = append(over, pickItem{label: "no turns yet", group: "Turns"})
	}
	p := &picker{title: "Usage", tabs: []string{"Overview", "Tools", "Turns", "Models"}, header: header}
	p.sets = [][]pickItem{over, orNothing(tools), orNothing(turns), orNothing(models)}
	p.setTab(0)
	return p
}

func (m *Model) sessionToolsAndTurns() (tools, turns []pickItem) {
	s := m.stats
	names := make([]string, 0, len(s.tools))
	for k := range s.tools {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool { return s.tools[names[i]].n > s.tools[names[j]].n })
	for _, k := range names {
		t := s.tools[k]
		d := fmt.Sprintf("%d× · %s total", t.n, fmtDur(time.Duration(t.ms)*time.Millisecond))
		if t.fails > 0 {
			d += fmt.Sprintf(" · %d failed", t.fails)
		}
		tools = append(tools, pickItem{label: k, detail: d})
	}
	for i := len(s.turns) - 1; i >= 0; i-- {
		t := s.turns[i]
		state := fmtDur(t.dur)
		if t.dur == 0 {
			state = "running"
		} else if !t.ok {
			state += " · stopped"
		}
		p, _, _ := strings.Cut(t.prompt, "\n")
		turns = append(turns, pickItem{label: fmt.Sprintf("#%d  %s", i+1, p), detail: fmt.Sprintf("%s · %d tools · %s", state, t.tools, inOut(t.in, t.out, t.dur != 0))})
	}
	return tools, turns
}

// fillUsage populates the Usage picker from the server's "usage" query JSON.
func (p *picker) fillUsage(m *Model, out string) error {
	var r usageReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return fmt.Errorf("usage: %w", err)
	}
	period := r.Period
	if period == "" {
		period = "all"
	}
	scope := r.Scope
	if scope == "" {
		scope = "folder"
	}
	pricesFile := r.PricesFile
	if pricesFile == "" {
		pricesFile = "~/.karya/prices.json"
	}
	pricesNote := pricesFile
	if r.PricesUpdated != "" {
		pricesNote += " (updated " + r.PricesUpdated + ")"
	}

	p.title = fmt.Sprintf("Usage · %s · %s", period, scope)
	tokens := inOut(r.Input, r.Output, r.Unknown > 0 && r.CacheRead+r.CacheWrite == 0)
	p.header = func(w int) []string {
		bold := lipgloss.NewStyle().Bold(true)
		periodLine := bold.Render("Period  ") + period + " · " + scope
		if r.Since != "" {
			periodLine += dim.Render("  ·  since " + r.Since)
		}
		return []string{
			periodLine,
			bold.Render("Tokens  ") + tokens + dim.Render("  ·  "+callsText(r.Calls, r.Failed, r.Unknown)),
			bold.Render("Cache   ") + cacheLine(r.Input, r.CacheRead, r.CacheWrite),
			bold.Render("Cost    ") + formatUsageCost(r.CostUSD, r.CostStatus) + dim.Render("  ·  "+pricesNote),
		}
	}

	over := []pickItem{
		{label: "period / scope", detail: period + " · " + scope, group: "Summary"},
		{label: "tokens", detail: fmt.Sprintf("%s · %s cache read · %s cache write", tokens, short(r.CacheRead), short(r.CacheWrite)), group: "Summary"},
		{label: "calls", detail: callsText(r.Calls, r.Failed, r.Unknown), group: "Summary"},
		{label: "estimated cost", detail: formatUsageCost(r.CostUSD, r.CostStatus), group: "Summary"},
		{label: "prices", detail: pricesNote, group: "Summary"},
		{label: "context now", detail: ctxText(m.usage), group: "Now"},
		{label: "model", detail: m.usage.Model, group: "Now"},
		{label: "folder", detail: m.cfg.Folder, group: "Now"},
	}

	var models []pickItem
	for _, bm := range r.ByModel {
		models = append(models, pickItem{label: bm.key(), detail: formatBreakdownDetail(bm)})
	}
	var roles []pickItem
	for _, br := range r.ByRole {
		roles = append(roles, pickItem{label: br.key(), detail: formatBreakdownDetail(br)})
	}
	tools, turns := m.sessionToolsAndTurns()

	p.tabs = []string{"Overview", "Models", "Roles", "Tools", "Turns"}
	p.sets = [][]pickItem{over, orNothing(models), orNothing(roles), orNothing(tools), orNothing(turns)}
	p.setTab(0)
	return nil
}

func formatBreakdownDetail(b usageBreakdown) string {
	d := callsText(b.Calls, b.Failed, b.Unknown) + " · " + inOut(b.Input, b.Output, b.Unknown > 0 && b.CacheRead+b.CacheWrite == 0)
	if b.CacheRead > 0 || b.CacheWrite > 0 {
		d += fmt.Sprintf(" · %s read · %s write", short(b.CacheRead), short(b.CacheWrite))
	}
	if b.CostStatus != "" || b.CostUSD > 0 {
		d += " · " + formatUsageCost(b.CostUSD, b.CostStatus)
	}
	return d
}

// inOut is a token count. unreported says that two zeros mean nothing was
// reported (an ACP agent, a failed call), not that nothing was used.
func inOut(in, out int, unreported bool) string {
	if unreported && in == 0 && out == 0 {
		return "tokens unknown"
	}
	return fmt.Sprintf("%s in · %s out", short(in), short(out))
}

func callsText(calls, failed, unknown int) string {
	s := fmt.Sprintf("%d calls", calls)
	if failed > 0 {
		s += fmt.Sprintf(" · %d failed", failed)
	}
	if unknown > 0 {
		s += fmt.Sprintf(" · %d with unknown tokens (not counted)", unknown)
	}
	return s
}

func formatUsageCost(costUSD float64, status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "estimated":
		return fmt.Sprintf("$%.4f (est.)", costUSD)
	case "na", "n/a":
		return "n/a"
	case "unknown", "":
		return "unknown"
	default:
		return status
	}
}

func cacheLine(in, cacheRead, cacheWrite int) string {
	base := fmt.Sprintf("%s read · %s write", short(cacheRead), short(cacheWrite))
	if denom := in + cacheRead + cacheWrite; denom > 0 {
		pct := cacheRead * 100 / denom
		return base + dim.Render(fmt.Sprintf("  ·  %d%% hit", pct))
	}
	return base + dim.Render("  ·  0% hit")
}

func isUnknownQueryErr(out string) bool {
	s := strings.ToLower(strings.TrimSpace(out))
	return s == "" || strings.Contains(s, "unknown query")
}

func orNothing(l []pickItem) []pickItem {
	if len(l) == 0 {
		return []pickItem{{label: "nothing yet in this session"}}
	}
	return l
}

func (s *stats) fails() int {
	n := 0
	for _, t := range s.tools {
		n += t.fails
	}
	return n
}

func ctxText(u wire.Usage) string {
	switch {
	case u.Context == 0:
		return "not reported by this model"
	case u.Window == 0:
		return short(u.Context) + " tokens"
	default:
		return fmt.Sprintf("%s / %s tokens (%d%%)", short(u.Context), short(u.Window), u.Context*100/u.Window)
	}
}

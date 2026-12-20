package ui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

// subAgent is one delegated task: its row in the main transcript stays one
// block that updates in place; its own tool calls and final report live
// here and open in a full view (click the row, or ctrl+a).
type subAgent struct {
	id, kind, desc, prompt string
	started                time.Time
	ended                  time.Duration
	tools                  []*toolRow
	byID                   map[string]*toolRow
	result                 *wire.ToolResult
	log                    []subItem // tool rows and reply text, in order
	lastIn, outTok         int       // last call's context; output summed
	lastAct, endAt         time.Time
}

// subItem is one entry of a sub-agent's own transcript.
type subItem struct {
	row  *toolRow
	text string
}

// tokens is the strip's count: the last call's context plus all output,
// as Claude Code counts it.
func (s *subAgent) tokens() int { return s.lastIn + s.outTok }

// tokenText is "↓2.1k tokens" while active (output in the last 2 s), else ↑.
func (s *subAgent) tokenText() string {
	if s.tokens() == 0 {
		return ""
	}
	arrow := "↑"
	if s.running() && time.Since(s.lastAct) < 2*time.Second {
		arrow = "↓"
	}
	return arrow + short(s.tokens()) + " tokens"
}

// status is the strip suffix: elapsed · tokens · tools, joined with " · ".
func (s *subAgent) status() string {
	parts := []string{fmtDur(s.elapsed())}
	if t := s.tokenText(); t != "" {
		parts = append(parts, t)
	}
	n := len(s.tools)
	parts = append(parts, fmt.Sprintf("%d tool%s", n, map[bool]string{true: "", false: "s"}[n == 1]))
	return strings.Join(parts, " · ")
}

// stateColor: purple running, green done, red failed.
func (s *subAgent) stateStyle() lipgloss.Style {
	switch {
	case s.running():
		return subStyle
	case s.result.OK:
		return okStyle.Bold(true)
	default:
		return errStyle.Bold(true)
	}
}

// isTask says whether a tool call starts a sub-agent: Karya's task tool,
// and the Task/Agent tools ACP agents such as Claude Code run.
func isTask(name string) bool {
	switch strings.ToLower(name) {
	case "task", "agent", "subagent", "dispatch_agent":
		return true
	}
	return false
}

func newSubAgent(c wire.ToolCall) *subAgent {
	s := &subAgent{id: c.ID, started: time.Now(), byID: map[string]*toolRow{}, kind: "general"}
	str := func(k ...string) string {
		for _, key := range k {
			if v, ok := c.Args[key].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	if k := str("agent", "subagent_type"); k != "" {
		s.kind = k
	}
	s.prompt = str("prompt", "task", "instructions")
	s.desc = str("description", "title")
	if s.desc == "" {
		s.desc, _, _ = strings.Cut(s.prompt, "\n")
	}
	if s.desc == "" {
		s.desc = c.Summary
	}
	return s
}

func (s *subAgent) running() bool { return s.result == nil }

// report is the result text without the server's <usage> block (the strip
// already shows those numbers).
func (s *subAgent) report() string {
	out, _, _ := strings.Cut(s.result.Output, "\n\n<usage>")
	return out
}

func (s *subAgent) elapsed() time.Duration {
	if s.running() {
		return time.Since(s.started)
	}
	return s.ended
}

// fmtDur is Claude Code's compact elapsed: 25s, 3m 4s, 1h 2m 3s.
func fmtDur(d time.Duration) string {
	s := int(d.Seconds())
	switch {
	case s < 60:
		return fmt.Sprintf("%ds", s)
	case s < 3600:
		return fmt.Sprintf("%dm %ds", s/60, s%60)
	default:
		return fmt.Sprintf("%dh %dm %ds", s/3600, s/60%60, s%60)
	}
}

var subStyle = lipgloss.NewStyle().Bold(true) // coloured by the theme

// row is the sub-agent's two lines in the main transcript.
func (s *subAgent) row(width int) []string {
	mark := subStyle.Render("◆")
	state := dim.Render("running " + fmtDur(s.elapsed()))
	if !s.running() {
		if s.result.OK {
			mark, state = okStyle.Render("◆"), dim.Render("done "+fmtDur(s.elapsed()))
		} else {
			mark, state = errStyle.Render("◆"), errStyle.Render("failed")
		}
	}
	head := mark + " " + subStyle.Render(s.kind) + "  " + s.desc
	head = ansi.Truncate(head, width-ansi.StringWidth(state)-2, "…")
	head += strings.Repeat(" ", max(1, width-ansi.StringWidth(head)-ansi.StringWidth(state))) + state

	peek := fmt.Sprintf("%d tools", len(s.tools))
	if len(s.tools) == 1 {
		peek = "1 tool"
	}
	if n := len(s.tools); n > 0 && s.running() {
		last := s.tools[n-1]
		peek += " · " + last.call.Name + " " + last.call.Summary
	}
	if !s.running() {
		first, _, _ := strings.Cut(strings.TrimSpace(s.report()), "\n")
		if first != "" {
			peek += " · " + first
		}
	}
	sub := dim.Render("  ⎿ ") + ansi.Truncate(dim.Render(peek), width-24, "…")
	sub += strings.Repeat(" ", max(1, width-ansi.StringWidth(sub)-17)) + dim.Render("click or ctrl+a")
	return []string{head, sub}
}

// detail builds the sub-agent's own transcript: the prompt, every tool it
// ran, and its report.
func (s *subAgent) detail(width int) *transcript {
	t := newTranscript(width)
	t.push(block{kind: "note", src: fmt.Sprintf("sub-agent %s · %s · %s", s.kind, fmtDur(s.elapsed()), map[bool]string{true: "running", false: "finished"}[s.running()])})
	if s.prompt != "" {
		t.push(block{kind: "user", src: s.prompt})
	}
	for _, it := range s.log {
		if it.row != nil {
			rc := *it.row
			t.push(block{kind: "tool", tool: &rc})
		} else {
			t.push(block{kind: "md", src: it.text})
		}
	}
	switch {
	case s.running():
		t.push(block{kind: "note", src: "working…"})
	case s.result.OK:
		if n := len(s.log); n == 0 || s.log[n-1].text != strings.TrimSpace(s.report()) { // the report, unless the last step already said it
			t.push(block{kind: "md", src: s.report()})
		}
	default:
		t.push(block{kind: "err", src: s.result.Output})
	}
	return t
}

package ui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/muthuishere/karya/term/internal/wire"
)

// block is one finished unit of transcript. Its rendered lines are cached and
// only recomputed on width change (or, for tool rows, when the result lands).
type block struct {
	kind  string // "md", "user", "tool", "note"
	src   string
	tool  *toolRow
	sub   *subAgent
	lines []string
	gap   bool // a blank line above (kind change)
}

// transcript holds finished blocks plus one streaming text tail.
//
// Redraw rule: a text delta only touches `pend`. Completed paragraphs (split
// at a blank line outside a code fence) are glamour-rendered ONCE and frozen
// into a block. The incomplete tail is shown as plain wrapped text, so no
// markdown parse happens per token. View walks from the bottom and touches
// only the visible lines.
type transcript struct {
	width  int
	md     *glamour.TermRenderer
	blocks []block
	tools  map[string]int // tool id -> block index
	total  int            // total cached lines across blocks

	pend      strings.Builder
	tailLines []string
	tailDirty bool

	offset   int  // lines scrolled up from bottom; 0 = follow tail
	expanded bool // true = show all collapsed tool/thinking groups expanded

	subIdx    map[string]int // task call id -> its sub-agent block
	viewBlock []int          // per row of the last view: block index, -1 = none
}

func (t *transcript) toggleExpand() {
	t.expanded = !t.expanded
	t.offset = 0
}

func newTranscript(width int) *transcript {
	t := &transcript{tools: map[string]int{}}
	t.setWidth(width)
	return t
}

func (t *transcript) setWidth(w int) {
	if w < 20 {
		w = 20
	}
	if w == t.width {
		return
	}
	t.width = w
	t.md, _ = glamour.NewTermRenderer(glamour.WithStandardStyle("dark"), glamour.WithWordWrap(w-2))
	t.total = 0
	for i := range t.blocks {
		t.blocks[i].lines = t.render(&t.blocks[i])
		t.total += len(t.blocks[i].lines)
	}
	t.tailDirty = true
}

var (
	userStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("12")).Bold(true)
	noteStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("8")).Italic(true)
)

func (t *transcript) render(b *block) []string {
	l := t.draw(b)
	if b.gap {
		return append([]string{""}, l...)
	}
	return l
}

func (t *transcript) draw(b *block) []string {
	switch b.kind {
	case "md":
		return t.renderMD(b.src)
	case "user":
		return userLines(b.src, t.width)
	case "tool":
		return b.tool.render(t.width)
	case "sub":
		return b.sub.row(t.width)
	case "think":
		return thinkLines(b.src, t.width)
	case "out": // command output: plain, wrapped per line
		var out []string
		for _, l := range strings.Split(b.src, "\n") {
			out = append(out, strings.Split(ansi.Wrap("  "+l, t.width, " "), "\n")...)
		}
		return out
	case "err":
		return strings.Split(errStyle.Render(ansi.Wrap("  "+b.src, t.width, " ")), "\n")
	default:
		return strings.Split(noteStyle.Render(ansi.Wrap(b.src, t.width, " ")), "\n")
	}
}

func splitTrim(s string) []string {
	s = strings.Trim(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// userLines draws a sent message: an accent bar and a shaded band, with
// air above and below so turns read as separate.
func userLines(src string, width int) []string {
	bar := lipgloss.NewStyle().Foreground(accent).Background(userBg).Render("┃ ")
	band := lipgloss.NewStyle().Background(userBg).Foreground(lipgloss.Color("255"))
	w := max(10, width-2)
	out := []string{""}
	for _, l := range strings.Split(ansi.Wrap(src, w-2, " "), "\n") {
		out = append(out, bar+band.Render(l+strings.Repeat(" ", max(0, w-2-ansi.StringWidth(l)))))
	}
	return append(out, "")
}

// gap is the blank line between blocks of different kinds (a tool row after
// text, text after tools); user blocks carry their own.
func gap(prev, next string) bool {
	if prev == "" || prev == "user" || next == "user" {
		return false
	}
	if prev == "note" || next == "note" { // notes (answers, compaction) stand apart
		return prev != next
	}
	return (prev == "tool") != (next == "tool")
}

func (t *transcript) push(b block) {
	if n := len(t.blocks); n > 0 {
		b.gap = gap(t.blocks[n-1].kind, b.kind)
	}
	b.lines = t.render(&b)
	t.blocks = append(t.blocks, b)
	t.total += len(b.lines)
	if t.offset > 0 { // keep the viewed region stable while scrolled up
		t.offset += len(b.lines)
	}
}

// appendText adds a streaming delta.
func (t *transcript) appendText(d string) {
	t.pend.WriteString(d)
	t.tailDirty = true
	if !strings.Contains(d, "\n") {
		return
	}
	s := t.pend.String()
	cut := lastParagraphCut(s)
	if cut <= 0 {
		return
	}
	t.push(block{kind: "md", src: s[:cut]})
	rest := s[cut:]
	t.pend.Reset()
	t.pend.WriteString(rest)
}

// lastParagraphCut returns the index just after the last blank line that is
// outside a fenced code block, or -1. Only complete lines are considered.
func lastParagraphCut(s string) int {
	cut, inFence, start := -1, false, 0
	for start < len(s) {
		n := strings.IndexByte(s[start:], '\n')
		if n < 0 {
			break
		}
		line := s[start : start+n]
		if strings.HasPrefix(strings.TrimLeft(line, " "), "```") {
			inFence = !inFence
		} else if line == "" && !inFence && start > 0 {
			cut = start + n + 1
		}
		start += n + 1
	}
	return cut
}

// flush freezes the streaming tail into a markdown block.
func (t *transcript) flush() {
	if strings.TrimSpace(t.pend.String()) != "" {
		t.push(block{kind: "md", src: t.pend.String()})
	}
	t.pend.Reset()
	t.tailLines = nil
	t.tailDirty = false
}

func (t *transcript) addUser(s string) { t.flush(); t.push(block{kind: "user", src: s}) }
func (t *transcript) addNote(s string) { t.flush(); t.push(block{kind: "note", src: s}) }
func (t *transcript) addOut(s string)  { t.flush(); t.push(block{kind: "out", src: s}) }
func (t *transcript) addErr(s string)  { t.flush(); t.push(block{kind: "err", src: s}) }

// reset empties the screen (for /clear); the width and renderer stay.
func (t *transcript) reset() {
	w := t.width
	*t = transcript{tools: map[string]int{}, subIdx: map[string]int{}, width: w, md: t.md, tailDirty: true}
}

// appendThought streams reasoning into one dim "thinking" block that grows
// in place until text or a tool call follows.
func (t *transcript) appendThought(d string) {
	if n := len(t.blocks); n > 0 && t.blocks[n-1].kind == "think" && t.pend.Len() == 0 {
		t.blocks[n-1].src += d
		t.redraw(n - 1)
		return
	}
	t.flush()
	t.push(block{kind: "think", src: d})
}

const maxThinkLines = 6

// thinkLines shows the last few lines of the reasoning, dim and italic.
func thinkLines(src string, width int) []string {
	st := lipgloss.NewStyle().Foreground(lipgloss.Color("244")).Italic(true)
	ls := strings.Split(ansi.Wrap(strings.TrimSpace(src), width-4, " "), "\n")
	head := st.Render("✻ thinking")
	if len(ls) > maxThinkLines {
		head += dim.Render(fmt.Sprintf("  (%d lines, last %d shown)", len(ls), maxThinkLines))
		ls = ls[len(ls)-maxThinkLines:]
	}
	out := []string{head}
	for _, l := range ls {
		out = append(out, dim.Render("  │ ")+st.Render(l))
	}
	return out
}

// childText / childUsage add a sub-agent's reply step and tokens.
func (t *transcript) childText(v wire.ChildText) {
	if i, ok := t.subIdx[v.Parent]; ok {
		sa := t.blocks[i].sub
		sa.log = append(sa.log, subItem{text: v.Text})
		sa.lastAct = time.Now()
		t.redraw(i)
	}
}

func (t *transcript) childUsage(v wire.ChildUsage) {
	if i, ok := t.subIdx[v.Parent]; ok {
		sa := t.blocks[i].sub
		sa.lastIn = v.Input
		sa.outTok += v.Output
		sa.lastAct = time.Now()
		t.redraw(i)
	}
}

// anyRunning says whether a sub-agent is still working (its clock ticks
// even after the main turn ended).
func (t *transcript) anyRunning() bool {
	for _, i := range t.subIdx {
		if t.blocks[i].sub.running() {
			return true
		}
	}
	return false
}

// restyle re-renders every block (a theme change).
func (t *transcript) restyle() {
	t.total = 0
	for i := range t.blocks {
		t.blocks[i].lines = t.render(&t.blocks[i])
		t.total += len(t.blocks[i].lines)
	}
	t.tailDirty = true
}

// redraw re-renders block i in place.
func (t *transcript) redraw(i int) {
	b := &t.blocks[i]
	old := len(b.lines)
	b.lines = t.render(b)
	t.total += len(b.lines) - old
}

// subs are the sub-agents in this transcript, in order.
func (t *transcript) subs() []*subAgent {
	var out []*subAgent
	for _, b := range t.blocks {
		if b.sub != nil {
			out = append(out, b.sub)
		}
	}
	return out
}

// tickSubs redraws running sub-agent rows (their elapsed time).
func (t *transcript) tickSubs() {
	for _, i := range t.subIdx {
		if t.blocks[i].sub.running() {
			t.redraw(i)
		}
	}
}

func (t *transcript) toolCall(c wire.ToolCall) {
	if i, ok := t.subIdx[c.Parent]; ok && c.Parent != "" { // a sub-agent's own call
		sa := t.blocks[i].sub
		r := &toolRow{call: c}
		sa.tools = append(sa.tools, r)
		sa.byID[c.ID] = r
		sa.log = append(sa.log, subItem{row: r})
		sa.lastAct = time.Now()
		t.redraw(i)
		return
	}
	t.flush()
	if isTask(c.Name) {
		t.push(block{kind: "sub", sub: newSubAgent(c)})
		if t.subIdx == nil {
			t.subIdx = map[string]int{}
		}
		t.subIdx[c.ID] = len(t.blocks) - 1
		return
	}
	t.push(block{kind: "tool", tool: &toolRow{call: c}})
	t.tools[c.ID] = len(t.blocks) - 1
}

// updateCall refreshes a call already on screen (an ACP agent sends its
// arguments after the call) and reports whether there was one.
func (t *transcript) updateCall(c wire.ToolCall) bool {
	if i, ok := t.subIdx[c.Parent]; ok && c.Parent != "" {
		if row := t.blocks[i].sub.byID[c.ID]; row != nil && row.result == nil {
			row.call = c
			t.redraw(i)
			return true
		}
		return false
	}
	i, ok := t.tools[c.ID]
	if !ok || t.blocks[i].tool == nil || t.blocks[i].tool.result != nil { // finished: an id reused by a new call
		return false
	}
	t.blocks[i].tool.call = c
	t.redraw(i)
	return true
}

func (t *transcript) toolResult(r wire.ToolResult) {
	if i, ok := t.subIdx[r.Parent]; ok && r.Parent != "" {
		if row := t.blocks[i].sub.byID[r.ID]; row != nil {
			rr := r
			row.result = &rr
			t.redraw(i)
		}
		return
	}
	if i, ok := t.subIdx[r.ID]; ok {
		sa := t.blocks[i].sub
		if sa.result == nil {
			sa.ended = time.Since(sa.started)
			sa.endAt = time.Now()
		}
		rr := r
		sa.result = &rr
		t.redraw(i)
		return
	}
	i, ok := t.tools[r.ID]
	if !ok {
		return
	}
	b := &t.blocks[i]
	b.tool.result = &r
	if n, sum := titleParts(r.Name); sum != "" && (b.tool.call.Summary == "" || b.tool.call.Summary == "{}") {
		b.tool.call.Name, b.tool.call.Summary = n, sum // the agent's fuller title, now known
	}
	if b.tool.call.Patch == "" {
		b.tool.call.Patch = r.Patch
	}
	old := len(b.lines)
	b.lines = t.render(b)
	t.total += len(b.lines) - old
	delete(t.tools, r.ID)
}

func (t *transcript) tail() []string {
	if t.tailDirty {
		s := t.pend.String()
		if s == "" {
			t.tailLines = nil
		} else {
			t.tailLines = strings.Split(ansi.Wrap(s, t.width-2, " "), "\n")
			for i := range t.tailLines {
				t.tailLines[i] = "  " + t.tailLines[i]
			}
			if n := len(t.blocks); n > 0 && gap(t.blocks[n-1].kind, "md") {
				t.tailLines = append([]string{""}, t.tailLines...)
			}
		}
		t.tailDirty = false
	}
	return t.tailLines
}

func (t *transcript) lineCount() int { return t.total + len(t.tail()) }

func (t *transcript) scroll(n, h int) {
	t.offset += n
	max := t.lineCount() - h
	if t.offset > max {
		t.offset = max
	}
	if t.offset < 0 {
		t.offset = 0
	}
}

// view returns exactly h lines (padded at the top), walking backward from the
// end. Cost is O(h + offset), independent of transcript length.
func (t *transcript) view(h int) []string {
	out := make([]string, h)
	t.viewBlock = make([]int, h)
	for i := range t.viewBlock {
		t.viewBlock[i] = -1
	}
	cur := -1
	skip := t.offset
	row := h - 1
	emit := func(l string) bool {
		if skip > 0 {
			skip--
			return true
		}
		if row < 0 {
			return false
		}
		out[row] = l
		t.viewBlock[row] = cur
		row--
		return row >= 0
	}
	tl := t.tail()
	for i := len(tl) - 1; i >= 0; i-- {
		if !emit(tl[i]) {
			return out
		}
	}
	for bi := len(t.blocks) - 1; bi >= 0; bi-- {
		cur = bi
		b := &t.blocks[bi]
		if !t.expanded && isCollapsibleTool(b) {
			lo := bi
			for lo > 0 && isCollapsibleTool(&t.blocks[lo-1]) {
				lo--
			}
			if bi-lo+1 >= 2 {
				ls := collapsedToolsLine(t.blocks[lo:bi+1], t.width)
				for i := len(ls) - 1; i >= 0; i-- {
					if !emit(ls[i]) {
						return out
					}
				}
				bi = lo
				continue
			}
		}
		if !t.expanded && b.kind == "think" && (bi < len(t.blocks)-1 || t.pend.Len() > 0) && strings.Contains(strings.TrimSpace(b.src), "\n") {
			ls := collapsedThinkLine(b.src)
			for i := len(ls) - 1; i >= 0; i-- {
				if !emit(ls[i]) {
					return out
				}
			}
			continue
		}
		ls := b.lines
		for i := len(ls) - 1; i >= 0; i-- {
			if !emit(ls[i]) {
				return out
			}
		}
	}
	return out
}

// isCollapsibleTool reports whether b is a finished, non-error tool call that
// can be folded into a compact summary row with adjacent finished tool calls.
func isCollapsibleTool(b *block) bool {
	return b.kind == "tool" && b.tool != nil && b.tool.result != nil && b.tool.result.OK
}

func collapsedToolsLine(run []block, width int) []string {
	counts := map[string]int{}
	var order []string
	for _, b := range run {
		name := b.tool.call.Name
		if counts[name] == 0 {
			order = append(order, name)
		}
		counts[name]++
	}
	var parts []string
	for _, name := range order {
		if counts[name] > 1 {
			parts = append(parts, fmt.Sprintf("%s ×%d", name, counts[name]))
		} else {
			parts = append(parts, name)
		}
	}
	line := fmt.Sprintf("  ▸ %d tools (%s)  (ctrl+o to expand)", len(run), strings.Join(parts, ", "))
	if width > 10 && ansi.StringWidth(line) > width {
		line = ansi.Truncate(line, width-1, "…")
	}
	out := []string{dim.Render(line)}
	if run[0].gap {
		out = append([]string{""}, out...)
	}
	return out
}

func collapsedThinkLine(src string) []string {
	n := len(strings.Split(strings.TrimSpace(src), "\n"))
	st := lipgloss.NewStyle().Foreground(lipgloss.Color("244")).Italic(true)
	return []string{st.Render("✻ thought") + dim.Render(fmt.Sprintf("  (%d lines · ctrl+o to expand)", n))}
}

// renderMD renders markdown, drawing each ![alt](target) image where it
// sits. Bare image paths in the prose are drawn after the paragraph.
func (t *transcript) renderMD(src string) []string {
	md := func(s string) []string {
		if strings.TrimSpace(s) == "" {
			return nil
		}
		out, err := t.md.Render(s)
		if err != nil {
			out = s
		}
		return splitTrim(out)
	}
	var lines []string
	shown := map[string]bool{}
	last := 0
	for _, m := range mdImageRe.FindAllStringSubmatchIndex(src, -1) {
		alt, target := src[m[2]:m[3]], mdTarget(src[m[4]:m[5]])
		var il []string
		if target != "" {
			il = imageLines(target, t.width)
		}
		if il == nil { // not (yet) drawable: keep it as text
			continue
		}
		lines = append(lines, md(src[last:m[0]])...)
		lines = append(lines, il...)
		if alt != "" {
			lines = append(lines, dim.Render("    "+alt))
		}
		shown[target] = true
		last = m[1]
	}
	lines = append(lines, md(src[last:])...)
	for _, p := range imagePaths(src) {
		if !shown[p] {
			if il := imageLines(p, t.width); il != nil {
				lines = append(lines, il...)
			}
		}
	}
	return lines
}

// rerenderImages redraws blocks that reference images, after a remote one lands.
func (t *transcript) rerenderImages() {
	for i := range t.blocks {
		b := &t.blocks[i]
		if b.kind != "md" || !mdImageRe.MatchString(b.src) {
			continue
		}
		old := len(b.lines)
		b.lines = t.render(b)
		t.total += len(b.lines) - old
	}
}

// titleParts splits "Write /path/x.py" into name and summary ("" if one word).
func titleParts(title string) (string, string) {
	name, rest, ok := strings.Cut(title, " ")
	if !ok {
		return title, ""
	}
	return strings.TrimSuffix(name, ":"), strings.TrimSpace(rest)
}

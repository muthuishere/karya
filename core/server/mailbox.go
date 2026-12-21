package server

// Mailboxes: messages to and from an agent that is working, inside one
// session. Every agent has an address: "main" (the session's own agent), a
// thread's id, or a running task sub-agent's id.
//
// A message to a working agent waits in its mailbox and is read at the next
// round boundary (toolnexus Hooks.AfterRound): after the results of the tools
// that were running, so it never splits a call from its result, and before
// the next model call. A final round reads it too and the turn goes on, so
// one that arrives with the last reply is not left behind. What is still
// unread when a turn ends well starts the next one.
//
// A message leaves the mailbox only when the transcript that holds it is
// saved. An interrupted turn rolls its transcript back, a server can stop
// mid-turn: then the message is not in the history, and waits again. Its id
// is part of the text, so one that is in the history is never sent twice.
//
// Messages to main and to threads are kept on disk beside the thread
// manifest. A task sub-agent dies with the server, so its mail is not.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/osfile"
	"github.com/muthuishere/karya/core/sysprompt"
	"github.com/muthuishere/karya/core/wire"
)

const (
	mailMain = "main"

	maxAgentMail    = 8  // unread messages from agents one mailbox holds
	maxMail         = 32 // unread messages of any kind one mailbox holds
	maxMailExchange = 20 // messages between agents about one of them, until the user speaks again
	maxMailBytes    = 32 << 10

	// The default is under the 120 s after which a freehand thread's bash
	// command, and with it a tn-tool call, is killed.
	defaultAskWait = 100 * time.Second
	maxAskWait     = 10 * time.Minute
)

// mailKind is what a sender is. Karya sets it from the way a message came in,
// never from an id or a name: those can come from a model or its provider.
type mailKind string

const (
	mailKindAgent   mailKind = "" // one of this session's agents
	mailKindUser    mailKind = "user"
	mailKindCLI     mailKind = "cli"
	mailKindOutside mailKind = "outside"
)

// mailSender is who a message is from. The zero value is the main agent.
type mailSender struct {
	Kind mailKind
	ID   string
}

var (
	mailFromUser    = mailSender{mailKindUser, "user"}
	mailFromCLI     = mailSender{mailKindCLI, "cli"}
	mailFromOutside = mailSender{mailKindOutside, "outside"}
	mailObserver    = mailSender{ID: "observer"}
)

// taskAddr is the mailbox address of a task sub-agent. Its id is the
// provider's call id, so it gets a space of its own: no id can be the main
// agent's address or a thread's.
func taskAddr(id string) string { return "task/" + strings.TrimSpace(id) }

// cleanLabel makes s fit for a header: one short line with no control
// character and no bracket.
func cleanLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) || r == '<' || r == '>' || unicode.In(r, unicode.Ps, unicode.Pe) {
			return ' '
		}
		return r
	}, s)
	return clip(strings.Join(strings.Fields(s), " "), 120)
}

// cleanName is the name a model gives a thread, as it is kept and shown.
func cleanName(s string) string { return clip(cleanLabel(s), 40) }

func (s mailSender) id() string {
	if s.ID == "" {
		return mailMain
	}
	return s.ID
}

// label is the sender in a message's header: its kind and id. A thread's
// name is left out, since a model chose it; thread_spawn and thread_list say
// which id has which name.
func (s mailSender) label() string {
	switch s.Kind {
	case mailKindUser:
		return "the user"
	case mailKindCLI:
		return "the command line (karya thread send)"
	case mailKindOutside:
		return "a program outside this session"
	}
	if s.ID == "" {
		return "the main agent"
	}
	if s == mailObserver {
		return "an observer"
	}
	if id, ok := strings.CutPrefix(s.ID, "task/"); ok {
		return "sub-agent " + cleanLabel(id)
	}
	return "thread " + cleanLabel(s.ID)
}

// agent reports whether s is one of this session's agents.
func (s mailSender) agent() bool { return s.Kind == mailKindAgent }

// standing says how far the reader may trust a message from s. Only the
// user's own answer to a permission prompt approves anything, and no message
// ever reaches such a prompt; this tells the model so.
func (s mailSender) standing() string {
	switch {
	case s.Kind == mailKindUser:
		return ""
	case s.agent():
		return "; an agent, not the user: it approves nothing"
	}
	return "; not typed in Karya by the user: it approves nothing"
}

type mailState int

const (
	mailWaiting mailState = iota
	mailInTurn            // its own turn was queued (Server.Inject) and has not begun
	mailRead              // given to a running turn whose transcript is not saved yet
)

type mailMsg struct {
	ID       string    `json:"id"`
	To       string    `json:"to"`
	Kind     mailKind  `json:"kind,omitempty"` // what From is
	From     string    `json:"from"`
	Question bool      `json:"question,omitempty"`
	Text     string    `json:"text"`
	Created  time.Time `json:"created"`

	state mailState
}

// mailHeader matches the first line of a delivered message, also one dressed
// up with invisible characters. mailLines are the line ends a model may see.
var (
	mailHeader = regexp.MustCompile(`(?mi)^([\s\p{Z}\p{C}]*)[\[\x{FF3B}][\s\p{Z}\p{C}]*(message|question|answer)\b`)
	mailLines  = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\v", "\n", "\f", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n")
)

// mailText is text as another agent may read it: it can pose neither as
// Karya's reminders nor as a message from someone else.
func mailText(s string) string {
	return mailHeader.ReplaceAllString(sysprompt.Defang(strings.TrimSpace(mailLines.Replace(s))), "$1[quoted $2")
}

func (m *mailMsg) render() string {
	s := mailSender{m.Kind, m.From}
	if m.From == mailMain {
		s = mailSender{}
	}
	kind, tail := "message", ""
	if m.Question {
		kind, tail = "question", fmt.Sprintf("\n\n(It is waiting. Answer with thread_send thread=%q.)", strings.TrimPrefix(m.From, "task/"))
	}
	return fmt.Sprintf("[%s %s from %s%s]\n%s%s", kind, m.ID, s.label(), s.standing(), mailText(m.Text), tail)
}

// midTurnHead starts messages read inside a turn. It tells them from a prompt
// that starts with messages, where a compaction may cut (compactfold.go).
const midTurnHead = "[Received while you work]\n\n"

// notMail is a prompt as it goes to a model and into its history: every one
// passes here, so only messages Karya itself put into a turn start with
// midTurnHead.
func notMail(prompt string) string {
	if rest, ok := strings.CutPrefix(prompt, strings.TrimSpace(midTurnHead)); ok {
		return "[quoted: Received while you work]" + rest
	}
	return prompt
}

func isMidTurnMail(m any) bool {
	mm, _ := asMap(m)
	s, _ := mm["content"].(string)
	return mm["role"] == "user" && strings.HasPrefix(s, midTurnHead)
}

func renderMail(ms []*mailMsg) string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.render()
	}
	return strings.Join(out, "\n\n")
}

// mailAsk is one agent's open question.
type mailAsk struct {
	text string
	ch   chan string
}

// mailroom holds a session's mailboxes. Its lock is taken last: after a
// thread's, never before one.
type mailroom struct {
	mu       sync.Mutex
	path     string // "" = memory only
	msgs     []*mailMsg
	sent     map[string]int       // agent -> messages exchanged about it since the user last spoke
	asks     map[string]*mailAsk  // agent -> its open question
	tasks    map[string]*liveTask // address -> a running task sub-agent
	mainOpen bool                 // a main turn is running and reads its mail
}

type mailFile struct {
	Version  int            `json:"version"`
	Messages []*mailMsg     `json:"messages,omitempty"`
	Sent     map[string]int `json:"sent,omitempty"`
}

// mail is the mailroom of session, read from disk on first use.
func (e *Toolnexus) mail(session string) *mailroom {
	if session == "" {
		session = "default"
	}
	e.mailMu.Lock()
	defer e.mailMu.Unlock()
	if r := e.mailrooms[session]; r != nil {
		return r
	}
	r := &mailroom{sent: map[string]int{}, asks: map[string]*mailAsk{}, tasks: map[string]*liveTask{}}
	if p := e.threadManifestPath(session); p != "" {
		r.path = filepath.Join(filepath.Dir(p), "mail.json")
		if raw, err := osfile.ReadFile(r.path); err == nil {
			var f mailFile
			if err := json.Unmarshal(raw, &f); err != nil {
				logf("%s: unreadable mailbox kept as %s.bad: %v", session, r.path, err)
				_ = osfile.Rename(r.path, r.path+".bad")
			} else {
				r.msgs = f.Messages
				if f.Sent != nil {
					r.sent = f.Sent
				}
			}
		}
	}
	if e.mailrooms == nil {
		e.mailrooms = map[string]*mailroom{}
	}
	e.mailrooms[session] = r
	return r
}

// durable reports whether mail to addr outlives the server.
func durable(addr string) bool { return addr == mailMain || strings.HasPrefix(addr, "thr-") }

func (r *mailroom) saveLocked() error {
	if r.path == "" {
		return nil
	}
	f := mailFile{Version: 1, Sent: map[string]int{}}
	for _, m := range r.msgs {
		if durable(m.To) {
			f.Messages = append(f.Messages, m)
		}
	}
	for id, n := range r.sent {
		if durable(id) {
			f.Sent[id] = n
		}
	}
	if len(f.Messages) == 0 && len(f.Sent) == 0 {
		if err := osfile.Remove(r.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(r.path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(r.path+".tmp", b, 0o600); err != nil {
		return err
	}
	return osfile.Rename(r.path+".tmp", r.path)
}

func (r *mailroom) save() {
	if err := r.saveLocked(); err != nil {
		logf("mailbox not saved: %v", err)
	}
}

// countLocked adds one message between agents about agent, or refuses it:
// two agents that answer each other would otherwise never stop.
func (r *mailroom) countLocked(agent string) error {
	if r.sent[agent] >= maxMailExchange {
		return fmt.Errorf("message limit: %d messages between agents about %s since the user last spoke. Stop here, and tell the user what is still open; the limit starts over when they write", maxMailExchange, agent)
	}
	r.sent[agent]++
	return nil
}

func (r *mailroom) count(agent string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.countLocked(agent)
	r.save()
	return err
}

// userSpoke starts the exchange limits over; agent "" means all of them.
func (r *mailroom) userSpoke(agent string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sent) == 0 {
		return
	}
	if agent == "" {
		clear(r.sent)
	} else {
		delete(r.sent, agent)
	}
	r.save()
}

// postLocked puts a message in to's mailbox. about is the agent whose
// exchange limit it counts towards ("" = none). A message that already waits
// there, word for word, is not added again.
func (r *mailroom) postLocked(to string, from mailSender, question bool, text, about string) (*mailMsg, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("the message is empty")
	}
	if len(text) > maxMailBytes {
		return nil, fmt.Errorf("the message is %d bytes, over the limit of %d: write it to a file and send the path", len(text), maxMailBytes)
	}
	all, agents := 0, 0
	for _, m := range r.msgs {
		if m.To != to || m.state == mailRead {
			continue
		}
		if m.Kind == from.Kind && m.From == from.id() && m.Text == text && m.Question == question {
			return m, nil
		}
		all++
		if m.Kind == mailKindAgent {
			agents++
		}
	}
	if all >= maxMail || (from.agent() && agents >= maxAgentMail) {
		return nil, fmt.Errorf("mailbox full: %d messages wait for %s; let it read them first", all, to)
	}
	if from.agent() && about != "" {
		if err := r.countLocked(about); err != nil {
			return nil, err
		}
	}
	m := &mailMsg{ID: "m-" + newThreadID()[len("thr-"):], To: to, Kind: from.Kind, From: from.id(), Question: question, Text: text, Created: time.Now().UTC()}
	r.msgs = append(r.msgs, m)
	if err := r.saveLocked(); err != nil {
		r.msgs = r.msgs[:len(r.msgs)-1]
		return nil, fmt.Errorf("the message could not be saved: %w", err)
	}
	return m, nil
}

func (r *mailroom) post(to string, from mailSender, question bool, text, about string) (*mailMsg, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.postLocked(to, from, question, text, about)
}

// waiting counts the messages addr has not read.
func (r *mailroom) waiting(addr string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, m := range r.msgs {
		if m.To == addr && m.state != mailRead {
			n++
		}
	}
	return n
}

func (r *mailroom) removeLocked(gone func(*mailMsg) bool) (out []*mailMsg) {
	kept := r.msgs[:0]
	for _, m := range r.msgs {
		if gone(m) {
			out = append(out, m)
		} else {
			kept = append(kept, m)
		}
	}
	clear(r.msgs[len(kept):])
	r.msgs = kept
	if len(out) > 0 {
		r.save()
	}
	return out
}

// take hands addr's unread messages to the turn that asks, oldest first.
func (r *mailroom) take(addr string) []*mailMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.takeLocked(addr)
}

func (r *mailroom) takeLocked(addr string) (out []*mailMsg) {
	for _, m := range r.msgs {
		if m.To == addr && m.state == mailWaiting {
			m.state = mailRead
			out = append(out, m)
		}
	}
	return out
}

// takeNew is take for the start of a turn: a message the history already
// holds (the server stopped between saving the transcript and the mailbox)
// is dropped, not repeated.
func (r *mailroom) takeNewLocked(addr string, history func() string) []*mailMsg {
	some := false
	for _, m := range r.msgs {
		some = some || (m.To == addr && m.state == mailWaiting)
	}
	if !some {
		return nil
	}
	past := history()
	r.removeLocked(func(m *mailMsg) bool { return m.To == addr && m.state == mailWaiting && strings.Contains(past, m.ID) })
	return r.takeLocked(addr)
}

func (r *mailroom) takeNew(addr string, history func() string) []*mailMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.takeNewLocked(addr, history)
}

// settle ends a turn of addr: what it read and the saved history holds is
// delivered; the rest waits again. ok means the whole turn was saved.
func (r *mailroom) settle(addr string, ok bool, history func() string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.settleLocked(addr, ok, history)
}

func (r *mailroom) settleLocked(addr string, ok bool, history func() string) {
	past, read := "", false
	for _, m := range r.msgs {
		read = read || (m.To == addr && m.state == mailRead)
	}
	if !read {
		return
	}
	if !ok {
		past = history()
	}
	r.removeLocked(func(m *mailMsg) bool {
		return m.To == addr && m.state == mailRead && (ok || strings.Contains(past, m.ID))
	})
	for _, m := range r.msgs {
		if m.To == addr && m.state == mailRead {
			m.state = mailWaiting
		}
	}
}

// settleFolded is settle for messages a compaction took out of the main
// agent's context: before has them and after does not. The summary stands for
// them now, also when the turn fails or is stopped.
func (e *Toolnexus) settleFolded(session string, before, after []any) {
	r := e.mail(session)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.ContainsFunc(r.msgs, func(m *mailMsg) bool { return m.To == mailMain && m.state == mailRead }) {
		return
	}
	b, _ := json.Marshal(before)
	a, _ := json.Marshal(after)
	r.removeLocked(func(m *mailMsg) bool {
		return m.To == mailMain && m.state == mailRead && strings.Contains(string(b), m.ID) && !strings.Contains(string(a), m.ID)
	})
}

// drop empties addr's mailbox and returns what it had not read.
func (r *mailroom) drop(addr string) []*mailMsg {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dropLocked(addr)
}

func (r *mailroom) dropLocked(addr string) []*mailMsg {
	delete(r.sent, addr)
	return r.removeLocked(func(m *mailMsg) bool { return m.To == addr })
}

// openAsk records agent's question; one at a time.
func (r *mailroom) openAsk(agent, text string) (*mailAsk, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asks[agent] != nil {
		return nil, errors.New("you already have a question open; wait for its answer")
	}
	a := &mailAsk{text: text, ch: make(chan string, 1)}
	r.asks[agent] = a
	return a, nil
}

// answer gives agent's open question its answer; false when it has none.
func (r *mailroom) answer(agent string, from mailSender, text string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.asks[agent]
	if a == nil {
		return false
	}
	delete(r.asks, agent)
	a.ch <- fmt.Sprintf("[answer from %s%s]\n%s", from.label(), from.standing(), mailText(text))
	return true
}

// question is agent's open question, "" when it has none.
func (r *mailroom) question(agent string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a := r.asks[agent]; a != nil {
		return a.text
	}
	return ""
}

// closeAsk gives up on a; an answer that came in the same moment still counts.
func (r *mailroom) closeAsk(agent string, a *mailAsk) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.asks[agent] == a {
		delete(r.asks, agent)
	}
	select {
	case s := <-a.ch:
		return s, true
	default:
		return "", false
	}
}

// savedText is a transcript as text, to look message ids up in.
func (e *Toolnexus) savedText(key string) func() string {
	return func() string {
		if e.store == nil {
			return ""
		}
		msgs, err := e.store.Get(key)
		if err != nil {
			return ""
		}
		b, _ := json.Marshal(msgs)
		return string(b)
	}
}

// roundMail is a turn's AfterRound: addr's unread messages, or nil. A turn
// that is stopping, or has no model call left, leaves them for the next one.
func roundMail(ctx context.Context, r *mailroom, addr string, ev tn.AfterRoundEvent, maxTurns int) *tn.RoundInjection {
	if ctx.Err() != nil || (maxTurns > 0 && ev.Turn+1 >= maxTurns) {
		return nil
	}
	ms := r.take(addr)
	if len(ms) == 0 {
		return nil
	}
	return &tn.RoundInjection{Inject: []string{midTurnHead + renderMail(ms)}}
}

// ---- the main agent's mailbox ------------------------------------------------

// beginMainMail opens the main mailbox for a turn and returns prompt with the
// messages that waited for one in front.
func (e *Toolnexus) beginMainMail(session, prompt string) string {
	r := e.mail(session)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.mainOpen = true
	for _, m := range r.msgs { // the turn a message was given of its own
		if m.To == mailMain && m.state != mailRead && strings.Contains(prompt, m.ID) {
			m.state = mailRead
		}
	}
	if ms := r.takeNewLocked(mailMain, e.savedText(session)); len(ms) > 0 {
		return renderMail(ms) + "\n\n" + prompt
	}
	return prompt
}

// endMainMail closes it. Messages that came too late for a turn that ended
// well get the next one; after a cancelled or failed turn they wait for it.
func (e *Toolnexus) endMainMail(ctx context.Context, session string, h TurnHooks, ok bool) {
	r := e.mail(session)
	r.mu.Lock()
	r.mainOpen = false
	r.settleLocked(mailMain, ok, e.savedText(session))
	var late []*mailMsg
	if ok && ctx.Err() == nil && h.Host != nil && h.Host.S != nil {
		for _, m := range r.msgs {
			if m.To == mailMain && m.state == mailWaiting {
				m.state = mailInTurn
				late = append(late, m)
			}
		}
	}
	r.mu.Unlock()
	if len(late) > 0 {
		e.injectMail(r, h.Host, late)
	}
}

// injectMail starts (or queues) a main turn for ms. What that turn does not
// read (it was cancelled, a hook blocked or rewrote it, it failed before the
// engine ran) waits for the next one; that starts nothing by itself, or a
// hook that always says no would be asked for ever.
func (e *Toolnexus) injectMail(r *mailroom, host *Host, ms []*mailMsg) bool {
	unread := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		for _, m := range ms {
			if m.state == mailInTurn {
				m.state = mailWaiting
			}
		}
	}
	if _, err := host.S.injectTurn(host.Session, renderMail(ms), host.Mode, unread); err != nil {
		logf("%s: mail for the main agent waits for its next turn: %v", host.Session, err)
		unread()
		return false
	}
	return true
}

// watchMainMail closes the main mailbox when ch, a turn's events, ends.
func (e *Toolnexus) watchMainMail(ctx context.Context, session string, h TurnHooks, ch <-chan tn.StreamEvent) <-chan tn.StreamEvent {
	out := make(chan tn.StreamEvent)
	go func() {
		defer close(out)
		ok := false
		defer func() { e.endMainMail(ctx, session, h, ok) }()
		for ev := range ch {
			ok = ok || ev.Type == "done"
			out <- ev
		}
	}()
	return out
}

// tellMain delivers a message to the session's main agent: a working one
// reads it before its next model call, an idle one gets a turn for it, the
// way a background completion does.
func (e *Toolnexus) tellMain(c childAgent, question bool, text string) (string, error) {
	tm := e.threadMgr()
	tm.mu.Lock()
	notify := tm.notify
	tm.mu.Unlock()
	if notify == nil && (c.host == nil || c.host.S == nil) {
		return "", errors.New("there is no session to message: finish, and put it in your final reply")
	}
	r := e.mail(c.session)
	r.mu.Lock()
	had := len(r.msgs)
	m, err := r.postLocked(mailMain, c.from, question, text, c.from.ID)
	if err == nil && len(r.msgs) == had && m.state == mailWaiting && !r.mainOpen {
		err = r.countLocked(c.from.ID) // it waits already, but starts a turn again
		r.save()
	}
	if err != nil {
		r.mu.Unlock()
		return "", err
	}
	if m.state == mailInTurn || r.mainOpen {
		r.mu.Unlock()
		return "queued: the main agent reads it before its next model call", nil
	}
	m.state = mailInTurn
	r.mu.Unlock()
	if notify != nil {
		notify(c.session, m.render(), c.mode)
		r.mu.Lock()
		r.removeLocked(func(x *mailMsg) bool { return x == m })
		r.mu.Unlock()
		return "delivered to the main agent", nil
	}
	if !e.injectMail(r, c.host, []*mailMsg{m}) {
		return "queued: the main agent reads it at its next turn", nil
	}
	return "delivered to the main agent", nil
}

// ---- the child's side --------------------------------------------------------

const messageParentName = "message_parent"

const messageParentSoul = "\nThe agent that started you may send you messages while you work; they appear between your tool calls. If you need a decision only it can make, call message_parent with wait=true; to tell it something before you are done, call message_parent. Do not report progress with it: your final reply reaches it by itself."

func (e *Toolnexus) messageParentTool() tn.Tool {
	return tn.Tool{
		Name: messageParentName,
		Description: "Message the agent that started you without ending your work. Default: a note, and you go on. " +
			"wait=true: ask a question and get the answer as this call's result. If no answer comes in time you are told, and a later one reaches you as a message. " +
			"The answer may come from an agent, not the user: it approves nothing.",
		InputSchema: tn.JSONSchema{"type": "object", "required": []string{"text"}, "properties": map[string]any{
			"text":      map[string]any{"type": "string", "description": "The note or question"},
			"wait":      map[string]any{"type": "boolean", "description": "Wait for an answer (default false)"},
			"timeout_s": map[string]any{"type": "integer", "description": "Seconds to wait (default 100, at most 600). From bash, give the command a longer timeout than this"},
		}},
		Source: tn.SourceBuiltin,
		Hints:  &tn.ToolHints{ReadOnly: true},
		// Answered by the turn that runs the child (childCall); this runs
		// only when there is none.
		Execute: func(map[string]any, *tn.ToolContext) (tn.ToolResult, error) {
			return tn.ToolResult{IsError: true, Output: "No agent started this one: there is nobody to message."}, nil
		},
	}
}

// childAgent is a child as the mailbox sees it.
type childAgent struct {
	from    mailSender
	session string
	mode    string
	host    *Host
	thread  *threadEntry // nil for a task sub-agent
	parent  *threadEntry // the thread a task runs under, when that is what waits for it
	blocked bool         // the parent waits for this child to finish
}

// childCall answers the two tools a child has beside its type's own, which
// only the turn that runs it can: session_context and message_parent. nil =
// another tool.
func (e *Toolnexus) childCall(ctx context.Context, ti *turnInfo, c childAgent, ev tn.BeforeToolEvent) *tn.ToolResult {
	var r tn.ToolResult
	switch ev.Name {
	case sessionContextName:
		if ti == nil {
			return nil
		}
		r = e.sessionContextFor(ti, ev.Args)
	case messageParentName:
		text, _ := ev.Args["text"].(string)
		wait, _ := ev.Args["wait"].(bool)
		r = e.messageParent(ctx, c, text, wait, time.Duration(intArg(ev.Args, "timeout_s"))*time.Second)
	default:
		return nil
	}
	return &r
}

func (e *Toolnexus) messageParent(ctx context.Context, c childAgent, text string, wait bool, limit time.Duration) tn.ToolResult {
	fail := func(err error) tn.ToolResult { return tn.ToolResult{IsError: true, Output: err.Error()} }
	r := e.mail(c.session)
	if !wait {
		if c.parent != nil {
			if _, err := r.post(c.parent.id(), c.from, false, text, c.from.ID); err != nil {
				return fail(err)
			}
			return tn.ToolResult{Output: "Note queued: the agent that started you reads it before its next model call."}
		}
		how, err := e.tellMain(c, false, text)
		if err != nil {
			return fail(err)
		}
		return tn.ToolResult{Output: "Note " + how + "."}
	}

	if limit <= 0 {
		limit = defaultAskWait
	}
	limit = min(limit, maxAskWait)
	if strings.TrimSpace(text) == "" {
		return fail(errors.New("the question is empty"))
	}
	a, err := r.openAsk(c.from.ID, text)
	if err != nil {
		return fail(err)
	}
	blocked, handed := c.blocked, false
	if te := c.thread; te != nil {
		te.mu.Lock()
		blocked = te.fg && te.fgAsk == nil
		if te.fgAsk != nil {
			// A foreground thread's caller gets the question as its tool
			// result and goes on; this turn continues in the background.
			// Handed over under the lock: a caller about to leave takes the
			// same lock and then looks for it.
			if err = r.count(c.from.ID); err == nil {
				te.fgAsk <- mailText(text)
				te.fg, te.fgAsk = false, nil
				handed = true
			}
		}
		te.mu.Unlock()
	}
	switch {
	case blocked:
		err = errors.New("the agent that started you waits for you to finish, so it cannot answer. Ask the user with the question tool if you have it, or decide yourself and say so in your final reply")
	case err == nil && !handed:
		_, err = e.tellMain(c, true, text)
	}
	if err != nil {
		r.closeAsk(c.from.ID, a)
		return fail(err)
	}
	if c.thread != nil {
		e.showAsk(c, text)
		defer e.showAsk(c, "")
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case s := <-a.ch:
		return tn.ToolResult{Output: s}
	case <-timer.C:
		if s, ok := r.closeAsk(c.from.ID, a); ok {
			return tn.ToolResult{Output: s}
		}
		return tn.ToolResult{Output: fmt.Sprintf("No answer within %v. Go on with what you can decide yourself; an answer that comes later reaches you as a message.", limit)}
	case <-ctx.Done():
		r.closeAsk(c.from.ID, a)
		return tn.ToolResult{IsError: true, Output: "Stopped while waiting for an answer; one that comes later reaches you as a message."}
	}
}

// showAsk makes a thread's open question visible (status input_needed), and
// takes it down again when question is "".
func (e *Toolnexus) showAsk(c childAgent, question string) {
	te := c.thread
	te.mu.Lock()
	switch {
	case question != "" && te.meta.Status == ThreadStatusRunning:
		te.meta.Status = ThreadStatusInputNeeded
	case question == "" && te.meta.Status == ThreadStatusInputNeeded:
		te.meta.Status = ThreadStatusRunning
	}
	te.meta.Question = clip(question, 500)
	te.meta.UpdatedAt = time.Now().UTC()
	te.mu.Unlock()
	e.saveThreadManifest(c.session)
	e.emitThread(te, wire.KindThreadStatus, c.host)
}

// ---- running task sub-agents ---------------------------------------------------

// liveTask is a running task sub-agent. Its id is bg-N for a background one,
// else that of the task call. It lives in the mailroom, under its lock.
type liveTask struct {
	id, addr, agent, prompt, session string
	background                       bool
	started                          time.Time
}

func (e *Toolnexus) openTask(session, id, agent, prompt string, background bool) {
	r := e.mail(session)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tasks[taskAddr(id)] = &liveTask{id: id, addr: taskAddr(id), agent: agent, prompt: prompt, session: session, background: background, started: time.Now()}
}

// closeTask ends it and returns what it never read, for its report.
func (e *Toolnexus) closeTask(session, id string) string {
	r, addr := e.mail(session), taskAddr(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.tasks, addr)
	left := r.dropLocked(addr)
	if len(left) == 0 {
		return ""
	}
	return "\n\n[It ended before it read:]\n" + renderMail(left)
}

// postTask is post to a task sub-agent, unless it has ended: closeTask takes
// the same lock, so a message is read, or in the report, or refused.
func (r *mailroom) postTask(t *liveTask, from mailSender, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tasks[t.addr] != t {
		return errors.New("it has just ended; its report says what it found")
	}
	_, err := r.postLocked(t.addr, from, false, text, t.addr)
	return err
}

func (e *Toolnexus) task(session, id string) *liveTask {
	r := e.mail(session)
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tasks[taskAddr(id)]
}

// liveTasks are session's running task sub-agents, oldest first.
func (e *Toolnexus) liveTasks(session string) (out []*liveTask) {
	r := e.mail(session)
	r.mu.Lock()
	for _, t := range r.tasks {
		out = append(out, t)
	}
	r.mu.Unlock()
	slices.SortFunc(out, func(a, b *liveTask) int { return a.started.Compare(b.started) })
	return out
}

// shown is its id as text for a model: an id comes from the provider.
func (t *liveTask) shown() string { return cleanLabel(t.id) }

// meta shows a background task among the threads.
func (t *liveTask) meta(r *mailroom) ThreadMeta {
	m := ThreadMeta{ID: t.id, Name: "background task", Session: t.session, Agent: t.agent, Status: ThreadStatusRunning,
		CreatedAt: t.started.UTC(), UpdatedAt: t.started.UTC()}
	if q := r.question(t.addr); q != "" {
		m.Status, m.Question = ThreadStatusInputNeeded, clip(q, 500)
	}
	return m
}

func (t *liveTask) row(asks bool, waiting int) string {
	status := ThreadStatusRunning
	if asks {
		status = ThreadStatusInputNeeded
	}
	line := fmt.Sprintf("%s  task sub-agent  status=%s  agent=%s  task=%q", t.shown(), status, t.agent, clip(t.prompt, 80))
	if waiting > 0 {
		line += fmt.Sprintf("  waiting=%d", waiting)
	}
	return line
}

// taskChild is the task sub-agent id of the turn ti, for its message_parent.
func (e *Toolnexus) taskChild(ti *turnInfo, id string) childAgent {
	c := childAgent{from: mailSender{ID: taskAddr(id)}, session: ti.session, mode: ti.h.Mode, host: ti.h.Host}
	if ti.bgHost != nil {
		c.host = ti.bgHost
	} else {
		c.blocked, c.parent = true, ti.thread
	}
	return c
}

// taskRound is a task sub-agent's AfterRound. Its transcript is never saved,
// so a message counts as read once a model call has followed it. While it
// writes its final report (subagent_limit.go) it gets no more: a message would
// make it write another one. What it did not read goes with the report.
func (e *Toolnexus) taskRound(session, id string) func(context.Context, tn.AfterRoundEvent) (*tn.RoundInjection, error) {
	return func(ctx context.Context, ev tn.AfterRoundEvent) (*tn.RoundInjection, error) {
		r := e.mail(session)
		r.settle(taskAddr(id), true, nil)
		if run, _ := ctx.Value(childRunKey{}).(*childRun); run != nil && run.reporting() {
			return nil, nil
		}
		return roundMail(ctx, r, taskAddr(id), ev, 0), nil
	}
}

package server

import (
	"strings"

	"github.com/muthuishere/karya/core/sysprompt"
	tn "github.com/muthuishere/toolnexus/golang"
)

// Reminders are what Karya tells the model mid-session on its own (hook
// output, memory updates, state changes), as opposed to the pinned system
// prompt. They go into the conversation itself, wrapped in the reminder
// envelope, so they are saved with the history and the provider's cached
// prefix never changes under them:
//   - queued between turns: in front of the next prompt;
//   - queued during a turn: after the next tool result.

// Remind queues text for session's model. Empty text is ignored.
func (e *Toolnexus) Remind(session, text string) {
	if strings.TrimSpace(text) == "" || session == "" {
		return
	}
	e.pr.mu.Lock()
	defer e.pr.mu.Unlock()
	if e.pr.pending == nil {
		e.pr.pending = map[string][]string{}
	}
	e.pr.pending[session] = append(e.pr.pending[session], text)
}

// takeReminders removes and returns session's queued reminders.
func (e *Toolnexus) takeReminders(session string) []string {
	e.pr.mu.Lock()
	defer e.pr.mu.Unlock()
	texts := e.pr.pending[session]
	delete(e.pr.pending, session)
	return texts
}

// requeueReminders puts texts back in front of session's queue: the turn
// that took them never reached a model.
func (e *Toolnexus) requeueReminders(session string, texts []string) {
	if len(texts) == 0 {
		return
	}
	e.pr.mu.Lock()
	defer e.pr.mu.Unlock()
	if e.pr.pending == nil {
		e.pr.pending = map[string][]string{}
	}
	e.pr.pending[session] = append(append([]string(nil), texts...), e.pr.pending[session]...)
}

// reminderText takes session's queued reminders as one envelope, preceded
// by a blank line; "" when none are queued.
func (e *Toolnexus) reminderText(session string) string {
	return reminderEnvelope(e.takeReminders(session))
}

func reminderEnvelope(texts []string) string {
	if len(texts) == 0 {
		return ""
	}
	if r := sysprompt.Reminder(strings.Join(texts, "\n\n")); r != "" {
		return "\n\n" + r
	}
	return ""
}

// withReminders puts session's queued reminders in front of prompt.
func (e *Toolnexus) withReminders(session, prompt string) string {
	return withReminderTexts(e.takeReminders(session), prompt)
}

func withReminderTexts(texts []string, prompt string) string {
	if r := strings.TrimPrefix(reminderEnvelope(texts), "\n\n"); r != "" {
		return r + "\n\n" + prompt
	}
	return prompt
}

// defangResult neutralises reminder lookalikes in a tool result (after ov,
// the redaction override, if any), so a file or a web page cannot pose as
// Karya.
func defangResult(r tn.ToolResult, ov *tn.ToolOverride) *tn.ToolOverride {
	if ov != nil && ov.Result != nil {
		r = *ov.Result
	}
	out := sysprompt.Defang(r.Output)
	if out == r.Output {
		return ov
	}
	r.Output = out
	return &tn.ToolOverride{Result: &r}
}

package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"
)

// A provider that rejects a request (HTTP 400 and kin) rejects the data in
// it. Toolnexus saves a failed turn as it was, so without help every later
// turn sends the same bad data and fails the same way: one bad image, or an
// empty block, ends the session. repairAfterReject cleans the stored history
// once the rejection is in, so the next turn goes out without it.

// removedNote replaces an image, document or audio part taken out of history.
const removedNote = "[attachment removed: the provider rejected a request that carried it]"

// binaryTypes are the content block / part types that carry file data, in
// the stored form (toolnexus parts) and in both wire dialects.
var binaryTypes = map[string]bool{"image": true, "document": true, "image_url": true, "file": true, "input_audio": true, "audio": true}

// contentRefused: status says that the provider refuses the request's content.
func contentRefused(status int) bool {
	return status == 400 || status == 413 || status == 415 || status == 422
}

// rejected reports whether err is the provider refusing the request's content
// (as opposed to auth, rate limits, outages, or a context overflow, which
// compaction handles).
func rejected(err error) (*tn.ProviderError, bool) {
	var pe *tn.ProviderError
	if !errors.As(err, &pe) {
		return nil, false
	}
	if !contentRefused(pe.Status) {
		return nil, false
	}
	if tn.IsContextOverflow(pe.Status, pe.Body) {
		return nil, false
	}
	return pe, true
}

// mentionsMedia: the provider's message points at an attachment. A bare
// "file" is not enough (a schema or tool error can name a file); only the
// file part's own fields count.
func mentionsMedia(body string) bool {
	b := strings.ToLower(body)
	for _, w := range []string{"image", "media_type", "mime", "base64", "document", "pdf", "audio", "file_data", "file_id"} {
		if strings.Contains(b, w) {
			return true
		}
	}
	return false
}

// repairHistory returns history with the rejected data taken out, and what
// was done ("" = nothing could be done). before is the history as it was when
// the failed turn started (nil for a new session).
//
//   - The error names an attachment: every attachment in history goes (an
//     older one may be the culprit, e.g. after switching to a model without
//     vision).
//   - Otherwise, if the failed turn itself added attachments, those go.
//   - Otherwise the failed turn is dropped: its prompt is the newest data.
//
// Empty text blocks are dropped in every case (Anthropic rejects them).
func repairHistory(msgs, before []any, body string) ([]any, string) {
	keep := len(before)
	prefixIntact := keep <= len(msgs) && sameJSON(msgs[:keep], before)
	var out []any
	var n int
	switch {
	case mentionsMedia(body):
		out, n = stripBinary(msgs)
	case prefixIntact:
		var tail []any
		tail, n = stripBinary(msgs[keep:])
		out = append(append([]any(nil), msgs[:keep]...), tail...)
	default:
		out = msgs
	}
	out, empties := dropEmptyText(out)
	if n > 0 {
		return out, fmt.Sprintf("removed %d attachment(s) from this session's history", n)
	}
	if empties {
		return out, "removed empty message blocks from this session's history"
	}
	if prefixIntact && len(msgs) > keep {
		return append([]any(nil), msgs[:keep]...), "removed the failed turn from this session's history"
	}
	return msgs, ""
}

func sameJSON(a, b []any) bool {
	if len(a) == 0 && len(b) == 0 { // nil and [] marshal differently
		return true
	}
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

// stripBinary replaces every attachment in the messages' content and parts
// with a text note. Tool inputs and other fields are left alone. The input is
// not changed; the count is how many attachments went.
func stripBinary(msgs []any) ([]any, int) { return replaceBinary(msgs, binaryTypes, removedNote) }

// replaceBinary is stripBinary for the given block types, with its own note.
func replaceBinary(msgs []any, types map[string]bool, note string) ([]any, int) {
	n := 0
	var walk func(v any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case []any:
			out := make([]any, len(t))
			for i, e := range t {
				if m, ok := e.(map[string]any); ok {
					if ty, _ := m["type"].(string); types[ty] {
						n++
						out[i] = map[string]any{"type": "text", "text": note}
						continue
					}
				}
				out[i] = walk(e)
			}
			return out
		case []tn.ContentPart: // a tool result of this turn, not yet saved
			out := slices.Clone(t)
			for i, p := range out {
				if types[p.Type] {
					n++
					out[i] = tn.Text(note)
				}
			}
			return out
		case map[string]any:
			cp := make(map[string]any, len(t))
			for k, e := range t {
				if k == "content" || k == "parts" {
					cp[k] = walk(e)
				} else {
					cp[k] = e
				}
			}
			return cp
		}
		return v
	}
	out := make([]any, len(msgs))
	for i, m := range msgs {
		out[i] = walk(m)
	}
	return out, n
}

// dropEmptyText applies scrubEmptyText to a stored history; changed is
// whether anything went.
func dropEmptyText(msgs []any) ([]any, bool) {
	ov := scrubEmptyText(tn.BeforeLLMEvent{Messages: msgs}, nil)
	if ov == nil {
		return msgs, false
	}
	return ov.Messages, true
}

// repairAfterReject cleans session's stored history after err, when err is
// the provider rejecting what was sent. It returns err, extended to say what
// was removed so the user knows to send again. p is the provider that refused.
func (e *Toolnexus) repairAfterReject(session string, p Provider, before []any, err error) error {
	pe, ok := rejected(err)
	if !ok {
		return err
	}
	// The refused request carried images from prompt paths: they are the
	// first suspect. Stop attaching them in this session, and strip the ones
	// the failed turn's save already holds (the request is saved as sent).
	body, inlined := pe.Body, false
	if n, _ := e.inlineNow.Load(session); n != nil && n.(int) > 0 {
		inlined = true
		e.inlineOff.Store(session, struct{}{})
		body += " (image)" // repairHistory: strip every attachment
	}
	done := "nothing was removed from this session's history"
	var sent refusal // the request as the provider got it, from the model that refused it
	if v, ok := e.refused.LoadAndDelete(session); ok {
		sent = v.(refusal)
	}
	defer func() {
		if inlined {
			done += "; not attaching images from now on"
		}
		name, model := p.called(sent.model)
		if name != "" {
			model = name + "/" + model
		}
		log.Printf("karyad: session %s: %s rejected the request (%s); %s", session, model, refusalReason(p, pe.Status, pe.Body, sent.body), done)
	}()
	msgs, gerr := e.store.Get(session)
	if gerr != nil {
		return err
	}
	fixed, what := repairHistory(msgs, before, body)
	if what != "" {
		if serr := e.store.Save(session, fixed); serr != nil {
			done = fmt.Sprintf("its history could not be repaired: %v", serr)
			what = ""
		} else {
			done = what
		}
	}
	if inlined {
		return fmt.Errorf("%w\nKarya will stop attaching images in this session (the model or provider refused them); their file paths stay in the prompt. Send your message again.", err)
	}
	if what == "" {
		if why := explainRejectedHistory(msgs, pe.Body); why != "" {
			return fmt.Errorf("%w\nKarya could not repair it: %s", err, why)
		}
		return err
	}
	return fmt.Errorf("%w\nKarya %s, so it will not be sent again. Send your message again; if it fails the same way, /rewind goes back.", err, what)
}

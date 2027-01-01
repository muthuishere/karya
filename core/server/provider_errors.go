package server

import (
	"errors"
	"fmt"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/keys"
)

// ExplainProviderErr is explainProviderErr for callers outside the server
// (karya providers test): ref is "provider/model", keyRef the configured
// key reference (env:NAME / sec:NAME, never a value).
func ExplainProviderErr(err error, ref, keyRef string) string {
	return explainProviderErr(err, Provider{Ref: ref, KeyRef: keyRef})
}

// explainProviderErr turns a provider's HTTP failure into a message that says
// what to do. Anything it does not know is err.Error() unchanged. The text
// names the key's reference, never its value.
func explainProviderErr(err error, p Provider) string {
	var pe *tn.ProviderError
	if err == nil || !errors.As(err, &pe) {
		if err == nil {
			return ""
		}
		return err.Error()
	}
	name, _, _ := strings.Cut(p.Ref, "/")
	if name == "" {
		name = "provider"
	}
	switch pe.Status {
	case 401, 403:
		ref := p.KeyRef
		if ref == "" {
			ref = "its key reference"
		}
		msg := fmt.Sprintf("%s rejected the key (%d). It is read from %s (for example env:MYBOX_TOKEN); check it, then run /reload.", name, pe.Status, ref)
		if name == "anthropic" {
			msg += " To run your installed Claude Code instead: /model claude/default."
		}
		return msg
	case 402:
		body := pe.Body
		if p.KeyValue != "" {
			body = string(keys.Redact([]byte(body), map[string]string{"PROVIDER_KEY": p.KeyValue}))
		}
		if len(body) > 200 {
			body = body[:200] + "..."
		}
		msg := name + ": out of credit (402)."
		if body != "" {
			msg += " " + body
		}
		return msg
	case 429:
		msg := name + ": rate limited (429)"
		if pe.RetryAfter != "" {
			msg += ", retry after " + pe.RetryAfter
		}
		return msg
	}
	return err.Error()
}

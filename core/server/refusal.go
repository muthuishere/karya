package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"unicode"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/keys"
	"github.com/muthuishere/karya/core/memory"
)

// What the log says about a provider's error. The provider's text can quote
// the prompt, with whatever the user pasted into it, so it is never copied:
// the log gets the status, the error's type and code, the field it is about,
// and of the message only words an error message is made of. Everything else is
// left out, and all of it when the message may hold more than that.

// refusal is a request a provider refused, as it was sent.
type refusal struct {
	model string // the one the request named; a fallback model may have taken over
	body  []byte
}

// noteRefusal keeps the refused request r for the turn's repair.
func (e *Toolnexus) noteRefusal(session, model string, r *http.Request) {
	if r.GetBody == nil {
		return
	}
	b, err := r.GetBody()
	if err != nil {
		return
	}
	defer b.Close()
	var raw json.RawMessage
	if json.NewDecoder(b).Decode(&raw) == nil {
		e.refused.Store(session, refusal{model: model, body: raw})
	}
}

// refusalReason describes a provider's error for the log. p is the provider that
// was called and sent the request it got; without the request (nil) the
// message's text is left out, because nothing tells what it quotes.
func refusalReason(p Provider, status int, body string, sent []byte) string {
	secrets := map[string]string{"PROVIDER_KEY": p.apiKey()}
	for name, v := range p.Headers {
		if len(v) >= 8 {
			secrets["HEADER_"+name] = v
		}
	}
	var in providerErrorBody
	msg := in.read(string(keys.Redact([]byte(body), secrets)))

	asked := " " + plainWords(requestText(sent)) + " "
	out := fmt.Sprint(status)
	for _, id := range []string{in.Type, in.code()} {
		if known(id, asked, sent != nil) && !strings.Contains(out, id) {
			out += " " + id
		}
	}
	at := errorPath(in.Param)
	if at == "" {
		at = errorPath(msg)
	}
	if at != "" {
		out += ", at " + at
	}
	switch text := errorText(msg, asked); {
	case strings.TrimSpace(msg) == "":
		out += ", no reason given"
	case sent == nil || text == "":
		out += fmt.Sprintf(", its message (%d characters) is left out", len([]rune(msg)))
	default:
		out += ": " + text
	}
	if memory.LooksSecret(out) {
		return fmt.Sprint(status)
	}
	return out
}

// providerErrorBody is what the dialects put in an error body.
type providerErrorBody struct {
	Type    string          `json:"type"`
	Code    json.RawMessage `json:"code"` // a string or a number
	Status  string          `json:"status"`
	Param   string          `json:"param"`
	Message string          `json:"message"`
}

// read fills b from body and returns the message ("" for JSON without one).
func (b *providerErrorBody) read(body string) string {
	var out struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal([]byte(body), &out) != nil {
		return body
	}
	var text string
	if json.Unmarshal(out.Error, &text) == nil && text != "" {
		return text
	}
	_ = json.Unmarshal(out.Error, b) // fields of another type stay empty
	if b.Message != "" {
		return b.Message
	}
	return out.Message
}

func (b *providerErrorBody) code() string {
	var s string
	if json.Unmarshal(b.Code, &s) == nil && s != "" {
		return s
	}
	return b.Status
}

var identifier = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{1,63}$`)

// known reports whether id is a name the provider made: an identifier that
// is made of error words, or that was not in the request (when there is one to
// compare with).
func known(id, asked string, compare bool) bool {
	if !identifier.MatchString(id) || memory.LooksSecret(id) {
		return false
	}
	all := true
	for _, w := range strings.Fields(plainWords(strings.ReplaceAll(id, "_", " "))) {
		all = all && errorWords[w]
	}
	return all || compare && !strings.Contains(asked, strings.TrimSpace(plainWords(id)))
}

// fieldPath is a request field at the start of a message or in "param":
// messages.2.content.0, messages[1].content, max_tokens.
var fieldPath = regexp.MustCompile(`^[a-z_]+(?:\.[a-z_]+|\.\d{1,5}|\[\d{1,5}\])*`)

// errorPath is the field s starts with, as far as its parts are request fields
// (a tool's own argument names are not).
func errorPath(s string) string {
	m := fieldPath.FindString(s)
	end := 0
	for i := 0; i <= len(m); i++ {
		if i < len(m) && m[i] != '.' && m[i] != '[' {
			continue
		}
		part := strings.Trim(m[end:i], ".[]")
		if part == "" || strings.Trim(part, "0123456789") != "" && !requestFields[part] {
			break
		}
		end = i
	}
	path := m[:end]
	if !strings.ContainsAny(path, "._[") { // "system", "model": as likely a word
		if s != path {
			return ""
		}
	}
	return path
}

// errorText is msg with everything but error words replaced by "[…]"; "" when it
// can't be told what msg quotes: it looks like it holds a secret, repeats a
// passage of the request, or is mostly other words.
func errorText(msg, asked string) string {
	if memory.LooksSecret(msg) || len(msg) > 2000 {
		return ""
	}
	if at := errorPath(msg); at != "" {
		msg = strings.TrimLeft(msg[len(at):], ": ")
	}
	msg = quoted.ReplaceAllString(msg, " \x00 ")
	words := strings.Fields(plainWords(msg))
	const passage = 4 // words in a row that are the request's own
	for i := 0; i+passage <= len(words); i++ {
		if strings.Contains(asked, " "+strings.Join(words[i:i+passage], " ")+" ") {
			return ""
		}
	}
	var out []string
	kept, gone := 0, 0
	for _, f := range strings.Fields(msg) {
		ok := f != "\x00"
		for _, w := range strings.Fields(plainWords(f)) {
			if strings.Trim(w, "0123456789") == "" { // a limit or a count, unless the prompt has it
				ok = ok && len(w) <= 7 && !strings.Contains(asked, " "+w+" ") && (len(w) < 4 || !strings.Contains(asked, w))
			} else {
				ok = ok && (errorWords[w] || requestFields[w])
			}
		}
		if ok {
			kept++
			out = append(out, f)
			continue
		}
		gone++
		if len(out) == 0 || out[len(out)-1] != "[…]" {
			out = append(out, "[…]")
		}
	}
	if kept <= gone || kept < 2 {
		return ""
	}
	s := strings.Join(out, " ")
	if r := []rune(s); len(r) > maxReason {
		s = string(r[:maxReason]) + "…"
	}
	return s
}

// maxReason is how much of a provider's error message the log keeps.
const maxReason = 300

// quoted is a passage in quote marks, up to the closing one or the end.
var quoted = regexp.MustCompile("(?s)\"[^\"]*(?:\"|$)|`[^`]*(?:`|$)|“[^”]*(?:”|$)|(?:^|[\\s:(\\[])'.*?(?:'(?:[\\s.,;:)\\]]|$)|$)")

// plainWords is s in lower case with one space between words. A word is letters,
// digits and _, so that max_tokens stays one.
func plainWords(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), " ")
}

// requestText is every string in a request body, unescaped.
func requestText(body []byte) string {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return ""
	}
	var b strings.Builder
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			b.WriteString(t + "\n")
		case []any:
			for _, x := range t {
				walk(x)
			}
		case map[string]any:
			for _, x := range t {
				walk(x)
			}
		}
	}
	walk(v)
	return b.String()
}

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// requestFields are the names of the request's own fields.
var requestFields = wordSet(`messages content contents role system tools tool name type text input output
	input_schema schema properties required items parameters function functions arguments custom tool_choice
	tool_use tool_result tool_use_id tool_calls tool_call_id thinking signature budget_tokens max_tokens
	max_completion_tokens max_output_tokens temperature top_p top_k model metadata stream stream_options
	stop stop_sequences source data media_type image image_url url document file file_data audio input_audio
	response_format reasoning reasoning_effort effort service_tier cache_control ttl citations parts`)

// errorWords are the words a provider's own error messages are made of. No word
// that could say something about the user's work belongs here.
var errorWords = wordSet(`a an the which this that these those is are was were be been being has have had do does did
	not no non nor and or but if then than of in on at to for from by with without within as it its your you
	must should can cannot could may might will would only also already more most less least greater larger
	smaller longer too many much few each every any all some one two both either neither first last next
	previous following final other same different exactly between after before above below per
	error errors invalid valid request requests requested api bad unknown unsupported supported support supports
	unexpected expected expects missing required requires require optional allowed permitted provided provide
	empty blank null whitespace nonempty value values field fields parameter parameters argument property type
	types format formats string strings number integer array arrays object objects list boolean json body header
	length size limit limits maximum minimum max min exceed exceeds exceeded count tokens token bytes characters
	long short large small high low range out input output prompt completion context window
	message messages content block blocks text role roles user assistant system tool tools function functions
	call calls result results use uses id ids name names corresponding matching match matches single
	immediately found multiple duplicate order start end ends begin
	model models does exist exists available endpoint version feature thinking reasoning enabled disabled
	image images document documents file files audio media attachment attachments url base64 encoding encoded
	dimensions pixels could process processed parse parsed parsing decode read load loaded loading
	failed failure fail refused rejected denied please try again check contact see docs documentation reduce
	set use using used specify specified include included contain contains remove removed add added
	schema temperature top deprecated param policy filter filtered blocked safety server internal service
	unavailable overloaded timeout rate quota billing credit balance insufficient permission authentication
	unauthorized forbidden access`)

// providerText is where a rendered provider error starts to carry its text.
var providerText = regexp.MustCompile(`(?s)\bLLM (\d{3})\b.*`)

// logSafe is err for the log: a provider's error in it without its text.
func logSafe(p Provider, err error) error {
	var pe *tn.ProviderError
	if errors.As(err, &pe) {
		return safeError{"the provider refused: " + refusalReason(p, pe.Status, pe.Body, nil), err}
	}
	if s := err.Error(); providerText.MatchString(s) {
		return safeError{providerText.ReplaceAllString(s, "the provider answered $1, its message is left out"), err}
	}
	return err
}

type safeError struct {
	text string
	err  error
}

func (e safeError) Error() string { return e.text }
func (e safeError) Unwrap() error { return e.err }

package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/muthuishere/karya/core/osfile"
)

// An image goes to a provider only when a person named its file. The text of
// a user message does not tell who wrote it: reminders, command files, hooks,
// other agents and the model (a thread's prompt) all write there, and a path
// a web page got into one of them must not send a private picture. So a
// prompt that may carry images is marked twice when it is sent: its files are
// saved here, and history keeps it as one text block, not a plain string
// (stampImages). The form tells it from the same words sent later by someone
// else, also after a rewind, a compaction or a restart. inlineImages needs
// both. A plain string, as every prompt in sessions of v0.1.8 and older,
// attaches nothing new; images already stored in history stay.

// imageMarks are one session's marks, its threads' included.
type imageMarks struct {
	V int `json:"v"`
	// Prompts: hash of the session or thread and its prompt as sent -> the
	// files it may carry.
	Prompts map[string][]string `json:"prompts"`
	// Named: the files a person named in the session itself. A thread prompt
	// the model wrote may carry these.
	Named []string `json:"named"`
}

type markStore struct {
	mu  sync.Mutex
	m   map[string]*imageMarks // by main session
	now map[string]string      // session or thread -> the prompt it was last sent, if that may carry images
}

func markKey(key, text string) string {
	h := sha256.Sum256([]byte(key + "\x00" + text))
	return hex.EncodeToString(h[:])
}

// mainSession is the session a store key belongs to: a thread's is its parent.
func mainSession(key string) string {
	s, _, _ := strings.Cut(key, "::thread::")
	return s
}

// imageMarksPath is where session's marks are saved, "" for an id that is not
// a plain file name. It is a folder of its own: beside the prompt snapshots,
// a session's id could name another one's marks.
func imageMarksPath(root, session string) string {
	p := promptSnapshotPath(root, session)
	if p == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(p), "images", filepath.Base(p))
}

// marksLocked loads session's marks once. e.marks.mu is held.
func (e *Toolnexus) marksLocked(session string) *imageMarks {
	if m := e.marks.m[session]; m != nil {
		return m
	}
	m := &imageMarks{}
	if path := imageMarksPath(e.root, session); path != "" {
		if b, err := osfile.ReadFile(path); err == nil && (json.Unmarshal(b, m) != nil || m.V != 1) {
			log.Printf("karyad: %s is damaged; images in this session's earlier prompts are not attached again", filepath.Base(path))
			m = &imageMarks{}
		}
	}
	m.V = 1
	if m.Prompts == nil {
		m.Prompts = map[string][]string{}
	}
	if e.marks.m == nil {
		e.marks.m = map[string]*imageMarks{}
	}
	e.marks.m[session] = m
	return m
}

// markImages lets prompt, exactly as sent under key now, carry files. It is
// called for every prompt: none ends what the one before it allowed.
func (e *Toolnexus) markImages(key, prompt string, files []string) {
	session := mainSession(key)
	e.marks.mu.Lock()
	defer e.marks.mu.Unlock()
	if len(files) == 0 {
		delete(e.marks.now, key)
		return
	}
	if e.marks.now == nil {
		e.marks.now = map[string]string{}
	}
	e.marks.now[key] = prompt
	m, k := e.marksLocked(session), markKey(key, prompt)
	n := len(m.Named)
	if key == session {
		for _, f := range files {
			if !slices.Contains(m.Named, f) {
				m.Named = append(m.Named, f)
			}
		}
	}
	if n == len(m.Named) && slices.Equal(m.Prompts[k], files) {
		return
	}
	m.Prompts[k] = files
	path := imageMarksPath(e.root, session)
	if e.root == "" || path == "" {
		return
	}
	b, err := json.Marshal(m)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		if err = os.WriteFile(path+".tmp", b, 0o600); err == nil {
			err = osfile.Rename(path+".tmp", path)
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("karyad: image marks: %v", err)
	}
}

// promptContent is prompt as history keeps it: a text block when it is the
// one sent under key now and may carry images, else a plain string.
func (e *Toolnexus) promptContent(key, prompt string) any {
	e.marks.mu.Lock()
	defer e.marks.mu.Unlock()
	if now, ok := e.marks.now[key]; ok && now == prompt {
		return []any{map[string]any{"type": "text", "text": prompt}}
	}
	return prompt
}

// stampImages gives the newest prompt in msgs its promptContent form, and
// tells whether that changed anything. msgs itself is not changed.
func (e *Toolnexus) stampImages(key string, msgs []any) ([]any, bool) {
	e.marks.mu.Lock()
	now, ok := e.marks.now[key]
	e.marks.mu.Unlock()
	if !ok {
		return msgs, false
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		m, _ := msgs[i].(map[string]any)
		if m["role"] != "user" {
			continue
		}
		if blocks, _ := m["content"].([]any); len(blocks) > 0 {
			if b, _ := blocks[0].(map[string]any); b["type"] == "text" && b["text"] == now {
				return msgs, false // done in an earlier round of this turn
			}
		}
		if m["content"] != any(now) {
			continue
		}
		out := slices.Clone(msgs)
		cp := maps.Clone(m)
		cp["content"] = e.promptContent(key, now)
		out[i] = cp
		return out, true
	}
	return msgs, false
}

// loneText is the text of a message that is one text block, the form a
// prompt that may carry images is kept in.
func loneText(content any) (string, bool) {
	blocks, _ := content.([]any)
	if len(blocks) != 1 {
		return "", false
	}
	b, _ := blocks[0].(map[string]any)
	t, ok := b["text"].(string)
	return t, ok && b["type"] == "text"
}

// markedImages are the files the message text, stored under key in the form
// loneText reads, may carry.
// A thread also reads its session's marks, for the history a fork copied;
// never another thread's.
func (e *Toolnexus) markedImages(key, text string) []string {
	e.marks.mu.Lock()
	defer e.marks.mu.Unlock()
	session := mainSession(key)
	m := e.marksLocked(session)
	if f := m.Prompts[markKey(key, text)]; len(f) > 0 {
		return f
	}
	return m.Prompts[markKey(session, text)]
}

// namedImages keeps the files of prompt a person already named in session.
func (e *Toolnexus) namedImages(session, prompt string) []string {
	e.marks.mu.Lock()
	named := slices.Clone(e.marksLocked(session).Named)
	e.marks.mu.Unlock()
	return slices.DeleteFunc(PromptImages(prompt), func(f string) bool { return !slices.Contains(named, f) })
}

// PromptImages are the image files text names, as resolved paths.
func PromptImages(text string) []string {
	var out []string
	for _, f := range promptImageFiles(text) {
		out = append(out, realPath(f.path))
	}
	return out
}

// realPath is p with links resolved, so two spellings of a file compare equal.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

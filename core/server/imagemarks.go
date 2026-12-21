package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// An image goes to a provider only when a person named its file. The text of
// a user message does not tell who wrote it: reminders, command files, hooks,
// other agents and the model (a thread's prompt) all write there, and a path
// a web page got into one of them must not send a private picture. So each
// prompt that may carry images is marked when it is sent, with the files it
// may carry, and inlineImages looks the mark up. The marks are saved beside
// the session, so a later turn or a restarted server reads history the same
// way. A prompt with no mark, as in sessions of v0.1.8 and older, attaches
// nothing new; images already stored in its history stay.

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
	mu sync.Mutex
	m  map[string]*imageMarks // by main session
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

// marksLocked loads session's marks once. e.marks.mu is held.
func (e *Toolnexus) marksLocked(session string) *imageMarks {
	if m := e.marks.m[session]; m != nil {
		return m
	}
	m := &imageMarks{}
	if path := promptSnapshotPath(e.root, session+".images"); path != "" {
		if b, err := os.ReadFile(path); err == nil && (json.Unmarshal(b, m) != nil || m.V != 1) {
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

// markImages lets prompt, exactly as sent under key, carry files.
func (e *Toolnexus) markImages(key, prompt string, files []string) {
	if len(files) == 0 {
		return
	}
	session := mainSession(key)
	e.marks.mu.Lock()
	defer e.marks.mu.Unlock()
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
	path := promptSnapshotPath(e.root, session+".images")
	if e.root == "" || path == "" {
		return
	}
	b, err := json.Marshal(m)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		if err = os.WriteFile(path+".tmp", b, 0o600); err == nil {
			err = os.Rename(path+".tmp", path)
		}
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("karyad: image marks: %v", err)
	}
}

// markedImages are the files the message text, stored under key, may carry.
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

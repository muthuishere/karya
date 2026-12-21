// Package transcript is the per-folder session store. It implements Toolnexus's
// ConversationStore (Get/Save) plus List/Delete/Flush.
//
// Layout under root, per session id:
//
//	<id>.jsonl          append-only log, one {"seq":n,"msg":...} per line, never rewritten
//	<id>.snapshot.json  active context after a compaction: {version,rev,base,messages}
//
// Get = snapshot.messages + log lines with seq >= base (whole log without a snapshot).
// Save appends when the messages extend the active list; anything else is a
// compaction: messages not yet in the log are appended first, then a new
// snapshot is written. A crash between the two leaves the old snapshot plus the
// new lines — complete, not duplicated.
//
// Durability: the log append happens on the call path; with SyncBackground the
// fsync runs after, so a process crash loses nothing and a power cut can lose
// the last append. Snapshots are always written temp+fsync+rename.
package transcript

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/muthuishere/karya/core/osfile"
)

type SyncMode string

const (
	SyncBackground SyncMode = "background" // default: fsync after the call returns
	SyncEvery      SyncMode = "every"      // fsync before Save returns
	SyncNone       SyncMode = "none"       // leave it to the OS
)

type Options struct {
	Sync SyncMode
	// Lock takes an exclusive OS lock on <root>/.lock for the store's life,
	// so a second process cannot write the same transcripts. Open fails with
	// ErrLocked while another holder is alive; the OS drops the lock when the
	// holder exits, so a crash never leaves it stale.
	Lock bool
}

// ErrLocked means another process holds the store's writer lock.
var ErrLocked = errors.New("transcript: store is locked by another process")

// Info mirrors toolnexus ConversationInfo, plus whether the last line was torn.
type Info struct {
	ID          string
	UpdatedAt   time.Time
	Interrupted bool
}

const snapshotVersion = 1

var idRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

const threadSep = "::thread::"

func validSimpleID(id string) bool { return id != "." && id != ".." && idRe.MatchString(id) }

func splitThreadID(id string) (sess, thr string, ok bool) {
	s, t, found := strings.Cut(id, threadSep)
	if !found || !validSimpleID(s) || !validSimpleID(t) {
		return "", "", false
	}
	return s, t, true
}

func validStoreID(id string) bool {
	if validSimpleID(id) {
		return true
	}
	_, _, ok := splitThreadID(id)
	return ok
}

type snapshot struct {
	Version  int   `json:"version"`
	Rev      int   `json:"rev"`
	Base     int   `json:"base"`
	Messages []any `json:"messages"`
}

type logLine struct {
	Seq int             `json:"seq"`
	Msg json.RawMessage `json:"msg"`
}

// session is the in-memory view of one id, loaded lazily on first touch.
type session struct {
	mu          sync.Mutex
	loaded      bool
	log         *os.File
	logLen      int
	logged      map[[32]byte]int // multiset of message hashes in the log
	active      [][32]byte       // hashes of the active context, in order
	rev         int
	interrupted bool

	flushMu  sync.Mutex
	flushing bool
	dirty    bool
	flushErr error
	idle     *sync.Cond
}

type Store struct {
	root string
	opts Options
	mu   sync.Mutex
	ss   map[string]*session
	lock *os.File
}

func Open(root string, opts Options) (*Store, error) {
	if opts.Sync == "" {
		opts.Sync = SyncBackground
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	st := &Store{root: root, opts: opts, ss: map[string]*session{}}
	if opts.Lock {
		f, err := lockFile(filepath.Join(root, ".lock"))
		if err != nil {
			return nil, err
		}
		st.lock = f
	}
	return st, nil
}

func (s *Store) logPath(id string) string {
	if sess, thr, ok := splitThreadID(id); ok {
		return filepath.Join(s.root, sess, "threads", thr+".jsonl")
	}
	return filepath.Join(s.root, id+".jsonl")
}

func (s *Store) snapPath(id string) string {
	if sess, thr, ok := splitThreadID(id); ok {
		return filepath.Join(s.root, sess, "threads", thr+".snapshot.json")
	}
	return filepath.Join(s.root, id+".snapshot.json")
}

func (s *Store) session(id string) (*session, error) {
	if !validStoreID(id) {
		return nil, fmt.Errorf("transcript: invalid id %q", id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ss := s.ss[id]
	if ss == nil {
		ss = &session{logged: map[[32]byte]int{}}
		ss.idle = sync.NewCond(&ss.flushMu)
		s.ss[id] = ss
	}
	return ss, nil
}

func hash(raw []byte) [32]byte { return sha256.Sum256(raw) }

// load reads the log and snapshot and returns the active messages.
// Caller holds ss.mu.
func (s *Store) load(id string, ss *session) ([]any, error) {
	ss.logLen, ss.logged, ss.active, ss.rev, ss.interrupted = 0, map[[32]byte]int{}, nil, 0, false
	var lines []json.RawMessage
	if b, err := os.ReadFile(s.logPath(id)); err == nil {
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 1<<20), 1<<30)
		for sc.Scan() {
			var l logLine
			if err := json.Unmarshal(sc.Bytes(), &l); err != nil || l.Seq != len(lines) {
				// A torn or out-of-order line ends the readable log: crash mid-append.
				ss.interrupted = true
				break
			}
			lines = append(lines, l.Msg)
		}
		if !ss.interrupted && len(b) > 0 && b[len(b)-1] != '\n' {
			ss.interrupted = true
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ss.logLen = len(lines)
	for _, m := range lines {
		ss.logged[hash(m)]++
	}

	var out []any
	base := 0
	if b, err := os.ReadFile(s.snapPath(id)); err == nil {
		var snap snapshot
		if err := json.Unmarshal(b, &snap); err != nil {
			return nil, fmt.Errorf("transcript: snapshot %s: %w", id, err)
		}
		if snap.Base > len(lines) {
			// The snapshot points past a torn log tail; it is still the active context.
			snap.Base = len(lines)
		}
		ss.rev, base = snap.Rev, snap.Base
		for _, m := range snap.Messages {
			raw, _ := json.Marshal(m)
			ss.active = append(ss.active, hash(raw))
			out = append(out, m)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, raw := range lines[base:] {
		var m any
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, err
		}
		ss.active = append(ss.active, hash(raw))
		out = append(out, m)
	}
	if ss.interrupted {
		// Rewrite nothing; new appends must not be glued onto a torn line.
		if err := s.cutTornTail(id, len(lines)); err != nil {
			return nil, err
		}
	}
	ss.loaded = true
	return out, nil
}

// cutTornTail truncates the log to its first n good lines so later appends start clean.
func (s *Store) cutTornTail(id string, n int) error {
	b, err := os.ReadFile(s.logPath(id))
	if err != nil {
		return err
	}
	off := 0
	for i := 0; i < n; i++ {
		off += bytes.IndexByte(b[off:], '\n') + 1
	}
	return os.Truncate(s.logPath(id), int64(off))
}

func (s *Store) Get(id string) ([]any, error) {
	ss, err := s.session(id)
	if err != nil {
		return nil, err
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return s.load(id, ss)
}

// Interrupted reports whether the log for id ended in a torn line when last loaded.
func (s *Store) Interrupted(id string) bool {
	ss, err := s.session(id)
	if err != nil {
		return false
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return ss.interrupted
}

func (s *Store) Save(id string, messages []any) error {
	ss, err := s.session(id)
	if err != nil {
		return err
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if !ss.loaded {
		if _, err := s.load(id, ss); err != nil {
			return err
		}
	}
	raws := make([][]byte, len(messages))
	hs := make([][32]byte, len(messages))
	for i, m := range messages {
		if raws[i], err = json.Marshal(m); err != nil {
			return err
		}
		hs[i] = hash(raws[i])
	}

	n := len(ss.active)
	if len(hs) >= n && (n == 0 || (hs[0] == ss.active[0] && hs[n-1] == ss.active[n-1])) {
		return s.appendLog(id, ss, raws[n:], hs[n:])
	}

	// Compaction: keep every message the log has not seen, then move the active view.
	seen := map[[32]byte]int{}
	var newRaws [][]byte
	var newHs [][32]byte
	for i, h := range hs {
		seen[h]++
		if seen[h] > ss.logged[h] {
			newRaws, newHs = append(newRaws, raws[i]), append(newHs, h)
		}
	}
	if err := s.appendLog(id, ss, newRaws, newHs); err != nil {
		return err
	}
	snap := snapshot{Version: snapshotVersion, Rev: ss.rev + 1, Base: ss.logLen, Messages: messages}
	if err := writeAtomic(s.snapPath(id), snap); err != nil {
		return err
	}
	ss.rev, ss.active = snap.Rev, hs
	return nil
}

// appendLog writes one line per message in a single write. Caller holds ss.mu.
func (s *Store) appendLog(id string, ss *session, raws [][]byte, hs [][32]byte) error {
	if len(raws) == 0 {
		return nil
	}
	if ss.log == nil {
		p := s.logPath(id)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		ss.log = f
	}
	var buf bytes.Buffer
	for i, raw := range raws {
		fmt.Fprintf(&buf, `{"seq":%d,"msg":`, ss.logLen+i)
		buf.Write(raw)
		buf.WriteString("}\n")
	}
	if _, err := ss.log.Write(buf.Bytes()); err != nil {
		return err
	}
	ss.logLen += len(raws)
	for _, h := range hs {
		ss.logged[h]++
	}
	ss.active = append(ss.active, hs...)
	switch s.opts.Sync {
	case SyncEvery:
		return ss.log.Sync()
	case SyncBackground:
		s.kickFlush(ss)
	}
	return nil
}

// kickFlush keeps at most one fsync in flight per session; a flush that starts
// after a write covers it.
func (s *Store) kickFlush(ss *session) {
	ss.flushMu.Lock()
	defer ss.flushMu.Unlock()
	ss.dirty = true
	if ss.flushing {
		return
	}
	ss.flushing = true
	f := ss.log
	go func() {
		for {
			ss.flushMu.Lock()
			if !ss.dirty {
				ss.flushing = false
				ss.idle.Broadcast()
				ss.flushMu.Unlock()
				return
			}
			ss.dirty = false
			ss.flushMu.Unlock()
			err := f.Sync()
			ss.flushMu.Lock()
			if err != nil && ss.flushErr == nil {
				ss.flushErr = err
			}
			ss.flushMu.Unlock()
		}
	}()
}

// Flush waits for background syncs of id and returns the first sync error since
// the last Flush.
func (s *Store) Flush(id string) error {
	ss, err := s.session(id)
	if err != nil {
		return err
	}
	ss.flushMu.Lock()
	defer ss.flushMu.Unlock()
	for ss.flushing {
		ss.idle.Wait()
	}
	err, ss.flushErr = ss.flushErr, nil
	return err
}

// Close flushes and closes every open log.
func (s *Store) Close() error {
	s.mu.Lock()
	ids := make([]string, 0, len(s.ss))
	for id := range s.ss {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	var first error
	for _, id := range ids {
		if err := s.Flush(id); err != nil && first == nil {
			first = err
		}
		ss, _ := s.session(id)
		ss.mu.Lock()
		if ss.log != nil {
			if err := ss.log.Close(); err != nil && first == nil {
				first = err
			}
			ss.log = nil
		}
		ss.mu.Unlock()
	}
	if s.lock != nil {
		s.lock.Close() // releases the OS lock
		s.lock = nil
	}
	return first
}

// List returns sessions newest first (ties by id). Continue picks List()[0],
// interrupted or not.
func (s *Store) List() ([]Info, error) {
	ents, err := os.ReadDir(s.root)
	if err != nil {
		return nil, err
	}
	var out []Info
	for _, e := range ents {
		id, ok := strings.CutSuffix(e.Name(), ".jsonl")
		if !ok || !idRe.MatchString(id) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		updated := fi.ModTime()
		if si, err := os.Stat(s.snapPath(id)); err == nil && si.ModTime().After(updated) {
			updated = si.ModTime()
		}
		out = append(out, Info{ID: id, UpdatedAt: updated, Interrupted: tornTail(s.logPath(id))})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func tornTail(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		return false
	}
	b := make([]byte, 1)
	f.ReadAt(b, fi.Size()-1)
	return b[0] != '\n'
}

// Delete removes the log and snapshot; a missing id is not an error.
func (s *Store) Delete(id string) error {
	ss, err := s.session(id)
	if err != nil {
		return err
	}
	s.Flush(id)
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if ss.log != nil {
		ss.log.Close()
		ss.log = nil
	}
	ss.loaded = false
	for _, p := range []string{s.logPath(id), s.snapPath(id)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func writeAtomic(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	if werr == nil {
		werr = f.Sync()
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = osfile.Rename(tmp, path)
	}
	if werr != nil {
		os.Remove(tmp)
	}
	return werr
}

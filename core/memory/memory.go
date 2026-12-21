// Package memory is Karya's document-store auto-memory: per-scope
// directories of small markdown files (each with frontmatter) and a
// MEMORY.md index of one-line pointers to them. The index is the only part
// that goes into a session's context; a file is read on demand.
//
// The package is pure storage and validation. It never calls a model and
// does not import the engine, so the CLI settings command can use it too.
//
// Relation to crossmem (core/server/crossmem.go): crossmem is a read-only,
// volatile bundle of what other coding agents recently did in the folder,
// regenerated from their session stores. This store is the opposite kind:
// durable, curated facts the agent chose to keep (preferences, decisions,
// where things live). The two complement each other; neither is written
// into the other, and the consolidation pass never reads the crossmem
// bundle.
package memory

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/muthuishere/karya/core/osfile"
)

// Caps. The index is what every session carries in context, so it is kept
// short; a memory file is meant to be read whole.
const (
	IndexFile      = "MEMORY.md"
	IndexMaxLines  = 200
	IndexMaxBytes  = 25_000
	RecallMaxBytes = 4096 // a file is refused above this, so recall never cuts one
	RecallMaxLines = 200
	HookMax        = 150
	TitleMax       = 100
	NameMax        = 80
	archiveDir     = "archive"
)

// Kinds of store.
const (
	KindProject = "project" // this folder, kept under ~/.karya (survives a re-clone, not committed)
	KindLocal   = "local"   // this folder on this machine only
	KindUser    = "user"    // the person, across every folder
	KindTeam    = "team"    // a mounted shared directory (machine settings only)
)

// UserScope is the user store's directory name. Project slugs never start
// with "@", so it cannot collide with one.
const UserScope = "@user"

// Types a memory may be tagged with. The tag helps the consolidation pass
// group related entries; it does not change how a memory is used.
var Types = []string{"preference", "fact", "decision", "pointer"}

// Store is one memory directory.
type Store struct {
	Name     string // project, local, user, or the mount's name
	Kind     string
	Dir      string
	ReadOnly bool
}

// Refusal is a write or read the store will not do, with a stable code the
// tools return to the model.
type Refusal struct {
	Code string // not_found, refused, read_only, bad_path, too_large, index_too_large, content_secret, version_conflict
	Msg  string
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Msg }

func refuse(code, format string, a ...any) error {
	return &Refusal{Code: code, Msg: fmt.Sprintf(format, a...)}
}

// Code is err's refusal code, or "error".
func Code(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return "error"
}

// Slug is the directory name for a project folder: a readable tail of the
// cleaned absolute path plus a short hash of the whole path, so two folders
// with the same tail never share memory. Only [A-Za-z0-9-], so it is safe on
// every filesystem.
func Slug(root string) string {
	abs, err := filepath.Abs(root)
	if err != nil {
		abs = root
	}
	abs = filepath.ToSlash(filepath.Clean(abs))
	var b strings.Builder
	dash := false
	for _, r := range abs {
		ok := r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9')
		if ok {
			b.WriteRune(r)
			dash = false
		} else if !dash {
			b.WriteByte('-')
			dash = true
		}
	}
	tail := strings.Trim(b.String(), "-")
	if len(tail) > 60 {
		tail = strings.TrimLeft(tail[len(tail)-60:], "-")
	}
	sum := sha256.Sum256([]byte(abs))
	if tail == "" {
		tail = "root"
	}
	return tail + "-" + hex.EncodeToString(sum[:4])
}

// Stores are the memory directories for folder root, in the order they are
// shown: project, local, user, then mounts from the machine settings.
func Stores(home, root string, s Settings) []Store {
	slug := Slug(root)
	base := filepath.Join(home, ".karya")
	out := []Store{
		{Name: KindProject, Kind: KindProject, Dir: filepath.Join(base, "agent-memory", slug), ReadOnly: s.ReadOnly},
		{Name: KindLocal, Kind: KindLocal, Dir: filepath.Join(base, "agent-memory-local", slug), ReadOnly: s.ReadOnly},
		{Name: KindUser, Kind: KindUser, Dir: filepath.Join(base, "agent-memory", UserScope), ReadOnly: s.ReadOnly},
	}
	for _, m := range s.Mounts {
		if m.Name == "" || m.Path == "" || nameTaken(out, m.Name) {
			continue
		}
		dir := m.Path
		if strings.HasPrefix(dir, "~/") {
			dir = filepath.Join(home, dir[2:])
		}
		if !filepath.IsAbs(dir) {
			continue // machine settings name absolute paths; anything else is ignored
		}
		out = append(out, Store{Name: m.Name, Kind: KindTeam, Dir: filepath.Clean(dir), ReadOnly: s.ReadOnly || m.ReadOnly})
	}
	return out
}

func nameTaken(ss []Store, n string) bool {
	for _, s := range ss {
		if s.Name == n {
			return true
		}
	}
	return false
}

// Find is the store named name ("" = project).
func Find(stores []Store, name string) (Store, error) {
	if name == "" {
		name = KindProject
	}
	for _, s := range stores {
		if s.Name == name {
			return s, nil
		}
	}
	names := make([]string, len(stores))
	for i, s := range stores {
		names[i] = s.Name
	}
	return Store{}, refuse("not_found", "no memory store %q (have: %s)", name, strings.Join(names, ", "))
}

var (
	validName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*\.md$`)
	continuation = regexp.MustCompile(`^(.+)-\d{1,2}\.md$`)
)

// checkName: a top-level markdown file name, not the index, not a
// continuation of an existing file (one topic, one file).
func (st Store) checkName(name string) error {
	if name == "" || len(name) > NameMax || !validName.MatchString(name) || strings.Contains(name, "..") {
		return refuse("bad_path", "%q: use a short top-level file name like topic-name.md (letters, digits, . _ -; at most %d characters)", name, NameMax)
	}
	if strings.EqualFold(name, IndexFile) {
		return refuse("bad_path", "%s is the index; Karya maintains it from each file's title and hook", IndexFile)
	}
	if m := continuation.FindStringSubmatch(name); m != nil {
		if _, err := os.Stat(filepath.Join(st.Dir, m[1]+".md")); err == nil {
			return refuse("bad_path", "%s would continue %s.md; update that file instead (keep one topic per file and under %d bytes)", name, m[1], RecallMaxBytes)
		}
	}
	return nil
}

// path is the file's path, refusing anything that resolves outside Dir.
func (st Store) path(name string) (string, error) {
	if err := st.checkName(name); err != nil {
		return "", err
	}
	p := filepath.Join(st.Dir, name)
	if fi, err := os.Lstat(p); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return "", refuse("bad_path", "%s is a symlink; memory files must be plain files", name)
	}
	return p, nil
}

// Entry is one memory file.
type Entry struct {
	File    string    `json:"file"`
	Title   string    `json:"title"`
	Hook    string    `json:"hook"`
	Type    string    `json:"type,omitempty"`
	Body    string    `json:"body"`
	Updated time.Time `json:"updatedAt"`
	Version string    `json:"version"`
	Cut     bool      `json:"cut,omitempty"` // recall stopped at the byte/line cap
}

// version is a content hash: what a write passes back to say "I am updating
// the copy I read".
func version(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:6])
}

// Read is one memory file, at most RecallMaxBytes / RecallMaxLines of it.
func (st Store) Read(name string) (Entry, error) {
	p, err := st.path(name)
	if err != nil {
		return Entry{}, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Entry{}, refuse("not_found", "%s has no %s", st.Name, name)
	}
	if err != nil {
		return Entry{}, err
	}
	en := parseEntry(name, b)
	if fi, err := os.Stat(p); err == nil {
		en.Updated = fi.ModTime().UTC()
	}
	en.Body, en.Cut = capText(en.Body, RecallMaxBytes, RecallMaxLines)
	return en, nil
}

// capText cuts s to n bytes (on a rune boundary) and lines lines.
func capText(s string, n, lines int) (string, bool) {
	cut := false
	if i := nthIndex(s, '\n', lines); i >= 0 {
		s, cut = s[:i], true
	}
	if len(s) > n {
		s = s[:n]
		for len(s) > 0 { // drop a rune the cut split
			if r, size := utf8.DecodeLastRuneInString(s); r != utf8.RuneError || size > 1 {
				break
			}
			s = s[:len(s)-1]
		}
		cut = true
	}
	return s, cut
}

func nthIndex(s string, c byte, n int) int {
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			n--
			if n == 0 {
				return i
			}
		}
	}
	return -1
}

// parseEntry reads the frontmatter (simple key: value lines) and the body.
func parseEntry(name string, b []byte) Entry {
	en := Entry{File: name, Version: version(b)}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	if rest, ok := strings.CutPrefix(s, "---\n"); ok {
		if fm, body, ok := strings.Cut(rest, "\n---\n"); ok {
			for _, line := range strings.Split(fm, "\n") {
				k, v, ok := strings.Cut(line, ":")
				if !ok {
					continue
				}
				v = strings.TrimSpace(v)
				switch strings.TrimSpace(k) {
				case "title":
					en.Title = v
				case "hook":
					en.Hook = v
				case "type":
					en.Type = v
				}
			}
			s = body
		}
	}
	en.Body = strings.TrimLeft(s, "\n")
	if en.Title == "" {
		en.Title = strings.TrimSuffix(name, ".md")
	}
	return en
}

// render is the file's bytes.
func render(en Entry) []byte {
	var b strings.Builder
	b.WriteString("---\n")
	fmt.Fprintf(&b, "title: %s\n", en.Title)
	fmt.Fprintf(&b, "hook: %s\n", en.Hook)
	if en.Type != "" {
		fmt.Fprintf(&b, "type: %s\n", en.Type)
	}
	fmt.Fprintf(&b, "updated: %s\n", en.Updated.UTC().Format(time.RFC3339))
	b.WriteString("---\n\n")
	b.WriteString(strings.TrimSpace(en.Body))
	b.WriteString("\n")
	return []byte(b.String())
}

// Write is a create or update of one memory.
type Write struct {
	File    string
	Title   string
	Hook    string
	Type    string
	Body    string
	Version string // optional: refuse when the file changed since this version was read
}

// SecretCheck reports whether s holds a secret value; the caller adds the
// values it knows (the provider key) to the built-in patterns.
type SecretCheck func(s string) bool

// locks serialise writers to one directory within this process; files are
// replaced by rename, so a reader never sees half a file.
var locks sync.Map

func (st Store) lock() func() {
	m, _ := locks.LoadOrStore(st.Dir, &sync.Mutex{})
	mu := m.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// validate checks one entry for writing and returns its bytes.
func (st Store) validate(en Entry, secret SecretCheck) ([]byte, error) {
	if err := st.checkName(en.File); err != nil {
		return nil, err
	}
	en.Title = strings.TrimSpace(en.Title)
	en.Hook = strings.TrimSpace(en.Hook)
	switch {
	case en.Title == "" || strings.ContainsAny(en.Title, "\r\n[]") || len(en.Title) > TitleMax:
		return nil, refuse("refused", "%s: title must be one line, at most %d characters, no brackets", en.File, TitleMax)
	case en.Hook == "" || strings.ContainsAny(en.Hook, "\r\n") || len(en.Hook) > HookMax:
		return nil, refuse("refused", "%s: hook must be one line of at most %d characters saying when this memory matters", en.File, HookMax)
	case strings.TrimSpace(en.Body) == "":
		return nil, refuse("refused", "%s: body is empty", en.File)
	}
	if en.Type != "" && !validType(en.Type) {
		return nil, refuse("refused", "%s: type must be one of %s", en.File, strings.Join(Types, ", "))
	}
	all := en.Title + "\n" + en.Hook + "\n" + en.Body
	if LooksSecret(all) || (secret != nil && secret(all)) {
		return nil, refuse("content_secret", "%s looks like it holds a secret value (key, token, password, private key). Store a reference instead (sec:NAME, env:NAME, or where it lives), never the value", en.File)
	}
	b := render(en)
	if len(b) > RecallMaxBytes || strings.Count(string(b), "\n") > RecallMaxLines {
		return nil, refuse("too_large", "%s is %d bytes; keep a memory under %d bytes and %d lines (split unrelated topics into separate files)", en.File, len(b), RecallMaxBytes, RecallMaxLines)
	}
	return b, nil
}

func validType(t string) bool {
	for _, x := range Types {
		if t == x {
			return true
		}
	}
	return false
}

// Save writes one memory and its index pointer. Nothing is written when any
// check fails (including the index cap).
func (st Store) Save(w Write, secret SecretCheck, now time.Time) (Entry, error) {
	if st.ReadOnly {
		return Entry{}, refuse("read_only", "the %s memory store is read-only", st.Name)
	}
	unlock := st.lock()
	defer unlock()
	p, err := st.path(w.File)
	if err != nil {
		return Entry{}, err
	}
	en := Entry{File: w.File, Title: strings.TrimSpace(w.Title), Hook: strings.TrimSpace(w.Hook), Type: w.Type, Body: w.Body, Updated: now}
	b, err := st.validate(en, secret)
	if err != nil {
		return Entry{}, err
	}
	if old, err := os.ReadFile(p); err == nil {
		if w.Version != "" && version(old) != w.Version {
			return Entry{}, refuse("version_conflict", "%s changed since version %s (now %s); read it again and merge", w.File, w.Version, version(old))
		}
	} else if w.Version != "" {
		return Entry{}, refuse("version_conflict", "%s no longer exists", w.File)
	}
	idx, err := st.indexWith(en)
	if err != nil {
		return Entry{}, err
	}
	if err := os.MkdirAll(st.Dir, 0o700); err != nil {
		return Entry{}, err
	}
	if err := writeAtomic(p, b); err != nil {
		return Entry{}, err
	}
	if err := writeAtomic(filepath.Join(st.Dir, IndexFile), idx); err != nil {
		return Entry{}, err
	}
	st.bumpWrites()
	en.Version = version(b)
	return en, nil
}

// Forget moves a memory to archive/ and drops its index pointer.
func (st Store) Forget(name string, now time.Time) error {
	if st.ReadOnly {
		return refuse("read_only", "the %s memory store is read-only", st.Name)
	}
	unlock := st.lock()
	defer unlock()
	p, err := st.path(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(p); err != nil {
		return refuse("not_found", "%s has no %s", st.Name, name)
	}
	lines := st.indexLines()
	kept := lines[:0]
	for _, l := range lines {
		if f, ok := pointerFile(l); ok && f == name {
			continue
		}
		kept = append(kept, l)
	}
	if err := st.archive(name, now.UTC().Format("20060102-150405")); err != nil {
		return err
	}
	st.bumpWrites()
	return writeAtomic(filepath.Join(st.Dir, IndexFile), joinLines(kept))
}

// archive moves name into archive/<stamp>/.
func (st Store) archive(name, stamp string) error {
	dir := filepath.Join(st.Dir, archiveDir, stamp)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return osfile.Rename(filepath.Join(st.Dir, name), filepath.Join(dir, name))
}

var pointer = regexp.MustCompile(`^\s*[-*]\s+\[[^\]]*\]\(([^)\s]+)\)`)

// pointerFile is the file an index line points to.
func pointerFile(line string) (string, bool) {
	m := pointer.FindStringSubmatch(line)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// PointerLine is en's index line.
func PointerLine(en Entry) string {
	return fmt.Sprintf("- [%s](%s) — %s", en.Title, en.File, en.Hook)
}

// readIndex is MEMORY.md's bytes; a symlink or other non-regular file is
// ignored, so a shared mount cannot pull an arbitrary file into the prompt.
func (st Store) readIndex() ([]byte, error) {
	p := filepath.Join(st.Dir, IndexFile)
	fi, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", p)
	}
	return os.ReadFile(p)
}

func (st Store) indexLines() []string {
	b, err := st.readIndex()
	if err != nil {
		return nil
	}
	var out []string
	sc := bufio.NewScanner(strings.NewReader(strings.ReplaceAll(string(b), "\r\n", "\n")))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	return out
}

// indexWith is the index with en's pointer replaced (or appended), refused
// when it would pass the caps.
func (st Store) indexWith(en Entry) ([]byte, error) {
	lines := st.indexLines()
	line := PointerLine(en)
	done := false
	for i, l := range lines {
		if f, ok := pointerFile(l); ok && f == en.File {
			lines[i], done = line, true
		}
	}
	if !done {
		lines = append(lines, line)
	}
	b := joinLines(lines)
	if err := checkIndex(b); err != nil {
		return nil, err
	}
	return b, nil
}

func checkIndex(b []byte) error {
	n := strings.Count(string(b), "\n")
	if n > IndexMaxLines || len(b) > IndexMaxBytes {
		return refuse("index_too_large", "the index would be %d lines / %d bytes (caps %d / %d). Merge related memories or forget stale ones first", n, len(b), IndexMaxLines, IndexMaxBytes)
	}
	return nil
}

func joinLines(lines []string) []byte {
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// Index is the store's MEMORY.md within the caps ("" when none).
func (st Store) Index() string {
	b, err := st.readIndex()
	if err != nil {
		return ""
	}
	s, cut := capText(strings.TrimSpace(string(b)), IndexMaxBytes, IndexMaxLines)
	if cut {
		s += "\n…(index cut at the cap; consolidate this store)"
	}
	return s
}

// Entries are every top-level memory file, sorted by name.
func (st Store) Entries() ([]Entry, error) {
	des, err := os.ReadDir(st.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, d := range des {
		n := d.Name()
		if !d.Type().IsRegular() || !strings.HasSuffix(n, ".md") || strings.EqualFold(n, IndexFile) || !validName.MatchString(n) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(st.Dir, n))
		if err != nil {
			continue
		}
		en := parseEntry(n, b)
		if fi, err := d.Info(); err == nil {
			en.Updated = fi.ModTime().UTC()
		}
		out = append(out, en)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].File < out[j].File })
	return out, nil
}

// Lint lists what is wrong with the store: pointers to missing files, files
// the index does not name, continuation files, an index over the caps.
func (st Store) Lint() []string {
	var out []string
	ens, _ := st.Entries()
	have := map[string]bool{}
	for _, en := range ens {
		have[en.File] = true
	}
	named := map[string]bool{}
	for _, l := range st.indexLines() {
		if f, ok := pointerFile(l); ok {
			named[f] = true
			if !have[f] {
				out = append(out, "index points to missing "+f)
			}
		}
	}
	for _, en := range ens {
		if !named[en.File] {
			out = append(out, en.File+" is not in the index")
		}
		if m := continuation.FindStringSubmatch(en.File); m != nil && have[m[1]+".md"] {
			out = append(out, en.File+" continues "+m[1]+".md; merge them")
		}
	}
	if b, err := st.readIndex(); err == nil {
		if err := checkIndex(b); err != nil {
			out = append(out, err.Error())
		}
	}
	return out
}

// writeAtomic writes b to p (0600) through a temp file and a rename.
func writeAtomic(p string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(b)
	cerr := tmp.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(name, 0o600)
	}
	if werr == nil {
		werr = osfile.Rename(name, p)
	}
	if werr != nil {
		os.Remove(name)
	}
	return werr
}

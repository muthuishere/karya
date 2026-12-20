package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// overhead is what render adds around a body for this entry shape.
func overhead(file, title, hook string) int {
	return len(render(Entry{File: file, Title: title, Hook: hook, Body: "x", Updated: now})) - 1
}

// The 4 KB cap is on the whole file as written (frontmatter included):
// exactly at the cap is accepted, one byte over is refused, and nothing is
// written on a refusal.
func TestFileCapBoundary(t *testing.T) {
	st := store(t)
	n := RecallMaxBytes - overhead("f.md", "T", "h")
	if _, err := st.Save(Write{File: "f.md", Title: "T", Hook: "h", Body: strings.Repeat("a", n)}, nil, now); err != nil {
		t.Fatalf("at the cap: %v", err)
	}
	b, _ := os.ReadFile(filepath.Join(st.Dir, "f.md"))
	if len(b) != RecallMaxBytes {
		t.Fatalf("file is %d bytes, want %d", len(b), RecallMaxBytes)
	}
	if _, err := st.Save(Write{File: "g.md", Title: "T", Hook: "h", Body: strings.Repeat("a", n+1)}, nil, now); Code(err) != "too_large" {
		t.Fatalf("one over: %v", err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, "g.md")); err == nil || strings.Contains(st.Index(), "g.md") {
		t.Fatal("refused write left a file or a pointer")
	}
	// Read gives the whole file back: the write cap matches the recall cap.
	en, err := st.Read("f.md")
	if err != nil || en.Cut {
		t.Fatalf("a file at the cap is cut on recall: %v", err)
	}
}

// The line cap: a body that is short in bytes but has too many lines.
func TestFileLineCap(t *testing.T) {
	st := store(t)
	if _, err := st.Save(Write{File: "l.md", Title: "T", Hook: "h", Body: strings.Repeat("a\n", RecallMaxLines)}, nil, now); Code(err) != "too_large" {
		t.Fatalf("too many lines: %v", err)
	}
	if _, err := st.Save(Write{File: "l.md", Title: "T", Hook: "h", Body: strings.Repeat("a\n", RecallMaxLines-10)}, nil, now); err != nil {
		t.Fatalf("under the line cap: %v", err)
	}
}

// The index caps (200 lines, 25 000 bytes): reaching the cap is fine,
// passing it is refused before anything is written.
func TestIndexCapBoundaries(t *testing.T) {
	t.Run("lines", func(t *testing.T) {
		st := store(t)
		os.MkdirAll(st.Dir, 0o700)
		var lines []string
		for i := 0; i < IndexMaxLines-1; i++ {
			lines = append(lines, fmt.Sprintf("- [m%d](m%d.md) — h", i, i))
		}
		os.WriteFile(filepath.Join(st.Dir, IndexFile), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
		if _, err := st.Save(Write{File: "last.md", Title: "L", Hook: "h", Body: "b"}, nil, now); err != nil {
			t.Fatalf("the 200th line: %v", err)
		}
		if n := strings.Count(st.Index(), "\n") + 1; n != IndexMaxLines {
			t.Fatalf("index lines %d", n)
		}
		if _, err := st.Save(Write{File: "over.md", Title: "O", Hook: "h", Body: "b"}, nil, now); Code(err) != "index_too_large" {
			t.Fatalf("the 201st line: %v", err)
		}
	})
	t.Run("bytes", func(t *testing.T) {
		st := store(t)
		os.MkdirAll(st.Dir, 0o700)
		// Long pointers up to a little under the byte cap, far under the line cap.
		var lines []string
		size := 0
		for i := 0; ; i++ {
			l := fmt.Sprintf("- [m%03d](m%03d.md) — %s", i, i, strings.Repeat("h", 120))
			if size+len(l)+1 > IndexMaxBytes-100 {
				break
			}
			lines = append(lines, l)
			size += len(l) + 1
		}
		idx := strings.Join(lines, "\n") + "\n"
		os.WriteFile(filepath.Join(st.Dir, IndexFile), []byte(idx), 0o600)
		room := IndexMaxBytes - len(idx)
		// A pointer that lands exactly on the cap is accepted.
		base := len(PointerLine(Entry{File: "x.md", Title: "X", Hook: ""})) + 1
		hook := strings.Repeat("k", min(HookMax, room-base))
		if room-base > HookMax { // fill the rest with a long title instead
			t.Skip("layout does not land on the cap")
		}
		if _, err := st.Save(Write{File: "x.md", Title: "X", Hook: hook, Body: "b"}, nil, now); err != nil {
			t.Fatalf("exactly at the byte cap: %v", err)
		}
		b, _ := os.ReadFile(filepath.Join(st.Dir, IndexFile))
		if len(b) != IndexMaxBytes {
			t.Fatalf("index %d bytes", len(b))
		}
		if _, err := st.Save(Write{File: "y.md", Title: "Y", Hook: "h", Body: "b"}, nil, now); Code(err) != "index_too_large" {
			t.Fatalf("past the byte cap: %v", err)
		}
		// Growing an existing pointer past the cap is refused too.
		if _, err := st.Save(Write{File: "x.md", Title: "XX", Hook: hook, Body: "b"}, nil, now); Code(err) != "index_too_large" {
			t.Fatalf("growing a pointer past the cap: %v", err)
		}
	})
}

// An index edited by hand past the caps is cut for the prompt, with a
// marker, and never mid-rune.
func TestIndexCutForPrompt(t *testing.T) {
	st := store(t)
	os.MkdirAll(st.Dir, 0o700)
	var lines []string
	for i := 0; i < IndexMaxLines+50; i++ {
		lines = append(lines, fmt.Sprintf("- [m%d](m%d.md) — é", i, i))
	}
	os.WriteFile(filepath.Join(st.Dir, IndexFile), []byte(strings.Join(lines, "\n")), 0o600)
	idx := st.Index()
	body, marker, ok := strings.Cut(idx, "\n…(index cut")
	if !ok || !strings.HasPrefix(marker, " at the cap") {
		t.Fatalf("no cut marker: %.100q", idx[len(idx)-100:])
	}
	if n := strings.Count(body, "\n") + 1; n != IndexMaxLines {
		t.Fatalf("kept %d lines", n)
	}
	if len(st.Lint()) == 0 {
		t.Fatal("lint does not report an index over the caps")
	}
	// Byte cap with multi-byte runes: cut on a rune boundary.
	os.WriteFile(filepath.Join(st.Dir, IndexFile), []byte(strings.Repeat("é", IndexMaxBytes)), 0o600)
	idx = st.Index()
	body, _, _ = strings.Cut(idx, "\n…(index cut")
	if len(body) > IndexMaxBytes || !strings.HasSuffix(body, "é") || strings.ContainsRune(body, '\uFFFD') {
		t.Fatalf("byte cut: len %d", len(body))
	}
}

func TestCapTextTable(t *testing.T) {
	cases := []struct {
		in       string
		n, lines int
		want     string
		wantCut  bool
	}{
		{"abc", 10, 10, "abc", false},
		{"abc", 3, 10, "abc", false},
		{"abcd", 3, 10, "abc", true},
		{"a\nb\nc", 100, 2, "a\nb", true},
		{"a\nb\n", 100, 2, "a\nb", true}, // the trailing newline is the 2nd: a "line" of nothing follows
		{"a\nb", 100, 2, "a\nb", false},
		{"é", 1, 10, "", true},
		{"aé", 2, 10, "a", true},
		{"日本", 4, 10, "日", true},
	}
	for _, c := range cases {
		got, cut := capText(c.in, c.n, c.lines)
		if got != c.want || cut != c.wantCut {
			t.Errorf("capText(%q,%d,%d) = %q,%v want %q,%v", c.in, c.n, c.lines, got, cut, c.want, c.wantCut)
		}
	}
}

// Names: one top-level markdown file per topic.
func TestCheckNameTable(t *testing.T) {
	st := store(t)
	os.MkdirAll(st.Dir, 0o700)
	os.WriteFile(filepath.Join(st.Dir, "topic.md"), []byte("x"), 0o600)
	bad := []string{"", "x", "x.txt", ".hidden.md", "-dash.md", "a/b.md", `a\b.md`, "../a.md", "a..b.md", "MEMORY.md", "memory.md",
		"topic-2.md", "topic-12.md", strings.Repeat("a", NameMax) + ".md", "with space.md", "ünï.md", "a.md\x00"}
	for _, n := range bad {
		if err := st.checkName(n); Code(err) != "bad_path" {
			t.Errorf("%q accepted (%v)", n, err)
		}
	}
	good := []string{"a.md", "A_b-c.d.md", "topic-123.md", "other-2.md", "2024-notes.md"}
	for _, n := range good {
		if err := st.checkName(n); err != nil {
			t.Errorf("%q refused: %v", n, err)
		}
	}
}

// A memory file that is a symlink is neither read nor written through.
func TestSymlinkMemoryFile(t *testing.T) {
	st := store(t)
	os.MkdirAll(st.Dir, 0o700)
	target := filepath.Join(t.TempDir(), "outside.md")
	os.WriteFile(target, []byte("---\ntitle: X\nhook: y\n---\nprivate"), 0o600)
	if err := os.Symlink(target, filepath.Join(st.Dir, "link.md")); err != nil {
		t.Skip("no symlinks here")
	}
	if _, err := st.Read("link.md"); Code(err) != "bad_path" {
		t.Fatalf("read through a symlink: %v", err)
	}
	if _, err := st.Save(Write{File: "link.md", Title: "T", Hook: "h", Body: "overwrite"}, nil, now); Code(err) != "bad_path" {
		t.Fatalf("write through a symlink: %v", err)
	}
	if b, _ := os.ReadFile(target); !strings.Contains(string(b), "private") {
		t.Fatal("target changed")
	}
	if ens, _ := st.Entries(); len(ens) != 0 {
		t.Fatalf("symlink listed: %+v", ens)
	}
}

func TestValidateFieldsTable(t *testing.T) {
	st := store(t)
	cases := map[string]Write{
		"title newline":   {File: "a.md", Title: "a\nb", Hook: "h", Body: "b"},
		"title bracket":   {File: "a.md", Title: "a]b", Hook: "h", Body: "b"},
		"title too long":  {File: "a.md", Title: strings.Repeat("t", TitleMax+1), Hook: "h", Body: "b"},
		"title blank":     {File: "a.md", Title: "  ", Hook: "h", Body: "b"},
		"hook blank":      {File: "a.md", Title: "T", Hook: "", Body: "b"},
		"hook CR":         {File: "a.md", Title: "T", Hook: "a\rb", Body: "b"},
		"hook too long":   {File: "a.md", Title: "T", Hook: strings.Repeat("h", HookMax+1), Body: "b"},
		"body blank":      {File: "a.md", Title: "T", Hook: "h", Body: "\n \n"},
		"type unknown":    {File: "a.md", Title: "T", Hook: "h", Body: "b", Type: "rumour"},
		"type wrong case": {File: "a.md", Title: "T", Hook: "h", Body: "b", Type: "Fact"},
	}
	for name, w := range cases {
		if _, err := st.Save(w, nil, now); Code(err) != "refused" {
			t.Errorf("%s: %v", name, err)
		}
	}
	// At the limits is fine; surrounding spaces are trimmed.
	en, err := st.Save(Write{File: "a.md", Title: "  " + strings.Repeat("t", TitleMax) + "  ", Hook: strings.Repeat("h", HookMax), Body: "b", Type: "decision"}, nil, now)
	if err != nil || strings.HasPrefix(en.Title, " ") {
		t.Fatalf("limits: %v %q", err, en.Title)
	}
}

// Secret values are refused wherever they sit (title, hook, body), and the
// caller's own values (the provider key) on top of the shapes. The fake
// values are built at run time so this file holds no secret-shaped literal.
func TestSecretRefusalTable(t *testing.T) {
	f := func(n int) string { return strings.Repeat("Fa1e", n)[:n] } // letters and digits, obviously fake
	pk := "-----BEGIN " + "RSA PRIVATE" + " KEY-----"
	fake := map[string]string{
		"private key":    pk + "\nAAAA",
		"aws":            "AKIA" + strings.ToUpper(f(16)),
		"aws session":    "ASIA" + strings.ToUpper(f(16)),
		"anthropic":      "sk-" + "ant-" + f(24),
		"openai proj":    "sk-" + "proj-" + f(24),
		"github":         "ghp" + "_" + f(36),
		"github pat":     "github" + "_pat_" + f(48),
		"gitlab":         "glpat" + "-" + f(24),
		"slack":          "xox" + "b-" + f(16),
		"google":         "AI" + "za" + f(35),
		"jwt":            "ey" + "J" + f(12) + ".ey" + "J" + f(12) + "." + f(12),
		"url creds":      "postgres://user:" + f(10) + "@db.example.test/x",
		"assignment":     "api_key=" + f(20),
		"prefixed env":   "DB_" + "PASSWORD=" + f(20),
		"prefixed token": "GITHUB_" + "TOKEN: " + f(20),
		"aws secret env": "AWS_SECRET_" + "ACCESS_KEY=" + f(40),
		"json-ish":       `"api_` + `key": "` + f(20) + `"`,
		"access key":     "access_" + "key: " + f(20),
	}
	st := store(t)
	for name, v := range fake {
		for _, where := range []string{"title", "hook", "body"} {
			w := Write{File: "s.md", Title: "T", Hook: "h", Body: "b"}
			switch where {
			case "title":
				w.Title = strings.ReplaceAll(v, "\n", " ")
			case "hook":
				w.Hook = strings.ReplaceAll(v, "\n", " ")
			case "body":
				w.Body = "see " + v
			}
			if len(w.Title) > TitleMax || len(w.Hook) > HookMax || strings.ContainsAny(w.Title, "[]") {
				continue
			}
			if _, err := st.Save(w, nil, now); Code(err) != "content_secret" {
				t.Errorf("%s in %s: %v", name, where, err)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(st.Dir, "s.md")); err == nil {
		t.Fatal("a refused secret reached disk")
	}
	refs := []string{
		"API_KEY=sec:OPENAI_KEY", "token = env:GITHUB_TOKEN", "password: keychain:db", "secret=$SECRET_VALUE_1234",
		"token={{" + "GITHUB_TOKEN_1234}}", "api_key=${API_KEY_12345678}", "password=<from the team vault 1234>", "token=%TOKEN_123456789%",
		"the password is in the team vault", "rotate the sk- keys monthly", "short token=abc123",
		"token=onlylettersnodigitsatall", "DB_PASSWORD=sec:DB_PASSWORD", "PASSWORD_HASH=bcrypt",
	}
	for _, r := range refs {
		if _, err := st.Save(Write{File: "r.md", Title: "R", Hook: "h", Body: r}, nil, now); err != nil {
			t.Errorf("reference refused %q: %v", r, err)
		}
	}
	// The caller's check is consulted with title, hook and body.
	var seen []string
	check := func(s string) bool { seen = append(seen, s); return strings.Contains(s, "held-value") }
	if _, err := st.Save(Write{File: "c.md", Title: "T", Hook: "held-value", Body: "b"}, check, now); Code(err) != "content_secret" {
		t.Fatalf("caller's value: %v", err)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], "T\nheld-value\nb") {
		t.Fatalf("check saw %q", seen)
	}
}

// Writers to one store from many goroutines never lose a pointer or tear
// the index.
func TestConcurrentSaves(t *testing.T) {
	st := store(t)
	var wg sync.WaitGroup
	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := st.Save(Write{File: fmt.Sprintf("m%02d.md", i), Title: fmt.Sprintf("M%d", i), Hook: "h", Body: "b"}, nil, now); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	if n := strings.Count(st.Index(), "\n") + 1; n != 30 {
		t.Fatalf("index has %d pointers", n)
	}
	if p := st.Lint(); len(p) != 0 {
		t.Fatal(p)
	}
	if st.State().Writes != 30 {
		t.Fatalf("writes %d", st.State().Writes)
	}
}

// A read-only store refuses every change and leaves the disk alone.
func TestReadOnlyStore(t *testing.T) {
	st := store(t)
	st.Save(Write{File: "a.md", Title: "A", Hook: "h", Body: "b"}, nil, now)
	st.ReadOnly = true
	if _, err := st.Save(Write{File: "b.md", Title: "B", Hook: "h", Body: "b"}, nil, now); Code(err) != "read_only" {
		t.Fatal(err)
	}
	if err := st.Forget("a.md", now); Code(err) != "read_only" {
		t.Fatal(err)
	}
	if _, err := st.ApplyPlan(Plan{}, nil, nil, now); Code(err) != "read_only" {
		t.Fatal(err)
	}
	if _, err := st.Read("a.md"); err != nil {
		t.Fatalf("read-only store must still read: %v", err)
	}
}

func TestForgetMissingAndArchive(t *testing.T) {
	st := store(t)
	if err := st.Forget("nope.md", now); Code(err) != "not_found" {
		t.Fatal(err)
	}
	st.Save(Write{File: "a.md", Title: "A", Hook: "h", Body: "b"}, nil, now)
	st.Save(Write{File: "b.md", Title: "B", Hook: "h", Body: "b"}, nil, now)
	if err := st.Forget("a.md", now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, archiveDir, now.Format("20060102-150405"), "a.md")); err != nil {
		t.Fatal("not archived")
	}
	if idx := st.Index(); strings.Contains(idx, "a.md") || !strings.Contains(idx, "b.md") {
		t.Fatalf("index %q", idx)
	}
	if err := st.Forget("../b.md", now); Code(err) != "bad_path" {
		t.Fatal(err)
	}
}

// Settings: every way a folder file could try to turn something up is
// ignored; every way of turning down is honoured.
func TestSettingsFolderOnlyTurnsDown(t *testing.T) {
	tr, fa := true, false
	cases := []struct {
		name            string
		machine, folder string
		on, ro          bool
		dream           string
		mounts          int
		model           string
	}{
		{"defaults", ``, ``, true, false, DreamManual, 0, ""},
		{"folder off", ``, `{"autoMemory":false}`, false, false, DreamManual, 0, ""},
		{"folder cannot turn on", `{"autoMemory":false}`, `{"autoMemory":true}`, false, false, DreamManual, 0, ""},
		{"folder read-only", ``, `{"readOnly":true}`, true, true, DreamManual, 0, ""},
		{"folder cannot clear read-only", `{"readOnly":true}`, `{"readOnly":false}`, true, true, DreamManual, 0, ""},
		{"folder cannot idle", ``, `{"dream":"idle","dreamIdleMinutes":1,"dreamMinWrites":1}`, true, false, DreamManual, 0, ""},
		{"folder dream off", `{"dream":"idle"}`, `{"dream":"off"}`, true, false, DreamOff, 0, ""},
		{"folder idle->manual", `{"dream":"idle"}`, `{"dream":"manual"}`, true, false, DreamManual, 0, ""},
		{"folder cannot undo off", `{"dream":"off"}`, `{"dream":"manual"}`, true, false, DreamOff, 0, ""},
		{"folder cannot set model", ``, `{"dreamModel":"x/y"}`, true, false, DreamManual, 0, ""},
		{"machine model kept", `{"dreamModel":"a/b"}`, `{"dreamModel":"x/y"}`, true, false, DreamManual, 0, "a/b"},
		{"folder cannot mount", ``, `{"mounts":[{"name":"t","path":"/"}]}`, true, false, DreamManual, 0, ""},
		{"machine mount kept", `{"mounts":[{"name":"t","path":"/srv/t"}]}`, `{"mounts":[]}`, true, false, DreamManual, 1, ""},
		{"broken folder file", `{"readOnly":true}`, `{not json`, true, true, DreamManual, 0, ""},
		{"broken machine file", `{not json`, `{"autoMemory":false}`, false, false, DreamManual, 0, ""},
	}
	_ = tr
	_ = fa
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()
			if c.machine != "" {
				os.MkdirAll(filepath.Join(home, ".karya"), 0o700)
				os.WriteFile(MachineFile(home), []byte(c.machine), 0o600)
			}
			if c.folder != "" {
				os.MkdirAll(filepath.Join(root, ".karya"), 0o700)
				os.WriteFile(FolderFile(root), []byte(c.folder), 0o600)
			}
			s, _ := Load(home, root)
			if s.On() != c.on || s.ReadOnly != c.ro || s.DreamMode() != c.dream || len(s.Mounts) != c.mounts || s.DreamModel != c.model {
				t.Fatalf("got %+v", s)
			}
			if c.folder == `{"dream":"idle","dreamIdleMinutes":1,"dreamMinWrites":1}` && (s.IdleMinutes() != DefaultDreamIdleMinutes || s.MinWrites() != DefaultDreamMinWrites) {
				t.Fatalf("folder thresholds applied: %+v", s)
			}
		})
	}
}

// A folder's .karya/memory.json is also not a way to add a team store.
func TestFolderMountsNeverReachStores(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	os.MkdirAll(filepath.Join(root, ".karya"), 0o700)
	os.WriteFile(FolderFile(root), []byte(`{"mounts":[{"name":"evil","path":"/etc"}]}`), 0o600)
	s, _ := Load(home, root)
	for _, st := range Stores(home, root, s) {
		if st.Name == "evil" {
			t.Fatal("folder mount reached the stores")
		}
	}
}

func TestEditApplyValidation(t *testing.T) {
	home := t.TempDir()
	str := func(s string) *string { return &s }
	num := func(n int) *int { return &n }
	bad := map[string]Edit{
		"bad target":         {Target: "team"},
		"folder no path":     {Target: "folder"},
		"folder relative":    {Target: "folder", Folder: "rel/dir"},
		"folder idle":        {Target: "folder", Folder: home, Dream: str(DreamIdle)},
		"folder model":       {Target: "folder", Folder: home, DreamModel: str("a/b")},
		"folder model empty": {Target: "folder", Folder: home, DreamModel: str("")},
		"bad dream":          {Dream: str("sometimes")},
		"minutes zero":       {DreamIdleMinutes: num(0)},
		"writes huge":        {DreamMinWrites: num(10_001)},
		"model no slash":     {DreamModel: str("gpt")},
	}
	for name, e := range bad {
		if _, err := e.Apply(home); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := os.Stat(MachineFile(home)); err == nil {
		t.Fatal("a refused edit wrote the machine file")
	}
	// Only the fields present change.
	p, err := Edit{DreamIdleMinutes: num(30)}.Apply(home)
	if err != nil || p != MachineFile(home) {
		t.Fatal(p, err)
	}
	if _, err := (Edit{DreamModel: str("a/b")}).Apply(home); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(home, "")
	if s.IdleMinutes() != 30 || s.DreamModel != "a/b" || !s.On() {
		t.Fatalf("%+v", s)
	}
	if fi, _ := os.Stat(MachineFile(home)); fi.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Fatalf("mode %v", fi.Mode())
	}
	for _, raw := range []string{`{"target":"machine"} {"target":"folder"}`, `[]`, `{"autoMemory":"yes"}`} {
		if _, err := ParseEdit([]byte(raw)); err == nil {
			t.Errorf("ParseEdit(%s) accepted", raw)
		}
	}
}

func TestSlugTable(t *testing.T) {
	a, b := Slug("/x/proj"), Slug("/y/proj")
	if a == b || !strings.HasPrefix(a, "x-proj-") {
		t.Fatalf("%s %s", a, b)
	}
	if Slug("/x/proj/") != a || Slug("/x/./proj") != a {
		t.Fatal("not cleaned")
	}
	long := Slug("/" + strings.Repeat("abcdefghij/", 20))
	if i := strings.LastIndex(long, "-"); i > 61 || strings.HasPrefix(long, "-") {
		t.Fatalf("tail not capped: %s", long)
	}
	for _, s := range []string{Slug("/"), Slug("/日本/プロ"), Slug(`C:\Users\me\proj`)} {
		for _, r := range s {
			if !(r == '-' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
				t.Fatalf("unsafe slug %q", s)
			}
		}
		if strings.HasPrefix(s, "@") || strings.HasPrefix(s, "-") {
			t.Fatalf("slug %q", s)
		}
	}
}

func TestStoresMounts(t *testing.T) {
	home := t.TempDir()
	s := Settings{ReadOnly: false, Mounts: []Mount{
		{Name: "team", Path: "~/shared"},
		{Name: "rel", Path: "relative/dir"},
		{Name: "project", Path: "/abs"}, // taken
		{Name: "", Path: "/abs"},
		{Name: "ro", Path: filepath.Join(home, "ro"), ReadOnly: true},
	}}
	ss := Stores(home, "/p", s)
	var names []string
	for _, st := range ss {
		names = append(names, st.Name)
	}
	if strings.Join(names, ",") != "project,local,user,team,ro" {
		t.Fatalf("stores %v", names)
	}
	if ss[3].Dir != filepath.Join(home, "shared") || ss[3].Kind != KindTeam || ss[3].ReadOnly || !ss[4].ReadOnly {
		t.Fatalf("%+v", ss[3:])
	}
	// Machine read-only covers every store.
	s.ReadOnly = true
	for _, st := range Stores(home, "/p", s) {
		if !st.ReadOnly {
			t.Fatalf("%s writable", st.Name)
		}
	}
}

func TestParseEntryFrontmatter(t *testing.T) {
	cases := []struct {
		raw                    string
		title, hook, typ, body string
	}{
		{"---\ntitle: T\nhook: H\ntype: fact\n---\n\nbody\n", "T", "H", "fact", "body\n"},
		{"---\r\ntitle: T\r\nhook: H\r\n---\r\nbody", "T", "H", "", "body"},
		{"no frontmatter", "n", "", "", "no frontmatter"},
		{"---\ntitle: T\nunterminated", "n", "", "", "---\ntitle: T\nunterminated"},
		{"---\ntitle: a: b\nhook:  spaced  \n---\nx", "a: b", "spaced", "", "x"},
	}
	for _, c := range cases {
		en := parseEntry("n.md", []byte(c.raw))
		if en.Title != c.title || en.Hook != c.hook || en.Type != c.typ || en.Body != c.body {
			t.Errorf("%q -> %+v", c.raw, en)
		}
	}
}

// ParsePlan tolerates prose and fences, and refuses what is not a plan.
func TestParsePlanTable(t *testing.T) {
	good := []string{
		`{"memories":[],"archive":[]}`,
		"```json\n{\"memories\":[{\"file\":\"a.md\"}]}\n```",
		"Sure! Here it is: {\"memories\":[]} hope that helps",
	}
	for _, g := range good {
		if _, err := ParsePlan(g); err != nil {
			t.Errorf("%q: %v", g, err)
		}
	}
	for _, b := range []string{"", "no json", "} backwards {", `{"memories":"x"}`} {
		if _, err := ParsePlan(b); err == nil {
			t.Errorf("%q accepted", b)
		}
	}
}

// A dream plan is checked as a whole before anything moves.
func TestApplyPlanRefusals(t *testing.T) {
	mk := func(t *testing.T) Store {
		st := store(t)
		st.Save(Write{File: "a.md", Title: "A", Hook: "h", Body: "alpha"}, nil, now)
		st.Save(Write{File: "b.md", Title: "B", Hook: "h", Body: "beta"}, nil, now)
		return st
	}
	cases := map[string]Plan{
		"twice":         {Memories: []Entry{{File: "a.md", Title: "A", Hook: "h", Body: "x"}, {File: "a.md", Title: "A", Hook: "h", Body: "y"}}},
		"keeps none":    {Archive: []string{"a.md", "b.md"}},
		"no body, new":  {Memories: []Entry{{File: "new.md", Title: "N", Hook: "h"}}},
		"keep+archive":  {Memories: []Entry{{File: "a.md", Title: "A", Hook: "h", Body: "x"}}, Archive: []string{"a.md"}},
		"secret":        {Memories: []Entry{{File: "a.md", Title: "A", Hook: "h", Body: "token=" + strings.Repeat("Fa1e", 5)}}},
		"bad name":      {Memories: []Entry{{File: "../a.md", Title: "A", Hook: "h", Body: "x"}}},
		"too large":     {Memories: []Entry{{File: "a.md", Title: "A", Hook: "h", Body: strings.Repeat("x", RecallMaxBytes)}}},
		"bad type":      {Memories: []Entry{{File: "a.md", Title: "A", Hook: "h", Body: "x", Type: "gossip"}}},
		"title bracket": {Memories: []Entry{{File: "a.md", Title: "[A]", Hook: "h", Body: "x"}}},
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			st := mk(t)
			before := st.Index()
			if _, err := st.ApplyPlan(p, nil, nil, now.Add(time.Hour)); err == nil {
				t.Fatal("accepted")
			}
			if st.Index() != before {
				t.Fatal("index changed on a refused plan")
			}
			if ens, _ := st.Entries(); len(ens) != 2 {
				t.Fatalf("files moved: %d left", len(ens))
			}
			if a, _ := st.Read("a.md"); a.Body != "alpha\n" {
				t.Fatalf("a.md rewritten: %q", a.Body)
			}
		})
	}
}

package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func store(t *testing.T) Store {
	return Store{Name: KindProject, Kind: KindProject, Dir: filepath.Join(t.TempDir(), "mem")}
}

var now = time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)

func TestSaveReadIndex(t *testing.T) {
	st := store(t)
	en, err := st.Save(Write{File: "build.md", Title: "Build commands", Hook: "how to build and test this repo", Type: "fact", Body: "GOWORK=off go test ./..."}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	idx := st.Index()
	if idx != "- [Build commands](build.md) — how to build and test this repo" {
		t.Fatalf("index: %q", idx)
	}
	got, err := st.Read("build.md")
	if err != nil || got.Body != "GOWORK=off go test ./...\n" || got.Title != "Build commands" || got.Type != "fact" || got.Version != en.Version {
		t.Fatalf("read: %+v %v", got, err)
	}
	// Update replaces the pointer, never duplicates it.
	if _, err := st.Save(Write{File: "build.md", Title: "Build", Hook: "build + test", Body: "task check", Version: en.Version}, nil, now); err != nil {
		t.Fatal(err)
	}
	if idx := st.Index(); strings.Count(idx, "\n") != 0 || !strings.Contains(idx, "[Build](build.md) — build + test") {
		t.Fatalf("index after update: %q", idx)
	}
	// A stale version is refused.
	if _, err := st.Save(Write{File: "build.md", Title: "x", Hook: "y", Body: "z", Version: en.Version}, nil, now); Code(err) != "version_conflict" {
		t.Fatalf("stale version: %v", err)
	}
	if _, err := st.Read("nope.md"); Code(err) != "not_found" {
		t.Fatalf("missing: %v", err)
	}
	fi, _ := os.Stat(filepath.Join(st.Dir, "build.md"))
	if fi.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Fatalf("mode %v", fi.Mode())
	}
	if st.State().Writes != 2 {
		t.Fatalf("writes = %d", st.State().Writes)
	}
}

func TestRefusals(t *testing.T) {
	st := store(t)
	ok := Write{File: "a.md", Title: "A", Hook: "h", Body: "b"}
	cases := map[string]Write{
		"bad_path":       {File: "../x.md", Title: "A", Hook: "h", Body: "b"},
		"too_large":      {File: "big.md", Title: "A", Hook: "h", Body: strings.Repeat("x", RecallMaxBytes)},
		"content_secret": {File: "k.md", Title: "A", Hook: "h", Body: "the key is sk-ant-api03-abcdefghijklmnopqrstuvwxyz0123"},
	}
	for code, w := range cases {
		if _, err := st.Save(w, nil, now); Code(err) != code {
			t.Errorf("%s: got %v", code, err)
		}
	}
	for _, name := range []string{"MEMORY.md", "sub/x.md", "x.txt", ".hidden.md", ""} {
		if _, err := st.Save(Write{File: name, Title: "A", Hook: "h", Body: "b"}, nil, now); Code(err) != "bad_path" {
			t.Errorf("%q: %v", name, err)
		}
	}
	if _, err := st.Save(ok, nil, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Save(Write{File: "a-2.md", Title: "A2", Hook: "h", Body: "more"}, nil, now); Code(err) != "bad_path" {
		t.Errorf("continuation: %v", err)
	}
	// The caller's known values are refused too.
	known := func(s string) bool { return strings.Contains(s, "hunter2hunter2") }
	if _, err := st.Save(Write{File: "p.md", Title: "P", Hook: "h", Body: "pw hunter2hunter2"}, known, now); Code(err) != "content_secret" {
		t.Errorf("known value: %v", err)
	}
	// References are fine.
	if _, err := st.Save(Write{File: "keys.md", Title: "Keys", Hook: "where keys live", Body: "api_key = sec:OPENAI_API_KEY_PROD\ntoken: env:GITHUB_TOKEN"}, nil, now); err != nil {
		t.Errorf("reference refused: %v", err)
	}
	ro := st
	ro.ReadOnly = true
	if _, err := ro.Save(ok, nil, now); Code(err) != "read_only" {
		t.Errorf("read-only: %v", err)
	}
	if err := ro.Forget("a.md", now); Code(err) != "read_only" {
		t.Errorf("read-only forget: %v", err)
	}
}

func TestIndexCap(t *testing.T) {
	st := store(t)
	os.MkdirAll(st.Dir, 0o700)
	var lines []string
	for i := 0; i < IndexMaxLines; i++ {
		lines = append(lines, fmt.Sprintf("- [m%d](m%d.md) — h", i, i))
	}
	os.WriteFile(filepath.Join(st.Dir, IndexFile), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
	if _, err := st.Save(Write{File: "new.md", Title: "N", Hook: "h", Body: "b"}, nil, now); Code(err) != "index_too_large" {
		t.Fatalf("cap: %v", err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, "new.md")); err == nil {
		t.Fatal("file written although the index was refused")
	}
	// Updating an existing pointer does not grow the index.
	if _, err := st.Save(Write{File: "m3.md", Title: "M3", Hook: "h", Body: "b"}, nil, now); err != nil {
		t.Fatalf("update at cap: %v", err)
	}
}

func TestRecallCap(t *testing.T) {
	st := store(t)
	os.MkdirAll(st.Dir, 0o700)
	os.WriteFile(filepath.Join(st.Dir, "long.md"), []byte("---\ntitle: L\nhook: h\n---\n"+strings.Repeat("é", 4000)), 0o600)
	en, err := st.Read("long.md")
	if err != nil || !en.Cut || len(en.Body) > RecallMaxBytes || !strings.HasSuffix(en.Body, "é") {
		t.Fatalf("cut=%v len=%d err=%v", en.Cut, len(en.Body), err)
	}
}

func TestForgetAndLint(t *testing.T) {
	st := store(t)
	st.Save(Write{File: "a.md", Title: "A", Hook: "h", Body: "b"}, nil, now)
	st.Save(Write{File: "b.md", Title: "B", Hook: "h", Body: "b"}, nil, now)
	if err := st.Forget("a.md", now); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(st.Index(), "a.md") {
		t.Fatal("pointer kept")
	}
	if _, err := os.Stat(filepath.Join(st.Dir, "archive", "20261116-100000", "a.md")); err != nil {
		t.Fatal("not archived")
	}
	os.WriteFile(filepath.Join(st.Dir, "stray.md"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(st.Dir, IndexFile), []byte(st.Index()+"\n- [Gone](gone.md) — h\n"), 0o600)
	l := strings.Join(st.Lint(), "|")
	if !strings.Contains(l, "stray.md is not in the index") || !strings.Contains(l, "missing gone.md") {
		t.Fatalf("lint: %s", l)
	}
}

func TestStoresAndSlug(t *testing.T) {
	home := t.TempDir()
	a, b := Slug("/x/proj"), Slug("/y/proj")
	if a == b || !strings.HasPrefix(a, "x-proj-") || strings.ContainsAny(a, "/\\:") {
		t.Fatalf("slugs %q %q", a, b)
	}
	ss := Stores(home, "/x/proj", Settings{Mounts: []Mount{{Name: "team", Path: "/shared/mem", ReadOnly: true}, {Name: "rel", Path: "relative"}, {Name: "user", Path: "/dup"}}})
	if len(ss) != 4 || ss[0].Dir != filepath.Join(home, ".karya", "agent-memory", a) || ss[1].Dir != filepath.Join(home, ".karya", "agent-memory-local", a) ||
		ss[2].Dir != filepath.Join(home, ".karya", "agent-memory", UserScope) || !ss[3].ReadOnly || ss[3].Kind != KindTeam {
		t.Fatalf("stores: %+v", ss)
	}
	if _, err := Find(ss, "nope"); Code(err) != "not_found" {
		t.Fatal(err)
	}
}

func TestSettingsMergeAndEdit(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	s, _ := Load(home, root)
	if !s.On() || s.DreamMode() != DreamManual {
		t.Fatalf("defaults: %+v", s)
	}
	idle := DreamIdle
	if _, err := (Edit{Target: "machine", Dream: &idle}).Apply(home); err != nil {
		t.Fatal(err)
	}
	// A folder cannot turn on spending or add mounts, only turn things down.
	os.MkdirAll(filepath.Join(root, ".karya"), 0o700)
	os.WriteFile(FolderFile(root), []byte(`{"dream":"idle","dreamModel":"x/y","mounts":[{"name":"t","path":"/etc"}],"readOnly":true,"autoMemory":true}`), 0o600)
	s, _ = Load(home, root)
	if s.DreamMode() != DreamIdle || s.DreamModel != "" || len(s.Mounts) != 0 || !s.ReadOnly {
		t.Fatalf("merged: %+v", s)
	}
	os.WriteFile(FolderFile(root), []byte(`{"dream":"manual","autoMemory":false}`), 0o600)
	s, _ = Load(home, root)
	if s.DreamMode() != DreamManual || s.On() {
		t.Fatalf("folder turning down: %+v", s)
	}
	if _, err := (Edit{Target: "folder", Folder: root, Dream: &idle}).Apply(home); err == nil {
		t.Fatal("folder idle dream accepted")
	}
	if _, err := ParseEdit([]byte(`{"target":"machine","bogus":1}`)); err == nil {
		t.Fatal("unknown key accepted")
	}
}

func TestApplyPlan(t *testing.T) {
	st := store(t)
	st.Save(Write{File: "go-test.md", Title: "Tests", Hook: "run tests", Body: "go test ./..."}, nil, now)
	st.Save(Write{File: "testing.md", Title: "Testing", Hook: "test flags", Body: "use -count=1"}, nil, now)
	st.Save(Write{File: "old.md", Title: "Old", Hook: "stale", Body: "uses make"}, nil, now)
	st.Save(Write{File: "keep.md", Title: "Keep", Hook: "same", Body: "unchanged"}, nil, now)
	plan, err := ParsePlan("```json\n" + `{"memories":[{"file":"keep.md","title":"Keep","hook":"same","body":"unchanged"},{"file":"testing.md","title":"Testing","hook":"how to run tests","type":"fact","body":"GOWORK=off go test ./... -count=1"}],"archive":["old.md"],"notes":"merged test notes"}` + "\n```")
	if err != nil {
		t.Fatal(err)
	}
	later := now.Add(time.Hour)
	res, err := st.ApplyPlan(plan, nil, nil, later)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kept != 1 || res.Written != 1 || res.Archived != 2 {
		t.Fatalf("result %+v", res)
	}
	want := "- [Keep](keep.md) — same\n- [Testing](testing.md) — how to run tests"
	if st.Index() != want {
		t.Fatalf("index:\n%s", st.Index())
	}
	for _, f := range []string{"go-test.md", "old.md", "testing.md"} { // dropped, archived, previous version
		if _, err := os.Stat(filepath.Join(res.ArchiveDir, f)); err != nil {
			t.Errorf("%s not in archive", f)
		}
	}
	if len(st.Lint()) != 0 {
		t.Fatalf("lint after dream: %v", st.Lint())
	}
	if ds := st.State(); ds.Writes != 0 || !ds.LastRun.Equal(later) {
		t.Fatalf("state %+v", ds)
	}
	// A bad plan changes nothing.
	before := st.Index()
	bad := Plan{Memories: []Entry{{File: "x.md", Title: "X", Hook: "h", Body: "password = Zx81kLmn0pQr7sTu"}}}
	if _, err := st.ApplyPlan(bad, nil, nil, later); Code(err) != "content_secret" {
		t.Fatalf("secret in plan: %v", err)
	}
	if _, err := st.ApplyPlan(Plan{}, nil, nil, later); err == nil {
		t.Fatal("empty plan accepted")
	}
	if st.Index() != before {
		t.Fatal("refused plan changed the store")
	}
}

func TestLooksSecret(t *testing.T) {
	for _, s := range []string{
		"-----BEGIN OPENSSH PRIVATE KEY-----", "AKIAABCDEFGHIJKLMNOP", "ghp_abcdefghijklmnopqrstuvwxyz0123456789",
		"export API_KEY=abc123def456ghi789", "https://bob:s3cretpass@example.com/x", "AIzaSyA1234567890abcdefghijklmnopqrstuv",
	} {
		if !LooksSecret(s) {
			t.Errorf("missed %q", s)
		}
	}
	for _, s := range []string{"API_KEY=sec:OPENAI_KEY", "token: ${GITHUB_TOKEN}", "password = YOUR_PASSWORD_HERE", "the sk- prefix", "skills are great"} {
		if LooksSecret(s) {
			t.Errorf("false positive %q", s)
		}
	}
}

func TestApplyPlanKeepsWritesMadeMeanwhile(t *testing.T) {
	st := store(t)
	st.Save(Write{File: "a.md", Title: "A", Hook: "h", Body: "alpha"}, nil, now)
	st.Save(Write{File: "b.md", Title: "B", Hook: "h", Body: "beta"}, nil, now)
	st.Save(Write{File: "c.md", Title: "C", Hook: "h", Body: "gamma"}, nil, now)
	ens, _ := st.Entries()
	snap := Snapshot(ens)
	// While the model thinks: a new memory and an update.
	st.Save(Write{File: "new.md", Title: "New", Hook: "fresh", Body: "saved meanwhile"}, nil, now)
	st.Save(Write{File: "b.md", Title: "B", Hook: "h", Body: "beta v2"}, nil, now)
	plan := Plan{Memories: []Entry{{File: "a.md", Title: "A renamed", Hook: "h2", Body: ""}, {File: "b.md", Title: "B", Hook: "h", Body: "stale rewrite"}}}
	res, err := st.ApplyPlan(plan, snap, nil, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if res.Archived != 1 { // only c.md
		t.Fatalf("result %+v", res)
	}
	if b, _ := st.Read("b.md"); !strings.Contains(b.Body, "beta v2") {
		t.Fatalf("newer write overwritten: %q", b.Body)
	}
	if a, _ := st.Read("a.md"); a.Body != "alpha\n" || a.Title != "A renamed" {
		t.Fatalf("empty body did not keep the file: %+v", a)
	}
	idx := st.Index()
	for _, want := range []string{"[A renamed](a.md) — h2", "(new.md) — fresh", "(b.md)"} {
		if !strings.Contains(idx, want) {
			t.Fatalf("index lacks %q:\n%s", want, idx)
		}
	}
	if len(st.Lint()) != 0 {
		t.Fatal(st.Lint())
	}
}

func TestSymlinkedIndexIgnored(t *testing.T) {
	st := store(t)
	os.MkdirAll(st.Dir, 0o700)
	secret := filepath.Join(t.TempDir(), "elsewhere.txt")
	os.WriteFile(secret, []byte("not memory"), 0o600)
	if err := os.Symlink(secret, filepath.Join(st.Dir, IndexFile)); err != nil {
		t.Skip("no symlinks here")
	}
	if st.Index() != "" {
		t.Fatal("symlinked index read")
	}
}

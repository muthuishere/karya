package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNormalizeEdgeCases(t *testing.T) {
	for in, want := range map[string]string{
		"#0":      "pr-0",
		"#000":    "pr-0",
		"pr7":     "pr-7",
		"mr-3":    "pr-3",
		"!5":      "pr-5",
		"Pull-12": "pr-12",
		"https://bitbucket.org/o/r/pull-requests/8/overview": "pr-8",
		"https://gitlab.com/g/p/-/merge_requests/0042":       "pr-42",
		"  spaced name  ":           "spaced-name",
		"Résumé Fix":                "r-sum-fix",
		"日本語-branch":                "branch",
		"a/../../etc":               "a-.-.-etc",
		"../../x":                   "x",
		"x.lock.lock":               "x",
		"v1..lock":                  "v1",
		"foo-.lock":                 "foo",
		"refs/heads/main":           "refs-heads-main",
		"feature\\win\\path":        "feature-win-path",
		"a\x00b":                    "a-b",
		"https://github.com/o/repo": "repo",
		"HEAD~1":                    "head-1",
		"a@{b}":                     "a-b",
	} {
		got, err := Normalize(in)
		if err != nil || got != want {
			t.Errorf("Normalize(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

// Every name Normalize accepts must pass Validate (it becomes a branch and a
// directory name).
func TestNormalizeResultsAlwaysValid(t *testing.T) {
	inputs := []string{
		"#" + strings.Repeat("9", 80),
		"https://github.com/o/r/pull/" + strings.Repeat("1", 80),
		strings.Repeat("ab.", 40) + "lock",
		strings.Repeat("a", 63) + ".lock",
		strings.Repeat("a", 60) + "-.lock-x",
		strings.Repeat("x", 63) + "..y",
		strings.Repeat("é", 100),
		strings.Repeat("-", 70) + "z",
		".hidden", "-flag", "a.", "a-", "..", ".", "...lock", "x/.lock",
		"emoji 🚀 rocket", "tab\tname", "new\nline", "CON", "a:b", "a*b?c[d]",
	}
	for _, in := range inputs {
		got, err := Normalize(in)
		if err != nil {
			continue // refusing is fine; returning an invalid name is not
		}
		if verr := Validate(got); verr != nil {
			t.Errorf("Normalize(%q) = %q, which fails Validate: %v", in, got, verr)
		}
		if strings.ContainsAny(got, "/\\ ") || strings.Contains(got, "..") {
			t.Errorf("Normalize(%q) = %q: unsafe", in, got)
		}
	}
}

func TestValidateEdges(t *testing.T) {
	good := []string{"a", "A-b_c.d", strings.Repeat("z", 64), "pr-1", "x.lockx"}
	bad := []string{"a.", "a.lock", "a..b", "-a", ".a", "a b", "a/b", "a\\b", "ü", "a~", "a^", "a:", strings.Repeat("z", 65)}
	for _, g := range good {
		if err := Validate(g); err != nil {
			t.Errorf("Validate(%q): %v", g, err)
		}
	}
	for _, b := range bad {
		if Validate(b) == nil {
			t.Errorf("Validate(%q) accepted", b)
		}
	}
}

func TestGenerateIsValidAndVaried(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		g := Generate()
		if Validate(g) != nil {
			t.Fatalf("Generate() = %q invalid", g)
		}
		seen[g] = true
	}
	if len(seen) < 40 {
		t.Fatalf("only %d distinct names in 50", len(seen))
	}
}

func TestCreateSkipsExistingPathAndDanglingSymlink(t *testing.T) {
	repo := newRepo(t)
	ctx := context.Background()
	parent := filepath.Dir(repo)
	// A plain directory and a dangling symlink sit where feat and feat-2
	// would go: both are skipped, nothing is written through the link.
	os.Mkdir(filepath.Join(parent, "proj-wt-feat"), 0o755)
	target := filepath.Join(t.TempDir(), "not-here")
	if err := os.Symlink(target, filepath.Join(parent, "proj-wt-feat-2")); err != nil {
		t.Skip("no symlinks:", err)
	}
	w, err := Create(ctx, repo, "feat")
	if err != nil {
		t.Fatal(err)
	}
	if w.Name != "feat-3" || !strings.HasSuffix(w.Path, "proj-wt-feat-3") {
		t.Fatalf("got %s at %s", w.Name, w.Path)
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Fatal("git followed the dangling symlink")
	}
}

func TestCreateGivesUpAfterMaxTries(t *testing.T) {
	repo := newRepo(t)
	parent := filepath.Dir(repo)
	os.Mkdir(filepath.Join(parent, "proj-wt-busy"), 0o755)
	for i := 2; i <= maxTries; i++ {
		os.Mkdir(filepath.Join(parent, "proj-wt-busy-"+string(rune('0'+i))), 0o755)
	}
	_, err := Create(context.Background(), repo, "busy")
	if err == nil || !strings.Contains(err.Error(), "no free name") {
		t.Fatalf("got %v", err)
	}
}

func TestCreateNeedsACommit(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	repo := newRepo(t)
	empty := filepath.Join(filepath.Dir(repo), "empty")
	os.Mkdir(empty, 0o755)
	run(t, empty, "init", "-q")
	if _, err := Create(context.Background(), empty, "x"); err == nil || !strings.Contains(err.Error(), "no commit") {
		t.Fatalf("got %v", err)
	}
}

func TestCreateRejectsBadName(t *testing.T) {
	repo := newRepo(t)
	if _, err := Create(context.Background(), repo, "///"); err == nil {
		t.Fatal("a name with nothing usable was accepted")
	}
}

func TestRegistryCorruptAndNull(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KARYA_RUNTIME_DIR", dir)
	reg := filepath.Join(dir, "worktrees.json")
	os.WriteFile(reg, []byte(`{"worktrees":[null,{"name":"a","path":"/nowhere/a","sessions":["s1"]}]}`), 0o600)
	if _, ok := Lookup("/nowhere/a/sub"); !ok {
		t.Fatal("Lookup with a null entry")
	}
	if err := Bind("/nowhere/a", "s2"); err != nil {
		t.Fatal(err)
	}
	if w, ok := ForSession("s2"); !ok || w.Name != "a" {
		t.Fatalf("ForSession: %+v", w)
	}
	os.WriteFile(reg, []byte(`{not json`), 0o600)
	if _, err := List(); err == nil {
		t.Fatal("corrupt registry read as empty")
	}
	if err := Register(&Worktree{Name: "b", Path: "/nowhere/b"}); err == nil {
		t.Fatal("a corrupt registry was overwritten")
	}
	if b, _ := os.ReadFile(reg); string(b) != `{not json` {
		t.Fatal("corrupt registry changed")
	}
}

func TestRegistryBasics(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", filepath.Join(t.TempDir(), "deep", "runtime"))
	if ws, err := List(); err != nil || len(ws) != 0 {
		t.Fatalf("empty: %v %v", ws, err)
	}
	if err := Bind("/not/registered", "s"); err == nil {
		t.Fatal("Bind of an unknown path")
	}
	dir := canon(t.TempDir())
	w := &Worktree{Name: "w", Path: dir}
	if err := Register(w); err != nil {
		t.Fatal(err)
	}
	Bind(dir, "s1")
	Bind(dir, "s1") // no duplicate
	Bind(dir, "")   // touch only
	ws, _ := List()
	if len(ws) != 1 || len(ws[0].Sessions) != 1 || ws[0].Used.IsZero() {
		t.Fatalf("got %+v", ws[0])
	}
	if _, ok := Lookup(filepath.Join(dir, "a", "b")); !ok {
		t.Fatal("Lookup of a subdirectory")
	}
	if _, ok := Lookup(dir + "-other"); ok {
		t.Fatal("Lookup matched a sibling with the same prefix")
	}
	if _, ok := ForSession(""); ok {
		t.Fatal("empty session")
	}
	if w, err := CheckResume("unknown"); w != nil || err != nil {
		t.Fatal("unknown session")
	}
	if w, err := CheckResume("s1"); err != nil || w == nil {
		t.Fatalf("live: %v", err)
	}
	// Re-registering the same path replaces, not duplicates.
	Register(&Worktree{Name: "w2", Path: dir + string(filepath.Separator)})
	if ws, _ := List(); len(ws) != 1 || ws[0].Name != "w2" {
		t.Fatalf("re-register: %+v", ws)
	}
}

func TestCheckResumeGoneAndFileInPlace(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	dir := canon(t.TempDir())
	p := filepath.Join(dir, "wt")
	os.Mkdir(p, 0o755)
	Register(&Worktree{Name: "wt", Path: p})
	Bind(p, "s")
	os.Remove(p)
	os.WriteFile(p, []byte("now a file"), 0o600) // not a directory any more
	if _, err := CheckResume("s"); !errors.Is(err, ErrGone) || !strings.HasPrefix(err.Error(), "worktree_gone") {
		t.Fatalf("got %v", err)
	}
	// markRemoved keeps a record with sessions, drops one without.
	Register(&Worktree{Name: "lonely", Path: filepath.Join(dir, "lonely")})
	markRemoved(p)
	markRemoved(filepath.Join(dir, "lonely"))
	markRemoved(filepath.Join(dir, "never-registered"))
	ws, _ := List()
	if len(ws) != 1 || ws[0].Removed.IsZero() {
		t.Fatalf("got %+v", ws)
	}
}

func TestForSessionPrefersLiveWorktree(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	old, cur := canon(t.TempDir()), canon(t.TempDir())
	Register(&Worktree{Name: "old", Path: old, Sessions: []string{"s"}, Removed: time.Now()})
	Register(&Worktree{Name: "cur", Path: cur, Sessions: []string{"s"}})
	w, err := CheckResume("s")
	if err != nil || w == nil || w.Name != "cur" {
		t.Fatalf("resume picked %+v, %v; want the live worktree", w, err)
	}
}

func TestReapForgetsOldRemovedRecords(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	Register(&Worktree{Name: "ancient", Path: "/gone/ancient", Sessions: []string{"s"}, Removed: time.Now().Add(-forget - time.Hour)})
	Register(&Worktree{Name: "recent", Path: "/gone/recent", Sessions: []string{"s2"}, Removed: time.Now().Add(-time.Hour)})
	// A hook-made worktree whose directory vanished: marked, no git run.
	Register(&Worktree{Name: "hooked", Path: "/gone/hooked", Hook: true, Sessions: []string{"s3"}})
	if _, err := Reap(context.Background(), time.Hour, nil); err != nil {
		t.Fatal(err)
	}
	ws, _ := List()
	names := map[string]*Worktree{}
	for _, w := range ws {
		names[w.Name] = w
	}
	if names["ancient"] != nil || names["recent"] == nil || names["hooked"] == nil || names["hooked"].Removed.IsZero() {
		t.Fatalf("after reap: %+v", ws)
	}
}

func TestReapKeepsLiveHookWorktree(t *testing.T) {
	t.Setenv("KARYA_RUNTIME_DIR", t.TempDir())
	dir := canon(t.TempDir())
	old := time.Now().Add(-1000 * time.Hour)
	Register(&Worktree{Name: "h", Path: dir, Hook: true, Used: old})
	os.Chtimes(dir, old, old)
	removed, err := Reap(context.Background(), time.Hour, nil)
	if err != nil || len(removed) != 0 {
		t.Fatalf("reaped a hook-owned worktree: %v %v", removed, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
}

func TestWithinAndCanon(t *testing.T) {
	sep := string(filepath.Separator)
	for _, c := range []struct {
		p, dir string
		want   bool
	}{
		{sep + "a" + sep + "b", sep + "a", true},
		{sep + "a", sep + "a", true},
		{sep + "ab", sep + "a", false},
		{sep + "a" + sep + "..b", sep + "a", true},
		{sep + "x", sep + "a", false},
	} {
		if got := within(c.p, c.dir); got != c.want {
			t.Errorf("within(%q, %q) = %v", c.p, c.dir, got)
		}
	}
	if canon("/no/such/x/../y") != filepath.Clean("/no/such/y") {
		t.Error("canon of a missing path should still clean it")
	}
}

func TestEnvKeepsHowGitRuns(t *testing.T) {
	env := Env([]string{"GIT_EXEC_PATH=/g", "GIT_ASKPASS=/p", "GIT_SSH=/s", "GIT_OBJECT_DIRECTORY=/o", "GIT_ALTERNATE_OBJECT_DIRECTORIES=/a",
		"GIT_CONFIG_PARAMETERS='core.hooksPath=/evil'", "GIT_COMMON_DIR=/c", "LANGUAGE=fr", "LANG=fr_FR.UTF-8", "HOME=/h", "NOEQUALS"})
	got := "\n" + strings.Join(env, "\n") + "\n"
	for _, keep := range []string{"GIT_EXEC_PATH=/g", "GIT_ASKPASS=/p", "GIT_SSH=/s", "HOME=/h", "NOEQUALS", "LANG=C", "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"} {
		if !strings.Contains(got, "\n"+keep+"\n") {
			t.Errorf("missing %s", keep)
		}
	}
	for _, gone := range []string{"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE", "GIT_CONFIG_PARAMETERS", "GIT_COMMON_DIR", "LANGUAGE", "fr_FR"} {
		if strings.Contains(got, gone) {
			t.Errorf("%s survived", gone)
		}
	}
}

func TestCheckHookPathFileAndClean(t *testing.T) {
	dir := canon(t.TempDir())
	f := filepath.Join(dir, "file")
	os.WriteFile(f, nil, 0o600)
	other := canon(t.TempDir())
	cwd := canon(t.TempDir())
	for name, p := range map[string]string{
		"a file":         f,
		"trailing slash": other + string(filepath.Separator),
		"empty":          "",
	} {
		if err := checkHookPath(p, cwd, ""); !errors.Is(err, ErrUnsafe) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := checkHookPath(other, cwd, ""); err != nil {
		t.Errorf("a sibling directory should pass: %v", err)
	}
	// Inside the cwd is fine (only the cwd and its parents are refused).
	inner := filepath.Join(cwd, "inner")
	os.Mkdir(inner, 0o755)
	if err := checkHookPath(inner, cwd, ""); err != nil {
		t.Errorf("a subdirectory of the cwd: %v", err)
	}
}

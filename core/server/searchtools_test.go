package server

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tn "github.com/muthuishere/toolnexus/golang"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, body := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func toolNamed(t *testing.T, e *Toolnexus, name string) tn.Tool {
	t.Helper()
	for _, x := range e.Toolkit().Tools() {
		if x.Name == name {
			return x
		}
	}
	t.Fatalf("no %s tool", name)
	return tn.Tool{}
}

func call(t *testing.T, x tn.Tool, args map[string]any) tn.ToolResult {
	t.Helper()
	r, err := x.Execute(args, &tn.ToolContext{})
	if err != nil || r.IsError {
		t.Fatalf("%s %v: %v %s", x.Name, args, err, r.Output)
	}
	return r
}

// Karya's state folder (.karya, at the root or nested) never shows up in a
// grep or glob result, even when its files would take the whole limit; line
// text that mentions .karya is a real match and stays.
func TestSearchSkipsStateFolder(t *testing.T) {
	ctxHome(t)
	root := t.TempDir()
	files := map[string]string{
		".karya/prompts/fake-session.json": `{"system":"FAKESTAGES ` + strings.Repeat("p", 10_000) + `"}`,
		"sub/.karya/sessions/fake.jsonl":   "FAKESTAGES nested\n",
		"src/stages.rs":                    "pub const FAKESTAGES: &[u8] = &[];\n// see .karya/prompts/fake-session.json:1:FAKESTAGES\nfn x() {}\n",
	}
	for i := 0; i < 150; i++ { // more state matches than the default limit
		files[fmt.Sprintf(".karya/sessions/s%03d.jsonl", i)] = "FAKESTAGES\n"
	}
	writeFiles(t, root, files)
	e, _ := ctxEngineAt(t, root, t.TempDir(), ctxProvider("http://127.0.0.1:1"))
	grep, glob := toolNamed(t, e, "grep"), toolNamed(t, e, "glob")

	r := call(t, grep, map[string]any{"pattern": "FAKESTAGES"})
	want := "src/stages.rs:1:pub const FAKESTAGES: &[u8] = &[];\nsrc/stages.rs:2:// see .karya/prompts/fake-session.json:1:FAKESTAGES"
	if r.Output != want {
		t.Fatalf("grep output:\n%s", r.Output)
	}
	if n, _ := metaInt(r.Metadata, "count"); n != 2 || r.Metadata["truncated"] != nil {
		t.Fatalf("grep metadata %v", r.Metadata)
	}

	r = call(t, grep, map[string]any{"pattern": "FAKESTAGES", "context": float64(1)})
	if strings.Contains(strings.ReplaceAll(r.Output, "see .karya/", ""), ".karya/") || !strings.Contains(r.Output, "src/stages.rs-3-fn x() {}") {
		t.Fatalf("grep with context:\n%s", r.Output)
	}

	r = call(t, grep, map[string]any{"pattern": "FAKESTAGES", "limit": float64(1)})
	if r.Output != "src/stages.rs:1:pub const FAKESTAGES: &[u8] = &[];" || r.Metadata["truncated"] != true {
		t.Fatalf("grep limit 1: %q %v", r.Output, r.Metadata)
	}
	if n, _ := metaInt(r.Metadata, "total"); n != 2 {
		t.Fatalf("total %v", r.Metadata)
	}

	r = call(t, glob, map[string]any{"pattern": "**/*"})
	if r.Output != "src/stages.rs" {
		t.Fatalf("glob output:\n%s", r.Output)
	}
	if n, _ := metaInt(r.Metadata, "count"); n != 1 {
		t.Fatalf("glob metadata %v", r.Metadata)
	}

	// Searching inside the state folder on purpose still works.
	r = call(t, glob, map[string]any{"pattern": "*.json", "path": ".karya/prompts"})
	if r.Output != "fake-session.json" {
		t.Fatalf("glob inside .karya: %q", r.Output)
	}
}

func TestExpandBracesTable(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"*.rs", []string{"*.rs"}},
		{"*.{md,rs,yml,html}", []string{"*.md", "*.rs", "*.yml", "*.html"}},
		{"src/{a,b}/*.{go,rs}", []string{"src/a/*.go", "src/a/*.rs", "src/b/*.go", "src/b/*.rs"}},
		{"*.{t{s,sx},js}", []string{"*.ts", "*.tsx", "*.js"}},
		{"{x}.{md,rs}", []string{"{x}.md", "{x}.rs"}},
		{"*.{md,rs", []string{"*.{md,rs"}},
		{"*.{md,md}", []string{"*.md"}},
	} {
		got, err := expandBraces(c.in)
		if err != nil || strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Fatalf("%s: %v %v", c.in, got, err)
		}
	}
	if _, err := expandBraces("{a,b,c,d}{a,b,c,d}{a,b,c,d}"); err == nil {
		t.Fatal("64 globs expanded")
	}
}

// A brace glob in grep's include or glob's pattern finds what each
// alternative finds, merged in path order; it is never a silent empty result.
func TestSearchExpandsBraces(t *testing.T) {
	ctxHome(t)
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"README.md":        "fake pipe: one\n",
		"src/pipe.rs":      "// fake pipe: two\n",
		"ci.yml":           "fake pipe: three\n",
		"notes.txt":        "fake pipe: not included\n",
		".karya/prompt.md": "fake pipe: state\n",
		"site/index.html":  "<p>fake pipe: four</p>\n",
		"site/other.htmlx": "fake pipe: no\n",
	})
	e, _ := ctxEngineAt(t, root, t.TempDir(), ctxProvider("http://127.0.0.1:1"))
	grep, glob := toolNamed(t, e, "grep"), toolNamed(t, e, "glob")

	r := call(t, grep, map[string]any{"pattern": "rocket|strike|pipe:", "include": "*.{md,rs,yml,html}"})
	want := "README.md:1:fake pipe: one\nci.yml:1:fake pipe: three\nsite/index.html:1:<p>fake pipe: four</p>\nsrc/pipe.rs:1:// fake pipe: two"
	if r.Output != want {
		t.Fatalf("grep:\n%s", r.Output)
	}
	if n, _ := metaInt(r.Metadata, "count"); n != 4 {
		t.Fatalf("grep metadata %v", r.Metadata)
	}
	r = call(t, grep, map[string]any{"pattern": "pipe:", "include": "*.{md,rs,yml,html}", "limit": float64(2)})
	if r.Output != "README.md:1:fake pipe: one\nci.yml:1:fake pipe: three" || r.Metadata["truncated"] != true {
		t.Fatalf("grep limit: %q %v", r.Output, r.Metadata)
	}
	r = call(t, glob, map[string]any{"pattern": "**/*.{rs,html}"})
	if r.Output != "site/index.html\nsrc/pipe.rs" {
		t.Fatalf("glob:\n%s", r.Output)
	}
	res, _ := glob.Execute(map[string]any{"pattern": "{a,b,c,d}{a,b,c,d}{a,b,c,d}"}, &tn.ToolContext{})
	if !res.IsError || !strings.Contains(res.Output, "one call per alternative") {
		t.Fatalf("too many alternatives: %+v", res)
	}
}

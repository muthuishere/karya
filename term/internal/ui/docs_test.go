package ui

// The README, docs and site quote facts from the code. These tests fail when
// the code moves and the words do not.

import (
	"encoding/json"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/providers"
)

func repoFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile("../../../" + path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(b), "\r\n", "\n")
}

// builtinNames is every slash command the terminal ships.
func builtinNames() []string {
	names := []string{commandsCmd.name}
	for _, c := range commands {
		names = append(names, c.name)
	}
	return names
}

func TestSiteSlashCommands(t *testing.T) {
	m := regexp.MustCompile(`(\d+) built-in slash commands`).FindStringSubmatch(repoFile(t, "site/src/pages/index.astro"))
	if m == nil {
		t.Fatal("index.astro no longer states the number of slash commands")
	}
	if want := len(builtinNames()); m[1] != strconv.Itoa(want) {
		t.Errorf("index.astro says %s built-in slash commands, the code has %d", m[1], want)
	}

	var rows [][2]string
	if err := json.Unmarshal([]byte(repoFile(t, "site/src/data/slash.json")), &rows); err != nil {
		t.Fatal(err)
	}
	var listed strings.Builder
	for _, r := range rows {
		listed.WriteString(r[0] + " \n")
	}
	for _, name := range builtinNames() {
		if !regexp.MustCompile(`/` + regexp.QuoteMeta(name) + `[^a-z-]`).MatchString(listed.String()) {
			t.Errorf("site/src/data/slash.json does not list /%s", name)
		}
	}
}

func TestSiteVersionMatchesChangelog(t *testing.T) {
	log := regexp.MustCompile(`(?m)^## (\d+\.\d+\.\d+)`).FindStringSubmatch(repoFile(t, "CHANGELOG.md"))
	site := regexp.MustCompile(`VERSION = '([^']+)'`).FindStringSubmatch(repoFile(t, "site/src/lib/site.ts"))
	if log == nil || site == nil || log[1] != site[1] {
		t.Errorf("site version %v, newest CHANGELOG entry %v", site, log)
	}
}

// The reference table of which harness works where names every agent CLI.
func TestReferenceHarnessTable(t *testing.T) {
	var row string
	for _, line := range strings.Split(repoFile(t, "docs/reference.md"), "\n") {
		if strings.HasPrefix(line, "|") && strings.Contains(line, "harness off") {
			row = line
		}
	}
	if row == "" {
		t.Fatal("docs/reference.md has no table row for the agent CLIs (\"harness off\")")
	}
	reg, err := providers.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for id, p := range reg.P {
		if (p.Kind == providers.KindACP || p.Kind == providers.KindExec) && !strings.Contains(row, "`"+id+"`") {
			t.Errorf("the harness table does not name %s", id)
		}
	}
}

// docs/usage.md lists every subcommand of the karya binary.
func TestUsageListsSubcommands(t *testing.T) {
	src := repoFile(t, "term/cmd/karya/main.go")
	usage := repoFile(t, "docs/usage.md")
	_, block, _ := strings.Cut(usage, "## Commands")
	block, _, _ = strings.Cut(block, "## Models")
	for _, m := range regexp.MustCompile(`(?m)^\t\tcase "([a-z]+)"`).FindAllStringSubmatch(src, -1) {
		switch name := m[1]; name {
		case "version", "help", "edit": // flags below, or hidden
		default:
			if !strings.Contains(block, "karya "+name) {
				t.Errorf("docs/usage.md Commands does not list karya %s", name)
			}
		}
	}
}

// Karya has no web UI; the docs point to Klark for a browser or phone.
func TestBrowserAndPhoneSection(t *testing.T) {
	for _, f := range []string{"docs/reference.md", "site/src/pages/features.astro"} {
		text := repoFile(t, f)
		for _, want := range []string{"In a browser or on your phone", "https://github.com/muthuishere/klark", "https://muthuishere.github.io/klark/hub/anywhere/", "klark hub serve"} {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not mention %q", f, want)
			}
		}
	}
}

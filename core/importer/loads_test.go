package importer

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/muthuishere/karya/core/commands"
	"github.com/muthuishere/karya/core/extensions"
	"github.com/muthuishere/karya/core/loader"
)

// What init writes is what Karya's own loaders read, below everything else.
func TestImportedLoadsWithLowestPrecedence(t *testing.T) {
	env := fixture(t)
	put(t, filepath.Join(env.Home, ".karya", "extensions", "zzz", "commands", "ship.md"), "Mine.\n")
	r, err := Scan(env)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(env, r); err != nil {
		t.Fatal(err)
	}
	p := loader.Paths{Home: env.Home, Root: env.Root}

	x := extensions.Active(env.Home, env.Root)
	if x[len(x)-1].Name != extensions.Imported {
		t.Fatalf("imported is not last: %+v", x)
	}
	set := commands.Discover(env.Home, env.Root)
	if c, ok := set.Find("git:pr"); !ok || c.Description != "Open a PR" {
		t.Fatalf("git:pr = %+v", c)
	}
	if c, _ := set.Find("ship"); !strings.Contains(c.Path, "zzz") {
		t.Fatalf("another extension must win over imported: %s", c.Path)
	}
	dirs := loader.SkillDirs(p)
	if !slices.Contains(dirs, filepath.Join(Target(env.Home), "skills")) {
		t.Fatalf("skill dirs = %v", dirs)
	}
	if got := loader.MeasureSkills(dirs).Loaded; got != 2 {
		t.Fatalf("skills loaded = %d", got)
	}
	var servers []string
	for _, s := range loader.LoadMCP(p, nil).Servers {
		if s.Name == "files" && (!s.Config.Tools["read_file"] || s.Untrusted || len(s.Config.Command) != 4) {
			t.Fatalf("files = %+v", s.Scope)
		}
		servers = append(servers, s.Name)
	}
	if !slices.Equal(servers, []string{"files", "kept", "projectsrv", "web"}) {
		t.Fatalf("servers = %v", servers)
	}

	// Running again plans the same and takes nothing from its own folder.
	again, err := Scan(env)
	if err != nil || names(again.Import) != names(r.Import) || len(again.Removed) != 0 {
		t.Fatalf("second scan: %v %s removed %s", err, names(again.Import), names(again.Removed))
	}
}

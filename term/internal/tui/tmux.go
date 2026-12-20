package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
)

// tmuxBin is the tmux command (tests add -L <socket> to stay off the
// user's server).
var tmuxBin = []string{"tmux"}

// devServer is a package.json project's dev commands: Watch (rebuild on
// change) and Start (the server). Either may be nil.
type devServer struct {
	Watch, Start []string
}

// detectDev reads dir/package.json scripts: "dev" (else "start") is the
// server, the first of "watch", "dev:watch", "build:watch" the watcher.
// The package manager follows the lock file.
func detectDev(dir string) (devServer, bool) {
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil || json.Unmarshal(b, &pkg) != nil {
		return devServer{}, false
	}
	pm := "npm"
	for _, l := range []struct{ file, pm string }{
		{"bun.lockb", "bun"}, {"bun.lock", "bun"}, {"pnpm-lock.yaml", "pnpm"}, {"yarn.lock", "yarn"},
	} {
		if _, err := os.Stat(filepath.Join(dir, l.file)); err == nil {
			pm = l.pm
			break
		}
	}
	var d devServer
	for _, s := range []string{"dev", "start"} {
		if pkg.Scripts[s] != "" {
			d.Start = []string{pm, "run", s}
			break
		}
	}
	for _, s := range []string{"watch", "dev:watch", "build:watch"} {
		if pkg.Scripts[s] != "" {
			d.Watch = []string{pm, "run", s}
			break
		}
	}
	return d, d.Start != nil || d.Watch != nil
}

// tmuxPlan is the tmux commands (without the tmux binary) that open the
// worktree session. With dev scripts: karya on the left, the watcher top
// right, the server below it, focus back on karya. Without: one pane. The
// last command attaches (or switches the client when already inside tmux).
// env is passed to the session's first pane with -e.
func tmuxPlan(name, dir string, argv, env []string, dev *devServer, inTmux bool) [][]string {
	newSess := []string{"new-session"}
	if dev == nil && !inTmux {
		// Plain: create-or-attach in one step.
		newSess = append(newSess, "-A", "-s", name, "-c", dir)
		for _, e := range env {
			newSess = append(newSess, "-e", e)
		}
		return [][]string{append(append(newSess, "--"), argv...)}
	}
	newSess = append(newSess, "-d", "-s", name, "-c", dir)
	for _, e := range env {
		newSess = append(newSess, "-e", e)
	}
	plan := [][]string{append(append(newSess, "--"), argv...)}
	if dev != nil {
		// "name:" is the session's current window and splits target its
		// active pane (the new right pane after -h), whatever base-index is.
		win := name + ":"
		if dev.Watch != nil {
			plan = append(plan, append([]string{"split-window", "-h", "-t", win, "-c", dir, "--"}, dev.Watch...))
		}
		if dev.Start != nil {
			split := "-v"
			if dev.Watch == nil {
				split = "-h"
			}
			plan = append(plan, append([]string{"split-window", split, "-t", win, "-c", dir, "--"}, dev.Start...))
		}
		plan = append(plan, []string{"select-pane", "-t", win + ".{top-left}"})
	}
	if inTmux {
		return append(plan, []string{"switch-client", "-t", name})
	}
	return append(plan, []string{"attach-session", "-t", name})
}

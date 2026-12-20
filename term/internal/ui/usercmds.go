package ui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/muthuishere/karya/term/internal/wire"
)

// User-defined commands (~/.karya/commands, <folder>/.karya/commands).
//
// The server discovers and expands them (core/server/commands.go); the
// terminal only lists them. It asks with the "commands" query at start, after
// every turn and on /commands, and merges the answer into the slash menu,
// /help and the ctrl+p palette. Running one is an ordinary submit of the
// line as typed ("/review 42"); the server expands it, so the terminal never
// reads command files and never links the engine.
//
// The list is package state, like the builtin table: one terminal runs one
// Model.

// userCmdWire is one command as the "commands" query sends it.
type userCmdWire struct {
	Name          string `json:"name"`
	Scope         string `json:"scope"`
	Description   string `json:"description"`
	ArgumentHint  string `json:"argument_hint"`
	UserInvocable bool   `json:"user_invocable"`
	Path          string `json:"path"`
}

type userCmdSet struct {
	Commands []userCmdWire `json:"commands"`
	Problems []struct {
		Path   string `json:"path"`
		Reason string `json:"reason"`
	} `json:"problems"`
}

var userCmds struct {
	list     []command // menu rows, user: true
	problems []string  // skipped files and shadowed names, for /commands
	show     bool      // /commands asked: print the next answer
}

// commandsCmd is the /commands builtin: lists the user's commands, re-reading
// the files (the server reads them on every query, so this is the reload).
var commandsCmd = command{name: "commands", desc: "your prompt commands (~/.karya/commands, .karya/commands); re-reads them", run: func(m *Model, _ string) tea.Cmd {
	userCmds.show = true
	m.cfg.Send(wire.Query{Name: "commands"})
	return nil
}}

// allCommands is the builtins, then the user's commands that do not reuse a
// builtin's name.
func allCommands() []command {
	out := make([]command, 0, len(commands)+1+len(userCmds.list))
	out = append(out, commands...)
	out = append(out, commandsCmd)
	return append(out, userCmds.list...)
}

// builtinName reports whether name is taken by a terminal builtin.
func builtinName(name string) bool {
	if _, ok := aliases[name]; ok || name == commandsCmd.name {
		return true
	}
	for _, c := range commands {
		if c.name == name {
			return true
		}
	}
	return false
}

// refreshUserCommands asks the server for the current list.
func (m *Model) refreshUserCommands() { m.cfg.Send(wire.Query{Name: "commands"}) }

// setUserCommands takes a "commands" result. An error (an older server that
// has no such query) leaves the menu as it was, quietly unless /commands
// asked.
func (m *Model) setUserCommands(r wire.Result) {
	show := userCmds.show
	userCmds.show = false
	var set userCmdSet
	if r.Error || json.Unmarshal([]byte(r.Output), &set) != nil {
		if show {
			m.tr.addErr("commands: " + r.Output)
		}
		return
	}
	var list []command
	var shadowed []string
	for _, c := range set.Commands {
		if !c.UserInvocable {
			continue
		}
		if builtinName(c.Name) {
			shadowed = append(shadowed, fmt.Sprintf("%s: /%s is a built-in command; rename the file", c.Path, c.Name))
			continue
		}
		desc := c.Description
		if c.Scope == "project" {
			desc += " (project)"
		} else {
			desc += " (user)"
		}
		list = append(list, command{name: c.Name, args: c.ArgumentHint, desc: desc, user: true})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].name < list[j].name })
	userCmds.list = list
	userCmds.problems = shadowed
	for _, p := range set.Problems {
		userCmds.problems = append(userCmds.problems, p.Path+": "+p.Reason)
	}
	if show {
		m.tr.addOut(userCommandsText())
	}
}

// userCommandsText is what /commands prints.
func userCommandsText() string {
	var b strings.Builder
	if len(userCmds.list) == 0 {
		b.WriteString("no prompt commands yet: add a markdown file to ~/.karya/commands/ or .karya/commands/ (subfolders become name:spaces)")
	}
	for i, c := range userCmds.list {
		if i > 0 {
			b.WriteByte('\n')
		}
		name := "/" + c.name
		if c.args != "" {
			name += " " + c.args
		}
		b.WriteString(name + strings.Repeat(" ", max(1, 24-len(name))) + c.desc)
	}
	if len(userCmds.problems) > 0 {
		b.WriteString("\n\nskipped:")
		for _, p := range userCmds.problems {
			b.WriteString("\n  " + p)
		}
	}
	return b.String()
}

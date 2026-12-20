package server

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/muthuishere/karya/core/hooks"
	"os"
	"strings"

	tn "github.com/muthuishere/toolnexus/golang"

	"github.com/muthuishere/karya/core/commands"
)

// User-defined slash commands (docs/specs/slash-commands.md).
//
// The split: the server discovers and expands commands, so the terminal,
// karya -p and karya acp all run them the same way and the terminal never
// reads command files itself. A client lists them with the "commands"
// query (JSON) and runs one by submitting the line as typed, "/name args":
// submit expands it before the turn starts. "//name …" is the escape: it
// reaches the model as "/name …", never expanded. Any other "//" text (a
// code comment, "//host/path") is sent unchanged.
//
// Files are read on every list and every command submit, so a new or
// edited command works at once; there is nothing to reload.

// CommandTurn is what a user command adds to its turn: the allowed-tools
// narrowing and the model override. Nil on an ordinary turn.
type CommandTurn struct {
	Name  string
	Rules []commands.Rule // non-empty: only these tools may run this turn
	Model string          // "provider/model" from the registry; "" = the session's
}

// commandHome is the user's home for ~/.karya/commands (tests swap it).
var commandHome = func() string { h, _ := os.UserHomeDir(); return h }

func (s *Server) commandSet() commands.Set { return commands.Discover(commandHome(), s.Root) }

// expandSubmit turns a submitted line into the turn's prompt. A "/name"
// that names no command is sent unchanged; "//name" sends "/name". The error is
// the submit's rejection reason.
func (s *Server) expandSubmit(line string) (string, *CommandTurn, error) {
	if _, _, ok := commands.SplitLine(strings.TrimPrefix(line, "/")); ok && strings.HasPrefix(line, "//") {
		return line[1:], nil, nil // the escape: "//review" sends "/review"
	}
	name, args, ok := commands.SplitLine(line)
	if !ok {
		return line, nil, nil
	}
	c, ok := s.commandSet().Find(name)
	if !ok {
		return line, nil, nil
	}
	if !c.UserInvocable {
		return "", nil, fmt.Errorf("/%s is set user-invocable: false (only the model runs it)", name)
	}
	prompt, err := commands.Expand(c, args)
	if err != nil {
		return "", nil, err
	}
	rules, err := commands.ParseRules(c.AllowedTools)
	if err != nil { // Discover validated them; a file edited since can still be wrong
		return "", nil, fmt.Errorf("/%s: allowed-tools: %v", name, err)
	}
	if len(rules) == 0 && c.Model == "" {
		return prompt, nil, nil
	}
	return prompt, &CommandTurn{Name: name, Rules: rules, Model: c.Model}, nil
}

// queryCommands lists the commands as JSON ({commands, problems}); the
// terminal merges them into its slash menu, ACP advertises them.
func queryCommands(s *Server, _ context.Context, _, _ string) (string, error) {
	set := s.commandSet()
	if set.Commands == nil {
		set.Commands = []commands.Command{}
	}
	b, err := json.Marshal(set)
	return string(b), err
}

// narrow wraps a permission gate (nil = none, e.g. bypass) with a
// command's allowed-tools: a tool outside them is refused before the gate
// runs. It only ever takes permission away: an allowed tool still goes
// through the gate and its ask, and no "always" grant is made here.
func narrow(ct *CommandTurn, gate func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error)) func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error) {
	if ct == nil || len(ct.Rules) == 0 {
		return gate
	}
	refuse := func(toolName string, args map[string]any) *tn.ToolOverride {
		name, args := unwrapCall(toolName, args)
		if commands.Allows(ct.Rules, name, args) {
			return nil
		}
		return &tn.ToolOverride{Result: &tn.ToolResult{IsError: true, Output: fmt.Sprintf(
			"Not allowed: /%s limits this turn to %s. Do not retry %s; work with those tools or tell the user what you need.",
			ct.Name, commands.Describe(ct.Rules), name)}}
	}
	return func(ctx context.Context, ev tn.BeforeToolEvent) (*tn.ToolOverride, error) {
		if ov := refuse(ev.Name, ev.Args); ov != nil {
			return ov, nil
		}
		if gate == nil {
			return nil, nil
		}
		ov, err := gate(ctx, ev)
		// A PermissionRequest hook may answer allow with updatedInput: the
		// limits hold for the call that will really run.
		if err == nil && ov != nil && ov.Result == nil && ov.Args != nil {
			if lo := refuse(ev.Name, ov.Args); lo != nil {
				return lo, nil
			}
		}
		return ov, err
	}
}

// turnGate is the turn's tool gate: permission asks, narrowed by a command.
func (e *Toolnexus) turnGate(session string, h TurnHooks) func(context.Context, tn.BeforeToolEvent) (*tn.ToolOverride, error) {
	return narrow(h.Command, e.permitHook(session, h.Mode, h.WaitFor))
}

// commandProvider is the provider a command's model frontmatter asks for,
// resolved through the provider registry; nil when the turn keeps the
// session's model. Narrowing needs Karya's own tool loop, so a command with
// allowed-tools is refused on an ACP or exec agent, which runs its own.
func (e *Toolnexus) commandProvider(session string, h TurnHooks) (*Provider, error) {
	ct := h.Command
	if ct == nil {
		return nil, nil
	}
	var over *Provider
	if ct.Model != "" {
		reg := e.Registry()
		if reg == nil {
			return nil, fmt.Errorf("/%s asks for model %q, but there is no provider config (models come from KARYA_* env vars); add ~/.karya/karya.json or set model: inherit", ct.Name, ct.Model)
		}
		p, err := e.fromRef(reg, ct.Model)
		if err != nil {
			return nil, fmt.Errorf("/%s: model %q: %v", ct.Name, ct.Model, err)
		}
		if len(p.ACP) > 0 {
			return nil, fmt.Errorf("/%s: model %q is an ACP agent with its own history; a command can only switch to an API model for one turn", ct.Name, ct.Model)
		}
		if cur, err := e.ProviderFor(session); err != nil || cur.Ref != p.Ref {
			over = &p
		}
	}
	if len(ct.Rules) > 0 {
		p := over
		if p == nil {
			cur, err := e.ProviderFor(session)
			if err != nil {
				return nil, err
			}
			p = &cur
		}
		if len(p.ACP) > 0 || len(p.Exec) > 0 {
			return nil, fmt.Errorf("/%s sets allowed-tools, but %s is an agent that runs its own tools, which Karya cannot limit; switch to an API model (/model) to run it", ct.Name, p.label())
		}
	}
	return over, nil
}

// commandTool lets the model run a user command that does not set
// disable-model-invocation: it returns the expanded prompt as instructions.
// The command's allowed-tools and model apply only when the user runs it
// (they are per turn, and this call is already inside one).
func (e *Toolnexus) commandTool() tn.Tool {
	home := commandHome()
	return tn.Tool{
		Name:        "slash_command",
		Description: "Run one of the user's slash commands (prompt files in .karya/commands): returns its instructions with the arguments filled in; then do what they say. Call with an empty name to list the commands you may run.",
		Hints:       &tn.ToolHints{ReadOnly: true},
		InputSchema: tn.JSONSchema{
			"type": "object",
			"properties": map[string]any{
				"name":      map[string]any{"type": "string", "description": "command name without the slash, e.g. \"review\" or \"git:pr\"; empty lists them"},
				"arguments": map[string]any{"type": "string", "description": "the argument text, as the user would type it after the name"},
			},
			"additionalProperties": false,
		},
		Execute: func(args map[string]any, _ *tn.ToolContext) (tn.ToolResult, error) {
			name, _ := args["name"].(string)
			name = strings.TrimPrefix(strings.TrimSpace(name), "/")
			argText, _ := args["arguments"].(string)
			set := commands.Discover(home, e.root)
			if name == "" {
				var b strings.Builder
				for _, c := range set.Commands {
					if !c.ModelInvocable {
						continue
					}
					fmt.Fprintf(&b, "/%s", c.Name)
					if c.ArgumentHint != "" {
						fmt.Fprintf(&b, " %s", c.ArgumentHint)
					}
					fmt.Fprintf(&b, ": %s", oneLine(c.Description, 200))
					if c.WhenToUse != "" {
						fmt.Fprintf(&b, " (use when: %s)", oneLine(c.WhenToUse, 200))
					}
					b.WriteByte('\n')
				}
				if b.Len() == 0 {
					return tn.ToolResult{Output: "no slash commands you may run here"}, nil
				}
				return tn.ToolResult{Output: strings.TrimRight(b.String(), "\n")}, nil
			}
			c, ok := set.Find(name)
			if !ok {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("no slash command /%s; call slash_command with an empty name to list them", name)}, nil
			}
			if !c.ModelInvocable {
				return tn.ToolResult{IsError: true, Output: fmt.Sprintf("/%s is reserved for the user (disable-model-invocation); do not run it yourself, suggest the user types /%s", name, name)}, nil
			}
			out, err := commands.Expand(c, argText)
			if err != nil {
				return tn.ToolResult{IsError: true, Output: err.Error()}, nil
			}
			return tn.ToolResult{Output: out}, nil
		},
	}
}

// hasModelCommands reports whether any command exists the model may run;
// the slash_command tool is registered only then.
func (e *Toolnexus) hasModelCommands() bool {
	for _, c := range commands.Discover(commandHome(), e.root).Commands {
		if c.ModelInvocable {
			return true
		}
	}
	return false
}

// promptExpanded fires UserPromptExpansion: a typed "/name args" became
// prompt. A blocking hook refuses the submit.
func (s *Server) promptExpanded(session, line, prompt string) error {
	e, ok := s.engineReady().(*Toolnexus)
	if !ok {
		return nil
	}
	name, args, _ := commands.SplitLine(line)
	r := e.fireEvent(context.Background(), hooks.UserPromptExpansion, session, map[string]any{
		"command": name, "args": args, "prompt": line, "expanded_prompt": prompt})
	return blocked(hooks.UserPromptExpansion, r)
}

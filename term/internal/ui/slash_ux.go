package ui

// Session-UX slash commands, added after slash.go's table (this file's init
// runs after slash.go's: files initialise in name order).

func init() {
	for i := range commands {
		if commands[i].name == "name" { // one naming path: /name is /rename
			commands[i].args, commands[i].run = "[name]", rename
			commands[i].desc = "name this session (unique among live sessions on this machine)"
		}
	}
	commands = append(commands,
		command{name: "rename", args: "[name]", desc: "rename this session; empty: name it from the first prompt", run: rename},
		command{name: "output-style", args: "[style]", desc: "list output styles, or switch this session's", run: outputStyleCmd},
		command{name: "keybindings", args: "[show]", desc: "show key bindings and edit ~/.karya/keybindings.json", run: keybindingsCmd},
	)
}

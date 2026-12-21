//go:build !windows

package shell

func argv() []string { return []string{"sh", "-c"} }

// Escape is line as it must be handed to the shell as one argument.
func Escape(line string) string { return line }

package shell

import (
	"os"
	"strings"
)

func argv() []string {
	name := os.Getenv("COMSPEC")
	if name == "" {
		name = "cmd"
	}
	return []string{name, "/d", "/s", "/c"}
}

// quoteVar holds one double quote.
const quoteVar = "KARYA_Q"

// Escape is line as it must be handed to cmd.exe as one argument. Go writes
// each " in an argument as \", which cmd.exe does not know, so a quoted path
// or message broke the command. cmd.exe expands variables before it looks at
// quotes, so %KARYA_Q% is as good as a typed ".
func Escape(line string) string {
	os.Setenv(quoteVar, "\"")
	return strings.ReplaceAll(line, "\"", "%"+quoteVar+"%")
}

package shell

import (
	"crypto/rand"
	"os"
	"strings"
	"sync"
)

func argv() []string {
	name := os.Getenv("COMSPEC")
	if name == "" {
		name = "cmd"
	}
	return []string{name, "/d", "/s", "/c"}
}

// quoteVar names the variable that holds one double quote. The name is random,
// so that text in a command does not name it by accident or on purpose.
var (
	quoteMu  sync.Mutex
	quoteVar string
)

const quotePrefix = "KARYA_Q"

// Escape is line as it must be handed to cmd.exe as one argument. Go writes
// each " in an argument as \", which cmd.exe does not know, so a quoted path
// or message broke the command. cmd.exe expands variables before it looks at
// quotes, so the variable is as good as a typed ".
//
// A line that already names the variable gets a new one, and the old one is
// unset: expanded there, it would end the quotes around that text.
func Escape(line string) string {
	quoteMu.Lock()
	defer quoteMu.Unlock()
	if quoteVar == "" { // the Karya that started this one may have left its own
		for _, kv := range os.Environ() {
			if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(strings.ToUpper(name), quotePrefix) {
				os.Unsetenv(name)
			}
		}
	}
	for quoteVar == "" || strings.Contains(strings.ToUpper(line), quoteVar) {
		if quoteVar != "" {
			os.Unsetenv(quoteVar)
		}
		quoteVar = quotePrefix + rand.Text()
		os.Setenv(quoteVar, "\"")
	}
	return strings.ReplaceAll(line, "\"", "%"+quoteVar+"%")
}

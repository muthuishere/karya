// Command karya-term is kept for development; users run the single karya binary.
package main

import (
	"os"

	"github.com/muthuishere/karya/term/internal/tui"
)

func main() { os.Exit(tui.Main(os.Args[1:])) }

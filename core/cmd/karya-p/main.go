// Command karya-p is kept for development; users run the single karya binary.
package main

import (
	"os"

	"github.com/muthuishere/karya/core/cli/prompt"
)

func main() { os.Exit(prompt.Main(os.Args[1:])) }

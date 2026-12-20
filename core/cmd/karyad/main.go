// Command karyad is kept for development; users run the single karya binary.
package main

import (
	"os"

	"github.com/muthuishere/karya/core/cli/serve"
)

func main() { os.Exit(serve.Main(os.Args[1:])) }

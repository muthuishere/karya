// Command karya-connect is kept for development; users run the single karya binary.
package main

import (
	"os"

	"github.com/muthuishere/karya/core/cli/connect"
)

func main() { os.Exit(connect.Main(os.Args[1:])) }

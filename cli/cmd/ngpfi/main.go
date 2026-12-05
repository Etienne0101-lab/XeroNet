// Command ngpfi is the NGP-FI command-line interface (master prompt §6.1).
package main

import (
	"os"

	"ngpfi/cli/internal/cli"
)

func main() {
	os.Exit(cli.Execute(os.Args[1:]))
}

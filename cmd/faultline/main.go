// Command faultline compiles a SPEC.md/PLAN.md into an executable behavioral
// twin, explores it for invariant violations, and later checks an
// implementation for conformance.
package main

import (
	"os"

	"github.com/dshills/faultline/internal/cli"
)

func main() { os.Exit(cli.Main()) }

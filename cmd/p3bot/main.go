// Command p3bot installs, updates, uninstalls, lists, and diagnoses the
// p3bot tools.
package main

import (
	"os"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/interrupt"

	"github.com/p3bot/p3bot/internal/cli"
)

func main() {
	os.Exit(fault.ExitCode(interrupt.Run(cli.Execute)))
}

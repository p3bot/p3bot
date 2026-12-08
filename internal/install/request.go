// Package install puts p3bot tools on the machine, one module at a time, as
// transactions. It decides each tool's outcome from its record and file
// before asking Go or the network anything, so a tool already installed
// reports existing offline.
package install

import (
	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/request"
)

// Parse validates the requested tools before any work: every name is in
// the index, and binaries of one module share one version. all requests
// every tool in index order.
func Parse(args []string, all bool) ([]request.Spec, error) {
	switch {
	case all && len(args) > 0:
		return nil, fault.CodeInvalidArgument.New("--all installs every tool and takes no tool names",
			"p3bot install --all, or name the tools without --all")
	case all:
		var specs []request.Spec
		for _, t := range index.Tools() {
			specs = append(specs, request.Spec{Tool: t})
		}
		return specs, nil
	case len(args) == 0:
		return nil, fault.CodeInputRequired.New("name the tools to install, or use --all",
			"p3bot install <tool>[@version]..., or p3bot install --all").WithValidValues(index.Names()...)
	}
	return request.Parse("install", args)
}

// Package install puts p3bot tools on the machine, one module at a time, as
// transactions. It decides each tool's outcome from its record and file
// before asking Go or the network anything, so a tool already installed
// reports existing offline.
package install

import (
	"fmt"
	"slices"
	"strings"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/index"
)

// Spec is one requested tool and its version query, empty when unpinned.
type Spec struct {
	Tool  index.Tool
	Query string
}

// Parse validates the requested tools before any work: every name is in
// the index, and binaries of one module share one version. all requests
// every tool in index order.
func Parse(args []string, all bool) ([]Spec, error) {
	switch {
	case all && len(args) > 0:
		return nil, fault.CodeInvalidArgument.New("--all installs every tool and takes no tool names",
			"p3bot install --all, or name the tools without --all")
	case all:
		var specs []Spec
		for _, t := range index.Tools() {
			specs = append(specs, Spec{Tool: t})
		}
		return specs, nil
	case len(args) == 0:
		return nil, fault.CodeInputRequired.New("name the tools to install, or use --all",
			"p3bot install <tool>[@version]..., or p3bot install --all").WithValidValues(index.Names()...)
	}

	var specs []Spec
	var unknown []string
	for _, arg := range args {
		name, query, pinned := strings.Cut(arg, "@")
		t, ok := index.Lookup(name)
		if !ok {
			unknown = append(unknown, name)
			continue
		}
		if pinned && (query == "" || strings.ContainsFunc(query, func(r rune) bool { return r <= ' ' || r == 0x7f })) {
			return nil, fault.CodeInvalidArgument.New(fmt.Sprintf("version %q in %q is empty or contains spaces or control characters", query, arg),
				fmt.Sprintf("p3bot install %s@<version>, such as %s@latest or %s@v1.2.3", name, name, name))
		}
		i := slices.IndexFunc(specs, func(s Spec) bool { return s.Tool.Name == name })
		switch {
		case i < 0:
			specs = append(specs, Spec{Tool: t, Query: query})
		case specs[i].Query != query:
			return nil, fault.CodeInvalidArgument.New(fmt.Sprintf("%s is requested twice with different versions", name),
				"name "+name+" once")
		}
	}
	if len(unknown) > 0 {
		return nil, fault.CodeNotFound.New(fmt.Sprintf("p3bot does not manage %s", strings.Join(unknown, ", ")),
			"name tools from the valid values").WithValidValues(index.Names()...)
	}
	for _, s := range specs {
		for _, o := range specs {
			if s.Tool.Module == o.Tool.Module && s.Query != "" && o.Query != "" && s.Query != o.Query {
				return nil, fault.CodeInvalidArgument.New(
					fmt.Sprintf("%s@%s and %s@%s are built from %s, so they must share one version", s.Tool.Name, s.Query, o.Tool.Name, o.Query, s.Tool.Module),
					fmt.Sprintf("pin both to one version, such as p3bot install %s@%s %s@%s", s.Tool.Name, s.Query, o.Tool.Name, s.Query))
			}
		}
	}
	return specs, nil
}

// Names returns the tool names of specs, for a retry command.
func Names(specs []Spec) []string {
	out := make([]string, len(specs))
	for i, s := range specs {
		out[i] = s.Tool.Name
	}
	return out
}

// modules groups specs by module, in order of first appearance, with each
// module's shared pin.
func modules(specs []Spec) []moduleRequest {
	var out []moduleRequest
	for _, s := range specs {
		i := slices.IndexFunc(out, func(m moduleRequest) bool { return m.module == s.Tool.Module })
		if i < 0 {
			out = append(out, moduleRequest{module: s.Tool.Module})
			i = len(out) - 1
		}
		out[i].specs = append(out[i].specs, s)
		if s.Query != "" {
			out[i].pin = s.Query
		}
	}
	return out
}

type moduleRequest struct {
	module string
	specs  []Spec
	// pin is the version query every binary of the module takes, empty when
	// none was pinned.
	pin string
}

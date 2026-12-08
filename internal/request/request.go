// Package request parses the tools a command names, as tool or
// tool@version, and groups them by module. Binaries of one module always run
// one version, so a module takes at most one version query.
package request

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

// Parse validates named tools before any work: every name is in the index,
// a tool named twice asks for one version, and binaries of one module are
// not pinned to different versions. command is the p3bot command the names
// belong to, such as "install", for the fixes.
func Parse(command string, args []string) ([]Spec, error) {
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
				fmt.Sprintf("p3bot %s %s@<version>, such as %s@latest or %s@v1.2.3", command, name, name, name))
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
		return nil, Unmanaged(unknown...)
	}
	for _, s := range specs {
		for _, o := range specs {
			if s.Tool.Module == o.Tool.Module && s.Query != "" && o.Query != "" && s.Query != o.Query {
				return nil, fault.CodeInvalidArgument.New(
					fmt.Sprintf("%s@%s and %s@%s are built from %s, so they must share one version", s.Tool.Name, s.Query, o.Tool.Name, o.Query, s.Tool.Module),
					fmt.Sprintf("pin both to one version, such as p3bot %s %s@%s %s@%s", command, s.Tool.Name, s.Query, o.Tool.Name, s.Query))
			}
		}
	}
	return specs, nil
}

// Unmanaged is the NOT_FOUND error for names the index does not hold, with
// every managed name as the valid values.
func Unmanaged(names ...string) error {
	return fault.CodeNotFound.New(fmt.Sprintf("p3bot does not manage %s", strings.Join(names, ", ")),
		"name tools from the valid values").WithValidValues(index.Names()...)
}

// Names returns the tool names of specs, for a retry command.
func Names(specs []Spec) []string {
	out := make([]string, len(specs))
	for i, s := range specs {
		out[i] = s.Tool.Name
	}
	return out
}

// Args returns each spec as the argument that names it: the tool name, or
// name@query when a version was pinned. A query can hold shell
// metacharacters, so a command line built from Args is quoted by the caller.
func Args(specs []Spec) []string {
	out := make([]string, len(specs))
	for i, s := range specs {
		out[i] = s.Tool.Name
		if s.Query != "" {
			out[i] += "@" + s.Query
		}
	}
	return out
}

// Module is the requested binaries of one module.
type Module struct {
	Path  string
	Specs []Spec
	// Pin is the version query every binary of the module takes, empty
	// when none was pinned.
	Pin string
}

// Modules groups specs by module, in order of first appearance, with each
// module's shared pin.
func Modules(specs []Spec) []Module {
	var out []Module
	for _, s := range specs {
		i := slices.IndexFunc(out, func(m Module) bool { return m.Path == s.Tool.Module })
		if i < 0 {
			out = append(out, Module{Path: s.Tool.Module})
			i = len(out) - 1
		}
		out[i].Specs = append(out[i].Specs, s)
		if s.Query != "" {
			out[i].Pin = s.Query
		}
	}
	return out
}

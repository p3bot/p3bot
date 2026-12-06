// Package deps detects the runtime dependencies a manifest declares. A
// missing dependency is a warning: p3bot never installs one, and never
// blocks an install on one.
package deps

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/pathcheck"
)

// Env is what detection reads.
type Env struct {
	// PATH is searched for a program dependency's any_of names.
	PATH string
	// Home expands ~/ in a dependency's paths.
	Home string
	GOOS string
	// Owned reports whether p3bot installed the named tool and its file is
	// intact. A tool dependency is checked only this way, never on PATH.
	Owned func(tool string) bool
}

// Missing returns a warning for each dependency in m that env lacks, naming
// tools as the binaries that need it, in dependency name order.
func Missing(m manifest.Manifest, tools []string, env Env) []fault.WarningPayload {
	names := make([]string, 0, len(m.Dependencies))
	for name := range m.Dependencies {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []fault.WarningPayload
	for _, name := range names {
		d := m.Dependencies[name]
		if d.IsTool() {
			if env.Owned == nil || !env.Owned(d.Tool) {
				out = append(out, toolWarning(name, d, tools))
			}
			continue
		}
		if !env.found(d) {
			out = append(out, programWarning(name, d, tools, env.GOOS))
		}
	}
	return out
}

func (env Env) found(d manifest.Dependency) bool {
	for _, cmd := range d.AnyOf {
		if _, ok := pathcheck.Find(cmd, env.PATH); ok {
			return true
		}
	}
	for _, p := range d.Paths[env.GOOS] {
		if rest, ok := strings.CutPrefix(p, "~/"); ok {
			if env.Home == "" {
				continue
			}
			p = filepath.Join(env.Home, rest)
		}
		if pathcheck.Runnable(p) {
			return true
		}
	}
	return false
}

func programWarning(name string, d manifest.Dependency, tools []string, goos string) fault.WarningPayload {
	looked := slices.Clone(d.AnyOf)
	looked = append(looked, d.Paths[goos]...)
	fix := d.Obtain.Linux
	if goos == "darwin" {
		fix = d.Obtain.Darwin
	}
	return fault.WarningPayload{
		Code:    codes.DependencyMissing,
		Message: fmt.Sprintf("%s %s %s (%s); none of %s was found", strings.Join(tools, ", "), needs(tools), name, d.Description, strings.Join(looked, ", ")),
		Fix:     fix,
		Details: fault.Details{{"dependency", name}},
	}
}

func toolWarning(name string, d manifest.Dependency, tools []string) fault.WarningPayload {
	fix := "p3bot install " + d.Tool
	if _, ok := index.Lookup(d.Tool); !ok {
		fix = "p3bot update p3bot, then p3bot install " + d.Tool
	}
	return fault.WarningPayload{
		Code:    codes.DependencyMissing,
		Message: fmt.Sprintf("%s %s %s (%s), which p3bot has not installed", strings.Join(tools, ", "), needs(tools), d.Tool, d.Description),
		Fix:     fix,
		Details: fault.Details{{"dependency", name}},
	}
}

func needs(tools []string) string {
	if len(tools) == 1 {
		return "needs"
	}
	return "need"
}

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
	// Home expands ~/ in a dependency's paths. When it is empty, a ~/ path
	// cannot be checked, and HomeErr, when set, says why.
	Home    string
	HomeErr error
	GOOS    string
	// Owned reports whether p3bot installed the named tool and its file is
	// intact. A tool dependency is checked only this way, never on PATH.
	Owned func(tool string) bool
}

// Status is one declared dependency and whether it was found.
type Status struct {
	Name       string
	Dependency manifest.Dependency
	Found      bool
	// Unknown is a program dependency not found anywhere p3bot could look,
	// with a ~/ path left unchecked because the home directory is unknown.
	// Found is false, and the dependency is not known to be missing.
	Unknown bool
	// Path is where a program dependency was found, empty for a tool
	// dependency or one not found.
	Path string
}

// Check reports each dependency in m against env, in dependency name order.
func Check(m manifest.Manifest, env Env) []Status {
	names := make([]string, 0, len(m.Dependencies))
	for name := range m.Dependencies {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Status, len(names))
	for i, name := range names {
		d := m.Dependencies[name]
		s := Status{Name: name, Dependency: d}
		if d.IsTool() {
			s.Found = env.Owned != nil && env.Owned(d.Tool)
		} else {
			s.Path, s.Found, s.Unknown = env.find(d)
		}
		out[i] = s
	}
	return out
}

// Fix is how to obtain the dependency on goos.
func (s Status) Fix(goos string) string {
	d := s.Dependency
	if d.IsTool() {
		if _, ok := index.Lookup(d.Tool); !ok {
			return "p3bot update p3bot, then p3bot install " + d.Tool
		}
		return "p3bot install " + d.Tool
	}
	if goos == "darwin" {
		return d.Obtain.Darwin
	}
	return d.Obtain.Linux
}

// Missing returns a warning for each dependency in m that env lacks, naming
// tools as the binaries that need it, in dependency name order.
func Missing(m manifest.Manifest, tools []string, env Env) []fault.WarningPayload {
	var out []fault.WarningPayload
	for _, s := range Check(m, env) {
		if !s.Found && !s.Unknown {
			out = append(out, s.Warning(tools, env.GOOS))
		}
	}
	return out
}

// Warning is the warning for s when it is missing, naming tools as the
// binaries that need it.
func (s Status) Warning(tools []string, goos string) fault.WarningPayload {
	if s.Dependency.IsTool() {
		return toolWarning(s, tools)
	}
	return programWarning(s, tools, goos)
}

// find returns where d was found. Not found, unknown reports that a ~/ path
// went unchecked because Home is empty.
func (env Env) find(d manifest.Dependency) (path string, found, unknown bool) {
	for _, cmd := range d.AnyOf {
		if p, ok := pathcheck.Find(cmd, env.PATH); ok {
			return p, true, false
		}
	}
	for _, p := range d.Paths[env.GOOS] {
		if rest, ok := strings.CutPrefix(p, "~/"); ok {
			if env.Home == "" {
				unknown = true
				continue
			}
			p = filepath.Join(env.Home, rest)
		}
		if pathcheck.Runnable(p) {
			return p, true, false
		}
	}
	return "", false, unknown
}

// HomeUnknown is the HOME_UNKNOWN error for statuses left Unknown because
// the home directory is unknown, naming each such dependency. It is nil when
// none is.
func HomeUnknown(statuses []Status, env Env) error {
	var names []string
	for _, s := range statuses {
		if s.Unknown {
			names = append(names, s.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	cause := "no home directory is set"
	if env.HomeErr != nil {
		cause = env.HomeErr.Error()
	}
	return codes.HomeUnknown.New(
		fmt.Sprintf("cannot tell whether %s %s present, because the home directory cannot be read: %s",
			strings.Join(names, ", "), isAre(names), cause),
		"set HOME to your home directory and rerun").
		WithDetails([2]string{"dependencies", strings.Join(names, ",")})
}

func isAre(names []string) string {
	if len(names) == 1 {
		return "is"
	}
	return "are"
}

func programWarning(s Status, tools []string, goos string) fault.WarningPayload {
	d := s.Dependency
	looked := slices.Clone(d.AnyOf)
	looked = append(looked, d.Paths[goos]...)
	return fault.WarningPayload{
		Code:    codes.DependencyMissing,
		Message: fmt.Sprintf("%s %s %s (%s); none of %s was found", strings.Join(tools, ", "), needs(tools), s.Name, d.Description, strings.Join(looked, ", ")),
		Fix:     s.Fix(goos),
		Details: fault.Details{{"dependency", s.Name}, {"looked_for", strings.Join(looked, ", ")}},
	}
}

func toolWarning(s Status, tools []string) fault.WarningPayload {
	d := s.Dependency
	return fault.WarningPayload{
		Code:    codes.DependencyMissing,
		Message: fmt.Sprintf("%s %s %s (%s), which p3bot has not installed", strings.Join(tools, ", "), needs(tools), d.Tool, d.Description),
		Fix:     s.Fix(""),
		Details: fault.Details{{"dependency", s.Name}, {"tool", d.Tool}},
	}
}

func needs(tools []string) string {
	if len(tools) == 1 {
		return "needs"
	}
	return "need"
}

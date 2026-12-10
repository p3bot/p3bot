// Package quickstart builds the onboarding prompt an agent acts on: the
// agents detected, the tools p3bot installed and their missing dependencies,
// the tools that need attention, and the exact commands to run next.
//
// It reads records, files, and PATH only. It never touches the network,
// runs no go and no tool, and judges each binary from its record and file
// hash alone.
package quickstart

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/skill/catalog"

	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/envinfo"
	"github.com/p3bot/p3bot/internal/inventory"
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
)

// Env is what the prompt is built from.
type Env struct {
	Store record.Store
	PATH  string
	// Deps is what dependency detection reads.
	Deps deps.Env
	// Agents is what agent detection reads.
	Agents catalog.Env
}

// Prompt returns the prompt, and warnings for what it could not tell:
// agents' skills roots or dependencies under a home directory that cannot
// be read.
func Prompt(ctx context.Context, env Env) (string, []fault.WarningPayload) {
	agents, warnings := envinfo.Agents(env.Agents)
	s := survey(ctx, env)
	warnings = append(warnings, s.warnings...)

	var b strings.Builder
	b.WriteString("You are setting up the p3bot tools on this machine. p3bot installs, updates, uninstalls, and diagnoses them, " +
		"never prompts, and changes nothing it did not install. Load the p3bot skill, or run p3bot skill, for its commands and exit codes. " +
		"Run the commands below as written.\n")

	b.WriteString("\nAgents on PATH: ")
	if len(agents) == 0 {
		b.WriteString("none found\n")
	} else {
		ids := make([]string, len(agents))
		for i, a := range agents {
			ids[i] = a.ID
		}
		slices.Sort(ids)
		b.WriteString(strings.Join(ids, ", ") + "\n")
		if slices.ContainsFunc(agents, func(a envinfo.Agent) bool { return !a.SkillsRootKnown }) {
			b.WriteString("Their skills roots are unknown, because the home directory cannot be read: set HOME, then run p3bot env.\n")
		}
	}

	section(&b, "Installed by p3bot:", s.installed)
	section(&b, "Needs attention; do not run these until p3bot doctor reports them fixed:", s.attention)
	section(&b, "Skill and dependencies unknown:", s.unreadable)
	section(&b, "Missing dependencies of installed tools:", s.missing)
	if len(s.notInstalled) > 0 {
		fmt.Fprintf(&b, "\nNot installed: %s\n", strings.Join(s.notInstalled, ", "))
	}

	var next []string
	if len(s.attention) > 0 || len(s.unreadable) > 0 || s.pathProblem {
		next = append(next, "p3bot doctor    # follow each problem's fix")
	}
	next = append(next, s.skills...)
	for _, name := range s.notInstalled {
		next = append(next, "p3bot get "+name+"    # its dependencies, before installing it")
	}
	if len(s.notInstalled) > 0 {
		next = append(next, "p3bot install "+strings.Join(s.notInstalled, " ")+
			"    # or p3bot install --all; each tool's preconditions are checked first, and a tool it refuses is left unchanged")
	}
	if len(next) == 0 {
		next = append(next, "p3bot list    # every tool is installed; this shows which are outdated")
	}
	section(&b, "Next:", next)
	return b.String(), warnings
}

func section(b *strings.Builder, heading string, items []string) {
	if len(items) == 0 {
		return
	}
	b.WriteString("\n" + heading + "\n")
	for _, it := range items {
		b.WriteString("  " + it + "\n")
	}
}

// machine is what the survey found, as prompt lines.
type machine struct {
	installed []string
	// attention are the binaries no command may run until doctor's fixes.
	attention []string
	// unreadable are the installed binaries whose recorded manifest cannot be
	// read. The binaries are intact and may run.
	unreadable []string
	// missing are the dependencies installed tools lack or that cannot be told.
	missing []string
	// skills are the commands that install installed tools' skills.
	skills       []string
	notInstalled []string
	// pathProblem is an installed tool PATH does not run.
	pathProblem bool
	warnings    []fault.WarningPayload
}

func survey(ctx context.Context, env Env) machine {
	var m machine
	entries := inventory.Lister{Store: env.Store}.List(ctx)
	// manifests is each module's first installed binary's recorded manifest,
	// including a parse that failed, stored as nil. A later binary does not
	// replace it. Dependency checks use this, as doctor does. Each binary's
	// skill command is decided from its own record.
	manifests := map[string]*manifest.Manifest{}
	// modules, in index order, key installed: each module's installed binaries.
	var modules []string
	installed := map[string][]string{}
	for _, e := range entries {
		switch e.State {
		case inventory.NotInstalled:
			m.notInstalled = append(m.notInstalled, e.Tool.Name)
		// Current and Outdated need a lookup, which is never made here.
		case inventory.Intact, inventory.Current, inventory.Outdated:
			m.intact(e, env, manifests)
			if !slices.Contains(modules, e.Tool.Module) {
				modules = append(modules, e.Tool.Module)
			}
			installed[e.Tool.Module] = append(installed[e.Tool.Module], e.Tool.Name)
		case inventory.Missing:
			m.needs(e, e.Path+" is gone")
		case inventory.Modified:
			m.needs(e, e.Path+" is not the file p3bot installed")
		case inventory.Pending:
			m.needs(e, "a change to "+e.Pending+" at "+e.Path+" has not finished")
		case inventory.Invalid:
			m.needs(e, "its install record cannot be trusted: "+fault.Payload(e.Err).Message)
		case inventory.Unknown:
			m.needs(e, e.Path+" cannot be read: "+fault.Payload(e.Err).Message)
		}
	}
	for _, module := range modules {
		m.dependencies(installed[module], env, manifests[module])
	}
	return m
}

// intact lists e as installed and, when its own recorded manifest declares a
// skill, the command that installs it. When that manifest cannot be read, e
// stays installed and is named under skill and dependencies unknown. The
// module's dependency check keeps the first installed binary's parse,
// including a failure, and a later binary does not replace it.
func (m *machine) intact(e inventory.Entry, env Env, manifests map[string]*manifest.Manifest) {
	r := *e.Record
	line := fmt.Sprintf("%s %s at %s", r.Tool, e.Installed, r.Path)
	if pathcheck.Check(r.Tool, r.Path, env.PATH) != nil {
		line += "; PATH does not run this file, so fix PATH as p3bot doctor says"
		m.pathProblem = true
	}
	m.installed = append(m.installed, line)
	parsed, err := manifest.Parse([]byte(r.Installed.Manifest))
	if _, seen := manifests[r.Module]; !seen {
		if err == nil {
			manifests[r.Module] = &parsed
		} else {
			manifests[r.Module] = nil
		}
	}
	if err != nil {
		m.unreadable = append(m.unreadable, r.Tool+": the manifest p3bot recorded for it cannot be read")
		return
	}
	if parsed.Binaries[r.Tool].Skill {
		m.skills = append(m.skills, probe.Command(r, env.PATH, r.Tool, "skill", "install")+"    # "+r.Tool+"'s agent skill")
	}
}

// dependencies lists each dependency in mf that is missing, naming names as
// the installed binaries that need it, and warns about those that cannot be
// told. mf is their module's recorded manifest.
func (m *machine) dependencies(names []string, env Env, mf *manifest.Manifest) {
	if mf == nil {
		return
	}
	statuses := deps.Check(*mf, env.Deps)
	for _, st := range statuses {
		if !st.Found && !st.Unknown {
			w := st.Warning(names, env.Deps.GOOS)
			m.missing = append(m.missing, w.Message+". Fix: "+w.Fix)
		}
	}
	if err := deps.HomeUnknown(statuses, env.Deps); err != nil {
		p := fault.Payload(err)
		m.missing = append(m.missing, p.Message)
		m.warnings = append(m.warnings, p.Warning())
	}
}

// needs lists e as needing attention for why.
func (m *machine) needs(e inventory.Entry, why string) {
	m.attention = append(m.attention, fmt.Sprintf("%s (%s): %s", e.Tool.Name, e.State, why))
}

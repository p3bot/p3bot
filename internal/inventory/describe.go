package inventory

import (
	"context"
	"fmt"
	"time"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/xdg"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/datadir"
	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/request"
	"github.com/p3bot/p3bot/internal/resolve"
)

// ResolveTimeout bounds reading the latest version's manifest for a tool
// with no record, which may download the module.
const ResolveTimeout = 30 * time.Second

// ManifestSource is where a Detail's manifest came from.
type ManifestSource string

// Manifest sources.
const (
	// FromRecord is the manifest copied into the record at install, which
	// describes the installed version.
	FromRecord ManifestSource = "record"
	// FromLatest is the latest version's manifest, read for a tool with no
	// record.
	FromLatest ManifestSource = "latest"
	// ManifestUnknown means no manifest could be read.
	ManifestUnknown ManifestSource = "unknown"
)

// Detail is one tool in depth.
type Detail struct {
	Entry
	// Found is what PATH runs for the tool, empty when it finds nothing.
	Found string
	// Siblings are the other binaries of the tool's module.
	Siblings []string
	Source   ManifestSource
	// Manifest is nil when Source is ManifestUnknown, and ManifestVersion
	// is the version it describes.
	Manifest        *manifest.Manifest
	ManifestVersion string
	// Package is the main package's import path, empty when unknown.
	Package      string
	Dependencies []deps.Status
	// Data is where the tool keeps its data here, whether or not it exists
	// yet. Nil when that cannot be told.
	Data []string
	// Skill and Service are nil when the manifest is unknown.
	Skill   *Check
	Service *Check
	// Warnings explain what could not be told.
	Warnings []fault.WarningPayload
}

// Check is a declaration in the manifest and, for a recorded tool, the
// live answer from the binary.
type Check struct {
	Declared bool
	// Asked reports whether the binary was asked; Result holds its answer.
	Asked  bool
	Result probe.Result
	// Service is the declared probe and stop commands, nil for a skill or
	// an undeclared service.
	Service *manifest.Service
}

// Describer reports one tool in depth.
type Describer struct {
	Lister
	Probe probe.Runner
	// Resolve loads a module at a version, as resolve.Load does.
	Resolve func(ctx context.Context, module, version string) (resolve.Module, error)
	// Deps is what dependency detection reads.
	Deps deps.Env
	// Dirs is the environment the tool's data directories resolve in.
	Dirs xdg.Env
}

// Describe reports the tool called name. Only an unknown name is an error:
// whatever cannot be told is unknown in the Detail, with a warning.
func (dsc Describer) Describe(ctx context.Context, name string) (Detail, error) {
	t, ok := index.Lookup(name)
	if !ok {
		return Detail{}, request.Unmanaged(name)
	}
	d := Detail{Entry: dsc.Entry(ctx, t), Source: ManifestUnknown}
	d.Found, _ = pathcheck.Find(t.Name, dsc.Deps.PATH)
	for _, o := range index.Tools() {
		if o.Module == t.Module && o.Name != t.Name {
			d.Siblings = append(d.Siblings, o.Name)
		}
	}
	d.Warnings = Warnings([]Entry{d.Entry})

	switch {
	case d.Record != nil && d.Record.Installed != nil:
		b := d.Record.Installed
		m, err := manifest.Parse([]byte(b.Manifest))
		if err != nil {
			d.Warnings = append(d.Warnings, warning(err, "cannot read the manifest recorded for "+t.Name+": "))
			break
		}
		d.Source, d.Manifest, d.ManifestVersion, d.Package = FromRecord, &m, b.Version, b.Package
	case d.State == NotInstalled:
		dsc.latestManifest(ctx, &d)
	}
	if d.Manifest == nil {
		return d, nil
	}

	d.Dependencies = deps.Check(*d.Manifest, dsc.Deps)
	if err := deps.HomeUnknown(d.Dependencies, dsc.Deps); err != nil {
		d.Warnings = append(d.Warnings, fault.Payload(err).Warning())
	}
	if paths, err := datadir.Resolve(d.Manifest.Data, dsc.Dirs); err != nil {
		d.Warnings = append(d.Warnings, fault.Payload(err).Warning())
	} else {
		d.Data = paths
	}
	bin, declared := d.Manifest.Binaries[t.Name]
	if !declared {
		d.Warnings = append(d.Warnings, fault.WarningPayload{
			Code:    fault.CodeNotFound.String(),
			Message: fmt.Sprintf("%s@%s does not declare %s, so p3bot cannot install it at that version", t.Module, d.ManifestVersion, t.Name),
			Fix: fmt.Sprintf("p3bot update p3bot, whose index may have dropped %s; or install a version that still declares it: p3bot install %s@<version>",
				t.Name, t.Name),
		})
	}
	d.Skill = &Check{Declared: bin.Skill}
	d.Service = &Check{Declared: bin.Service != nil, Service: bin.Service}
	// A file the state check could not read has its one warning already.
	if d.Source == FromRecord && d.State != Pending && d.Err == nil {
		dsc.ask(ctx, &d)
	}
	return d, nil
}

// latestManifest reads the latest version's manifest for a tool with no
// record, so its dependencies can be seen before installing it.
func (dsc Describer) latestManifest(ctx context.Context, d *Detail) {
	t := d.Tool
	fail := func(err error) {
		d.Warnings = append(d.Warnings, warning(err,
			"cannot read the manifest of "+t.Module+"'s latest version, so what "+t.Name+" declares is unknown: "))
	}
	lctx, cancel := context.WithTimeout(ctx, LookupTimeout)
	v, err := dsc.Latest(lctx, t.Module)
	cancel()
	if err != nil {
		fail(err)
		return
	}
	d.Latest = v
	rctx, cancel := context.WithTimeout(ctx, ResolveTimeout)
	defer cancel()
	m, err := dsc.Resolve(rctx, t.Module, v)
	if err != nil {
		fail(err)
		return
	}
	d.Source, d.Manifest, d.ManifestVersion = FromLatest, &m.Manifest, m.Version
	d.Package, _ = m.Package(t.Name)
}

// ask asks the recorded binary about each declared skill and service. The
// probe runs it only after its hash matches the record.
func (dsc Describer) ask(ctx context.Context, d *Detail) {
	r := *d.Record
	unverified := probe.No
	if d.Skill.Declared {
		d.Skill.Asked, d.Skill.Result = true, dsc.Probe.Skill(ctx, r)
		switch res := d.Skill.Result; res.Answer {
		case probe.No, probe.Yes:
		case probe.Unknown:
			d.Warnings = append(d.Warnings, checkWarning(codes.SkillCheckFailed,
				fmt.Sprintf("cannot tell whether %s's agent skill is installed: %v", r.Tool, res.Err),
				probe.Command(r, dsc.Deps.PATH, r.Tool, "skill", "list")))
		case probe.Missing, probe.Modified:
			unverified = res.Answer
		}
	}
	if d.Service.Declared {
		svc := *d.Service.Service
		d.Service.Asked, d.Service.Result = true, dsc.Probe.Service(ctx, r, svc)
		switch res := d.Service.Result; res.Answer {
		case probe.No, probe.Yes:
		case probe.Unknown:
			d.Warnings = append(d.Warnings, checkWarning(codes.ServiceCheckFailed,
				fmt.Sprintf("cannot tell whether %s's background process is running: %v", r.Tool, res.Err),
				probe.Command(r, dsc.Deps.PATH, svc.Probe...)))
		case probe.Missing, probe.Modified:
			unverified = res.Answer
		}
	}
	// Both checks read the same file, so one warning covers them. It names
	// only the checks the manifest declares.
	names, verb := uncheckedNames(d)
	switch unverified {
	case probe.No, probe.Yes, probe.Unknown:
	case probe.Missing:
		d.Warnings = append(d.Warnings, fault.WarningPayload{
			Code:    fault.CodeNotFound.String(),
			Message: fmt.Sprintf("%s is missing, so %s's %s %s not checked", r.Path, r.Tool, names, verb),
			Fix:     "p3bot update " + r.Tool + " restores it",
			Details: fault.Details{{"tool", r.Tool}, {"path", r.Path}},
		})
	case probe.Modified:
		w := warning(record.ModifiedError(r.Path), "")
		w.Message += fmt.Sprintf("; %s's %s %s not checked, because p3bot never runs a file it cannot vouch for", r.Tool, names, verb)
		d.Warnings = append(d.Warnings, w)
	}
}

// uncheckedNames is the checks the manifest declares, and the verb that
// agrees with them. A missing or modified file was not asked those checks.
func uncheckedNames(d *Detail) (names, verb string) {
	switch {
	case d.Skill != nil && d.Skill.Declared && d.Service != nil && d.Service.Declared:
		return "agent skill and background process", "were"
	case d.Service != nil && d.Service.Declared:
		return "background process", "was"
	default:
		return "agent skill", "was"
	}
}

func checkWarning(code fault.Code, message, command string) fault.WarningPayload {
	return fault.WarningPayload{Code: code.String(), Message: message, Fix: "run " + command + " to see why"}
}

package cli

import (
	"context"
	"io"
	"strings"

	"github.com/p3bot/x/clikit/output"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/inventory"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/resolve"
)

func (a *app) newGetCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "get <tool>",
		Aliases: []string{"view"},
		Short:   "Show one tool in depth",
		Long: `Show what p3bot knows about one tool: its state as p3bot list reports it,
the installed and latest versions, the version a change in flight is
installing, the Go that built it and the Go it requires, its recorded path
and what this environment's PATH runs, the other
binaries of its module, its dependencies and whether each is present, its
agent skill and background process, and the data paths it keeps.

For a tool p3bot installed, everything comes from its install record and
describes the installed version, and p3bot asks the binary whether its skill
is installed and its background process runs, only after checking the file
is the one it installed. For a tool with no record, get reads the latest
version's manifest, so its dependencies can be seen before installing it.
What cannot be told is reported as unknown with a warning, and get still
exits 0. get changes nothing but caches.

With --json, a null field means p3bot could not tell; an empty one means
there is none.`,
		Example: `  p3bot get snag
  p3bot get tk --json`,
		Args:              usageArgs(cobra.ExactArgs(1)),
		Annotations:       map[string]string{access: readOnly},
		ValidArgsFunction: oneToolName,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runGet(cmd.Context(), args[0])
		},
	}
}

func oneToolName(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return toolNames(cmd, args, toComplete)
}

func (a *app) runGet(ctx context.Context, name string) error {
	home, homeErr := a.sys.homeDir()
	engine := a.engine()
	store := a.store()
	dsc := inventory.Describer{
		Lister: a.lister(),
		Probe:  probe.Runner{Env: a.sys.environ(), Log: a.log},
		Resolve: func(ctx context.Context, module, version string) (resolve.Module, error) {
			return resolve.Load(ctx, engine.Runner, module, version)
		},
		Deps: deps.Env{PATH: a.sys.getenv("PATH"), Home: home, HomeErr: homeErr, GOOS: a.sys.goos, Owned: store.Owns},
	}
	d, err := dsc.Describe(ctx, name)
	if err != nil {
		return err
	}
	a.log.Debug("tool described", "tool", name, "state", d.State, "manifest", d.Source)
	return a.data(newGetResult(d, a.sys.goos), d.Warnings...)
}

// getResult is one tool in depth. A nil pointer or slice encodes as null:
// p3bot could not tell.
type getResult struct {
	Tool            string         `json:"tool"`
	Module          string         `json:"module"`
	State           string         `json:"state"`
	Installed       *string        `json:"installed"`
	Pending         *string        `json:"pending"`
	Latest          *string        `json:"latest"`
	Source          *string        `json:"source"`
	Package         *string        `json:"package"`
	GoVersion       *string        `json:"go_version"`
	GoRequires      *string        `json:"go_requires"`
	Path            *string        `json:"path"`
	Found           string         `json:"found"`
	Siblings        []string       `json:"siblings"`
	Manifest        string         `json:"manifest"`
	ManifestVersion *string        `json:"manifest_version"`
	Dependencies    []dependency   `json:"dependencies"`
	Skill           *skillResult   `json:"skill"`
	Service         *serviceResult `json:"service"`
	Data            []string       `json:"data"`
}

type dependency struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Kind is program or tool.
	Kind string `json:"kind"`
	// Tool is the p3bot tool a tool dependency names.
	Tool string `json:"tool,omitempty"`
	// State is present or missing, nil when p3bot could not tell.
	State *string `json:"state"`
	Path  string  `json:"path,omitempty"`
	Fix   string  `json:"fix,omitempty"`
}

type skillResult struct {
	Declared bool `json:"declared"`
	// Installed is the binary's answer: yes, no, unknown, missing, or
	// modified. Absent when it was not asked.
	Installed string   `json:"installed,omitempty"`
	Copies    []string `json:"copies,omitempty"`
}

type serviceResult struct {
	Declared bool     `json:"declared"`
	Probe    []string `json:"probe,omitempty"`
	Stop     []string `json:"stop,omitempty"`
	// Running is the probe's answer, as skillResult.Installed.
	Running string `json:"running,omitempty"`
	Version string `json:"version,omitempty"`
}

func newGetResult(d inventory.Detail, goos string) getResult {
	r := getResult{
		Tool: d.Tool.Name, Module: d.Tool.Module, State: string(d.State), Found: d.Found,
		Siblings: d.Siblings, Manifest: string(d.Source),
	}
	if r.Siblings == nil {
		r.Siblings = []string{}
	}
	var b *record.Build
	if d.Record != nil {
		b = d.Record.Installed
	}
	// Record fields are empty for a tool with no record. They are unknown
	// when the record cannot be read, and when a change in flight has no
	// finished install: no hash decides whether the new file is in place.
	field := func(v func(*record.Build) string) *string {
		switch {
		case b != nil:
			return ptr(v(b))
		case d.State == inventory.NotInstalled:
			return ptr("")
		}
		return nil
	}
	r.Installed = field(func(b *record.Build) string { return b.Version })
	r.Source = field(func(*record.Build) string { return record.Source })
	r.GoVersion = field(func(b *record.Build) string { return b.GoVersion })
	r.GoRequires = field(func(b *record.Build) string { return b.GoRequires })
	// Pending is the in-flight version. Empty when a readable record has
	// no pending change, and null only when the record cannot be read.
	if d.State == inventory.Invalid {
		r.Pending = nil
	} else {
		r.Pending = ptr(d.Pending)
	}
	if d.Latest != "" {
		r.Latest = ptr(d.Latest)
	}
	switch {
	case d.Record != nil:
		r.Path = ptr(d.Record.Path)
	case d.State == inventory.NotInstalled:
		r.Path = ptr("")
	}
	if d.Manifest == nil {
		if b != nil {
			r.Package = ptr(b.Package)
		}
		return r
	}
	r.ManifestVersion, r.Package = ptr(d.ManifestVersion), ptr(d.Package)
	r.Dependencies = []dependency{}
	for _, s := range d.Dependencies {
		dep := dependency{Name: s.Name, Description: s.Dependency.Description, Kind: "program", Tool: s.Dependency.Tool, State: ptr("present"), Path: s.Path}
		if s.Dependency.IsTool() {
			dep.Kind = "tool"
		}
		switch {
		case s.Unknown:
			dep.State = nil
		case !s.Found:
			dep.State, dep.Fix = ptr("missing"), s.Fix(goos)
		}
		r.Dependencies = append(r.Dependencies, dep)
	}
	r.Skill = &skillResult{Declared: d.Skill.Declared}
	if d.Skill.Asked {
		r.Skill.Installed, r.Skill.Copies = d.Skill.Result.Answer.String(), d.Skill.Result.Copies
	}
	r.Service = &serviceResult{Declared: d.Service.Declared}
	if svc := d.Service.Service; svc != nil {
		r.Service.Probe, r.Service.Stop = svc.Probe, svc.Stop
	}
	if d.Service.Asked {
		r.Service.Running = d.Service.Result.Answer.String()
		if d.Service.Result.Answer == probe.Yes {
			r.Service.Version = d.Service.Result.Version
		}
	}
	r.Data = append([]string{}, d.Manifest.Data...)
	return r
}

func ptr(s string) *string { return &s }

// RenderText writes one aligned "label: value" line per fact.
func (r getResult) RenderText(w io.Writer) error {
	var labels []string
	values := map[string]any{}
	add := func(label string, v any) {
		labels = append(labels, label)
		values[label] = v
	}
	add("tool", r.Tool)
	add("module", r.Module)
	add("state", r.State)
	add("installed", orUnknown(r.Installed))
	add("pending", orUnknown(r.Pending))
	add("latest", orUnknown(r.Latest))
	add("package", orUnknown(r.Package))
	add("go version", orUnknown(r.GoVersion))
	add("go requires", orUnknown(r.GoRequires))
	add("path", orUnknown(r.Path))
	found := r.Found
	if found == "" {
		found = "nothing"
	}
	add("found on PATH", found)
	add("siblings", strings.Join(r.Siblings, ", "))
	manifest := r.Manifest
	if r.ManifestVersion != nil {
		manifest += " (" + *r.ManifestVersion + ")"
	}
	add("manifest", manifest)
	switch {
	case r.Dependencies == nil:
		add("dependencies", "unknown")
	case len(r.Dependencies) == 0:
		add("dependencies", "")
	}
	for _, d := range r.Dependencies {
		v := orUnknown(d.State) + ": " + d.Description
		if d.Path != "" {
			v += " at " + d.Path
		}
		if d.Fix != "" {
			v += "; fix: " + d.Fix
		}
		add("dependency "+d.Name, v)
	}
	add("skill", r.Skill.text())
	add("service", r.Service.text())
	if r.Data == nil {
		add("data", "unknown")
	} else {
		add("data", strings.Join(r.Data, ", "))
	}
	sel, err := output.SelectFields(nil, labels)
	if err != nil {
		return err
	}
	return output.Record{Fields: sel, Values: values}.RenderText(w)
}

func (s *skillResult) text() string {
	switch {
	case s == nil:
		return "unknown"
	case !s.Declared:
		return ""
	case s.Installed == "":
		return "declared"
	case len(s.Copies) > 0:
		return "declared; installed: " + strings.Join(s.Copies, ", ")
	}
	return "declared; installed: " + s.Installed
}

func (s *serviceResult) text() string {
	switch {
	case s == nil:
		return "unknown"
	case !s.Declared:
		return ""
	}
	v := "declared"
	if s.Running != "" {
		v += "; running: " + s.Running
	}
	if s.Version != "" {
		v += " (" + s.Version + ")"
	}
	return v
}

// orUnknown is *v, or unknown in place of a nil v. An empty value stays
// empty.
func orUnknown(v *string) string {
	if v == nil {
		return "unknown"
	}
	return *v
}

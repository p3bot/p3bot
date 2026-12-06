package install

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/p3bot/x/clikit/duration"
	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/binfo"
	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/report"
	"github.com/p3bot/p3bot/internal/resolve"
	"github.com/p3bot/p3bot/internal/shellquote"
	"github.com/p3bot/p3bot/internal/txn"
)

// DefaultTimeout bounds the work on one module.
const DefaultTimeout = 10 * time.Minute

// Installer installs tools. Every value it reads from the process is a
// field, so a run depends only on what the caller passes in.
type Installer struct {
	Engine txn.Engine
	// PATH is the environment's PATH, for the path check and dependencies.
	PATH string
	// Home expands ~/ in dependency paths.
	Home string
	// Executable is the running p3bot, empty when unknown.
	Executable string
	// Latest returns a module's cached latest version, empty when unknown.
	// It never reaches the network.
	Latest func(module string) string
	// Timeout bounds the work on each module. Zero means DefaultTimeout.
	Timeout time.Duration
	// Progress receives a line as each module starts. Nil discards.
	Progress func(string)
	Log      *slog.Logger
}

// built is what one module's work yields for the warnings and hints that
// follow: the manifest of the version it installed and its binaries.
type built struct {
	manifest manifest.Manifest
	tools    []string
}

// Run installs specs, as returned by Parse, one module at a time, and
// reports each tool in request order. A failure stops only the tools it
// concerns. After an interrupt the module in progress finishes or rolls
// back, and no further module starts.
func (in Installer) Run(ctx context.Context, specs []Spec) report.Report {
	results := map[string]report.Tool{}
	var done []built
	for _, m := range modules(specs) {
		if ctx.Err() != nil {
			for _, s := range m.specs {
				results[s.Tool.Name] = failed(s, fmt.Errorf("%s was not started: %w", s.Tool.Name, context.Cause(ctx)))
			}
			continue
		}
		out, b := in.module(ctx, m)
		for _, t := range out {
			results[t.Name] = t
		}
		if b != nil {
			done = append(done, *b)
		}
	}
	// The sweep is optional tidying a later run repeats, so an interrupted
	// run skips it rather than wait for the state lock.
	if ctx.Err() == nil {
		sweepCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := in.Engine.Sweep(sweepCtx); err != nil {
			in.logger().Debug("staging sweep skipped", "error", err)
		}
		cancel()
	}

	var r report.Report
	for _, s := range specs {
		t := results[s.Tool.Name]
		if t.Status != report.Failed {
			if f := pathcheck.Check(t.Name, t.Path, in.PATH); f != nil {
				t.Err = f.Err()
			}
			if latest := in.latest(s.Tool.Module); latest != "" && semver.Compare(latest, t.Version) > 0 {
				t.Next = append(t.Next, report.Next{Command: "p3bot update " + t.Name, Reason: t.Name + " " + latest + " is available"})
			}
		}
		r.Tools = append(r.Tools, t)
	}
	env := deps.Env{PATH: in.PATH, Home: in.Home, GOOS: in.Engine.GOOS, Owned: in.owned}
	for _, b := range done {
		r.Warnings = append(r.Warnings, deps.Missing(b.manifest, b.tools, env)...)
	}
	return r
}

// module does the work for one module under its own timeout, returning the
// outcome of each requested tool, and what it built when it built anything.
func (in Installer) module(parent context.Context, m moduleRequest) ([]report.Tool, *built) {
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	w := &work{in: in, ctx: ctx, req: m, results: map[string]report.Tool{}}
	w.run()
	out := make([]report.Tool, 0, len(m.specs))
	for _, s := range m.specs {
		t := w.results[s.Tool.Name]
		if t.Err != nil && errors.Is(t.Err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded && parent.Err() == nil {
			t.Err = codes.Timeout.New(
				fmt.Sprintf("installing %s did not finish within --timeout %s, so this run did not install it", s.Tool.Name, duration.Format(timeout)),
				"retry with a longer --timeout: p3bot install "+strings.Join(Names(m.specs), " ")+" --timeout "+duration.Format(2*timeout)).
				WithCause(t.Err)
		}
		out = append(out, t)
	}
	return out, w.built
}

// work is the state of one module's install.
type work struct {
	in      Installer
	ctx     context.Context
	req     moduleRequest
	results map[string]report.Tool
	built   *built
}

func (w *work) set(t report.Tool) { w.results[t.Name] = t }

func (w *work) failAll(specs []Spec, err error) {
	for _, s := range specs {
		w.set(failed(s, err))
	}
}

func (w *work) run() {
	in, req := w.in, w.req
	if err := in.Engine.Settle(w.ctx, req.module); err != nil {
		w.failAll(req.specs, err)
		return
	}

	// Every record of the module is read, requested or not, because each
	// one holds the module's version. A file that cannot be read concerns
	// only its own binary, and its record still counts.
	statuses := map[string]record.Status{}
	unreadable := map[string]error{}
	invalid := map[string]error{}
	var firstInvalid error
	var recorded []string
	for _, tool := range index.Tools() {
		if tool.Module != req.module {
			continue
		}
		st, err := in.Engine.Store.Inspect(tool)
		if err != nil && fault.Payload(err).Code == codes.RecordInvalid.String() {
			invalid[tool.Name] = err
			if firstInvalid == nil {
				firstInvalid = err
			}
			continue
		}
		if err != nil {
			unreadable[tool.Name] = err
		} else if st.State == record.StatePending {
			err := fault.CodeConflict.New(fmt.Sprintf("another p3bot run changed %s while this one was settling it", tool.Name),
				"retry: p3bot install "+strings.Join(Names(req.specs), " "))
			w.failAll(req.specs, err)
			return
		}
		statuses[tool.Name] = st
		if st.Record != nil && st.Record.Installed != nil && !slices.Contains(recorded, st.Record.Installed.Version) {
			recorded = append(recorded, st.Record.Installed.Version)
		}
	}
	// An invalid sibling record hides the module's version, so it blocks
	// every binary of the module, each with the error naming the files to
	// repair.
	if firstInvalid != nil {
		for _, s := range req.specs {
			if own := invalid[s.Tool.Name]; own != nil {
				w.set(failed(s, own))
			} else {
				w.set(failed(s, firstInvalid))
			}
		}
		return
	}
	if len(recorded) > 1 {
		w.failAll(req.specs, fault.CodeConflict.New(
			fmt.Sprintf("the records of %s's binaries name different versions (%s)", req.module, strings.Join(recorded, ", ")), "p3bot doctor"))
		return
	}
	recVersion, recTool := "", ""
	if len(recorded) == 1 {
		recVersion = recorded[0]
		for _, tool := range index.Tools() {
			if st := statuses[tool.Name]; tool.Module == req.module && st.Record != nil && recTool == "" {
				recTool = tool.Name
			}
		}
	}
	pin := req.pin
	exact := pin != "" && semver.IsValid(pin) && semver.Canonical(pin) == pin

	var toBuild, toCheck []Spec
	var claim *Spec
	for _, s := range req.specs {
		if err := unreadable[s.Tool.Name]; err != nil {
			w.set(failed(s, err))
			continue
		}
		st := statuses[s.Tool.Name]
		switch st.State {
		case record.StateOwned:
			v := st.Record.Installed.Version
			switch {
			case pin == "" || pin == v:
				w.set(report.Tool{Name: s.Tool.Name, Status: report.Existing, Version: v, Path: st.Path})
			case exact:
				w.set(failed(s, versionConflict(s.Tool.Name, s.Tool.Name, v, pin)))
			default:
				toCheck = append(toCheck, s)
			}
		case record.StateModified:
			w.set(failed(s, fault.CodeConflict.New(
				fmt.Sprintf("%s is not the binary p3bot installed there: its hash differs from the record", st.Path),
				"p3bot doctor").WithDetails([2]string{"path", st.Path})))
		case record.StateUnrecorded:
			if s.Tool.Module == record.SelfModule {
				claim = &s
			} else {
				w.set(failed(s, unrecorded(s.Tool, st.Path)))
			}
		case record.StateMissing, record.StateAbsent:
			if exact && recVersion != "" && pin != recVersion {
				w.set(failed(s, versionConflict(s.Tool.Name, recTool, recVersion, pin)))
			} else {
				toBuild = append(toBuild, s)
			}
		case record.StatePending:
			// Settled above.
		}
	}
	if claim != nil {
		w.claim(*claim, statuses[claim.Tool.Name], exact)
	}
	if len(toBuild)+len(toCheck) == 0 {
		return
	}

	query := pin
	if query == "" {
		query = recVersion
	}
	if query == "" {
		query = "latest"
	}
	in.progress(fmt.Sprintf("resolving %s@%s", req.module, query))
	mod, err := resolve.Load(w.ctx, in.Engine.Runner, req.module, query)
	if err != nil {
		w.failAll(append(toBuild, toCheck...), err)
		return
	}
	for _, s := range toCheck {
		st := statuses[s.Tool.Name]
		if v := st.Record.Installed.Version; mod.Version == v {
			w.set(report.Tool{Name: s.Tool.Name, Status: report.Existing, Version: v, Path: st.Path})
		} else {
			w.set(failed(s, versionConflict(s.Tool.Name, s.Tool.Name, v, mod.Version)))
		}
	}
	if recVersion != "" && mod.Version != recVersion {
		for _, s := range toBuild {
			w.set(failed(s, versionConflict(s.Tool.Name, recTool, recVersion, mod.Version)))
		}
		return
	}
	w.build(toBuild, statuses, mod)
}

// build checks the preconditions of each tool to build, then builds the
// rest of the module in one go install.
func (w *work) build(specs []Spec, statuses map[string]record.Status, mod resolve.Module) {
	in := w.in
	platform := in.Engine.GOOS + "/" + in.Engine.GOARCH
	if !slices.Contains(mod.Manifest.Platforms, platform) {
		w.failAll(specs, codes.PlatformUnsupported.New(
			fmt.Sprintf("%s@%s does not support %s", mod.Path, mod.Version, platform),
			"install on one of the supported platforms").WithValidValues(mod.Manifest.Platforms...))
		return
	}
	ch := txn.Change{Module: mod.Path, Version: mod.Version, GoRequires: mod.GoRequires, Manifest: string(mod.Manifest.Source())}
	var placed []Spec
	for _, s := range specs {
		bin, ok := mod.Manifest.Binaries[s.Tool.Name]
		if !ok {
			declared := make([]string, 0, len(mod.Manifest.Binaries))
			for name := range mod.Manifest.Binaries {
				declared = append(declared, name)
			}
			sort.Strings(declared)
			w.set(failed(s, fault.CodeNotFound.New(
				fmt.Sprintf("%s@%s does not declare the binary %s", mod.Path, mod.Version, s.Tool.Name),
				"install one of the binaries this version declares, or a version that declares "+s.Tool.Name).
				WithValidValues(declared...)))
			continue
		}
		st := statuses[s.Tool.Name]
		if err := txn.Writable(filepath.Dir(st.Path)); err != nil {
			w.set(failed(s, err))
			continue
		}
		ch.Targets = append(ch.Targets, txn.Target{
			Tool: s.Tool, Path: st.Path, Package: importPath(mod.Path, bin.Package), Record: st.Record, SHA256: st.SHA256,
		})
		placed = append(placed, s)
	}
	if len(placed) == 0 {
		return
	}
	if _, err := in.Engine.Apply(w.ctx, ch); err != nil {
		w.failAll(placed, err)
		return
	}
	w.installed(placed, statuses, mod)
}

func (w *work) installed(specs []Spec, statuses map[string]record.Status, mod resolve.Module) {
	b := &built{manifest: mod.Manifest}
	for _, s := range specs {
		t := report.Tool{Name: s.Tool.Name, Status: report.Installed, Version: mod.Version, Path: statuses[s.Tool.Name].Path}
		if mod.Manifest.Binaries[s.Tool.Name].Skill {
			t.Next = append(t.Next, report.Next{Command: s.Tool.Name + " skill install", Reason: "install the agent skill"})
		}
		w.set(t)
		b.tools = append(b.tools, s.Tool.Name)
	}
	w.built = b
}

// claim records the running p3bot as installed when the bootstrap go
// install placed it at the target: the file must be the running binary,
// built by go install from a published version of p3bot.
func (w *work) claim(s Spec, st record.Status, exact bool) {
	in := w.in
	info, err := binfo.Read(st.Path)
	if err != nil || info.Module != record.SelfModule || in.Executable == "" || !pathcheck.SameFile(st.Path, in.Executable) {
		w.set(failed(s, unrecorded(s.Tool, st.Path)))
		return
	}
	dir := filepath.Dir(st.Path)
	gobinFix := fmt.Sprintf("GOBIN=%s %s, then %s install p3bot",
		shellquote.Word(dir), record.SelfInstall, shellquote.Word(st.Path))
	notPublished := func(why string) error {
		return fault.CodeConflict.New(
			fmt.Sprintf("%s is %s, but %s, so p3bot cannot record it", st.Path, info, why), gobinFix).
			WithDetails([2]string{"path", st.Path}, [2]string{"build", info.String()})
	}
	if !info.Published() {
		w.set(failed(s, notPublished("it was not built by go install from a published version")))
		return
	}
	pinFix := func(version string) error {
		return fault.CodeConflict.New(
			fmt.Sprintf("%s is p3bot %s, the running copy, not %s", st.Path, info.Version, version),
			"p3bot install p3bot, then p3bot update p3bot@"+version).WithDetails([2]string{"path", st.Path}, [2]string{"build", info.String()})
	}
	query := w.req.pin
	if exact && query != info.Version {
		w.set(failed(s, pinFix(query)))
		return
	}
	if query == "" {
		query = info.Version
	}
	mod, err := resolve.Load(w.ctx, in.Engine.Runner, s.Tool.Module, query)
	switch {
	case err != nil && fault.Payload(err).Code == fault.CodeNotFound.String():
		w.set(failed(s, notPublished("the module proxy does not know that version")))
		return
	case err != nil:
		w.set(failed(s, err))
		return
	case mod.Version != info.Version:
		w.set(failed(s, pinFix(mod.Version)))
		return
	}
	bin, ok := mod.Manifest.Binaries[s.Tool.Name]
	if !ok {
		w.set(failed(s, fault.CodeNotFound.New(fmt.Sprintf("%s@%s does not declare the binary %s", mod.Path, mod.Version, s.Tool.Name),
			"install a version of p3bot that declares it")))
		return
	}
	_, err = in.Engine.Claim(w.ctx, txn.Change{
		Module: mod.Path, Version: mod.Version, GoRequires: mod.GoRequires, Manifest: string(mod.Manifest.Source()),
		Targets: []txn.Target{{Tool: s.Tool, Path: st.Path, Package: importPath(mod.Path, bin.Package), SHA256: st.SHA256}},
	})
	if err != nil {
		w.set(failed(s, err))
		return
	}
	w.installed([]Spec{s}, map[string]record.Status{s.Tool.Name: st}, mod)
}

func failed(s Spec, err error) report.Tool {
	return report.Tool{Name: s.Tool.Name, Status: report.Failed, Err: err}
}

// versionConflict refuses wanted for tool because recTool, tool itself or a
// binary of the same module, is recorded at recorded. Install never changes
// a recorded version, and binaries of one module run one version.
func versionConflict(tool, recTool, recorded, wanted string) error {
	msg := fmt.Sprintf("%s is recorded at %s, not %s, and install never changes a recorded version", tool, recorded, wanted)
	if recTool != tool {
		msg = fmt.Sprintf("%s shares its module with %s, which is recorded at %s, not %s; binaries of one module run one version", tool, recTool, recorded, wanted)
	}
	return fault.CodeConflict.New(msg, "p3bot update "+recTool+"@"+wanted).
		WithDetails([2]string{"recorded", recorded}, [2]string{"requested", wanted})
}

func unrecorded(tool index.Tool, path string) error {
	what := "a file p3bot cannot read build information from"
	if info, err := binfo.Read(path); err == nil {
		what = info.String()
	}
	return fault.CodeConflict.New(
		fmt.Sprintf("%s exists and p3bot did not install it (%s); p3bot never replaces a file it has not recorded", path, what),
		fmt.Sprintf("to let p3bot manage %s, remove or move %s, then p3bot install %s", tool.Name, path, tool.Name)).
		WithDetails([2]string{"path", path}, [2]string{"build", what})
}

// importPath is the import path of a manifest package: "." or "./" and a
// path below the module root.
func importPath(module, pkg string) string {
	return module + strings.TrimPrefix(pkg, ".")
}

func (in Installer) owned(tool string) bool {
	t, ok := index.Lookup(tool)
	if !ok {
		return false
	}
	st, err := in.Engine.Store.Inspect(t)
	return err == nil && st.State == record.StateOwned
}

func (in Installer) latest(module string) string {
	if in.Latest == nil {
		return ""
	}
	return in.Latest(module)
}

func (in Installer) progress(msg string) {
	if in.Progress != nil {
		in.Progress(msg)
	}
}

func (in Installer) logger() *slog.Logger {
	if in.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return in.Log
}

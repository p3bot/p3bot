package install

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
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
	"github.com/p3bot/p3bot/internal/request"
	"github.com/p3bot/p3bot/internal/resolve"
	"github.com/p3bot/p3bot/internal/shellquote"
	"github.com/p3bot/p3bot/internal/txn"
)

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
	// Timeout bounds the work on each module. Zero means txn.DefaultTimeout.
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
func (in Installer) Run(ctx context.Context, specs []request.Spec) report.Report {
	results := map[string]report.Tool{}
	var done []built
	for _, m := range request.Modules(specs) {
		if ctx.Err() != nil {
			for _, s := range m.Specs {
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
	// run skips it.
	if ctx.Err() == nil {
		if err := in.Engine.Sweep(); err != nil {
			in.logger().Debug("staging sweep skipped", "error", err)
		}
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
		code := ""
		if t.Err != nil {
			code = fault.Payload(t.Err).Code
		}
		in.logger().Debug("tool outcome", "tool", t.Name, "status", t.Status, "version", t.Version, "code", code)
		r.Tools = append(r.Tools, t)
	}
	env := deps.Env{PATH: in.PATH, Home: in.Home, GOOS: in.Engine.GOOS, Owned: in.Engine.Store.Owns}
	for _, b := range done {
		r.Warnings = append(r.Warnings, deps.Missing(b.manifest, b.tools, env)...)
	}
	return r
}

// module does the work for one module under its own timeout, returning the
// outcome of each requested tool, and what it built when it built anything.
func (in Installer) module(parent context.Context, m request.Module) ([]report.Tool, *built) {
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = txn.DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	w := &work{in: in, ctx: ctx, req: m, results: map[string]report.Tool{}}
	w.run()
	out := make([]report.Tool, 0, len(m.Specs))
	for _, s := range m.Specs {
		t := w.results[s.Tool.Name]
		if t.Err != nil && errors.Is(t.Err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded && parent.Err() == nil {
			t.Err = codes.Timeout.New(
				fmt.Sprintf("installing %s did not finish within --timeout %s, so this run did not install it", s.Tool.Name, duration.Format(timeout)),
				"retry with a longer --timeout: "+w.retry+" --timeout "+duration.Format(2*timeout)).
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
	req     request.Module
	results map[string]report.Tool
	built   *built
	// retry repeats this module's request. One line serves the built
	// change, the claim, and the timeout fix.
	retry string
}

func (w *work) set(t report.Tool) { w.results[t.Name] = t }

func (w *work) failAll(specs []request.Spec, err error) {
	for _, s := range specs {
		w.set(failed(s, err))
	}
}

func (w *work) run() {
	in, req := w.in, w.req
	w.retry = retryLine(req.Specs)
	if err := in.Engine.Settle(w.ctx, req.Path); err != nil {
		w.failAll(req.Specs, err)
		return
	}
	mod := in.Engine.Store.InspectModule(req.Path)
	for _, t := range index.Tools() {
		if st, ok := mod.Status[t.Name]; ok {
			in.logger().Debug("tool inspected", "tool", t.Name, "state", st.State, "path", st.Path, "error", mod.Unreadable[t.Name])
		}
	}
	if mod.Blocked(w.retry) != nil {
		for _, s := range req.Specs {
			w.set(failed(s, mod.BlockedFor(s.Tool.Name, w.retry)))
		}
		return
	}
	statuses, unreadable := mod.Status, mod.Unreadable
	recVersion, recTool := mod.Version, mod.VersionTool
	pin := req.Pin
	exact := pin != "" && semver.IsValid(pin) && semver.Canonical(pin) == pin

	var toBuild, toCheck []request.Spec
	var claim *request.Spec
	for _, s := range req.Specs {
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
			w.set(failed(s, record.ModifiedError(st.Path)))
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
	in.progress(fmt.Sprintf("resolving %s@%s", req.Path, query))
	resolved, err := resolve.Load(w.ctx, in.Engine.Runner, req.Path, query)
	if err != nil {
		w.failAll(append(toBuild, toCheck...), err)
		return
	}
	for _, s := range toCheck {
		st := statuses[s.Tool.Name]
		if v := st.Record.Installed.Version; resolved.Version == v {
			w.set(report.Tool{Name: s.Tool.Name, Status: report.Existing, Version: v, Path: st.Path})
		} else {
			w.set(failed(s, versionConflict(s.Tool.Name, s.Tool.Name, v, resolved.Version)))
		}
	}
	if recVersion != "" && resolved.Version != recVersion {
		for _, s := range toBuild {
			w.set(failed(s, versionConflict(s.Tool.Name, recTool, recVersion, resolved.Version)))
		}
		return
	}
	w.build(toBuild, statuses, resolved)
}

// build checks the preconditions of each tool to build, then builds the
// rest of the module in one go install.
func (w *work) build(specs []request.Spec, statuses map[string]record.Status, mod resolve.Module) {
	in := w.in
	if err := mod.Supports(in.Engine.GOOS, in.Engine.GOARCH); err != nil {
		w.failAll(specs, err)
		return
	}
	ch := txn.Change{Module: mod.Path, Version: mod.Version, GoRequires: mod.GoRequires, Manifest: string(mod.Manifest.Source()),
		Retry: w.retry}
	var placed []request.Spec
	for _, s := range specs {
		pkg, ok := mod.Package(s.Tool.Name)
		if !ok {
			w.set(failed(s, fault.CodeNotFound.New(
				fmt.Sprintf("%s@%s does not declare the binary %s", mod.Path, mod.Version, s.Tool.Name),
				"install one of the binaries this version declares, or a version that declares "+s.Tool.Name).
				WithValidValues(mod.Binaries()...)))
			continue
		}
		st := statuses[s.Tool.Name]
		if err := txn.Writable(filepath.Dir(st.Path)); err != nil {
			w.set(failed(s, err))
			continue
		}
		ch.Targets = append(ch.Targets, txn.Target{
			Tool: s.Tool, Path: st.Path, Package: pkg, Record: st.Record, SHA256: st.SHA256,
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

func (w *work) installed(specs []request.Spec, statuses map[string]record.Status, mod resolve.Module) {
	b := &built{manifest: mod.Manifest}
	for _, s := range specs {
		t := report.Tool{Name: s.Tool.Name, Status: report.Installed, Version: mod.Version, Path: statuses[s.Tool.Name].Path}
		if mod.Manifest.Binaries[s.Tool.Name].Skill {
			t.Next = append(t.Next, report.SkillHint(s.Tool.Name))
		}
		w.set(t)
		b.tools = append(b.tools, s.Tool.Name)
	}
	w.built = b
}

// claim records the running p3bot as installed when the bootstrap go
// install placed it at the target: the file must be the running binary,
// built by go install from a published version of p3bot.
func (w *work) claim(s request.Spec, st record.Status, exact bool) {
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
	query := w.req.Pin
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
	pkg, ok := mod.Package(s.Tool.Name)
	if !ok {
		w.set(failed(s, fault.CodeNotFound.New(fmt.Sprintf("%s@%s does not declare the binary %s", mod.Path, mod.Version, s.Tool.Name),
			"install a version of p3bot that declares it")))
		return
	}
	_, err = in.Engine.Claim(w.ctx, txn.Change{
		Module: mod.Path, Version: mod.Version, GoRequires: mod.GoRequires, Manifest: string(mod.Manifest.Source()),
		Retry:   w.retry,
		Targets: []txn.Target{{Tool: s.Tool, Path: st.Path, Package: pkg, SHA256: st.SHA256}},
	})
	if err != nil {
		w.set(failed(s, err))
		return
	}
	w.installed([]request.Spec{s}, map[string]record.Status{s.Tool.Name: st}, mod)
}

func failed(s request.Spec, err error) report.Tool {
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
	what := binfo.Describe(path)
	return fault.CodeConflict.New(
		fmt.Sprintf("%s exists and p3bot did not install it (%s); p3bot never replaces a file it has not recorded", path, what),
		fmt.Sprintf("to let p3bot manage %s, remove or move %s, then p3bot install %s", tool.Name, path, tool.Name)).
		WithDetails([2]string{"path", path}, [2]string{"build", what})
}

func (in Installer) latest(module string) string {
	if in.Latest == nil {
		return ""
	}
	return in.Latest(module)
}

// retryLine is the command that repeats this module's request. Version
// queries are quoted: a pin such as <v0.4 is a valid query and a shell
// redirection when pasted bare.
func retryLine(specs []request.Spec) string {
	return shellquote.Join(append([]string{"p3bot", "install"}, request.Args(specs)...))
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

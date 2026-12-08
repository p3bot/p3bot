package update

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/p3bot/x/clikit/duration"
	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/report"
	"github.com/p3bot/p3bot/internal/request"
	"github.com/p3bot/p3bot/internal/resolve"
	"github.com/p3bot/p3bot/internal/shellquote"
	"github.com/p3bot/p3bot/internal/txn"
)

// Updater updates tools. Every value it reads from the process is a field,
// so a run depends only on what the caller passes in.
type Updater struct {
	Engine txn.Engine
	// Probe asks a recorded binary whether its background process runs.
	Probe probe.Runner
	// Latest looks up a module's latest version. A failure is the lookup's
	// coded error, so a tool is never reported current when p3bot cannot
	// tell.
	Latest func(ctx context.Context, module string) (string, error)
	// PATH is the environment's PATH, for the path check, dependencies, and
	// commands named in fixes.
	PATH string
	// Home expands ~/ in dependency paths.
	Home string
	// Force proceeds past a running or unknown background process. It never
	// replaces a file p3bot cannot vouch for.
	Force bool
	// Timeout bounds the work on each module. Zero means txn.DefaultTimeout.
	Timeout time.Duration
	// Progress receives a line as each module's version is looked up. Nil
	// discards.
	Progress func(string)
	Log      *slog.Logger
	// Exec hands the rest of the run to the p3bot just committed at path,
	// passing p3bot's result and the warnings its update raised. It replaces the process, so it returns
	// only when the hand-off failed, and a nil return means the hand-off
	// happened and this run has nothing left to do. Nil never hands off.
	Exec func(path string, h Handoff) error
	// Handoff is p3bot's result and warnings from the p3bot that handed this
	// run over, nil otherwise. With it, p3bot is not updated again and
	// nothing is handed off.
	Handoff *Handoff
}

// Run updates req one module at a time, p3bot's first, and reports each
// tool: p3bot's first, then the rest in request order, or in index order
// when none was named. A sibling that moved without being named follows
// the named tools of its module. A failure stops only the module it
// concerns. After an interrupt the module in progress finishes or rolls
// back, and no further module starts.
//
// When p3bot moved to a newer version, Run hands the rest to it through
// Exec and returns handedOff true if that worked, with nothing to report.
func (u Updater) Run(ctx context.Context, req Request) (r report.Report, handedOff bool) {
	specs := req.Specs
	if req.All() {
		specs = u.recorded()
	}
	mods := request.Modules(specs)
	if i := slices.IndexFunc(mods, func(m request.Module) bool { return m.Path == record.SelfModule }); i > 0 {
		self := mods[i]
		mods = append([]request.Module{self}, slices.Delete(mods, i, i+1)...)
	}
	if u.Handoff != nil {
		r.Tools = append(r.Tools, u.Handoff.Self)
		r.Warnings = append(r.Warnings, u.Handoff.Warnings...)
		mods = slices.DeleteFunc(mods, func(m request.Module) bool { return m.Path == record.SelfModule })
	}
	for _, m := range mods {
		if ctx.Err() != nil {
			for _, s := range m.Specs {
				r.Tools = append(r.Tools, failed(s.Tool.Name, fmt.Errorf("%s was not started: %w", s.Tool.Name, context.Cause(ctx))))
			}
			continue
		}
		out := u.module(ctx, m)
		r.Tools = append(r.Tools, out.tools...)
		r.Warnings = append(r.Warnings, out.warnings...)
		// After an interrupt the run stops, so it is not handed on either.
		if out.handoff == "" || u.Exec == nil || ctx.Err() != nil {
			continue
		}
		self := out.tools[slices.IndexFunc(out.tools, func(t report.Tool) bool {
			tool, _ := index.Lookup(t.Name)
			return tool.Module == record.SelfModule
		})]
		u.logger().Debug("handing the run to the new p3bot", "path", out.handoff, "version", self.Version)
		// p3bot's module runs first, so its warnings are all this run has.
		err := u.Exec(out.handoff, Handoff{Self: self, Warnings: out.warnings})
		if err == nil {
			return report.Report{}, true
		}
		u.logger().Debug("hand-off failed", "error", err)
		r.Warnings = append(r.Warnings, fault.WarningPayload{
			Code: codes.HandoffFailed,
			Message: fmt.Sprintf("p3bot %s could not be started to update the rest (%v), so the p3bot that updated it did, with its own index and manifest code",
				self.Version, err),
			Fix:     "run p3bot update again if a tool needs the new p3bot's handling",
			Details: fault.Details{{"path", out.handoff}},
		})
	}
	// The sweep is optional tidying a later run repeats, so an interrupted
	// run skips it.
	if ctx.Err() == nil {
		if err := u.Engine.Sweep(); err != nil {
			u.logger().Debug("staging sweep skipped", "error", err)
		}
	}
	for _, t := range r.Tools {
		code := ""
		if t.Err != nil {
			code = fault.Payload(t.Err).Code
		}
		u.logger().Debug("tool outcome", "tool", t.Name, "status", t.Status, "version", t.Version, "code", code)
	}
	return r, false
}

// outcome is what one module's update yields.
type outcome struct {
	tools    []report.Tool
	warnings []fault.WarningPayload
	// handoff is the path of the p3bot this module's update committed when
	// it is newer than the one running, empty otherwise.
	handoff string
}

// module updates one module under its own timeout.
func (u Updater) module(parent context.Context, m request.Module) outcome {
	timeout := u.Timeout
	if timeout <= 0 {
		timeout = txn.DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	w := &work{u: u, ctx: ctx, req: m, retry: retryLine(m.Specs)}
	w.run()

	out := outcome{warnings: w.warnings}
	for _, t := range w.tools {
		switch {
		case t.Err != nil && errors.Is(t.Err, context.DeadlineExceeded) && ctx.Err() == context.DeadlineExceeded && parent.Err() == nil:
			fix := "retry with a longer --timeout: " + w.retry + " --timeout " + duration.Format(2*timeout)
			if u.Force {
				fix += " --force"
			}
			t.Err = codes.Timeout.New(
				fmt.Sprintf("updating %s did not finish within --timeout %s, so this run did not change it", t.Name, duration.Format(timeout)),
				fix).
				WithCause(t.Err)
		case t.Status == report.Updated || t.Status == report.Existing:
			if f := pathcheck.Check(t.Name, t.Path, u.PATH); f != nil {
				t.Err = f.Err()
			}
		}
		out.tools = append(out.tools, t)
	}
	env := deps.Env{PATH: u.PATH, Home: u.Home, GOOS: u.Engine.GOOS, Owned: u.Engine.Store.Owns}
	var sources []string
	byManifest := map[string][]placed{}
	for _, p := range w.placed {
		if p.manifestErr != nil {
			fix := "p3bot update p3bot, then check whether " + p.tool.Name + " needs its agent skill reinstalled"
			if p.tool.Module == record.SelfModule {
				fix = "run " + record.SelfInstall + ", then run that copy with: install p3bot"
			}
			out.warnings = append(out.warnings, fault.WarningPayload{Code: codes.ManifestInvalid.String(),
				Message: fmt.Sprintf("p3bot cannot read the manifest recorded for %s %s (%v), so it cannot tell whether its agent skill needs reinstalling or its dependencies are present",
					p.tool.Name, p.version, p.manifestErr),
				Fix: fix, Details: fault.Details{{"tool", p.tool.Name}}})
		} else {
			src := string(p.manifest.Source())
			if _, ok := byManifest[src]; !ok {
				sources = append(sources, src)
			}
			byManifest[src] = append(byManifest[src], p)
		}
		if p.tool.Module == record.SelfModule && semver.Compare(p.version, w.from) > 0 {
			out.handoff = p.path
		}
	}
	for _, src := range sources {
		group := byManifest[src]
		names := make([]string, len(group))
		for i, p := range group {
			names[i] = p.tool.Name
		}
		out.warnings = append(out.warnings, deps.Missing(group[0].manifest, names, env)...)
	}
	return out
}

// placed is a binary this run put at its path, by building it or by
// finishing a change a crash left in flight.
type placed struct {
	tool     index.Tool
	version  string
	path     string
	manifest manifest.Manifest
	// manifestErr is why this p3bot cannot read the recorded manifest, such
	// as a newer schema, so the skill and dependencies are unknown.
	manifestErr error
}

// work is the state of one module's update.
type work struct {
	u     Updater
	ctx   context.Context
	req   request.Module
	retry string

	tools    []report.Tool
	warnings []fault.WarningPayload
	// requested are the named tools that have a record.
	requested []request.Spec
	// from is the module's version before this run, placed the binaries
	// this run changed, and settled those that settling changed.
	from    string
	placed  []placed
	settled map[string]placed
}

func (w *work) run() {
	u, req := w.u, w.req
	// Settling finishes a change a crash left in flight, which is this
	// run's change to the machine, so the state before it is the baseline.
	before := map[string]string{}
	for _, t := range index.Tools() {
		if r, err := u.Engine.Store.Read(t); t.Module == req.Path && err == nil && r != nil && r.Installed != nil {
			before[t.Name] = r.Installed.SHA256
			if w.from == "" {
				w.from = r.Installed.Version
			}
		}
	}
	if err := u.Engine.Settle(w.ctx, req.Path); err != nil {
		w.failAll(req.Specs, err)
		return
	}
	mod := u.Engine.Store.InspectModule(req.Path)
	w.settled = map[string]placed{}
	for _, st := range mod.Status {
		if st.Record != nil && st.Record.Installed != nil && before[st.Tool.Name] != st.Record.Installed.SHA256 {
			w.settled[st.Tool.Name] = settledChange(st)
		}
	}
	defer w.reportSettled()
	if mod.Blocked(w.retry) != nil {
		for _, s := range req.Specs {
			w.tools = append(w.tools, failed(s.Tool.Name, mod.BlockedFor(s.Tool.Name, w.retry)))
		}
		return
	}
	for _, s := range req.Specs {
		switch st := mod.Status[s.Tool.Name]; {
		case st.Record != nil:
			w.requested = append(w.requested, s)
		case s.Tool.Module == record.SelfModule:
			w.tools = append(w.tools, report.Tool{Name: s.Tool.Name, Status: report.Unmanaged, Next: []report.Next{{
				Command: "p3bot install p3bot", Reason: "p3bot did not install this p3bot, so it cannot update itself",
			}}})
		default:
			w.tools = append(w.tools, failed(s.Tool.Name, fault.CodeNotFound.New(
				fmt.Sprintf("%s is not installed by p3bot, so there is nothing to update", s.Tool.Name),
				"p3bot install "+s.Tool.Name)))
		}
	}
	if len(w.requested) == 0 {
		return
	}

	// Every recorded binary moves, because binaries of one module run one
	// version. One p3bot cannot vouch for blocks them all.
	var recorded, missing []record.Status
	for _, t := range index.Tools() {
		st := mod.Status[t.Name]
		if t.Module != req.Path || st.Record == nil {
			continue
		}
		if err := mod.Unreadable[t.Name]; err != nil {
			w.failModule(t.Name, err)
			return
		}
		switch st.State {
		case record.StateModified:
			w.failModule(t.Name, record.ModifiedError(st.Path))
			return
		case record.StateMissing:
			if t.Module == record.SelfModule {
				w.failModule(t.Name, codes.Shadowed.New(
					fmt.Sprintf("p3bot's recorded file %s is missing, and update does not restore it", st.Path),
					"p3bot install p3bot").WithDetails([2]string{"recorded", st.Path}))
				return
			}
			missing = append(missing, st)
		case record.StateOwned:
		case record.StateAbsent, record.StateUnrecorded, record.StatePending:
			// Unreachable: these have no finished record, or blocked the module.
		}
		recorded = append(recorded, st)
	}

	target, ok := w.decide(mod.Version, len(missing) > 0)
	if !ok {
		return
	}
	if target == nil {
		w.rows(recorded, nil, nil)
		return
	}
	// With nothing newer, only the missing binaries are rebuilt, at the
	// recorded version.
	targets := recorded
	if target.Version == mod.Version {
		targets = missing
	}
	if err := w.check(target, recorded, targets); err != nil {
		w.failAll(w.requested, err)
		return
	}
	warnings, about, err := w.guard(targets)
	if err != nil {
		w.failModule(about, err)
		return
	}
	ch := txn.Change{Module: target.Path, Version: target.Version, GoRequires: target.GoRequires,
		Manifest: string(target.Manifest.Source()), Retry: w.retry}
	for _, st := range targets {
		pkg, _ := target.Package(st.Tool.Name)
		ch.Targets = append(ch.Targets, txn.Target{Tool: st.Tool, Path: st.Path, Package: pkg, Record: st.Record, SHA256: st.SHA256})
	}
	if _, err := u.Engine.Apply(w.ctx, ch); err != nil {
		w.failAll(w.requested, err)
		return
	}
	w.warnings = append(w.warnings, warnings...)
	w.rows(recorded, targets, target)
}

// decide resolves the version the module moves to. It returns a nil module
// when nothing needs to change, and ok false when it failed the module.
func (w *work) decide(recorded string, missing bool) (*resolve.Module, bool) {
	u, pin := w.u, w.req.Pin
	if pin != "" && semver.IsValid(pin) && semver.Canonical(pin) == pin && pin == recorded && !missing {
		return nil, true
	}
	var loaded *resolve.Module
	version := ""
	if pin != "" {
		m, err := w.load(pin)
		if err != nil {
			w.failAll(w.requested, err)
			return nil, false
		}
		loaded, version = &m, m.Version
	} else {
		u.progress(fmt.Sprintf("checking %s for a newer version than %s", w.req.Path, recorded))
		latest, err := u.Latest(w.ctx, w.req.Path)
		if err != nil {
			w.failAll(w.requested, err)
			return nil, false
		}
		version = Target(recorded, latest, false)
	}
	u.logger().Debug("version decided", "module", w.req.Path, "recorded", recorded, "pin", pin, "target", version, "missing", missing)
	if version == recorded && !missing {
		return nil, true
	}
	if loaded == nil {
		m, err := w.load(version)
		if err != nil {
			w.failAll(w.requested, err)
			return nil, false
		}
		loaded = &m
	}
	return loaded, true
}

func (w *work) load(query string) (resolve.Module, error) {
	w.u.progress(fmt.Sprintf("resolving %s@%s", w.req.Path, query))
	return resolve.Load(w.ctx, w.u.Engine.Runner, w.req.Path, query)
}

// check applies install's preconditions to the target version: it declares
// every recorded binary, supports this platform, and each target's
// directory is writable.
func (w *work) check(target *resolve.Module, recorded, targets []record.Status) error {
	var undeclared []string
	for _, st := range recorded {
		if _, ok := target.Package(st.Tool.Name); !ok {
			undeclared = append(undeclared, st.Tool.Name)
		}
	}
	if len(undeclared) > 0 {
		names := strings.Join(undeclared, " ")
		return fault.CodeConflict.New(
			fmt.Sprintf("%s@%s does not declare %s, which p3bot installed from %s; binaries of one module run one version, and update never removes one",
				target.Path, target.Version, strings.Join(undeclared, ", "), target.Path),
			fmt.Sprintf("p3bot uninstall %s, then retry: %s; or pin a version that still declares %s", names, w.retry, strings.Join(undeclared, " and "))).
			WithDetails([2]string{"version", target.Version}, [2]string{"declared", strings.Join(target.Binaries(), " ")})
	}
	if err := target.Supports(w.u.Engine.GOOS, w.u.Engine.GOARCH); err != nil {
		return err
	}
	for _, st := range targets {
		if err := txn.Writable(filepath.Dir(st.Path)); err != nil {
			return err
		}
	}
	return nil
}

// guard asks each target with a background process, as its recorded
// manifest declares, whether that process runs, because replacing the
// binary under it leaves it running the old version. It returns the
// warnings to raise once the change is committed, or the error that blocks
// the module and the binary it concerns.
func (w *work) guard(targets []record.Status) (warnings []fault.WarningPayload, about string, err error) {
	u := w.u
	for _, st := range targets {
		r := *st.Record
		name := r.Tool
		warn := func(message, fix string) {
			warnings = append(warnings, fault.WarningPayload{Code: codes.ProcessRemains, Message: message, Fix: fix,
				Details: fault.Details{{"tool", name}}})
		}
		m, perr := manifest.Parse([]byte(r.Installed.Manifest))
		if perr != nil {
			if !u.Force {
				fix := "p3bot update p3bot, then retry; or " + w.retry + " --force"
				if st.Tool.Module == record.SelfModule {
					// Updating p3bot is the command that failed, so the repair is a
					// fresh copy from outside p3bot.
					fix = w.retry + " --force; or run " + record.SelfInstall + ", then run that copy with: install p3bot"
				}
				return nil, name, codes.ManifestInvalid.New(
					fmt.Sprintf("the manifest recorded for %s cannot be read (%v), so p3bot cannot tell whether its background process runs", name, perr),
					fix).WithCause(perr)
			}
			warn(fmt.Sprintf("p3bot could not read %s's recorded manifest, so a background process of %s may still run the replaced binary", name, name),
				"if one runs, stop it and start it again")
			continue
		}
		svc := m.Binaries[name].Service
		if svc == nil {
			continue
		}
		stop, check := probe.Command(r, u.PATH, svc.Stop...), probe.Command(r, u.PATH, svc.Probe...)
		restart := "if it runs, restart it: " + stop + ", then start it again"
		if st.State == record.StateMissing {
			if !u.Force {
				return nil, name, codes.ServiceCheckFailed.New(
					fmt.Sprintf("%s is missing from %s, so p3bot cannot ask whether its background process runs", name, r.Path),
					fmt.Sprintf("if a %s process may still run, find it with pgrep -lx %s and end it, then retry: %s; or %s --force, which restores %s and leaves any process running",
						name, name, w.retry, w.retry, name)).WithDetails([2]string{"path", r.Path})
			}
			warn(fmt.Sprintf("%s was missing, so p3bot restored it without asking whether its background process runs; one started from the old binary may still run", name),
				"check with "+check+"; "+restart)
			continue
		}
		res := u.Probe.Service(w.ctx, r, *svc)
		u.logger().Debug("service probe", "tool", name, "answer", res.Answer, "version", res.Version, "error", res.Err)
		running := name + "'s background process is running"
		if res.Version != "" {
			running += " (version " + res.Version + ")"
		}
		switch res.Answer {
		case probe.No:
		case probe.Yes:
			if !u.Force {
				return nil, name, fault.CodeConflict.New(running+", and updating would replace its binary under it",
					fmt.Sprintf("stop it with %s, then retry: %s; or %s --force, which leaves it running the old version", stop, w.retry, w.retry)).
					WithDetails([2]string{"stop", stop})
			}
			warn(running+", and p3bot replaced its binary without stopping it, so it runs the old version", restart)
		case probe.Unknown:
			if !u.Force {
				return nil, name, codes.ServiceCheckFailed.New(
					fmt.Sprintf("p3bot cannot tell whether %s's background process is running, so it did not update %s: %v", name, w.req.Path, res.Err),
					fmt.Sprintf("run %s to see why; or %s --force, which leaves any running process alone", check, w.retry)).WithCause(res.Err)
			}
			warn(fmt.Sprintf("p3bot could not tell whether %s's background process is running (%v), so it may still run the old version", name, res.Err),
				"check with "+check+"; "+restart)
		case probe.Modified:
			return nil, name, record.ModifiedError(r.Path)
		case probe.Missing:
			return nil, name, fault.CodeConflict.New(fmt.Sprintf("%s changed while p3bot was checking %s, so nothing was updated", r.Path, name),
				"retry: "+w.retry)
		}
	}
	return warnings, "", nil
}

// rows reports the requested tools, then any sibling this run changed
// without it being named. A binary in built is updated to the target
// version; one that settling changed is updated to its recorded version;
// every other one is existing.
func (w *work) rows(recorded, built []record.Status, target *resolve.Module) {
	change := func(st record.Status) (placed, bool) {
		if slices.ContainsFunc(built, func(b record.Status) bool { return b.Tool.Name == st.Tool.Name }) {
			return placed{tool: st.Tool, version: target.Version, path: st.Path, manifest: target.Manifest}, true
		}
		p, ok := w.settled[st.Tool.Name]
		return p, ok
	}
	row := func(st record.Status) report.Tool {
		p, ok := change(st)
		if !ok {
			return report.Tool{Name: st.Tool.Name, Status: report.Existing, Version: st.Record.Installed.Version, Path: st.Path}
		}
		w.placed = append(w.placed, p)
		return p.row()
	}
	named := func(name string) bool {
		return slices.ContainsFunc(w.requested, func(s request.Spec) bool { return s.Tool.Name == name })
	}
	for _, s := range w.requested {
		w.tools = append(w.tools, row(recorded[slices.IndexFunc(recorded, func(st record.Status) bool { return st.Tool.Name == s.Tool.Name })]))
	}
	for _, st := range recorded {
		if _, ok := change(st); ok && !named(st.Tool.Name) {
			w.tools = append(w.tools, row(st))
		}
	}
}

// reportSettled shows the changes settling made when the run failed after
// it, because they happened all the same: a failed row keeps its error and
// gains the version now on disk and the skill hint, and a sibling with no
// row reports updated.
func (w *work) reportSettled() {
	for _, t := range index.Tools() {
		p, ok := w.settled[t.Name]
		if !ok {
			continue
		}
		switch i := slices.IndexFunc(w.tools, func(r report.Tool) bool { return r.Name == t.Name }); {
		case i < 0:
			w.tools = append(w.tools, p.row())
			w.placed = append(w.placed, p)
		case w.tools[i].Status == report.Failed:
			r := p.row()
			w.tools[i].Version, w.tools[i].Path, w.tools[i].Next = r.Version, r.Path, r.Next
			w.placed = append(w.placed, p)
		}
	}
}

// settledChange is a binary settling changed, as its record now describes it.
func settledChange(st record.Status) placed {
	m, err := manifest.Parse([]byte(st.Record.Installed.Manifest))
	return placed{tool: st.Tool, version: st.Record.Installed.Version, path: st.Path, manifest: m, manifestErr: err}
}

// row is p's updated result, with the skill hint when its manifest declares
// a skill.
func (p placed) row() report.Tool {
	t := report.Tool{Name: p.tool.Name, Status: report.Updated, Version: p.version, Path: p.path}
	if p.manifest.Binaries[p.tool.Name].Skill {
		t.Next = append(t.Next, report.SkillHint(p.tool.Name))
	}
	return t
}

func (w *work) failAll(specs []request.Spec, err error) {
	for _, s := range specs {
		w.tools = append(w.tools, failed(s.Tool.Name, err))
	}
}

// failModule fails every requested tool because about, a binary of the
// module, cannot move: with err itself for about, and for a sibling with
// err explaining why it did not move either.
func (w *work) failModule(about string, err error) {
	for _, s := range w.requested {
		if s.Tool.Name == about {
			w.tools = append(w.tools, failed(s.Tool.Name, err))
			continue
		}
		w.tools = append(w.tools, failed(s.Tool.Name,
			fmt.Errorf("%s was not updated, because binaries of one module move together and %s cannot: %w", s.Tool.Name, about, err)))
	}
}

func failed(name string, err error) report.Tool {
	return report.Tool{Name: name, Status: report.Failed, Err: err}
}

func (u Updater) progress(msg string) {
	if u.Progress != nil {
		u.Progress(msg)
	}
}

// retryLine is the command that repeats this module's request. Version
// queries are quoted: a pin such as <v0.4 is a valid query and a shell
// redirection when pasted bare.
func retryLine(specs []request.Spec) string {
	return shellquote.Join(append([]string{"p3bot", "update"}, request.Args(specs)...))
}

func (u Updater) logger() *slog.Logger {
	if u.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return u.Log
}

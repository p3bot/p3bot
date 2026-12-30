// Package uninstall removes p3bot tools, deleting only files p3bot can prove
// it installed. Before removing a binary it asks the binary whether an agent
// skill is installed or a background process is running, because the
// commands that clean those up are lost with the binary. Tool data is never
// removed.
package uninstall

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/p3bot/x/clikit/duration"
	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/xdg"

	"github.com/p3bot/p3bot/internal/binfo"
	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/datadir"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/report"
	"github.com/p3bot/p3bot/internal/shellquote"
	"github.com/p3bot/p3bot/internal/txn"
)

// Request is what to uninstall: the named tools in request order, or, with
// All, every recorded tool.
type Request struct {
	Tools []index.Tool
	All   bool
}

// Parse validates the requested tools before any work: every name is in
// the index.
func Parse(args []string, all bool) (Request, error) {
	switch {
	case all && len(args) > 0:
		return Request{}, fault.CodeInvalidArgument.New("--all uninstalls every recorded tool and takes no tool names",
			"p3bot uninstall --all, or name the tools without --all")
	case all:
		return Request{All: true}, nil
	case len(args) == 0:
		return Request{}, fault.CodeInputRequired.New("name the tools to uninstall, or use --all",
			"p3bot uninstall <tool>..., or p3bot uninstall --all").WithValidValues(index.Names()...)
	}
	var req Request
	var unknown []string
	for _, name := range args {
		t, ok := index.Lookup(name)
		switch {
		case !ok:
			unknown = append(unknown, name)
		case !slices.Contains(req.Tools, t):
			req.Tools = append(req.Tools, t)
		}
	}
	if len(unknown) > 0 {
		return Request{}, fault.CodeNotFound.New(fmt.Sprintf("p3bot does not manage %s", strings.Join(unknown, ", ")),
			"name tools from the valid values").WithValidValues(index.Names()...)
	}
	return req, nil
}

// Uninstaller removes tools. Every value it reads from the process is a
// field, so a run depends only on what the caller passes in.
type Uninstaller struct {
	// Engine settles a change in flight before a tool is evaluated, and
	// holds the record store.
	Engine txn.Engine
	// Probe asks a recorded binary about its skill and background process.
	Probe probe.Runner
	// PATH is the environment's PATH, searched for other copies after a
	// tool is gone.
	PATH string
	// Dirs is the environment a tool's data directories resolve in.
	Dirs xdg.Env
	// Force bypasses the skill, background process, and p3bot guards. It
	// never removes a file p3bot cannot vouch for.
	Force bool
	// Timeout bounds the work on each module, which can wait for the state
	// lock and rebuild an interrupted change. Zero means txn.DefaultTimeout.
	Timeout time.Duration
	Log     *slog.Logger
}

// Run uninstalls req and reports each tool in request order, or, with All,
// in index order. Modules are settled and evaluated one at a time, p3bot's
// last, so naming p3bot with the other tools removes it after them. After an
// interrupt the tool in progress finishes, and no further tool starts.
func (u Uninstaller) Run(ctx context.Context, req Request) report.Report {
	tools := req.Tools
	if req.All {
		tools = u.recorded()
	}
	outcomes := map[string]outcome{}
	for _, group := range modules(tools) {
		module := group[0].Module
		if req.All && module == record.SelfModule {
			for _, t := range group {
				outcomes[t.Name] = u.keepSelf(t)
			}
			continue
		}
		if ctx.Err() != nil {
			for _, t := range group {
				outcomes[t.Name] = failed(t, fmt.Errorf("%s was not started: %w", t.Name, context.Cause(ctx)))
			}
			continue
		}
		maps.Copy(outcomes, u.module(ctx, group))
	}
	// Uninstall may be the last p3bot run on this machine, so it removes the
	// staging a settle or a crashed install left. An interrupted run skips it.
	if ctx.Err() == nil {
		if err := u.Engine.Sweep(); err != nil {
			u.logger().Debug("staging sweep skipped", "error", err)
		}
	}
	var r report.Report
	for _, t := range tools {
		o := outcomes[t.Name]
		code := ""
		if o.tool.Err != nil {
			code = fault.Payload(o.tool.Err).Code
		}
		u.logger().Debug("tool outcome", "tool", t.Name, "status", o.tool.Status, "code", code)
		r.Tools = append(r.Tools, o.tool)
		r.Warnings = append(r.Warnings, o.warnings...)
	}
	return r
}

// outcome is one tool's result and the warnings it raised.
type outcome struct {
	tool     report.Tool
	warnings []fault.WarningPayload
}

func (o *outcome) warn(code, message, fix string, details ...[2]string) {
	o.warnings = append(o.warnings, fault.WarningPayload{
		Code: code, Message: message, Fix: fix, Details: append(fault.Details{{"tool", o.tool.Name}}, details...),
	})
}

func failed(t index.Tool, err error) outcome {
	return outcome{tool: report.Tool{Name: t.Name, Status: report.Failed, Err: err}}
}

// module settles one module's change in flight and evaluates its requested
// tools, under the module's timeout.
func (u Uninstaller) module(parent context.Context, group []index.Tool) map[string]outcome {
	timeout := u.Timeout
	if timeout <= 0 {
		timeout = txn.DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	out := map[string]outcome{}
	if err := u.Engine.Settle(ctx, group[0].Module); err != nil {
		for _, t := range group {
			out[t.Name] = failed(t, err)
		}
	} else {
		for _, t := range group {
			if ctx.Err() != nil {
				out[t.Name] = failed(t, fmt.Errorf("%s was not started: %w", t.Name, context.Cause(ctx)))
				continue
			}
			out[t.Name] = u.one(ctx, t)
		}
	}
	if ctx.Err() == context.DeadlineExceeded && parent.Err() == nil {
		for name, o := range out {
			if o.tool.Err != nil && errors.Is(o.tool.Err, context.DeadlineExceeded) {
				o.tool.Status, o.warnings = report.Failed, nil
				o.tool.Err = codes.Timeout.New(
					fmt.Sprintf("uninstalling %s did not finish within %s, so this run did not remove it", name, duration.Format(timeout)),
					"retry: p3bot uninstall "+name).WithCause(o.tool.Err)
				out[name] = o
			}
		}
	}
	return out
}

// recorded returns every tool with a record, in index order. A record that
// cannot be read counts, so --all reports it rather than skipping it.
func (u Uninstaller) recorded() []index.Tool {
	var out []index.Tool
	for _, t := range index.Tools() {
		if r, err := u.Engine.Store.Read(t); err != nil || r != nil {
			out = append(out, t)
		}
	}
	return out
}

// modules groups tools by module, in order of first appearance, with
// p3bot's own module last.
func modules(tools []index.Tool) [][]index.Tool {
	var out [][]index.Tool
	for _, t := range tools {
		i := slices.IndexFunc(out, func(g []index.Tool) bool { return g[0].Module == t.Module })
		if i < 0 {
			out = append(out, nil)
			i = len(out) - 1
		}
		out[i] = append(out[i], t)
	}
	if i := slices.IndexFunc(out, func(g []index.Tool) bool { return g[0].Module == record.SelfModule }); i >= 0 {
		self := out[i]
		out = append(slices.Delete(out, i, i+1), self)
	}
	return out
}

// keepSelf reports p3bot under --all: kept, because removing it would leave
// nothing to manage the records, and not a failure.
func (u Uninstaller) keepSelf(t index.Tool) outcome {
	o := outcome{tool: report.Tool{Name: t.Name, Status: report.Kept}}
	if r, err := u.Engine.Store.Read(t); err == nil && r != nil {
		o.tool.Path = r.Path
		if r.Installed != nil {
			o.tool.Version = r.Installed.Version
		}
	}
	o.tool.Next = []report.Next{{Command: "p3bot uninstall p3bot", Reason: "--all keeps p3bot; remove it last"}}
	return o
}

// one evaluates a settled tool and acts on its state.
func (u Uninstaller) one(ctx context.Context, t index.Tool) outcome {
	st, err := u.Engine.Store.Inspect(t)
	if err != nil {
		return failed(t, err)
	}
	u.logger().Debug("tool inspected", "tool", t.Name, "state", st.State, "path", st.Path)
	switch st.State {
	case record.StateAbsent:
		o := outcome{tool: report.Tool{Name: t.Name, Status: report.Absent, Path: st.Path}}
		o.warn(fault.WarningAlreadyDeleted, fmt.Sprintf("%s is not installed: p3bot has no record of it and no file is at %s", t.Name, st.Path), "")
		u.stillOnPath(&o)
		return o
	case record.StateUnrecorded:
		build := binfo.Describe(st.Path)
		return outcome{tool: report.Tool{Name: t.Name, Status: report.Kept, Path: st.Path, Err: fault.CodeConflict.New(
			fmt.Sprintf("%s exists and p3bot did not install it (%s), so p3bot does not remove it", st.Path, build),
			"remove or move "+shellquote.Word(st.Path)+" yourself if nothing else needs it").
			WithDetails([2]string{"path", st.Path}, [2]string{"build", build})}}
	case record.StateModified:
		return keptModified(t, *st.Record)
	case record.StateMissing:
		return u.forget(ctx, t, *st.Record, notAsked(), notAsked())
	case record.StateOwned:
		return u.remove(ctx, t, *st.Record)
	case record.StatePending:
	}
	return failed(t, fault.CodeConflict.New(fmt.Sprintf("another p3bot run changed %s while this one was settling it", t.Name),
		"retry: p3bot uninstall "+t.Name))
}

// installed is what the recorded manifest says about one binary.
type installed struct {
	binary manifest.Binary
	data   manifest.Data
	// err is set when the recorded manifest cannot be read, so whether the
	// binary has a skill or service is unknown.
	err error
}

func readInstalled(r record.Record) installed {
	m, err := manifest.Parse([]byte(r.Installed.Manifest))
	if err != nil {
		return installed{err: err}
	}
	return installed{binary: m.Binaries[r.Tool], data: m.Data}
}

// keptData names the tool's data that is on disk, which every uninstall leaves
// in place.
func (u Uninstaller) keptData(o *outcome, d manifest.Data) {
	paths, err := datadir.Resolve(d, u.Dirs)
	if err != nil {
		p := fault.Payload(err)
		// The record goes with the binary, so a rerun could not name the data.
		o.warn(p.Code, p.Message, "set HOME to your home directory, then run p3bot get "+o.tool.Name+" to see where it keeps data")
	}
	o.tool.KeptData = datadir.Existing(paths)
}

// notAsked is a check that did not run. forget warns from the manifest then,
// which is the missing-file path's behaviour when nothing was asked.
func notAsked() probe.Result { return probe.Result{Answer: probe.Unknown} }

// forget removes the record of a binary that is already gone. svc and skill
// are checks that already ran; notAsked means that check did not. A check
// that answered no suppresses its warning, a yes keeps the definite answer,
// and anything else warns that it may remain when the manifest says it might.
func (u Uninstaller) forget(ctx context.Context, t index.Tool, r record.Record, svc, skill probe.Result) outcome {
	in := readInstalled(r)
	o := outcome{tool: report.Tool{Name: t.Name, Status: report.Absent, Version: r.Installed.Version, Path: r.Path}}
	u.keptData(&o, in.data)
	if err := u.locked(ctx, t, r, func(exists bool, _ string) error {
		if exists {
			return changed(t, r.Path)
		}
		return u.Engine.Store.Remove(t.Name)
	}); err != nil {
		return failed(t, err)
	}
	o.warn(fault.WarningAlreadyDeleted, fmt.Sprintf("%s was already gone from %s, so p3bot removed its record", t.Name, r.Path), "")
	switch svc.Answer {
	case probe.No:
	case probe.Yes:
		msg, fix := runningProcess(t.Name, r.Path, svc.Version, false)
		o.warn(codes.ProcessRemains, msg, fix)
	case probe.Unknown, probe.Missing, probe.Modified:
		if in.err != nil || in.binary.Service != nil {
			o.warn(codes.ProcessRemains, fmt.Sprintf("a background process of %s may still be running, and p3bot could not ask the missing binary", t.Name),
				endProcess(r.Tool, r.Path))
		}
	}
	switch skill.Answer {
	case probe.No:
	case probe.Yes:
		o.warn(codes.SkillRemains, fmt.Sprintf("%s's agent skill is still installed at %s, and agents still hold it", t.Name, strings.Join(skill.Copies, ", ")),
			"remove each copy's "+t.Name+" folder by hand")
	case probe.Unknown, probe.Missing, probe.Modified:
		if in.err != nil || in.binary.Skill {
			o.warn(codes.SkillRemains, fmt.Sprintf("an agent skill for %s may still be installed, and p3bot could not ask the missing binary", t.Name),
				"remove any "+t.Name+" folder from your agents' skills directories")
		}
	}
	u.stillOnPath(&o)
	return o
}

// remove applies the guards to an intact recorded binary, then deletes it
// and its record.
func (u Uninstaller) remove(ctx context.Context, t index.Tool, r record.Record) outcome {
	in := readInstalled(r)
	o := outcome{tool: report.Tool{Name: t.Name, Status: report.Removed, Version: r.Installed.Version, Path: r.Path}}
	u.keptData(&o, in.data)
	refuse := func(err error) outcome {
		return outcome{tool: report.Tool{Name: t.Name, Status: report.Failed, Version: r.Installed.Version, Path: r.Path, Err: err}}
	}
	if t.Module == record.SelfModule && !u.Force {
		if others := u.othersRecorded(); len(others) > 0 {
			return refuse(fault.CodeConflict.New(
				fmt.Sprintf("p3bot still has records for %s, and without p3bot nothing manages them", strings.Join(others, ", ")),
				"p3bot uninstall --all, then p3bot uninstall p3bot; or p3bot uninstall p3bot --force, which keeps their records for a later p3bot").
				WithValidValues(others...))
		}
	}
	if in.err != nil {
		if !u.Force {
			return refuse(codes.ManifestInvalid.New(
				fmt.Sprintf("the manifest recorded for %s cannot be read (%v), so p3bot cannot tell whether its skill or background process remains", t.Name, in.err),
				"p3bot update p3bot, then retry; or p3bot uninstall "+t.Name+" --force").WithCause(in.err))
		}
		o.warn(codes.ProcessRemains, fmt.Sprintf("p3bot could not read %s's recorded manifest, so a background process of %s may still be running", t.Name, t.Name),
			endProcess(r.Tool, r.Path))
		o.warn(codes.SkillRemains, fmt.Sprintf("p3bot could not read %s's recorded manifest, so an agent skill for %s may still be installed", t.Name, t.Name),
			"remove any "+t.Name+" folder from your agents' skills directories")
	}
	svcRes := notAsked()
	if svc := in.binary.Service; svc != nil {
		res, err := u.checkService(ctx, &o, r, *svc)
		if err != nil {
			return refuse(err)
		}
		svcRes = res
		if unverified(res.Answer) {
			return u.followUnverified(ctx, t, r, res, notAsked())
		}
	}
	if in.binary.Skill {
		res, err := u.checkSkill(ctx, &o, r)
		if err != nil {
			return refuse(err)
		}
		if unverified(res.Answer) {
			return u.followUnverified(ctx, t, r, svcRes, res)
		}
	}

	gone, modified := false, false
	err := u.locked(ctx, t, r, func(exists bool, sum string) error {
		switch {
		case !exists:
			gone = true
		case sum != r.Installed.SHA256:
			modified = true
			return nil
		default:
			if err := os.Remove(r.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return removeErr(r.Path, err)
			}
		}
		return u.Engine.Store.Remove(t.Name)
	})
	switch {
	case err != nil:
		return refuse(err)
	case modified:
		return keptModified(t, r)
	}
	if svcRes.Answer == probe.Yes {
		msg, fix := runningProcess(t.Name, r.Path, svcRes.Version, !gone)
		o.warn(codes.ProcessRemains, msg, fix)
	}
	if gone {
		o.tool.Status = report.Absent
		o.warn(fault.WarningAlreadyDeleted, fmt.Sprintf("%s was already gone from %s, so p3bot removed its record", t.Name, r.Path), "")
	}
	u.stillOnPath(&o)
	return o
}

// unverified reports whether a check found the recorded file missing or
// modified, so it ran nothing.
func unverified(a probe.Answer) bool { return a == probe.Missing || a == probe.Modified }

// followUnverified applies the state table to a recorded file that a check
// found missing or modified after the tool was evaluated as intact. svc and
// skill are the checks so far, including the one that found the file unverified,
// so a missing file keeps an answer that already came back.
func (u Uninstaller) followUnverified(ctx context.Context, t index.Tool, r record.Record, svc, skill probe.Result) outcome {
	if svc.Answer == probe.Modified || skill.Answer == probe.Modified {
		return keptModified(t, r)
	}
	return u.forget(ctx, t, r, svc, skill)
}

// keptModified is the outcome for a recorded file that is not the recorded
// binary: kept, with or without --force.
func keptModified(t index.Tool, r record.Record) outcome {
	return outcome{tool: report.Tool{Name: t.Name, Status: report.Kept, Version: r.Installed.Version, Path: r.Path, Err: record.ModifiedError(r.Path)}}
}

// checkService refuses a running or unknown background process, or with
// --force warns that it remains. It returns the probe's result, which the
// caller follows when the file was missing or modified.
func (u Uninstaller) checkService(ctx context.Context, o *outcome, r record.Record, svc manifest.Service) (probe.Result, error) {
	res := u.Probe.Service(ctx, r, svc)
	u.logger().Debug("service probe", "tool", r.Tool, "answer", res.Answer, "version", res.Version, "error", res.Err)
	stop := u.command(r, svc.Stop...)
	switch res.Answer {
	case probe.No, probe.Missing, probe.Modified:
		return res, nil
	case probe.Yes:
		running := r.Tool + "'s background process is running"
		if res.Version != "" {
			running += " (version " + res.Version + ")"
		}
		if u.Force {
			// The removal sentence is written after the locked step, once
			// this run knows whether it deleted the binary.
			return res, nil
		}
		return res, fault.CodeConflict.New(running+", and the command that stops it is lost with the binary",
			fmt.Sprintf("stop it with %s, then p3bot uninstall %s; or p3bot uninstall %s --force, which leaves it running", stop, r.Tool, r.Tool)).
			WithDetails([2]string{"stop", stop})
	case probe.Unknown:
		if u.Force {
			o.warn(codes.ProcessRemains, fmt.Sprintf("p3bot could not tell whether %s's background process is running (%v), so it may still be", r.Tool, res.Err),
				endProcess(r.Tool, r.Path))
			return res, nil
		}
		return res, codes.ServiceCheckFailed.New(
			fmt.Sprintf("p3bot cannot tell whether %s's background process is running, so it did not remove %s: %v", r.Tool, r.Tool, res.Err),
			fmt.Sprintf("run %s to see why; or p3bot uninstall %s --force, which leaves any running process alone", u.command(r, svc.Probe...), r.Tool)).
			WithCause(res.Err)
	}
	return res, fmt.Errorf("unknown probe answer %v", res.Answer)
}

// checkSkill refuses an installed or unknown agent skill, or with --force
// warns that it remains. It returns the check's result, as checkService does.
func (u Uninstaller) checkSkill(ctx context.Context, o *outcome, r record.Record) (probe.Result, error) {
	res := u.Probe.Skill(ctx, r)
	u.logger().Debug("skill check", "tool", r.Tool, "answer", res.Answer, "copies", res.Copies, "error", res.Err)
	uninstallSkill := u.command(r, r.Tool, "skill", "uninstall")
	switch res.Answer {
	case probe.No:
	case probe.Yes:
		where := strings.Join(res.Copies, ", ")
		if !u.Force {
			return res, fault.CodeConflict.New(
				fmt.Sprintf("%s's agent skill is installed at %s, and only %s can remove it", r.Tool, where, r.Tool),
				fmt.Sprintf("%s, then p3bot uninstall %s; or p3bot uninstall %s --force, which leaves the skill in place", uninstallSkill, r.Tool, r.Tool)).
				WithValidValues(res.Copies...)
		}
		o.warn(codes.SkillRemains, fmt.Sprintf("%s's agent skill is still installed at %s, and agents still hold it", r.Tool, where),
			"remove each copy's "+r.Tool+" folder by hand")
	case probe.Unknown:
		if !u.Force {
			return res, codes.SkillCheckFailed.New(
				fmt.Sprintf("p3bot cannot tell whether %s's agent skill is installed, so it did not remove %s: %v", r.Tool, r.Tool, res.Err),
				fmt.Sprintf("run %s to see why; or p3bot uninstall %s --force, which leaves any installed skill in place",
					u.command(r, r.Tool, "skill", "list"), r.Tool)).WithCause(res.Err)
		}
		o.warn(codes.SkillRemains, fmt.Sprintf("p3bot could not tell whether %s's agent skill is installed (%v), so agents may still hold it", r.Tool, res.Err),
			"remove any "+r.Tool+" folder from your agents' skills directories")
	case probe.Missing, probe.Modified:
		return res, nil
	}
	o.warn(codes.LocalSkillsUnchecked,
		fmt.Sprintf("project-local copies of %s's agent skill cannot be discovered, so any are left in place", r.Tool),
		"in a project that installed one with "+r.Tool+" skill install --local, remove its "+r.Tool+" folder from the agents' skills directory")
	return res, nil
}

func (u Uninstaller) command(r record.Record, argv ...string) string {
	return probe.Command(r, u.PATH, argv...)
}

// locked runs act under the state lock once the record is confirmed
// unchanged since it was evaluated, with whether a file is at the recorded
// path and its hash. The binary is deleted before its record, so a crash
// between the two leaves a record whose file is missing, which the next run
// removes.
func (u Uninstaller) locked(ctx context.Context, t index.Tool, r record.Record, act func(exists bool, sum string) error) error {
	store := u.Engine.Store
	lock, err := store.Lock(ctx)
	if err != nil {
		return err
	}
	defer func() {
		if err := lock.Release(); err != nil {
			u.logger().Debug("lock release failed", "error", err)
		}
	}()
	now, err := store.Read(t)
	if err != nil {
		return err
	}
	if now == nil || !reflect.DeepEqual(*now, r) {
		return changed(t, r.Path)
	}
	sum, exists, err := record.HashFile(r.Path)
	if err != nil {
		return err
	}
	return act(exists, sum)
}

// othersRecorded names the tools other than p3bot that have a record, or a
// record that cannot be read.
func (u Uninstaller) othersRecorded() []string {
	var out []string
	for _, t := range index.Tools() {
		if t.Module == record.SelfModule {
			continue
		}
		if r, err := u.Engine.Store.Read(t); err != nil || r != nil {
			out = append(out, t.Name)
		}
	}
	return out
}

// stillOnPath warns when PATH still finds a copy of a tool p3bot no longer
// has. p3bot did not install that copy and never touches it.
func (u Uninstaller) stillOnPath(o *outcome) {
	found, ok := pathcheck.Find(o.tool.Name, u.PATH)
	if !ok {
		return
	}
	o.warn(codes.StillOnPath,
		fmt.Sprintf("%s still runs from %s on this environment's PATH; p3bot did not install that copy and left it alone", o.tool.Name, found),
		"if you no longer want it, remove "+shellquote.Word(found)+" with whatever installed it", [2]string{"path", found})
}

// runningProcess is the PROCESS_REMAINS warning for a process the probe
// found running. removed is true when this run deleted the binary; otherwise
// the binary was already gone and this run removed the record.
func runningProcess(tool, path, version string, removed bool) (string, string) {
	running := tool + "'s background process is running"
	if version != "" {
		running += " (version " + version + ")"
	}
	if removed {
		running += ", and p3bot removed the binary it runs from without stopping it"
	} else {
		running += ", and the binary was already gone, so p3bot removed the record without stopping it"
	}
	return running, endProcess(tool, path)
}

// endProcess is the fix for a background process left running after its
// binary is gone, when its own stop command can no longer run. The process
// name finds it however it was launched, since a command line holds the path
// only when it was started by path; the name is not unique, so each pid is
// checked before it is ended.
func endProcess(tool, path string) string {
	return "find it with pgrep -lx -- " + shellquote.Word(tool) + " (or pgrep -fl -- " + shellquote.Word(path) +
		"), check each pid is that " + tool + ", then end it with kill <pid>"
}

func changed(t index.Tool, path string) error {
	return fault.CodeConflict.New(fmt.Sprintf("%s changed while p3bot was checking %s, so nothing was removed", path, t.Name),
		"retry: p3bot uninstall "+t.Name)
}

func removeErr(path string, err error) error {
	dir := filepath.Dir(path)
	if errors.Is(err, fs.ErrPermission) {
		return fault.CodePermissionDenied.New(fmt.Sprintf("cannot remove %s: %v", path, err),
			"make "+dir+" writable by your user, then retry").WithCause(err)
	}
	return fault.CodeUnknown.New(fmt.Sprintf("removing %s: %v", path, err), "check "+dir+", then retry").WithCause(err)
}

func (u Uninstaller) logger() *slog.Logger {
	if u.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return u.Log
}

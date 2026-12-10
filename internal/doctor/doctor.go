// Package doctor diagnoses the tools p3bot manages and the environment they
// run in, without changing anything. Each problem names what is wrong, the
// evidence for it, and the fix. A check that could not run says why, and is
// never reported as healthy or as a problem.
//
// Doctor runs a recorded binary only after its file matches the record, and
// never runs a name found on PATH.
package doctor

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/report"
)

// Timeouts for the checks that wait on something outside p3bot.
const (
	GoTimeout    = 10 * time.Second
	ProxyTimeout = 10 * time.Second
	// LockTimeout bounds the wait for another run's state lock, which a
	// commit holds only briefly.
	LockTimeout = 5 * time.Second
)

// Check names one of doctor's checks.
type Check string

// Checks, in the order doctor runs and reports them.
const (
	CheckGo            Check = "go"
	CheckBinDir        Check = "bin-dir"
	CheckShadowing     Check = "shadowing"
	CheckDrift         Check = "drift"
	CheckOutsideBinDir Check = "outside-bin-dir"
	CheckPending       Check = "pending"
	CheckRecords       Check = "records"
	CheckStaging       Check = "staging"
	CheckDependencies  Check = "dependencies"
	CheckHomebrew      Check = "homebrew"
	CheckSkills        Check = "skills"
	CheckServices      Check = "services"
	CheckProxy         Check = "proxy"
)

// checkOrder is every check in report order.
var checkOrder = []Check{
	CheckGo, CheckBinDir, CheckShadowing, CheckDrift, CheckOutsideBinDir, CheckPending, CheckRecords,
	CheckStaging, CheckDependencies, CheckHomebrew, CheckSkills, CheckServices, CheckProxy,
}

// Finding is a problem doctor found.
type Finding struct {
	Check Check
	// Tools are the binaries it concerns, none for the machine as a whole.
	Tools []string
	// Code is a codes finding code, or the code of the error it reports.
	Code     string
	Problem  string
	Evidence fault.Details
	Fix      string
}

// Unchecked is a check that could not run, for Tools or for the machine.
type Unchecked struct {
	Check Check
	Tools []string
	// Err is coded, and says why.
	Err error
}

// Status is a check's outcome.
type Status string

// Statuses.
const (
	OK Status = "ok"
	// Problem means the check found at least one problem.
	Problem Status = "problem"
	// NotChecked means the check found no problem but could not run in
	// full.
	NotChecked Status = "unchecked"
)

// Report is what one run of doctor found.
type Report struct {
	// Checks are the checks that ran, in order.
	Checks    []Check
	Problems  []Finding
	Unchecked []Unchecked
}

// Status is c's outcome. A problem outranks a part that could not run.
func (r Report) Status(c Check) Status {
	switch {
	case slices.ContainsFunc(r.Problems, func(f Finding) bool { return f.Check == c }):
		return Problem
	case slices.ContainsFunc(r.Unchecked, func(u Unchecked) bool { return u.Check == c }):
		return NotChecked
	}
	return OK
}

// Err is the run's error: nil when every check ran and found nothing,
// PROBLEMS_FOUND when any problem exists, and otherwise the checks that
// could not run, rolled up as a command's failed items are.
func (r Report) Err() error {
	if len(r.Problems) > 0 {
		labels := make([]string, len(r.Problems))
		for i, f := range r.Problems {
			labels[i] = label(f.Check, f.Tools) + " (" + f.Code + ")"
		}
		msg := fmt.Sprintf("found %d %s: %s", len(r.Problems), plural(len(r.Problems), "problem"), strings.Join(labels, ", "))
		if n := len(r.Unchecked); n > 0 {
			msg += fmt.Sprintf("; %d %s could not run", n, plural(n, "check"))
		}
		return codes.ProblemsFound.New(msg, "follow the fix shown for each problem, then run p3bot doctor again")
	}
	failures := make([]fault.ItemFailure, len(r.Unchecked))
	for i, u := range r.Unchecked {
		failures[i] = fault.ItemFailure{Item: label(u.Check, u.Tools), Err: u.Err}
	}
	// One unchecked error keeps its own message and exit. Rollup returns
	// that error only when the requested count is 1, so ask it for the
	// checks that ran once more than one could not.
	if len(failures) == 1 {
		return failures[0].Err
	}
	retry := func([]string) string { return "p3bot doctor" }
	return report.Rollup("checks could not run", retry).Err(len(r.Checks), failures)
}

func label(c Check, tools []string) string {
	if len(tools) == 0 {
		return string(c)
	}
	return string(c) + " for " + strings.Join(tools, ", ")
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

// Doctor runs the checks against one state tier and environment. Every
// value it reads from the process is a field.
type Doctor struct {
	// Store is the state tier; its BinDir is the current bin dir.
	Store record.Store
	PATH  string
	// Deps is what dependency detection reads.
	Deps  deps.Env
	Probe probe.Runner
	// GoEnv runs go env for names, as gotool.Runner.GoEnv does.
	GoEnv func(ctx context.Context, names ...string) (map[string]string, error)
	// Proxy resolves a module's latest version through the module proxy.
	Proxy func(ctx context.Context, module string) (string, error)
	// Log receives a debug record per finding. Nil discards.
	Log *slog.Logger
}

// Run runs every check.
func (d Doctor) Run(ctx context.Context) Report {
	s := d.survey()
	s.goCheck(ctx)
	s.local(ctx)
	s.skills(ctx)
	s.services(ctx)
	s.proxy(ctx)
	return s.done()
}

// Summary is the offline overview bare p3bot prints.
type Summary struct {
	// Installed counts the binaries with a finished record and no change
	// in flight, out of Managed.
	Installed, Managed int
	// Report is the local checks' report.
	Report Report
}

// Summary counts the installed tools and runs only the checks that read
// files, records, and PATH: it never touches the network or runs go or a
// tool.
func (d Doctor) Summary(ctx context.Context) Summary {
	s := d.survey()
	s.local(ctx)
	sum := Summary{Managed: len(s.tools), Report: s.done()}
	for _, ts := range s.tools {
		if ts.settled() != nil {
			sum.Installed++
		}
	}
	return sum
}

// run is one survey of the machine and the report it builds.
type run struct {
	d     Doctor
	tools []toolState
	rep   Report
}

// toolState is one managed binary on disk.
type toolState struct {
	tool index.Tool
	st   record.Status
	// err is RECORD_INVALID, or the failure to read the file.
	err error
	// manifest is the recorded manifest, nil when there is no finished
	// install or it cannot be parsed; manifestErr says why it cannot.
	manifest    *manifest.Manifest
	manifestErr error
}

func (d Doctor) survey() *run {
	s := &run{d: d}
	for _, t := range index.Tools() {
		st, err := d.Store.Inspect(t)
		ts := toolState{tool: t, st: st, err: err}
		if r := ts.recorded(); r != nil {
			m, err := manifest.Parse([]byte(r.Installed.Manifest))
			if err != nil {
				ts.manifestErr = fmt.Errorf("the manifest recorded for %s cannot be read: %w", t.Name, err)
			} else {
				ts.manifest = &m
			}
		}
		s.tools = append(s.tools, ts)
	}
	return s
}

// invalid reports whether ts's record cannot be trusted.
func (ts toolState) invalid() bool {
	return ts.err != nil && fault.Payload(ts.err).Code == codes.RecordInvalid.String()
}

// recorded is ts's trusted record when it has a finished install, else nil.
func (ts toolState) recorded() *record.Record {
	if ts.invalid() || ts.st.Record == nil || ts.st.Record.Installed == nil {
		return nil
	}
	return ts.st.Record
}

// settled is ts's record when it has a finished install and no change in
// flight: the records whose contents doctor checks further. An invalid or
// pending record's own finding stands for those checks.
func (ts toolState) settled() *record.Record {
	if r := ts.recorded(); r != nil && r.Pending == nil {
		return r
	}
	return nil
}

func (s *run) ran(c Check) { s.rep.Checks = append(s.rep.Checks, c) }

func (s *run) problem(f Finding) {
	s.logger().Debug("doctor problem", "check", f.Check, "tools", f.Tools, "code", f.Code, "problem", f.Problem)
	s.rep.Problems = append(s.rep.Problems, f)
}

func (s *run) unchecked(c Check, tools []string, err error) {
	s.logger().Debug("doctor could not check", "check", c, "tools", tools, "error", err)
	s.rep.Unchecked = append(s.rep.Unchecked, Unchecked{Check: c, Tools: tools, Err: err})
}

func (s *run) done() Report {
	order := func(c Check) int { return slices.Index(checkOrder, c) }
	slices.SortStableFunc(s.rep.Checks, func(a, b Check) int { return order(a) - order(b) })
	slices.SortStableFunc(s.rep.Problems, func(a, b Finding) int { return order(a.Check) - order(b.Check) })
	slices.SortStableFunc(s.rep.Unchecked, func(a, b Unchecked) int { return order(a.Check) - order(b.Check) })
	return s.rep
}

func (s *run) logger() *slog.Logger {
	if s.d.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.d.Log
}

// fromPayload is the finding a coded error or warning describes, with more
// evidence after its details.
func fromPayload(c Check, tools []string, code, message, fix string, details fault.Details, more ...[2]string) Finding {
	return Finding{Check: c, Tools: tools, Code: code, Problem: message, Fix: fix, Evidence: append(slices.Clone(details), more...)}
}

func fromErr(c Check, tools []string, err error, more ...[2]string) Finding {
	p := fault.Payload(err)
	return fromPayload(c, tools, p.Code, p.Message, p.Fix, p.Details, more...)
}

func fromWarning(c Check, tools []string, w fault.WarningPayload, more ...[2]string) Finding {
	return fromPayload(c, tools, w.Code, w.Message, w.Fix, w.Details, more...)
}

// Package report holds the per-tool outcome of a command that acts on
// several tools, and rolls their failures up into the run's one error and
// exit code. Each tool's outcome stands on its own: one failure neither
// hides nor undoes another's success.
package report

import (
	"fmt"
	"slices"
	"strings"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
)

// Status is the outcome of the work on one tool.
type Status string

// Statuses.
const (
	Installed Status = "installed"
	Existing  Status = "existing"
	Failed    Status = "failed"
)

// Next is a command suggested after a tool's outcome, and why.
type Next struct {
	Command string
	// Reason reads before the command in a hint, such as
	// "install the agent skill".
	Reason string
}

// Tool is one tool's outcome. Err is set when it failed, whatever its
// Status: a path check failure keeps the status of the work that placed or
// found the file.
type Tool struct {
	Name    string
	Status  Status
	Version string
	Path    string
	Err     error
	Next    []Next
}

// Report is the outcome of one command.
type Report struct {
	Tools    []Tool
	Warnings []fault.WarningPayload
}

// Err returns the run's error, or nil when nothing failed. deferred, which
// may be nil, is a problem outside the requested tools, such as a shadowed
// p3bot: it is the run's error only when every requested tool succeeded, so
// it never masks their failures.
//
// With one tool requested and one failure, that failure is the run's error.
// Otherwise the failures roll up, taking the first rule that applies: all
// with the same code and exit 75 or 78 keep it; all transient are
// UPSTREAM_ERROR; all path check results are SHADOWED; else PARTIAL_FAILURE.
// retry turns failed tool names into the command that retries them.
func (r Report) Err(retry func(tools []string) string, deferred error) error {
	type failure struct {
		name string
		err  error
	}
	var failed []failure
	for _, t := range r.Tools {
		if t.Err != nil {
			failed = append(failed, failure{t.Name, t.Err})
		}
	}
	if len(failed) == 0 {
		return deferred
	}
	if len(r.Tools) == 1 && len(failed) == 1 {
		return failed[0].err
	}

	var names, labels, fixes []string
	var causes []error
	payloads := make([]*fault.ErrorPayload, len(failed))
	for i, f := range failed {
		p := fault.Payload(f.err)
		payloads[i] = p
		if !slices.Contains(names, f.name) {
			names = append(names, f.name)
		}
		labels = append(labels, f.name+" ("+p.Code+")")
		if !slices.Contains(fixes, p.Fix) {
			fixes = append(fixes, p.Fix)
		}
		causes = append(causes, f.err)
	}
	all := func(pred func(p *fault.ErrorPayload) bool) bool {
		return !slices.ContainsFunc(payloads, func(p *fault.ErrorPayload) bool { return !pred(p) })
	}
	first := payloads[0]
	out := &rolledUp{causes: causes}
	switch {
	case all(func(p *fault.ErrorPayload) bool { return p.Code == first.Code }) && (first.Exit() == fault.ExitTransient || first.Exit() == fault.ExitConfig):
		out.code, out.exit = first.Code, first.Exit()
	case all(func(p *fault.ErrorPayload) bool { return p.Exit() == fault.ExitTransient }):
		out.code, out.exit = fault.CodeUpstreamError.String(), fault.ExitTransient
	case all(func(p *fault.ErrorPayload) bool {
		return p.Code == codes.Shadowed.String() || p.Code == codes.NotOnPath.String()
	}):
		out.code, out.exit = codes.Shadowed.String(), codes.Shadowed.Exit()
	default:
		out.code, out.exit = codes.PartialFailure.String(), codes.PartialFailure.Exit()
	}
	out.message = fmt.Sprintf("%d of %d tools failed: %s", len(failed), len(r.Tools), strings.Join(labels, ", "))
	switch {
	case out.exit == fault.ExitTransient && retry != nil:
		out.fix = retry(names)
	case len(fixes) == 1:
		out.fix = "for " + strings.Join(names, ", ") + ": " + fixes[0]
	default:
		out.fix = "follow the fix shown for each of: " + strings.Join(names, ", ")
	}
	return out
}

// rolledUp is the run's error over several failed tools. It carries a code
// that may be canonical or domain, so it implements the coded-error
// interfaces itself rather than being built from a declared Code.
type rolledUp struct {
	code, message, fix string
	exit               int
	causes             []error
}

func (e *rolledUp) Error() string   { return e.message }
func (e *rolledUp) Code() string    { return e.code }
func (e *rolledUp) Fix() string     { return e.fix }
func (e *rolledUp) ExitCode() int   { return e.exit }
func (e *rolledUp) Unwrap() []error { return e.causes }

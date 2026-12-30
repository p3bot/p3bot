// Package report holds the per-tool outcome of a command that acts on
// several tools, and rolls their failures up into the run's one error and
// exit code. Each tool's outcome stands on its own: one failure neither
// hides nor undoes another's success.
package report

import (
	"slices"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
)

// Status is the outcome of the work on one tool.
type Status string

// Statuses.
const (
	Installed Status = "installed"
	// Existing is a tool already at the version asked for, left as it was.
	Existing Status = "existing"
	Failed   Status = "failed"
	// Updated is a binary update moved to another version, or restored at
	// its path after its file went missing.
	Updated Status = "updated"
	// Unmanaged is p3bot itself when p3bot has no record of it, so update
	// cannot change it. It is not a failure.
	Unmanaged Status = "unmanaged"
	// Removed is a binary uninstall deleted, with its record.
	Removed Status = "removed"
	// Kept is a file uninstall leaves in place by rule rather than by
	// failure: one p3bot cannot vouch for, or p3bot itself under --all.
	Kept Status = "kept"
	// Absent is a tool uninstall found no file for: nothing was recorded,
	// or the binary was already gone and uninstall removed its record.
	Absent Status = "absent"
)

// Next is a command suggested after a tool's outcome, and why.
type Next struct {
	Command string
	// Reason reads before the command in a hint, such as
	// "install the agent skill".
	Reason string
}

// SkillHint is the next step after placing a new binary of tool, which
// declares an agent skill: installed skill copies are snapshots of the binary
// that wrote them.
func SkillHint(tool string) Next {
	return Next{Command: tool + " skill install", Reason: "install the agent skill"}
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
	// KeptData are the absolute paths of the tool's data that are on disk and
	// that an uninstall left in place.
	KeptData []string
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
// The failures roll up through fault.Rollup, with p3bot's one rule after the
// transient rules: failures that share an exit-78 code keep it, and failures
// that are all path check results are SHADOWED. retry turns failed tool names
// into the command that retries them.
func (r Report) Err(retry func(tools []string) string, deferred error) error {
	failures := make([]fault.ItemFailure, 0, len(r.Tools))
	for _, t := range r.Tools {
		if t.Err != nil {
			failures = append(failures, fault.ItemFailure{Item: t.Name, Err: t.Err})
		}
	}
	if len(failures) == 0 {
		return deferred
	}
	return Rollup("tools failed", retry).Err(len(r.Tools), failures)
}

// Rollup is fault.Rollup with p3bot's one rule, for any command that rolls
// several failures into one error. summary and retry are as in fault.Rollup.
func Rollup(summary string, retry func(items []string) string) fault.Rollup {
	return fault.Rollup{Summary: summary, Retry: retry, Rules: []fault.RollupRule{configRule}}
}

// configRule keeps a code every failure shares when it exits 78, since one
// configuration fix then serves them all, and holds SHADOWED over failures
// that are all path check results, which one PATH fix serves.
func configRule(failures []fault.ErrorPayload) (fault.Code, bool) {
	first := failures[0]
	if first.Exit() == fault.ExitConfig && !slices.ContainsFunc(failures, func(p fault.ErrorPayload) bool { return p.Code != first.Code }) {
		return fault.Code{}, true
	}
	pathCheck := func(p fault.ErrorPayload) bool {
		return p.Code == codes.Shadowed.String() || p.Code == codes.NotOnPath.String()
	}
	if !slices.ContainsFunc(failures, func(p fault.ErrorPayload) bool { return !pathCheck(p) }) {
		return codes.Shadowed, true
	}
	return fault.Code{}, false
}

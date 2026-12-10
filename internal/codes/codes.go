// Package codes declares p3bot's domain error codes, each with its exit code.
//
// Canonical codes come from clikit's fault package. fault.MustDomain binds each
// domain code to its exit code and fails at start on a canonical or invalid
// declaration. The package test rejects a repeated one.
package codes

import "github.com/p3bot/x/clikit/fault"

var declared []fault.Code

func declare(name string, exit int) fault.Code {
	c := fault.MustDomain(name, exit)
	declared = append(declared, c)
	return c
}

// Domain error codes.
var (
	ManifestMissing     = declare("MANIFEST_MISSING", fault.ExitNotFound)
	Timeout             = declare("TIMEOUT", fault.ExitTransient)
	GoMissing           = declare("GO_MISSING", fault.ExitConfig)
	GoTooOld            = declare("GO_TOO_OLD", fault.ExitConfig)
	Shadowed            = declare("SHADOWED", fault.ExitConfig)
	NotOnPath           = declare("NOT_ON_PATH", fault.ExitConfig)
	PlatformUnsupported = declare("PLATFORM_UNSUPPORTED", fault.ExitFailure)
	ManifestInvalid     = declare("MANIFEST_INVALID", fault.ExitFailure)
	RecordInvalid       = declare("RECORD_INVALID", fault.ExitFailure)
	BuildFailed         = declare("BUILD_FAILED", fault.ExitFailure)
	BuildMismatch       = declare("BUILD_MISMATCH", fault.ExitFailure)
	SkillCheckFailed    = declare("SKILL_CHECK_FAILED", fault.ExitFailure)
	ServiceCheckFailed  = declare("SERVICE_CHECK_FAILED", fault.ExitFailure)
	ProblemsFound       = declare("PROBLEMS_FOUND", fault.ExitFailure)
	HomeUnknown         = declare("HOME_UNKNOWN", fault.ExitConfig)
)

// Warning codes. A warning never changes the exit code of its run.
const (
	// DependencyMissing is a runtime dependency that was not found.
	DependencyMissing = "DEPENDENCY_MISSING"
	// StillOnPath is a copy p3bot did not install that PATH still runs after
	// an uninstall.
	StillOnPath = "STILL_ON_PATH"
	// SkillRemains is an agent skill that is, or may be, still installed
	// after its tool was uninstalled.
	SkillRemains = "SKILL_REMAINS"
	// LocalSkillsUnchecked says project-local skill copies cannot be found.
	LocalSkillsUnchecked = "LOCAL_SKILLS_UNCHECKED"
	// ProcessRemains is a background process that is, or may be, still
	// running after its binary was changed or removed.
	ProcessRemains = "PROCESS_REMAINS"
	// HandoffFailed is a self-update whose new p3bot could not be started
	// to update the rest, so the p3bot that committed it did.
	HandoffFailed = "HANDOFF_FAILED"
	// ChangePending is a record whose change has not finished. Another
	// p3bot run may still be making it.
	ChangePending = "CHANGE_PENDING"
)

// Doctor finding codes. Each names a problem p3bot doctor reports; a
// finding carries one of these or the code of the error it reports.
const (
	// FileMissing is a recorded binary whose file is gone.
	FileMissing = "FILE_MISSING"
	// FileModified is a recorded binary whose file differs from the record.
	FileModified = "FILE_MODIFIED"
	// OutsideBinDir is a record whose path is not in the current bin dir.
	OutsideBinDir = "OUTSIDE_BIN_DIR"
	// StagingLeft is a staging directory no live p3bot run holds.
	StagingLeft = "STAGING_LEFT"
	// HomebrewCopy is a copy of a managed binary that Homebrew installed.
	HomebrewCopy = "HOMEBREW_COPY"
	// SkillStale is an installed agent skill copy that differs from what
	// the installed binary prints.
	SkillStale = "SKILL_STALE"
	// ProcessMismatch is a background process running another version than
	// the installed binary.
	ProcessMismatch = "PROCESS_MISMATCH"
)

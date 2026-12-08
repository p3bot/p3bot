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
	// HomeUnknown is a home directory that cannot be read, so facts that
	// depend on it are unknown.
	HomeUnknown = "HOME_UNKNOWN"
)

// Package codes declares p3bot's domain error codes, each with its exit code.
//
// Canonical codes come from clikit's fault package. A domain code is built
// only through its Code value here, so its exit code cannot be left out.
package codes

import "github.com/p3bot/x/clikit/fault"

// Code is a domain error code and the exit code a failure with it ends in.
type Code struct {
	name string
	exit int
}

var declared []Code

func declare(name string, exit int) Code {
	c := Code{name: name, exit: exit}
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
	SkillCheckFailed    = declare("SKILL_CHECK_FAILED", fault.ExitFailure)
	ServiceCheckFailed  = declare("SERVICE_CHECK_FAILED", fault.ExitFailure)
	ProblemsFound       = declare("PROBLEMS_FOUND", fault.ExitFailure)
	PartialFailure      = declare("PARTIAL_FAILURE", fault.ExitFailure)
)

// New returns an error with c's code and exit code, message, and fix.
func (c Code) New(message, fix string) *fault.Error {
	return fault.New(c.name, message, fix).WithDomainExitCode(c.exit)
}

// String returns the code as it appears in an error payload.
func (c Code) String() string { return c.name }

// Exit returns the process exit code of an error with c.
func (c Code) Exit() int { return c.exit }

// Package update moves installed p3bot tools to other versions, one module
// at a time, as transactions. Every recorded binary of a module moves with
// it, a binary p3bot cannot vouch for is never replaced or executed, and
// without a pin nothing moves to an older version. p3bot's own module goes
// first, so a newer p3bot can update the rest.
package update

import (
	"slices"

	"golang.org/x/mod/semver"

	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/request"
)

// Request is what to update: the named tools, or, when none is named,
// every recorded tool and p3bot.
type Request struct {
	Specs []request.Spec
}

// All reports whether no tool was named.
func (r Request) All() bool { return len(r.Specs) == 0 }

// Includes reports whether the run updates tool.
func (r Request) Includes(tool string) bool {
	return r.All() || slices.ContainsFunc(r.Specs, func(s request.Spec) bool { return s.Tool.Name == tool })
}

// Parse validates the named tools before any work: every name is in the
// index, and binaries of one module share one version. No names means every
// recorded tool, so update has no --all.
func Parse(args []string) (Request, error) {
	if len(args) == 0 {
		return Request{}, nil
	}
	specs, err := request.Parse("update", args)
	if err != nil {
		return Request{}, err
	}
	return Request{Specs: specs}, nil
}

// Target is the version a module moves to from recorded. A pinned version
// is taken as is, in either direction. Otherwise available, the latest
// version, is taken only when it is newer, so an installed pseudo-version
// ahead of the latest tag stays.
func Target(recorded, available string, pinned bool) string {
	if pinned || semver.Compare(available, recorded) > 0 {
		return available
	}
	return recorded
}

// recorded returns every tool with a record, or with a record that cannot
// be read, so it is reported rather than skipped, and p3bot, which reports
// unmanaged when it has none. Tools are in index order.
func (u Updater) recorded() []request.Spec {
	var out []request.Spec
	for _, t := range index.Tools() {
		if r, err := u.Engine.Store.Read(t); err != nil || r != nil || t.Module == record.SelfModule {
			out = append(out, request.Spec{Tool: t})
		}
	}
	return out
}

// Package inventory reports what p3bot knows about the binaries it manages,
// without changing any of them: each binary's state from its record, its
// file, and the latest version, and one tool in depth.
//
// A failed latest-version lookup makes a state unknown, never current,
// missing, or not-installed. Only a recorded binary whose file matches its
// record consults the latest version.
package inventory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/update"
)

// LookupTimeout bounds each latest-version lookup, so a listing stays quick
// when the proxy cannot be reached.
const LookupTimeout = 5 * time.Second

// State is what p3bot can say about one managed binary.
type State string

// States.
const (
	// Current is recorded, intact, and at or ahead of the latest version.
	Current State = "current"
	// Outdated is recorded, intact, and behind the latest version: the
	// binary an unpinned update would move.
	Outdated State = "outdated"
	// NotInstalled has no record. A copy p3bot did not install is no
	// evidence, so it is not-installed too.
	NotInstalled State = "not-installed"
	// Unknown is recorded, but p3bot cannot tell more: the latest version
	// could not be determined, or the file could not be read.
	Unknown State = "unknown"
	// Modified is recorded, and the file differs from the record.
	Modified State = "modified"
	// Missing is recorded, and the file is gone.
	Missing State = "missing"
	// Invalid has a record that is malformed or in an unknown format.
	Invalid State = "invalid"
	// Pending has a record whose change has not finished. The file may
	// match either the old or the new hash, so no hash decides it.
	Pending State = "pending"
	// Intact is recorded, and the file matches the record. A latest-version
	// lookup settles it as Current, Outdated, or Unknown, so only a Lister
	// with no Latest reports it.
	Intact State = "intact"
)

// Entry is one binary's state.
type Entry struct {
	Tool  index.Tool
	State State
	// Record is nil for NotInstalled and Invalid.
	Record *record.Record
	// Path is the recorded path, or the bin dir path without a record.
	Path string
	// Installed is the recorded finished version, empty when there is none.
	Installed string
	// Pending is the version a change in flight is installing, empty when
	// the record has no pending change or could not be read.
	Pending string
	// Latest is the latest version, empty when it was not consulted or
	// could not be determined.
	Latest string
	// Err is RECORD_INVALID for Invalid, or the failure to read the file
	// for Unknown.
	Err error
	// LatestErr is the failed lookup that made the state Unknown.
	LatestErr error
}

// Lister evaluates binaries against one state tier.
type Lister struct {
	Store record.Store
	// Latest returns a module's latest version, from a cache or a lookup.
	// Lister bounds each call with LookupTimeout. Nil looks nothing up and
	// leaves intact binaries Intact.
	Latest func(ctx context.Context, module string) (string, error)
}

// List returns every managed binary's entry in index order. Lookups run
// once per module, concurrently, and only for modules with an intact
// recorded binary.
func (l Lister) List(ctx context.Context) []Entry {
	tools := index.Tools()
	entries := make([]Entry, len(tools))
	var modules []string
	for i, t := range tools {
		entries[i] = inspect(l.Store, t)
		if entries[i].State == Intact && !slices.Contains(modules, t.Module) {
			modules = append(modules, t.Module)
		}
	}
	latest := l.lookup(ctx, modules)
	for i := range entries {
		if lk, ok := latest[entries[i].Tool.Module]; ok && entries[i].State == Intact {
			entries[i].settle(lk)
		}
	}
	return entries
}

// Entry returns t's entry.
func (l Lister) Entry(ctx context.Context, t index.Tool) Entry {
	e := inspect(l.Store, t)
	if e.State != Intact {
		return e
	}
	if lk, ok := l.lookup(ctx, []string{t.Module})[t.Module]; ok {
		e.settle(lk)
	}
	return e
}

type lookup struct {
	version string
	err     error
}

func (l Lister) lookup(ctx context.Context, modules []string) map[string]lookup {
	out := make(map[string]lookup, len(modules))
	if l.Latest == nil {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, m := range modules {
		wg.Go(func() {
			lctx, cancel := context.WithTimeout(ctx, LookupTimeout)
			defer cancel()
			v, err := l.Latest(lctx, m)
			mu.Lock()
			out[m] = lookup{v, err}
			mu.Unlock()
		})
	}
	wg.Wait()
	return out
}

// inspect reads t's record and file.
func inspect(store record.Store, t index.Tool) Entry {
	st, err := store.Inspect(t)
	e := Entry{Tool: t, Record: st.Record, Path: st.Path}
	if st.Record != nil && st.Record.Installed != nil {
		e.Installed = st.Record.Installed.Version
	}
	if st.Record != nil && st.Record.Pending != nil {
		e.Pending = st.Record.Pending.Version
	}
	switch {
	case err != nil && fault.Payload(err).Code == codes.RecordInvalid.String():
		e.State, e.Err, e.Record, e.Path, e.Pending = Invalid, err, nil, "", ""
	case st.Record == nil && err == nil:
		e.State = NotInstalled
	case st.Record != nil && st.Record.Pending != nil:
		e.State = Pending
	case err != nil:
		e.State, e.Err = Unknown, err
	case st.State == record.StateMissing:
		e.State = Missing
	case st.State == record.StateModified:
		e.State = Modified
	default:
		e.State = Intact
	}
	return e
}

// settle replaces Intact with the state l decides.
func (e *Entry) settle(l lookup) {
	switch {
	case l.err != nil:
		e.State, e.LatestErr = Unknown, l.err
	case update.Target(e.Installed, l.version, false) != e.Installed:
		e.State, e.Latest = Outdated, l.version
	default:
		e.State, e.Latest = Current, l.version
	}
}

// Warnings explains the entries a caller cannot act on from the state
// alone: an invalid record, a change in flight, a file that cannot be read,
// and a failed lookup, once per module.
func Warnings(entries []Entry) []fault.WarningPayload {
	var out []fault.WarningPayload
	var looked []string
	for _, e := range entries {
		switch {
		case e.State == Invalid:
			out = append(out, warning(e.Err, ""))
		case e.State == Pending:
			out = append(out, PendingWarning(e))
		case e.Err != nil:
			out = append(out, warning(e.Err, "cannot tell the state of "+e.Tool.Name+": "))
		case e.LatestErr != nil && !slices.Contains(looked, e.Tool.Module):
			looked = append(looked, e.Tool.Module)
			out = append(out, warning(e.LatestErr,
				fmt.Sprintf("cannot tell whether %s is current, because the latest version of %s is unknown: ", strings.Join(recordedOf(entries, e.Tool.Module), ", "), e.Tool.Module)))
		}
	}
	return out
}

// recordedOf names the entries of module whose lookup failed.
func recordedOf(entries []Entry, module string) []string {
	var out []string
	for _, e := range entries {
		if e.Tool.Module == module && e.LatestErr != nil {
			out = append(out, e.Tool.Name)
		}
	}
	return out
}

// PendingWarning explains e's change in flight and how to settle it. e
// needs its Tool, Path, Installed, and Pending.
func PendingWarning(e Entry) fault.WarningPayload {
	// p3bot with no finished install is the same condition the
	// start-of-command check reports. One payload lets that command warn once.
	if e.Tool.Module == record.SelfModule && e.Installed == "" {
		return fault.Payload(UnfinishedSelf(e.Path)).Warning()
	}
	return fault.WarningPayload{
		Code: codes.ChangePending,
		Message: fmt.Sprintf("%s has a change to %s at %s that has not finished; another p3bot run may still be making it. "+
			"Installing %s settles it: a finished version stays in place, and an unfinished first install is installed again",
			e.Tool.Name, e.Pending, e.Path, e.Tool.Name),
		Fix:     "p3bot install " + e.Tool.Name,
		Details: fault.Details{{"tool", e.Tool.Name}, {"path", e.Path}, {"version", e.Pending}},
	}
}

// UnfinishedSelf is the CONFLICT for p3bot's record when a first install has
// not finished. The start-of-command check refuses a mutating command with
// it, and a read-only command warns with the same payload the pending row uses.
func UnfinishedSelf(path string) error {
	return fault.CodeConflict.New(
		fmt.Sprintf("p3bot's first install at %s has not finished, so no copy of p3bot is recorded yet; only p3bot install p3bot may change anything until it does", path),
		"finish it: p3bot install p3bot").WithDetails([2]string{"recorded", path})
}

// warning is err as a warning, its message after prefix.
func warning(err error, prefix string) fault.WarningPayload {
	w := fault.Payload(err).Warning()
	w.Message = prefix + w.Message
	return w
}

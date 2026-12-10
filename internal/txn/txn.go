// Package txn changes installed binaries as transactions: every binary of a
// change ends at its new state or all at their previous one, even after a
// crash, because each step leaves enough on disk for the next run to finish
// or undo it.
//
// A change is built outside the state lock and committed under it: pending
// records first, then renames from a staging directory in each target
// directory, then the records are finished. A run that finds a pending change
// settles it before anything else (Settle), and staging that no live run or
// pending record owns is removed (Sweep).
package txn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/filelock"

	"github.com/p3bot/p3bot/internal/binfo"
	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
)

// DefaultTimeout bounds the work on one module: waiting for the state lock,
// building, and committing.
const DefaultTimeout = 10 * time.Minute

// Engine applies changes to one state tier and its installed binaries.
type Engine struct {
	Store  record.Store
	Runner gotool.Runner
	// GOOS and GOARCH are the platform binaries are built for.
	GOOS, GOARCH string
	// Now reads the clock. Nil means time.Now.
	Now func() time.Time
	// Log receives debug records at each decision. Nil discards.
	Log *slog.Logger
	// Progress receives one line before each build. Nil discards.
	Progress func(string)

	// step, when set, runs after each commit step and after undo restores
	// files, so tests can stop a commit there as a crash would or change
	// what the next step meets.
	step func(name string)
}

// Target is one binary of a change and what is on disk for it now.
type Target struct {
	Tool index.Tool
	// Path is where the binary goes.
	Path string
	// Package is the import path that builds it.
	Package string
	// Record is the binary's current record, nil when it has none.
	Record *record.Record
	// SHA256 is the hash of the file now at Path, empty when there is none.
	SHA256 string
}

// Change installs binaries of one module version.
type Change struct {
	Module     string
	Version    string
	GoRequires string
	// Manifest is the version's p3bot.cue text.
	Manifest string
	Targets  []Target
	// Retry is the command that retries this change, named in the fix when
	// a target changes under it. Empty names none.
	Retry string
}

func (ch Change) names() []string {
	names := make([]string, len(ch.Targets))
	for i, t := range ch.Targets {
		names[i] = t.Tool.Name
	}
	return names
}

// Apply builds ch, verifies each binary, and commits them together. On
// success every target holds its new binary and a finished record. On
// failure nothing changed, except when undoing a failed commit itself
// failed: then the pending records and their staging remain for Settle.
//
// ctx bounds the wait for the state lock and the build. Once the commit
// starts, cancelling ctx no longer stops it.
func (e Engine) Apply(ctx context.Context, ch Change) ([]record.Record, error) {
	if len(ch.Targets) == 0 {
		return nil, nil
	}
	stg, err := e.stage(ctx, ch)
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		if keep {
			stg.release(e.logger())
		} else {
			stg.remove(e.logger())
		}
	}()
	builds, err := e.build(ctx, ch, stg)
	if err != nil {
		return nil, err
	}
	recs, undoFailed, err := e.commit(ctx, ch, stg, builds)
	keep = undoFailed
	return recs, err
}

// stagings maps each target directory to the staging directory in it.
type stagings map[string]*staging

func (s stagings) remove(log *slog.Logger) {
	for _, st := range s {
		st.remove(log)
	}
}

// release gives up the staging directories without removing them, for a
// pending change the next run settles.
func (s stagings) release(log *slog.Logger) {
	for _, st := range s {
		release(st.lock, log)
	}
}

// stage creates a staging directory in each target directory, under the
// state lock so a concurrent sweep never sees one without its lock.
func (e Engine) stage(ctx context.Context, ch Change) (stagings, error) {
	lock, err := e.Store.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release(lock, e.logger())
	stg := stagings{}
	for _, t := range ch.Targets {
		dir := filepath.Dir(t.Path)
		if stg[dir] != nil {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			stg.remove(e.logger())
			return nil, dirErr(dir, err)
		}
		s, err := newStaging(dir)
		if err != nil {
			stg.remove(e.logger())
			return nil, err
		}
		stg[dir] = s
	}
	return stg, nil
}

// built is one verified binary in its staging directory.
type built struct {
	staged string
	build  record.Build
}

// build runs one go install into the staging directory of the first target,
// then places and verifies a copy of each binary in the staging directory of
// its own target directory.
func (e Engine) build(ctx context.Context, ch Change, stg stagings) ([]built, error) {
	primary := stg[filepath.Dir(ch.Targets[0].Path)]
	gobin := filepath.Join(primary.dir, "bin")
	if err := os.Mkdir(gobin, 0o755); err != nil {
		return nil, dirErr(primary.dir, err)
	}
	var pkgs []string
	for _, t := range ch.Targets {
		if !slices.Contains(pkgs, t.Package) {
			pkgs = append(pkgs, t.Package)
		}
	}
	e.progress(fmt.Sprintf("building %s@%s (%s)", ch.Module, ch.Version, strings.Join(ch.names(), ", ")))
	err := e.Runner.Install(ctx, gotool.Build{
		Module: ch.Module, Version: ch.Version, Packages: pkgs, GOBIN: gobin, GOOS: e.GOOS, GOARCH: e.GOARCH,
	})
	if err != nil {
		return nil, err
	}
	now := e.now()
	out := make([]built, len(ch.Targets))
	for i, t := range ch.Targets {
		src := filepath.Join(gobin, execName(t.Package))
		info, err := verify(src, ch, t)
		if err != nil {
			return nil, err
		}
		sum, _, err := record.HashFile(src)
		if err != nil {
			return nil, err
		}
		staged := filepath.Join(stg[filepath.Dir(t.Path)].dir, t.Tool.Name)
		if err := copyFile(src, staged); err != nil {
			return nil, dirErr(filepath.Dir(staged), err)
		}
		if got, _, err := record.HashFile(staged); err != nil {
			return nil, err
		} else if got != sum {
			return nil, fault.CodeUnknown.New(fmt.Sprintf("the copy of %s at %s does not match the built binary", t.Tool.Name, staged),
				"check the disk holding "+filepath.Dir(t.Path)+", then retry")
		}
		out[i] = built{staged: staged, build: record.Build{
			Package: t.Package, Version: ch.Version, SHA256: sum, GoVersion: info.GoVersion,
			GoRequires: ch.GoRequires, InstalledAt: now, Manifest: ch.Manifest,
		}}
		e.logger().Debug("binary staged", "tool", t.Tool.Name, "staged", staged, "sha256", sum, "go_version", info.GoVersion)
	}
	return out, nil
}

// verify checks that the binary at file is t's package from ch's module
// version. A GOFLAGS or GOENV setting can change what go install builds,
// and the build info is the only evidence of what it built.
func verify(file string, ch Change, t Target) (binfo.Info, error) {
	info, err := binfo.Read(file)
	if err != nil {
		return binfo.Info{}, codes.BuildMismatch.New(
			fmt.Sprintf("go install of %s@%s produced no readable %s: %v", ch.Module, ch.Version, t.Tool.Name, err),
			"check GOFLAGS and other go settings that change what go install writes, then retry").WithCause(err)
	}
	if info.Module != ch.Module || info.Version != ch.Version || info.Package != t.Package {
		return binfo.Info{}, codes.BuildMismatch.New(
			fmt.Sprintf("go install built %s for %s, which is %s; expected %s from %s@%s", t.Tool.Name, ch.Module, info, t.Package, ch.Module, ch.Version),
			"check GOFLAGS and other go settings that change what go install builds, then retry").
			WithDetails([2]string{"tool", t.Tool.Name}, [2]string{"built", info.String()})
	}
	return info, nil
}

// commit replaces every target under the state lock. undoFailed reports that
// a failed commit could not be undone, so its staging must stay for Settle.
func (e Engine) commit(ctx context.Context, ch Change, stg stagings, builds []built) (recs []record.Record, undoFailed bool, err error) {
	lock, err := e.Store.Lock(ctx)
	if err != nil {
		return nil, false, err
	}
	defer release(lock, e.logger())
	if err := e.recheck(ch); err != nil {
		return nil, false, err
	}

	names := ch.names()
	var written, renamed []int
	// pending holds each target's record as the first step writes it, so
	// undo can put the whole change back in flight.
	pending := make([]record.Record, len(ch.Targets))
	undo := func(cause error) ([]record.Record, bool, error) {
		if uerr := e.undo(ch, stg, written, renamed, pending); uerr != nil {
			e.logger().Debug("undo failed", "module", ch.Module, "error", uerr)
			return nil, true, fmt.Errorf("%w; undoing it also failed, and the next p3bot run will settle it: %w", cause, uerr)
		}
		return nil, false, cause
	}

	for i, t := range ch.Targets {
		r := record.Record{Tool: t.Tool.Name, Module: ch.Module, Path: t.Path, Pending: &record.Pending{
			Build: builds[i].build, Staging: builds[i].staged, PreviousSHA256: t.SHA256, Binaries: names,
		}}
		if t.Record != nil {
			r.Installed = t.Record.Installed
		}
		pending[i] = r
		if err := e.Store.Write(r); err != nil {
			return undo(err)
		}
		written = append(written, i)
		e.after("pending:" + t.Tool.Name)
	}
	for i, t := range ch.Targets {
		if t.SHA256 != "" {
			kept := keptPath(stg, t)
			if err := os.Link(t.Path, kept); err != nil {
				return undo(dirErr(filepath.Dir(t.Path), err))
			}
		}
		if err := os.Rename(builds[i].staged, t.Path); err != nil {
			return undo(dirErr(filepath.Dir(t.Path), err))
		}
		renamed = append(renamed, i)
		e.after("renamed:" + t.Tool.Name)
	}
	for i, t := range ch.Targets {
		b := builds[i].build
		r := record.Record{Tool: t.Tool.Name, Module: ch.Module, Path: t.Path, Installed: &b}
		if err := e.Store.Write(r); err != nil {
			return undo(err)
		}
		recs = append(recs, r)
		e.after("finished:" + t.Tool.Name)
	}
	e.logger().Debug("change committed", "module", ch.Module, "version", ch.Version, "binaries", names)
	return recs, false, nil
}

// recheck confirms, under the state lock, that every target is as it was
// when the change was planned.
func (e Engine) recheck(ch Change) error {
	for _, t := range ch.Targets {
		r, err := e.Store.Read(t.Tool)
		if err != nil {
			return err
		}
		sum, _, err := record.HashFile(t.Path)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(r, t.Record) || sum != t.SHA256 {
			fix := "retry the command"
			if ch.Retry != "" {
				fix = "retry: " + ch.Retry
			}
			return fault.CodeConflict.New(
				fmt.Sprintf("%s changed while %s@%s was being built, so nothing was changed", t.Path, ch.Module, ch.Version), fix)
		}
	}
	return nil
}

// undo restores the files a failed commit changed, newest first, and then
// the records. When a file cannot be put back, the other files are still
// restored, and every written record is rewritten to the pending form the
// commit's first step wrote, even one the last step had already finished.
// The whole change is then in flight again: Settle decides it from the files
// on disk, and the pending records keep the sweep from deleting the staging
// directory and the kept previous binaries in it.
func (e Engine) undo(ch Change, stg stagings, written, renamed []int, pending []record.Record) error {
	var ferrs []error
	for _, i := range slices.Backward(renamed) {
		t := ch.Targets[i]
		if t.SHA256 != "" {
			if err := os.Rename(keptPath(stg, t), t.Path); err != nil {
				ferrs = append(ferrs, err)
			}
			continue
		}
		if err := os.Remove(t.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			ferrs = append(ferrs, err)
		}
	}
	e.after("undo:files")
	if len(ferrs) > 0 {
		for _, i := range written {
			ferrs = append(ferrs, e.Store.Write(pending[i]))
		}
		return errors.Join(ferrs...)
	}
	var errs []error
	for _, i := range slices.Backward(written) {
		t := ch.Targets[i]
		if t.Record != nil {
			errs = append(errs, e.Store.Write(*t.Record))
		} else {
			errs = append(errs, e.Store.Remove(t.Tool.Name))
		}
	}
	return errors.Join(errs...)
}

func keptPath(stg stagings, t Target) string {
	return filepath.Join(stg[filepath.Dir(t.Path)].dir, t.Tool.Name+".previous")
}

// Settle finishes or drops the change in flight for module, under the state
// lock, and does nothing when there is none:
//
//   - a file matching neither its previous nor its new hash is CONFLICT, and
//     nothing changes
//   - when every binary is at its new hash or has its staged file, the
//     renames are finished
//   - when no binary is at its new hash, the pending change is dropped
//   - otherwise the module is rebuilt at the pending version and committed
//
// A binary named in a change whose record has no pending part is either
// untouched or already finished, and needs nothing.
func (e Engine) Settle(ctx context.Context, module string) error {
	lock, err := e.Store.Lock(ctx)
	if err != nil {
		return err
	}
	ch, err := e.settleLocked(module)
	release(lock, e.logger())
	if err != nil || ch == nil {
		return err
	}
	e.logger().Debug("rebuilding a change in flight", "module", module, "version", ch.Version, "binaries", ch.names())
	_, err = e.Apply(ctx, *ch)
	return err
}

type inFlight struct {
	rec       record.Record
	tool      index.Tool
	sum       string
	stagedSum string
}

func (f inFlight) atNew() bool { return f.sum == f.rec.Pending.SHA256 }

// Unrecognised reports whether the file at a pending record's path, with
// hash sum, is neither the binary p replaces nor the one it installs. Settle
// refuses to act while it is there; with no file there it carries on.
func Unrecognised(p record.Pending, sum string, exists bool) bool {
	return exists && sum != p.PreviousSHA256 && sum != p.SHA256
}

// settleLocked settles what it can under the held lock, and returns the
// change to rebuild when files are at mixed states with staging lost.
func (e Engine) settleLocked(module string) (*Change, error) {
	var pending []inFlight
	for _, tool := range index.Tools() {
		if tool.Module != module {
			continue
		}
		r, err := e.Store.Read(tool)
		if err != nil {
			return nil, err
		}
		if r == nil || r.Pending == nil {
			continue
		}
		f := inFlight{rec: *r, tool: tool}
		var exists bool
		if f.sum, exists, err = record.HashFile(r.Path); err != nil {
			return nil, err
		}
		if Unrecognised(*r.Pending, f.sum, exists) {
			return nil, fault.CodeConflict.New(
				fmt.Sprintf("%s matches neither the previous nor the new binary of the unfinished change to %s, so p3bot cannot tell what it is", r.Path, module),
				"p3bot doctor").WithDetails([2]string{"tool", tool.Name}, [2]string{"path", r.Path})
		}
		if f.stagedSum, _, err = record.HashFile(r.Pending.Staging); err != nil {
			return nil, err
		}
		pending = append(pending, f)
	}
	if len(pending) == 0 {
		return nil, nil
	}
	// A named binary with no pending part was either never reached by the
	// pending writes, so no rename has happened, or already finished, so
	// every rename has. Only the second may be finished.
	started := slices.ContainsFunc(pending, inFlight.atNew)
	recorded := true
	for _, name := range pending[0].rec.Pending.Binaries {
		if !slices.ContainsFunc(pending, func(f inFlight) bool { return f.tool.Name == name }) {
			recorded = false
		}
	}
	log := e.logger()
	switch {
	case (recorded || started) && !slices.ContainsFunc(pending, func(f inFlight) bool { return !f.atNew() && f.stagedSum != f.rec.Pending.SHA256 }):
		log.Debug("finishing a change in flight", "module", module)
		for _, f := range pending {
			if !f.atNew() {
				if err := os.Rename(f.rec.Pending.Staging, f.rec.Path); err != nil {
					return nil, dirErr(filepath.Dir(f.rec.Path), err)
				}
			}
		}
		for _, f := range pending {
			b := f.rec.Pending.Build
			if err := e.Store.Write(record.Record{Tool: f.rec.Tool, Module: f.rec.Module, Path: f.rec.Path, Installed: &b}); err != nil {
				return nil, err
			}
		}
		return nil, nil
	case !started:
		log.Debug("dropping a change in flight", "module", module)
		for _, f := range pending {
			var err error
			if f.rec.Installed != nil {
				r := f.rec
				r.Pending = nil
				err = e.Store.Write(r)
			} else {
				err = e.Store.Remove(f.rec.Tool)
			}
			if err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	p := pending[0].rec.Pending
	ch := Change{Module: module, Version: p.Version, GoRequires: p.GoRequires, Manifest: p.Manifest}
	for _, f := range pending {
		r := f.rec
		ch.Targets = append(ch.Targets, Target{Tool: f.tool, Path: r.Path, Package: r.Pending.Package, Record: &r, SHA256: f.sum})
	}
	return &ch, nil
}

// Claim records the file already at the single target's path as the
// change's binary, without building. It is how p3bot adopts the copy of
// itself that the bootstrap go install placed in the bin dir; the caller has
// established that the file is the running p3bot.
func (e Engine) Claim(ctx context.Context, ch Change) (record.Record, error) {
	if len(ch.Targets) != 1 {
		return record.Record{}, fmt.Errorf("claim takes one binary, got %d", len(ch.Targets))
	}
	t := ch.Targets[0]
	lock, err := e.Store.Lock(ctx)
	if err != nil {
		return record.Record{}, err
	}
	defer release(lock, e.logger())
	if err := e.recheck(ch); err != nil {
		return record.Record{}, err
	}
	info, err := verify(t.Path, ch, t)
	if err != nil {
		return record.Record{}, err
	}
	r := record.Record{Tool: t.Tool.Name, Module: ch.Module, Path: t.Path, Installed: &record.Build{
		Package: t.Package, Version: ch.Version, SHA256: t.SHA256, GoVersion: info.GoVersion,
		GoRequires: ch.GoRequires, InstalledAt: e.now(), Manifest: ch.Manifest,
	}}
	if err := e.Store.Write(r); err != nil {
		return record.Record{}, err
	}
	e.logger().Debug("binary claimed", "tool", t.Tool.Name, "path", t.Path, "version", ch.Version)
	return r, nil
}

// Sweep removes staging directories that no live run holds and no pending
// record names, from the bin dir and the directory of every recorded path.
// A staging directory it cannot remove is left for a later run. It is
// optional tidying, so it never waits: when another run holds the state lock
// it does nothing.
func (e Engine) Sweep() error {
	lock, ok, err := e.Store.TryLock()
	if err != nil {
		return err
	}
	if !ok {
		e.logger().Debug("staging sweep skipped: the state lock is held")
		return nil
	}
	defer release(lock, e.logger())
	for _, dir := range stagingCandidates(e.Store) {
		sweepOne(dir, e.logger())
	}
	return nil
}

// LeftoverStaging returns the staging directories Sweep would remove now:
// those no live run holds and no pending record names. It changes nothing.
// It holds the state lock while it looks, waiting until ctx is done, so no
// run is midway through creating one; a state tier with no lock file has
// had no run to wait for. A wait that ctx ends is TIMEOUT for a deadline.
func LeftoverStaging(ctx context.Context, store record.Store) ([]string, error) {
	if _, err := os.Stat(store.LockFile()); err == nil {
		l, err := filelock.Acquire(ctx, store.LockFile())
		switch {
		case err != nil && errors.Is(context.Cause(ctx), context.DeadlineExceeded):
			return nil, codes.Timeout.New("another p3bot run held the state lock "+store.LockFile()+", so its staging could not be told from a leftover",
				"retry once the other p3bot run has finished").WithCause(err)
		case err != nil && ctx.Err() != nil:
			return nil, fmt.Errorf("waiting for the state lock %s: %w", store.LockFile(), err)
		case err != nil:
			return nil, fault.CodeUnknown.New("taking the state lock "+store.LockFile()+": "+err.Error(),
				"check that "+store.LockFile()+" is readable and writable by your user").WithCause(err)
		}
		defer func() { _ = l.Release() }()
	}
	var out []string
	for _, dir := range stagingCandidates(store) {
		held, err := stagingHeld(dir)
		if err != nil {
			return nil, err
		}
		if !held {
			out = append(out, dir)
		}
	}
	return out, nil
}

// stagingCandidates returns the staging directories in the bin dir and in
// the directory of every recorded path, except those a pending record names.
func stagingCandidates(store record.Store) []string {
	dirs := []string{store.BinDir}
	var named []string
	for _, tool := range index.Tools() {
		r, err := store.Read(tool)
		if err != nil || r == nil {
			continue
		}
		if d := filepath.Dir(r.Path); !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
		if r.Pending != nil {
			named = append(named, filepath.Dir(r.Pending.Staging))
		}
	}
	var out []string
	for _, d := range dirs {
		matches, err := filepath.Glob(filepath.Join(d, stagingPrefix+"*"))
		if err != nil {
			continue
		}
		for _, m := range matches {
			if !slices.Contains(named, m) {
				out = append(out, m)
			}
		}
	}
	return out
}

// stagingHeld reports whether a live run holds the staging directory dir.
// One without a lock file was never locked by a live run.
func stagingHeld(dir string) (bool, error) {
	file := filepath.Join(dir, stagingLock)
	if _, err := os.Lstat(file); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	l, ok, err := filelock.TryAcquire(file)
	if err != nil {
		return false, fault.CodeUnknown.New("checking whether a p3bot run holds "+dir+": "+err.Error(),
			"check that "+file+" is readable and writable by your user").WithCause(err)
	}
	if ok {
		_ = l.Release()
	}
	return !ok, nil
}

func sweepOne(dir string, log *slog.Logger) {
	l, ok, err := filelock.TryAcquire(filepath.Join(dir, stagingLock))
	if err != nil || !ok {
		log.Debug("staging left in place", "dir", dir, "held", !ok, "error", err)
		return
	}
	defer release(l, log)
	if err := os.RemoveAll(dir); err != nil {
		log.Debug("staging not removed", "dir", dir, "error", err)
		return
	}
	log.Debug("staging removed", "dir", dir)
}

// Writable checks that binaries can be placed in dir, or in the directory
// that would be created there, without changing anything.
func Writable(dir string) error {
	for d := dir; ; d = filepath.Dir(d) {
		fi, err := os.Stat(d)
		if (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)) && filepath.Dir(d) != d {
			continue
		}
		if err != nil {
			return dirErr(dir, err)
		}
		if !fi.IsDir() {
			return fault.CodeConflict.New(d+" is not a directory, so binaries cannot be placed in "+dir,
				"move "+d+" aside, or choose another bin dir with P3BOT_BIN_DIR")
		}
		if err := syscall.Access(d, 0x2|0x1); err != nil {
			return dirErr(dir, &fs.PathError{Op: "access", Path: d, Err: err})
		}
		return nil
	}
}

func dirErr(dir string, err error) error {
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
		return fault.CodePermissionDenied.New(fmt.Sprintf("cannot write to %s: %v", dir, err),
			"make "+dir+" writable by your user, or choose a bin dir you own with P3BOT_BIN_DIR").WithCause(err)
	}
	return fault.CodeUnknown.New(fmt.Sprintf("writing to %s: %v", dir, err),
		"check "+dir+" and free disk space, then retry").WithCause(err)
}

// execName is the file name go install gives the binary of import path pkg:
// its last element, or the one before a major version suffix such as /v2.
func execName(pkg string) string {
	dir, elem := path.Split(pkg)
	if dir != "" && isVersionElement(elem) {
		_, elem = path.Split(strings.TrimSuffix(dir, "/"))
	}
	return elem
}

func isVersionElement(s string) bool {
	if len(s) < 2 || s[0] != 'v' || s[1] == '0' || s[1] == '1' && len(s) == 2 {
		return false
	}
	for _, c := range s[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func copyFile(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
	}()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

func release(l *filelock.Lock, log *slog.Logger) {
	if err := l.Release(); err != nil {
		log.Debug("lock release failed", "error", err)
	}
}

func (e Engine) after(step string) {
	if e.step != nil {
		e.step(step)
	}
}

func (e Engine) now() time.Time {
	if e.Now == nil {
		return time.Now()
	}
	return e.Now()
}

func (e Engine) logger() *slog.Logger {
	if e.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return e.Log
}

func (e Engine) progress(msg string) {
	if e.Progress != nil {
		e.Progress(msg)
	}
}

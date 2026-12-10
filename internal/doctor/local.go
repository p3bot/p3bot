package doctor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/binfo"
	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/inventory"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/shellquote"
	"github.com/p3bot/p3bot/internal/txn"
)

// local runs the checks that read only files, records, and PATH.
func (s *run) local(ctx context.Context) {
	s.records()
	s.pending()
	s.drift()
	s.outsideBinDir()
	s.binDir()
	s.copiesOnPath()
	s.staging(ctx)
	s.dependencies()
}

func (s *run) records() {
	s.ran(CheckRecords)
	for _, ts := range s.tools {
		if ts.invalid() {
			s.problem(fromErr(CheckRecords, []string{ts.tool.Name}, ts.err))
		}
	}
	s.versions()
}

// versions reports each module whose finished records name different
// versions, which blocks install and update. A module with a change in
// flight is left to the pending check: its records settle together.
func (s *run) versions() {
	var done []string
	for _, ts := range s.tools {
		module := ts.tool.Module
		if slices.Contains(done, module) {
			continue
		}
		done = append(done, module)
		var recs []*record.Record
		pending := false
		for _, o := range s.tools {
			if r := o.recorded(); o.tool.Module == module && r != nil {
				recs = append(recs, r)
				pending = pending || r.Pending != nil
			}
		}
		if pending || len(recs) == 0 {
			continue
		}
		newest := slices.MaxFunc(recs, func(a, b *record.Record) int {
			return semver.Compare(a.Installed.Version, b.Installed.Version)
		}).Installed.Version
		var names, listed, steps []string
		var evidence [][2]string
		for _, r := range recs {
			names = append(names, r.Tool)
			listed = append(listed, r.Tool+" "+r.Installed.Version)
			evidence = append(evidence, [2]string{"tool", r.Tool}, [2]string{"version", r.Installed.Version})
			// Install builds the version a sibling records, so reinstalling
			// the older binaries moves them up and downgrades none.
			if r.Installed.Version != newest {
				steps = append(steps, "p3bot uninstall "+r.Tool+", then p3bot install "+r.Tool)
			}
		}
		if len(steps) == 0 {
			continue
		}
		s.problem(Finding{
			Check: CheckRecords, Tools: names, Code: fault.CodeConflict.String(),
			Problem: fmt.Sprintf("the records of %s's binaries name different versions (%s), so p3bot cannot install or update them",
				module, strings.Join(listed, ", ")),
			Evidence: evidence,
			Fix:      fmt.Sprintf("bring them to %s: %s", newest, strings.Join(steps, ", then ")),
		})
	}
}

func (s *run) pending() {
	s.ran(CheckPending)
	for _, ts := range s.tools {
		// The record decides, not the state: a file that cannot be read
		// leaves no state, and the change is still unfinished.
		if ts.invalid() || ts.st.Record == nil || ts.st.Record.Pending == nil {
			continue
		}
		// A file that was read has a hash, and a missing one has none.
		if txn.Unrecognised(*ts.st.Record.Pending, ts.st.SHA256, ts.st.SHA256 != "") {
			s.problem(s.unrecognised(ts))
			continue
		}
		e := inventory.Entry{Tool: ts.tool, Path: ts.st.Path, Pending: ts.st.Record.Pending.Version}
		if b := ts.st.Record.Installed; b != nil {
			e.Installed = b.Version
		}
		s.problem(fromWarning(CheckPending, []string{ts.tool.Name}, inventory.PendingWarning(e)))
	}
}

// unrecognised is the finding for a change in flight that cannot settle,
// because the file at its path is neither side of the change. Installing
// settles it only once that file is out of the way.
func (s *run) unrecognised(ts toolState) Finding {
	r := ts.st.Record
	previous := r.Pending.PreviousSHA256
	if previous == "" {
		previous = "none"
	}
	fix := fmt.Sprintf("move %s aside if nothing else needs it, then p3bot install %s", shellquote.Word(r.Path), r.Tool)
	if ts.tool.Module == record.SelfModule {
		// The record stays, so the change in flight is still settled. A copy
		// built elsewhere may install p3bot once the recorded file is gone.
		dir := filepath.Join(s.d.Store.Dir, "repair")
		fix = fmt.Sprintf("move %s aside, then GOBIN=%s %s, then %s install %s",
			shellquote.Word(r.Path), shellquote.Word(dir), record.SelfInstall, shellquote.Word(filepath.Join(dir, r.Tool)), r.Tool)
	}
	return Finding{
		Check: CheckPending, Tools: []string{r.Tool}, Code: codes.ChangePending,
		Problem: fmt.Sprintf("%s has an unfinished change to %s, and the file at %s is neither the previous nor the new binary, so p3bot cannot finish it",
			r.Tool, r.Pending.Version, r.Path),
		Evidence: [][2]string{{"tool", r.Tool}, {"path", r.Path}, {"previous_sha256", previous},
			{"new_sha256", r.Pending.SHA256}, {"sha256", ts.st.SHA256}, {"file", binfo.Describe(r.Path)}},
		Fix: fix,
	}
}

// drift compares each finished record with the file at its path.
func (s *run) drift() {
	s.ran(CheckDrift)
	for _, ts := range s.tools {
		r := ts.settled()
		if r == nil {
			continue
		}
		name := []string{ts.tool.Name}
		switch {
		case ts.err != nil:
			s.unchecked(CheckDrift, name, ts.err)
		case ts.st.State == record.StateMissing:
			s.problem(Finding{
				Check: CheckDrift, Tools: name, Code: codes.FileMissing,
				Problem:  fmt.Sprintf("%s is missing: p3bot installed %s %s there, and the file is gone", r.Path, r.Tool, r.Installed.Version),
				Evidence: [][2]string{{"tool", r.Tool}, {"path", r.Path}, {"version", r.Installed.Version}},
				Fix:      s.reinstallFix(ts, "restore it at the recorded version: p3bot install "+r.Tool),
			})
		case ts.st.State == record.StateModified:
			s.problem(Finding{
				Check: CheckDrift, Tools: name, Code: codes.FileModified,
				Problem: fmt.Sprintf("%s is not the binary p3bot installed there: its hash differs from the record", r.Path),
				Evidence: [][2]string{{"tool", r.Tool}, {"path", r.Path}, {"recorded_sha256", r.Installed.SHA256},
					{"sha256", ts.st.SHA256}, {"file", binfo.Describe(r.Path)}},
				Fix: s.reinstallFix(ts, fmt.Sprintf("move %s aside if nothing else needs it, then restore %s %s: p3bot install %s",
					shellquote.Word(r.Path), r.Tool, r.Installed.Version, r.Tool)),
			})
		}
	}
}

func (s *run) outsideBinDir() {
	s.ran(CheckOutsideBinDir)
	bin := s.d.Store.BinDir
	for _, ts := range s.tools {
		if ts.invalid() || ts.st.Record == nil {
			continue
		}
		r := ts.st.Record
		if sameDir(filepath.Dir(r.Path), bin) {
			continue
		}
		s.problem(Finding{
			Check: CheckOutsideBinDir, Tools: []string{r.Tool}, Code: codes.OutsideBinDir,
			Problem:  fmt.Sprintf("%s is recorded at %s, outside the current bin dir %s", r.Tool, r.Path, bin),
			Evidence: [][2]string{{"tool", r.Tool}, {"path", r.Path}, {"bin_dir", bin}},
			Fix:      s.reinstallFix(ts, fmt.Sprintf("move it into the bin dir: p3bot uninstall %s, then p3bot install %s", r.Tool, r.Tool)),
		})
	}
}

func sameDir(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b) || pathcheck.SameFile(a, b)
}

func (s *run) binDir() {
	s.ran(CheckBinDir)
	bin := s.d.Store.BinDir
	if pathcheck.OnPath(bin, s.d.PATH) {
		return
	}
	s.problem(Finding{
		Check: CheckBinDir, Code: codes.NotOnPath.String(),
		Problem:  fmt.Sprintf("the bin dir %s is not on this environment's PATH, so the tools p3bot installs there do not run by name", bin),
		Evidence: [][2]string{{"bin_dir", bin}, {"path", s.d.PATH}},
		Fix:      "put " + bin + " on PATH in your shell startup file: " + shellquote.ExportPath(bin),
	})
}

// copiesOnPath looks for every managed binary name in every PATH directory,
// without running anything. Each Homebrew copy is a foreign finding. Any
// other copy matters only when PATH runs it in place of the recorded file.
func (s *run) copiesOnPath() {
	s.ran(CheckHomebrew)
	s.ran(CheckShadowing)
	for _, t := range index.Tools() {
		var seen []string
		for _, dir := range filepath.SplitList(s.d.PATH) {
			p := filepath.Join(dir, t.Name)
			if !filepath.IsAbs(dir) || !pathcheck.Runnable(p) {
				continue
			}
			resolved, err := filepath.EvalSymlinks(p)
			if err != nil {
				resolved = p
			}
			if slices.Contains(seen, resolved) {
				continue
			}
			seen = append(seen, resolved)
			if formula, ok := cellarFormula(resolved); ok {
				s.homebrew(t, p, resolved, formula)
			}
		}
	}
	bin := s.d.Store.BinDir
	for _, ts := range s.tools {
		r := ts.settled()
		if r == nil || ts.err != nil || ts.st.State != record.StateOwned {
			continue
		}
		f := pathcheck.Check(r.Tool, r.Path, s.d.PATH)
		switch {
		case f == nil:
		case f.Found != "" && homebrewCopy(f.Found):
		case f.Found == "" && !f.DirOnPath && sameDir(filepath.Dir(r.Path), bin):
			// The bin dir check reports this, with the same fix.
		default:
			s.problem(fromErr(CheckShadowing, []string{r.Tool}, f.Err()))
		}
	}
}

func (s *run) homebrew(t index.Tool, path, resolved, formula string) {
	found, _ := pathcheck.Find(t.Name, s.d.PATH)
	runs := "no"
	if pathcheck.SameFile(found, path) {
		runs = "yes"
	}
	s.problem(Finding{
		Check: CheckHomebrew, Tools: []string{t.Name}, Code: codes.HomebrewCopy,
		Problem:  fmt.Sprintf("%s is a copy of %s that Homebrew installed from the formula %s; p3bot does not manage it", path, t.Name, formula),
		Evidence: [][2]string{{"tool", t.Name}, {"path", path}, {"resolved", resolved}, {"formula", formula}, {"runs_on_path", runs}},
		Fix:      "brew uninstall " + shellquote.Word(formula),
	})
}

// cellarFormula returns the formula of a path with a Cellar directory
// component, as in <prefix>/Cellar/<formula>/<version>/bin/<tool>. A
// Homebrew prefix alone is no evidence.
func cellarFormula(resolved string) (string, bool) {
	parts := strings.Split(filepath.Clean(resolved), string(filepath.Separator))
	for i, p := range parts[:max(len(parts)-2, 0)] {
		if p == "Cellar" && parts[i+1] != "" {
			return parts[i+1], true
		}
	}
	return "", false
}

func homebrewCopy(path string) bool {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		resolved = path
	}
	_, ok := cellarFormula(resolved)
	return ok
}

func (s *run) staging(ctx context.Context) {
	s.ran(CheckStaging)
	lctx, cancel := context.WithTimeout(ctx, LockTimeout)
	defer cancel()
	dirs, err := txn.LeftoverStaging(lctx, s.d.Store)
	if err != nil {
		s.unchecked(CheckStaging, nil, err)
		return
	}
	for _, dir := range dirs {
		s.problem(Finding{
			Check: CheckStaging, Code: codes.StagingLeft,
			Problem:  fmt.Sprintf("%s is staging an interrupted p3bot run left behind", dir),
			Evidence: [][2]string{{"path", dir}},
			Fix:      "the next p3bot install, update, or uninstall removes it",
		})
	}
}

// dependencies checks each module's recorded manifest once, naming the
// module's recorded binaries as the ones that need what is missing.
func (s *run) dependencies() {
	s.ran(CheckDependencies)
	var done []string
	for _, ts := range s.tools {
		if ts.settled() == nil || slices.Contains(done, ts.tool.Module) {
			continue
		}
		done = append(done, ts.tool.Module)
		var names []string
		for _, o := range s.tools {
			if o.tool.Module == ts.tool.Module && o.settled() != nil {
				names = append(names, o.tool.Name)
			}
		}
		if ts.manifest == nil {
			s.unchecked(CheckDependencies, names, s.manifestErr(ts))
			continue
		}
		statuses := deps.Check(*ts.manifest, s.d.Deps)
		for _, st := range statuses {
			if !st.Found && !st.Unknown {
				s.problem(fromWarning(CheckDependencies, names, st.Warning(names, s.d.Deps.GOOS)))
			}
		}
		if err := deps.HomeUnknown(statuses, s.d.Deps); err != nil {
			s.unchecked(CheckDependencies, names, err)
		}
	}
}

// manifestErr is the coded error for ts's unreadable recorded manifest.
func (s *run) manifestErr(ts toolState) error {
	return codes.ManifestInvalid.New(ts.manifestErr.Error(), s.reinstallFix(ts,
		"reinstall it so its record holds a manifest this p3bot reads: p3bot update p3bot, then p3bot uninstall "+ts.tool.Name+" and p3bot install "+ts.tool.Name))
}

// reinstallFix is fix, except for p3bot itself. p3bot cannot run the steps
// that reinstall it: uninstalling it, or moving its file aside, leaves no
// p3bot for the next step, and install does not replace a record. So go
// builds a fresh copy into the bin dir once the record is gone, and that copy
// records itself.
func (s *run) reinstallFix(ts toolState, fix string) string {
	if ts.tool.Module != record.SelfModule {
		return fix
	}
	r, bin := ts.st.Record, s.d.Store.BinDir
	var steps []string
	if sameDir(filepath.Dir(r.Path), bin) {
		if _, err := os.Lstat(r.Path); err == nil {
			steps = append(steps, "move "+shellquote.Word(r.Path)+" aside")
		}
	}
	steps = append(steps,
		"rm "+shellquote.Word(s.d.Store.File(r.Tool)),
		"GOBIN="+shellquote.Word(bin)+" "+record.SelfInstall,
		shellquote.Word(filepath.Join(bin, r.Tool))+" install "+r.Tool)
	return "reinstall p3bot from outside it: " + strings.Join(steps, ", then ")
}

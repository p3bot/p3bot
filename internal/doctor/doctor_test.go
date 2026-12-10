package doctor_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/filelock"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/doctor"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/txn"
)

const (
	tkCUE = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: {\n\ttk: {package: \"./cmd/tk\", skill: true}\n" +
		"\ttkv: {package: \"./cmd/tkv\", service: {probe: [\"tkv\", \"status\"], stop: [\"tkv\", \"stop\"]}}\n}\n"
	kagiCUE = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: kagi: {package: \".\"}\n"
	snagCUE = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: snag: {package: \".\"}\n" +
		"dependencies: browser: {description: \"A Chromium-family browser\", any_of: [\"no-such-browser\"], paths: linux: [\"~/browser\"], " +
		"obtain: {linux: \"install chromium\", darwin: \"install chrome\"}}\n"
	skillText = "---\nname: tk\n---\nUse tk.\n"
	// healthyTK answers skill list with nothing installed.
	healthyTK = `[ "$1 $2" = "skill list" ] && exit 0; [ "$1" = skill ] && printf -- '` + skillText + `'`
	// idleTKV's background process is not running.
	idleTKV = `[ "$1" = status ] && echo '{"running":false}'`
)

// fixture is a machine under t.TempDir: a bin dir on PATH, a state tier, a
// home, and a fake go and proxy.
type fixture struct {
	t     *testing.T
	root  string
	bin   string
	home  string
	store record.Store
	// pathDirs is PATH, in order.
	pathDirs             []string
	goVersion, toolchain string
	goErr, proxyErr      error
	goCalls, proxyCalls  int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{
		t: t, root: root, bin: filepath.Join(root, "bin"), home: filepath.Join(root, "home"),
		goVersion: "go1.27.3", toolchain: "local",
	}
	f.store = record.Store{Dir: filepath.Join(root, "state"), BinDir: f.bin}
	f.pathDirs = []string{f.bin}
	if err := os.MkdirAll(f.bin, 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) path() string { return strings.Join(f.pathDirs, string(os.PathListSeparator)) }

func (f *fixture) doctor() doctor.Doctor {
	return doctor.Doctor{
		Store: f.store,
		PATH:  f.path(),
		Deps:  deps.Env{PATH: f.path(), Home: f.home, GOOS: "linux", Owned: f.store.Owns},
		Probe: probe.Runner{},
		GoEnv: func(context.Context, ...string) (map[string]string, error) {
			f.goCalls++
			if f.goErr != nil {
				return nil, f.goErr
			}
			return map[string]string{"GOVERSION": f.goVersion, "GOTOOLCHAIN": f.toolchain}, nil
		},
		Proxy: func(context.Context, string) (string, error) {
			f.proxyCalls++
			return "v1.0.0", f.proxyErr
		},
	}
}

// script is a tool that appends its arguments to "ran" in its directory,
// then runs body.
func script(body string) []byte {
	return []byte("#!/bin/sh\necho \"$*\" >> \"${0%/*}/ran\"\n" + body + "\n")
}

func write(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o755); err != nil {
		t.Fatal(err)
	}
}

// record places body as name in dir and records it at version from cue.
func (f *fixture) recordIn(dir, name, version, cue, body string) record.Record {
	f.t.Helper()
	tool, _ := index.Lookup(name)
	path := filepath.Join(dir, name)
	write(f.t, path, script(body))
	sum, _, err := record.HashFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	r := record.Record{Tool: name, Module: tool.Module, Path: path, Installed: &record.Build{
		Package: tool.Module + "/cmd/" + name, Version: version, SHA256: sum, GoVersion: "go1.27.3", GoRequires: "1.27.0",
		InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: cue,
	}}
	if err := f.store.Write(r); err != nil {
		f.t.Fatal(err)
	}
	return r
}

func (f *fixture) record(name, version, cue, body string) record.Record {
	f.t.Helper()
	return f.recordIn(f.bin, name, version, cue, body)
}

// healthy records tk, whose skill is not installed, and tkv, whose
// background process is not running.
func (f *fixture) healthy() {
	f.t.Helper()
	f.record("tk", "v0.4.0", tkCUE, healthyTK)
	f.record("tkv", "v0.4.0", tkCUE, idleTKV)
}

func (f *fixture) ran(dir string) []string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "ran"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.Fields(string(b))
}

func TestHealthy(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.healthy()
	rep := f.doctor().Run(context.Background())
	if err := rep.Err(); err != nil || len(rep.Problems) != 0 || len(rep.Unchecked) != 0 {
		t.Fatalf("Err %v, problems %+v, unchecked %+v", err, rep.Problems, rep.Unchecked)
	}
	want := []doctor.Check{doctor.CheckGo, doctor.CheckBinDir, doctor.CheckShadowing, doctor.CheckDrift, doctor.CheckOutsideBinDir,
		doctor.CheckPending, doctor.CheckRecords, doctor.CheckStaging, doctor.CheckDependencies, doctor.CheckHomebrew,
		doctor.CheckSkills, doctor.CheckServices, doctor.CheckProxy}
	if !slices.Equal(rep.Checks, want) {
		t.Errorf("checks = %v, want %v", rep.Checks, want)
	}
	for _, c := range rep.Checks {
		if rep.Status(c) != doctor.OK {
			t.Errorf("%s = %s", c, rep.Status(c))
		}
	}
	if f.goCalls != 1 || f.proxyCalls != 1 {
		t.Errorf("go env ran %d times and the proxy was asked %d times, want once each", f.goCalls, f.proxyCalls)
	}
}

// Each check has a fixture whose finding names the problem, the evidence,
// and the fix, and any problem is PROBLEMS_FOUND.
func TestFindings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		setup func(f *fixture)
		check doctor.Check
		code  string
	}{
		{"go missing", func(f *fixture) {
			f.goErr = codes.GoMissing.New("no go command found on PATH", "install Go")
		}, doctor.CheckGo, codes.GoMissing.String()},
		{"go too old", func(f *fixture) { f.goVersion = "go1.26.0" }, doctor.CheckGo, codes.GoTooOld.String()},
		{"bin dir not on PATH", func(f *fixture) { f.pathDirs = nil }, doctor.CheckBinDir, codes.NotOnPath.String()},
		{"shadowed", func(f *fixture) {
			other := filepath.Join(f.root, "other")
			write(t, filepath.Join(other, "tk"), script(""))
			f.pathDirs = []string{other, f.bin}
		}, doctor.CheckShadowing, codes.Shadowed.String()},
		{"missing", func(f *fixture) {
			if err := os.Remove(filepath.Join(f.bin, "tk")); err != nil {
				t.Fatal(err)
			}
		}, doctor.CheckDrift, codes.FileMissing},
		{"modified", func(f *fixture) { write(t, filepath.Join(f.bin, "tkv"), script("echo changed")) }, doctor.CheckDrift, codes.FileModified},
		{"outside bin dir", func(f *fixture) {
			old := filepath.Join(f.root, "oldbin")
			f.recordIn(old, "kagi", "v1.0.0", kagiCUE, "")
			f.pathDirs = append(f.pathDirs, old)
		}, doctor.CheckOutsideBinDir, codes.OutsideBinDir},
		{"pending", func(f *fixture) {
			r := f.record("kagi", "v1.0.0", kagiCUE, "")
			r.Pending = &record.Pending{Build: *r.Installed, Staging: filepath.Join(f.bin, ".p3bot-staging-x", "kagi"), Binaries: []string{"kagi"}}
			r.Pending.Version = "v1.1.0"
			if err := f.store.Write(r); err != nil {
				t.Fatal(err)
			}
		}, doctor.CheckPending, codes.ChangePending},
		{"malformed record", func(f *fixture) { write(t, f.store.File("kagi"), []byte("{broken")) }, doctor.CheckRecords, codes.RecordInvalid.String()},
		{"staging", func(f *fixture) {
			if err := os.MkdirAll(filepath.Join(f.bin, ".p3bot-staging-123"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, doctor.CheckStaging, codes.StagingLeft},
		{"dependency", func(f *fixture) { f.record("snag", "v1.0.0", snagCUE, "") }, doctor.CheckDependencies, codes.DependencyMissing},
		{"homebrew", func(f *fixture) {
			prefix := filepath.Join(f.root, "opt", "homebrew")
			write(t, filepath.Join(prefix, "Cellar", "kagi", "1.0.0", "bin", "kagi"), script(""))
			link(t, filepath.Join(prefix, "bin", "kagi"), filepath.Join("..", "Cellar", "kagi", "1.0.0", "bin", "kagi"))
			f.pathDirs = append(f.pathDirs, filepath.Join(prefix, "bin"))
		}, doctor.CheckHomebrew, codes.HomebrewCopy},
		{"stale skill", func(f *fixture) {
			copyFile := filepath.Join(f.home, ".claude", "skills", "tk", "SKILL.md")
			write(t, copyFile, []byte("---\nname: tk\n---\nAn older tk.\n"))
			f.record("tk", "v0.4.0", tkCUE, `[ "$1 $2" = "skill list" ] && printf '%s\tclaude-code\n' '`+copyFile+`' && exit 0; `+
				`[ "$1" = skill ] && printf -- '`+skillText+`'`)
		}, doctor.CheckSkills, codes.SkillStale},
		{"process version", func(f *fixture) {
			f.record("tkv", "v0.4.0", tkCUE, `[ "$1" = status ] && echo '{"running":true,"version":"v0.3.0"}'`)
		}, doctor.CheckServices, codes.ProcessMismatch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.healthy()
			tt.setup(f)
			rep := f.doctor().Run(context.Background())
			i := slices.IndexFunc(rep.Problems, func(p doctor.Finding) bool { return p.Check == tt.check && p.Code == tt.code })
			if i < 0 {
				t.Fatalf("no %s finding from %s: problems %+v, unchecked %+v", tt.code, tt.check, rep.Problems, rep.Unchecked)
			}
			for _, p := range rep.Problems {
				if p.Problem == "" || p.Evidence.IsZero() || p.Fix == "" {
					t.Errorf("finding %+v lacks a problem, evidence, or fix", p)
				}
			}
			if rep.Status(tt.check) != doctor.Problem {
				t.Errorf("%s status = %s", tt.check, rep.Status(tt.check))
			}
			p := fault.Payload(rep.Err())
			if p == nil || p.Code != codes.ProblemsFound.String() || p.Exit() != 1 || p.Message == "" || p.Fix == "" {
				t.Errorf("Err = %+v, want PROBLEMS_FOUND", p)
			}
		})
	}
}

func link(t *testing.T, path, target string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// With no problem, checks that could not run decide the exit: a transient
// one alone keeps its code, a failed probe alone keeps its own, and the two
// together are PARTIAL_FAILURE.
func TestCouldNotCheck(t *testing.T) {
	t.Parallel()
	upstream := fault.CodeUpstreamError.New("go: proxy.golang.org: no such host", "check the network")
	garbage := `[ "$1" = status ] && echo 'not json'`
	tests := []struct {
		name      string
		proxyErr  error
		tkv       string
		code      string
		transient bool
	}{
		{"proxy", upstream, idleTKV, fault.CodeUpstreamError.String(), true},
		{"probe", nil, garbage, codes.ServiceCheckFailed.String(), false},
		{"both", upstream, garbage, fault.CodePartialFailure.String(), false},
		{"missing go", codes.GoMissing.New("no go command found", "install Go"), idleTKV, codes.GoMissing.String(), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.record("tk", "v0.4.0", tkCUE, healthyTK)
			f.record("tkv", "v0.4.0", tkCUE, tt.tkv)
			f.proxyErr = tt.proxyErr
			rep := f.doctor().Run(context.Background())
			if len(rep.Problems) != 0 {
				t.Fatalf("problems %+v", rep.Problems)
			}
			p := fault.Payload(rep.Err())
			if p == nil || p.Code != tt.code || p.Transient() != tt.transient || p.Message == "" || p.Fix == "" {
				t.Fatalf("Err = %+v, want %s transient %v", p, tt.code, tt.transient)
			}
			if tt.name == "both" {
				if len(rep.Checks) != 13 || !strings.Contains(p.Message, "2 of 13 checks could not run") {
					t.Errorf("message = %q, checks %d, want 2 of 13", p.Message, len(rep.Checks))
				}
			} else if strings.Contains(p.Message, "checks could not run") {
				t.Errorf("one unchecked error was rolled up: %q", p.Message)
			}
			if tt.name == "missing go" && (strings.Contains(p.Message, "cannot reach") || !strings.Contains(p.Message, "cannot look up the latest version of")) {
				t.Errorf("message = %q, want the lookup prefix and not cannot reach", p.Message)
			}
			for _, u := range rep.Unchecked {
				if up := fault.Payload(u.Err); up.Message == "" || up.Fix == "" {
					t.Errorf("unchecked %+v lacks a message or fix", up)
				}
			}
		})
	}
}

// Each condition doctor cannot judge makes its check could-not-check, with
// a coded error that has a message and fix, and never a problem from that
// check.
func TestUncheckedPaths(t *testing.T) {
	t.Parallel()
	mkdir := func(t *testing.T, dir string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// replace swaps tk's recorded file for what put leaves at its path.
	replace := func(put func(t *testing.T, path string)) func(*fixture) {
		return func(f *fixture) {
			path := filepath.Join(f.bin, "tk")
			if err := os.Remove(path); err != nil {
				f.t.Fatal(err)
			}
			put(f.t, path)
		}
	}
	tests := []struct {
		name  string
		setup func(f *fixture)
		check doctor.Check
		tool  string
		code  string
	}{
		{"go version", func(f *fixture) { f.goVersion = "not-a-version" }, doctor.CheckGo, "", fault.CodeUnknown.String()},
		{"go requirement", func(f *fixture) {
			r := f.record("kagi", "v1.0.0", kagiCUE, "")
			r.Installed.GoRequires = "x"
			if err := f.store.Write(r); err != nil {
				f.t.Fatal(err)
			}
		}, doctor.CheckGo, "kagi", fault.CodeUnknown.String()},
		{"service version", func(f *fixture) {
			f.record("tkv", "v0.4.0", tkCUE, `[ "$1" = status ] && echo '{"running":true}'`)
		}, doctor.CheckServices, "tkv", codes.ServiceCheckFailed.String()},
		{"skill copy", func(f *fixture) {
			gone := filepath.Join(f.home, ".claude", "skills", "tk", "SKILL.md")
			f.record("tk", "v0.4.0", tkCUE, `[ "$1 $2" = "skill list" ] && printf '%s\tclaude-code\n' '`+gone+`' && exit 0; `+
				`[ "$1" = skill ] && printf -- '`+skillText+`'`)
		}, doctor.CheckSkills, "tk", codes.SkillCheckFailed.String()},
		{"manifest", func(f *fixture) { f.record("kagi", "v1.0.0", "binaries: {", "") },
			doctor.CheckDependencies, "kagi", codes.ManifestInvalid.String()},
		{"file unreadable", replace(mkdir), doctor.CheckSkills, "tk", codes.SkillCheckFailed.String()},
		{"file missing", replace(func(*testing.T, string) {}), doctor.CheckSkills, "tk", codes.SkillCheckFailed.String()},
		{"state lock", func(f *fixture) { mkdir(f.t, f.store.LockFile()) }, doctor.CheckStaging, "", fault.CodeUnknown.String()},
		{"staging lock", func(f *fixture) {
			mkdir(f.t, filepath.Join(f.bin, ".p3bot-staging-odd", ".lock"))
		}, doctor.CheckStaging, "", fault.CodeUnknown.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.healthy()
			tt.setup(f)
			rep := f.doctor().Run(context.Background())
			if rep.Status(tt.check) != doctor.NotChecked {
				t.Fatalf("%s = %s: problems %+v, unchecked %+v", tt.check, rep.Status(tt.check), rep.Problems, rep.Unchecked)
			}
			found := false
			for _, u := range rep.Unchecked {
				p := fault.Payload(u.Err)
				if p.Message == "" || p.Fix == "" {
					t.Errorf("unchecked %+v lacks a message or fix", p)
				}
				if u.Check == tt.check && strings.Join(u.Tools, ",") == tt.tool && p.Code == tt.code {
					found = true
				}
			}
			if !found {
				t.Errorf("no %s unchecked for %q with %s: %+v", tt.check, tt.tool, tt.code, rep.Unchecked)
			}
		})
	}
}

// A Homebrew copy is one foreign finding, wherever it is on PATH, and never
// also a shadowing finding. Any other copy that wins on PATH is shadowing
// only, with a fix that does not mention brew.
func TestCopiesOnPath(t *testing.T) {
	t.Parallel()
	cellarLink := func(f *fixture) string {
		prefix := filepath.Join(f.root, "opt", "homebrew")
		write(t, filepath.Join(prefix, "Cellar", "tk", "0.3.0", "bin", "tk"), script(""))
		link(t, filepath.Join(prefix, "bin", "tk"), filepath.Join("..", "Cellar", "tk", "0.3.0", "bin", "tk"))
		return filepath.Join(prefix, "bin")
	}
	plain := func(dir string) func(f *fixture) string {
		return func(f *fixture) string {
			d := filepath.Join(f.root, dir)
			write(t, filepath.Join(d, "tk"), script(""))
			return d
		}
	}
	tests := []struct {
		name  string
		setup func(f *fixture) string
		first bool
		codes []string
	}{
		{"cellar link wins", cellarLink, true, []string{codes.HomebrewCopy}},
		{"cellar link later", cellarLink, false, []string{codes.HomebrewCopy}},
		{"usr local wins", plain("usr/local/bin"), true, []string{codes.Shadowed.String()}},
		{"opt homebrew file wins", plain("opt/homebrew/bin"), true, []string{codes.Shadowed.String()}},
		{"plain copy later", plain("usr/local/bin"), false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.healthy()
			dir := tt.setup(f)
			if tt.first {
				f.pathDirs = []string{dir, f.bin}
			} else {
				f.pathDirs = []string{f.bin, dir}
			}
			rep := f.doctor().Summary(context.Background()).Report
			var got []string
			for _, p := range rep.Problems {
				got = append(got, p.Code)
				switch p.Code {
				case codes.HomebrewCopy:
					if p.Fix != "brew uninstall tk" {
						t.Errorf("fix = %q, want brew uninstall tk", p.Fix)
					}
				case codes.Shadowed.String():
					if strings.Contains(p.Fix, "brew uninstall") || !strings.Contains(p.Fix, filepath.Join(dir, "tk")) || !strings.Contains(p.Fix, f.bin) {
						t.Errorf("fix = %q, want both paths and no brew", p.Fix)
					}
				}
			}
			if !slices.Equal(got, tt.codes) {
				t.Errorf("problems %v, want %v: %+v", got, tt.codes, rep.Problems)
			}
		})
	}
}

// A recorded file replaced by something else is never run: its skill and
// service checks could not run, beside the drift finding.
func TestModifiedFileNotRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	marker := filepath.Join(f.root, "marker")
	f.healthy()
	for _, name := range []string{"tk", "tkv"} {
		write(t, filepath.Join(f.bin, name), []byte("#!/bin/sh\necho ran > '"+marker+"'\n"))
	}
	rep := f.doctor().Run(context.Background())
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a modified file ran: %v", err)
	}
	var drift []string
	for _, p := range rep.Problems {
		if p.Code == codes.FileModified {
			drift = append(drift, p.Tools...)
		}
	}
	if !slices.Equal(drift, []string{"tk", "tkv"}) {
		t.Errorf("drift findings for %v, want tk and tkv", drift)
	}
	var unchecked []string
	for _, u := range rep.Unchecked {
		p := fault.Payload(u.Err)
		if p.Message == "" || p.Fix == "" {
			t.Errorf("unchecked %+v lacks a message or fix", p)
		}
		unchecked = append(unchecked, string(u.Check)+":"+strings.Join(u.Tools, ",")+":"+p.Code)
	}
	want := []string{"skills:tk:" + codes.SkillCheckFailed.String(), "services:tkv:" + codes.ServiceCheckFailed.String()}
	if !slices.Equal(unchecked, want) {
		t.Errorf("unchecked = %v, want %v", unchecked, want)
	}
}

// The Go check compares with go_requires, never go_version, and only a
// toolchain setting that forbids downloading makes an older go a problem.
func TestGoRequirement(t *testing.T) {
	t.Parallel()
	tests := []struct {
		goVersion, toolchain string
		problem              bool
	}{
		{"go1.27.0", "local", false},
		{"go1.27.1", "local", false},
		{"go1.26.9", "local", true},
		{"go1.26.9", "go1.26.9", true},
		{"go1.26.9", "path", true},
		{"go1.26.9", "auto", false},
		{"go1.26.9", "go1.26.9+auto", false},
	}
	for _, tt := range tests {
		f := newFixture(t)
		f.record("kagi", "v1.0.0", kagiCUE, "")
		f.goVersion, f.toolchain = tt.goVersion, tt.toolchain
		rep := f.doctor().Run(context.Background())
		var found *doctor.Finding
		for i, p := range rep.Problems {
			if p.Check == doctor.CheckGo {
				found = &rep.Problems[i]
			}
		}
		if (found != nil) != tt.problem {
			t.Errorf("%s GOTOOLCHAIN=%s: problem %+v, want %v", tt.goVersion, tt.toolchain, found, tt.problem)
			continue
		}
		if found != nil && (!strings.Contains(found.Problem, "1.27.0") || strings.Contains(found.Problem, "1.27.3")) {
			t.Errorf("problem %q does not name the requirement 1.27.0 alone", found.Problem)
		}
	}
}

// The local checks run no go and no tool and ask no proxy.
func TestLocalRunsNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.healthy()
	r := f.record("kagi", "v1.0.0", kagiCUE, "")
	r.Pending = &record.Pending{Build: *r.Installed, Staging: filepath.Join(f.bin, ".p3bot-staging-x", "kagi"), Binaries: []string{"kagi"}}
	if err := f.store.Write(r); err != nil {
		t.Fatal(err)
	}
	sum := f.doctor().Summary(context.Background())
	if len(sum.Report.Problems) != 1 || sum.Report.Problems[0].Code != codes.ChangePending || len(sum.Report.Unchecked) != 0 {
		t.Errorf("problems %+v, unchecked %+v", sum.Report.Problems, sum.Report.Unchecked)
	}
	if sum.Installed != 2 || sum.Managed != len(index.Tools()) {
		t.Errorf("installed %d of %d, want 2 of %d", sum.Installed, sum.Managed, len(index.Tools()))
	}
	if f.goCalls != 0 || f.proxyCalls != 0 || f.ran(f.bin) != nil {
		t.Errorf("go ran %d, proxy asked %d, tools ran %v", f.goCalls, f.proxyCalls, f.ran(f.bin))
	}
}

// Staging another run holds is no problem, and staging is never removed.
func TestStaging(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.healthy()
	live := filepath.Join(f.bin, ".p3bot-staging-live")
	dead := filepath.Join(f.bin, ".p3bot-staging-dead")
	for _, d := range []string{live, dead} {
		write(t, filepath.Join(d, ".lock"), nil)
	}
	l, ok, err := filelock.TryAcquire(filepath.Join(live, ".lock"))
	if err != nil || !ok {
		t.Fatalf("lock: %v %v", ok, err)
	}
	defer func() { _ = l.Release() }()

	rep := f.doctor().Summary(context.Background()).Report
	var dirs []string
	for _, p := range rep.Problems {
		if p.Code == codes.StagingLeft {
			dirs = append(dirs, p.Evidence[0][1])
		}
	}
	if !slices.Equal(dirs, []string{dead}) {
		t.Errorf("staging findings %v, want %v", dirs, []string{dead})
	}
	for _, d := range []string{live, dead} {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("%s: %v", d, err)
		}
	}
}

// While another run holds the state lock, staging cannot be told from a
// leftover, so that check could not run.
func TestStagingLockHeld(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.healthy()
	l, err := f.store.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Release() }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	rep := f.doctor().Summary(ctx).Report
	if rep.Status(doctor.CheckStaging) != doctor.NotChecked {
		t.Fatalf("staging = %s, unchecked %+v", rep.Status(doctor.CheckStaging), rep.Unchecked)
	}
	if p := fault.Payload(rep.Err()); p.Code != codes.Timeout.String() || !p.Transient() {
		t.Errorf("Err = %+v, want TIMEOUT", p)
	}
}

// A dependency that cannot be looked for because the home directory is
// unknown could not be checked, and is no problem.
func TestDependencyHomeUnknown(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.record("snag", "v1.0.0", "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: snag: {package: \".\"}\n"+
		"dependencies: browser: {description: \"A browser\", any_of: [\"no-such-browser\"], paths: linux: [\"~/browser\"], obtain: {linux: \"a\", darwin: \"b\"}}\n", "")
	f.home = ""
	d := f.doctor()
	d.Deps.Home = ""
	rep := d.Summary(context.Background()).Report
	if len(rep.Problems) != 0 || rep.Status(doctor.CheckDependencies) != doctor.NotChecked {
		t.Fatalf("problems %+v, unchecked %+v", rep.Problems, rep.Unchecked)
	}
	if p := fault.Payload(rep.Err()); p.Code != codes.HomeUnknown.String() || p.Message == "" || p.Fix == "" {
		t.Errorf("Err = %+v", p)
	}
}

// p3bot cannot uninstall or reinstall itself, so every fix that reinstalls it
// builds a fresh copy into the bin dir with go.
func TestSelfReinstallFix(t *testing.T) {
	t.Parallel()
	const selfCUE = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: p3bot: {package: \"./cmd/p3bot\", skill: true}\n"
	tests := []struct {
		name string
		// setup returns the directory the record is in.
		setup func(f *fixture) string
		// aside is whether a file in the bin dir has to be moved first.
		aside bool
		check doctor.Check
	}{
		{"missing", func(f *fixture) string {
			r := f.record("p3bot", "v0.1.0", selfCUE, "")
			if err := os.Remove(r.Path); err != nil {
				t.Fatal(err)
			}
			return f.bin
		}, false, doctor.CheckDrift},
		{"missing, skill not checked", func(f *fixture) string {
			r := f.record("p3bot", "v0.1.0", selfCUE, "")
			if err := os.Remove(r.Path); err != nil {
				t.Fatal(err)
			}
			return f.bin
		}, false, doctor.CheckSkills},
		{"modified", func(f *fixture) string {
			r := f.record("p3bot", "v0.1.0", selfCUE, "")
			write(t, r.Path, script("echo changed"))
			return f.bin
		}, true, doctor.CheckDrift},
		{"outside bin dir", func(f *fixture) string {
			old := filepath.Join(f.root, "oldbin")
			f.recordIn(old, "p3bot", "v0.1.0", selfCUE, "")
			return old
		}, false, doctor.CheckOutsideBinDir},
		{"manifest unreadable", func(f *fixture) string {
			f.record("p3bot", "v0.1.0", "binaries: {", "")
			return f.bin
		}, true, doctor.CheckDependencies},
		{"go requirement unreadable", func(f *fixture) string {
			r := f.record("p3bot", "v0.1.0", selfCUE, "")
			r.Installed.GoRequires = "x"
			if err := f.store.Write(r); err != nil {
				t.Fatal(err)
			}
			return f.bin
		}, true, doctor.CheckGo},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			dir := tt.setup(f)
			rep := f.doctor().Run(context.Background())
			var fixes []string
			for _, p := range rep.Problems {
				if p.Check == tt.check {
					fixes = append(fixes, p.Fix)
				}
			}
			for _, u := range rep.Unchecked {
				if u.Check == tt.check {
					fixes = append(fixes, fault.Payload(u.Err).Fix)
				}
			}
			if len(fixes) != 1 {
				t.Fatalf("%s fixes %q: problems %+v, unchecked %+v", tt.check, fixes, rep.Problems, rep.Unchecked)
			}
			fix := fixes[0]
			steps := []string{"rm " + f.store.File("p3bot"), "GOBIN=" + f.bin + " " + record.SelfInstall,
				filepath.Join(f.bin, "p3bot") + " install p3bot"}
			if !strings.Contains(fix, strings.Join(steps, ", then ")) || strings.Contains(fix, "uninstall p3bot") {
				t.Errorf("fix = %q, want the steps %q and no uninstall", fix, steps)
			}
			if aside := strings.Contains(fix, "move "+filepath.Join(dir, "p3bot")+" aside"); aside != tt.aside {
				t.Errorf("fix = %q, want move aside %v", fix, tt.aside)
			}
		})
	}
}

// A change in flight whose file is neither side of it cannot settle until
// that file is moved aside, and the fix says so. p3bot keeps its record and
// is installed by a copy built elsewhere.
func TestPendingUnrecognised(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"kagi", "p3bot"} {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			r := f.record(tool, "v1.0.0", kagiCUE, "")
			r.Pending = &record.Pending{Build: *r.Installed, Staging: filepath.Join(f.bin, ".p3bot-staging-x", tool),
				PreviousSHA256: r.Installed.SHA256, Binaries: []string{tool}}
			r.Pending.Version, r.Pending.SHA256 = "v1.1.0", strings.Repeat("ab", 32)
			if err := f.store.Write(r); err != nil {
				t.Fatal(err)
			}
			write(t, r.Path, script("echo foreign"))
			engine := txn.Engine{Store: f.store}
			err := engine.Settle(context.Background(), r.Module)
			if p := fault.Payload(err); p == nil || p.Code != fault.CodeConflict.String() {
				t.Fatalf("Settle = %v, want CONFLICT", err)
			}

			rep := f.doctor().Summary(context.Background()).Report
			i := slices.IndexFunc(rep.Problems, func(p doctor.Finding) bool { return p.Check == doctor.CheckPending })
			if i < 0 {
				t.Fatalf("no pending finding: %+v", rep.Problems)
			}
			fix := rep.Problems[i].Fix
			dir := filepath.Join(f.store.Dir, "repair")
			want := "then p3bot install kagi"
			if tool == "p3bot" {
				want = "then GOBIN=" + dir + " " + record.SelfInstall + ", then " + filepath.Join(dir, "p3bot") + " install p3bot"
			}
			if !strings.HasPrefix(fix, "move "+r.Path+" aside") || !strings.Contains(fix, want) || strings.Contains(fix, "rm ") {
				t.Errorf("fix = %q, want the file moved aside and %q, keeping the record", fix, want)
			}

			if err := os.Remove(r.Path); err != nil {
				t.Fatal(err)
			}
			if err := engine.Settle(context.Background(), r.Module); err != nil {
				t.Errorf("Settle after moving the file aside: %v", err)
			}
		})
	}
}

// A pending record whose file cannot be read is still reported.
func TestPendingUnreadableFile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := f.record("kagi", "v1.0.0", kagiCUE, "")
	r.Pending = &record.Pending{Build: *r.Installed, Staging: filepath.Join(f.bin, ".p3bot-staging-x", "kagi"), Binaries: []string{"kagi"}}
	if err := f.store.Write(r); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(r.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(r.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	rep := f.doctor().Summary(context.Background()).Report
	if rep.Status(doctor.CheckPending) != doctor.Problem {
		t.Errorf("pending = %s: %+v", rep.Status(doctor.CheckPending), rep.Problems)
	}
}

// Sibling records naming different versions block install and update, and
// the fix reinstalls the older binary, even when it is first in the index.
func TestSiblingVersions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.record("tk", "v0.3.0", tkCUE, healthyTK)
	r := f.record("tkv", "v0.4.0", tkCUE, idleTKV)
	if f.store.InspectModule(r.Module).Blocked("retry") == nil {
		t.Fatal("the module is not blocked")
	}
	rep := f.doctor().Summary(context.Background()).Report
	if len(rep.Problems) != 1 {
		t.Fatalf("problems %+v", rep.Problems)
	}
	p := rep.Problems[0]
	if p.Check != doctor.CheckRecords || p.Code != fault.CodeConflict.String() || !slices.Equal(p.Tools, []string{"tk", "tkv"}) ||
		!strings.Contains(p.Problem, "tk v0.3.0, tkv v0.4.0") || p.Evidence.IsZero() {
		t.Errorf("finding %+v", p)
	}
	if want := "bring them to v0.4.0: p3bot uninstall tk, then p3bot install tk"; p.Fix != want {
		t.Errorf("fix = %q, want %q", p.Fix, want)
	}

	// A change in flight is the pending check's to report.
	r.Pending = &record.Pending{Build: *r.Installed, Staging: filepath.Join(f.bin, ".p3bot-staging-x", "tkv"), Binaries: []string{"tkv"}}
	if err := f.store.Write(r); err != nil {
		t.Fatal(err)
	}
	rep = f.doctor().Summary(context.Background()).Report
	if rep.Status(doctor.CheckRecords) != doctor.OK {
		t.Errorf("records = %s: %+v", rep.Status(doctor.CheckRecords), rep.Problems)
	}
}

// The stale skill fix rewrites the copy doctor found, including one in an
// agent's native root, which skill install does not write.
func TestStaleSkillFix(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	stale := filepath.Join(f.home, ".codex", "skills", "tk", "SKILL.md")
	write(t, stale, []byte("---\nname: tk\n---\nAn older tk.\n"))
	f.record("tk", "v0.4.0", tkCUE, `[ "$1 $2" = "skill list" ] && printf '%s\tcodex\n' '`+stale+`' && exit 0; `+
		`[ "$1" = skill ] && printf -- '`+skillText+`'`)
	rep := f.doctor().Run(context.Background())
	if len(rep.Problems) != 1 || rep.Problems[0].Code != codes.SkillStale {
		t.Fatalf("problems %+v, unchecked %+v", rep.Problems, rep.Unchecked)
	}
	command, ok := strings.CutPrefix(rep.Problems[0].Fix, "rewrite the copy: ")
	if !ok || command != "tk skill > "+stale {
		t.Fatalf("fix = %q", rep.Problems[0].Fix)
	}
	sh := exec.Command("/bin/sh", "-c", command)
	sh.Env = []string{"PATH=" + f.path()}
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", command, err, out)
	}
	if rep = f.doctor().Run(context.Background()); len(rep.Problems) != 0 {
		t.Errorf("problems after the fix: %+v", rep.Problems)
	}
}

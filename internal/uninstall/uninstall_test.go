package uninstall_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/binfo"
	"github.com/p3bot/p3bot/internal/binfo/binfotest"
	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/report"
	"github.com/p3bot/p3bot/internal/txn"
	"github.com/p3bot/p3bot/internal/uninstall"
)

// Recorded manifests. tk declares a skill, tkv and webctl a service, and
// each names a data path the test creates under the harness root.
const (
	tkManifest = `schema: 1
platforms: ["linux/amd64"]
binaries: {
	tk: {package: "./cmd/tk", skill: true}
	tkv: {package: "./cmd/tkv", service: {probe: ["tkv", "status"], stop: ["tkv", "stop"]}}
}
data: paths: ["DATA/tk", "DATA/never-created"]
`
	kagiManifest   = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: kagi: {package: \".\"}\n"
	webctlManifest = `schema: 1
platforms: ["linux/amd64"]
binaries: webctl: {package: ".", skill: true, service: {probe: ["webctl", "status", "--json"], stop: ["webctl", "stop"]}}
`
	selfManifest = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: p3bot: {package: \"./cmd/p3bot\"}\n"
)

// Replies a fake tool gives.
const (
	noSkill    = "true"
	hasSkill   = `printf '/home/u/.claude/skills/%s/SKILL.md\tclaude\n' "$n"`
	noCommand  = `echo "Error: unknown command" >&2; exit 1`
	stopped    = `echo '{"running":false}'`
	running    = `echo '{"running":true,"version":"v0.4.0"}'`
	badJSON    = `echo '{"running":'`
	probeFails = `echo 'cannot reach daemon' >&2; exit 3`
)

type harness struct {
	t       *testing.T
	root    string
	bin     string
	data    string
	store   record.Store
	path    string
	force   bool
	timeout time.Duration
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{t: t, root: root, bin: filepath.Join(root, "bin"), data: filepath.Join(root, "data")}
	h.store = record.Store{Dir: filepath.Join(root, "state"), BinDir: h.bin}
	h.path = h.bin
	if err := os.MkdirAll(filepath.Join(h.data, "tk"), 0o755); err != nil {
		t.Fatal(err)
	}
	return h
}

// script is a fake tool that logs each run to <name>.ran beside it and
// answers skill list and its probe with the given shell code.
func script(skill, status string) []byte {
	return []byte(`#!/bin/sh
d=$(dirname "$0"); n=$(basename "$0")
printf '%s\n' "$*" >> "$d/$n.ran"
case "$*" in
"skill list") ` + skill + ` ;;
"status"|"status --json") ` + status + ` ;;
*) echo "unexpected: $*" >&2; exit 1 ;;
esac
`)
}

// install places a fake tool in the bin dir and records it with the
// manifest of its module.
func (h *harness) install(name string, body []byte) string {
	h.t.Helper()
	tool, ok := index.Lookup(name)
	if !ok {
		h.t.Fatalf("unknown tool %s", name)
	}
	path := filepath.Join(h.bin, name)
	write(h.t, path, body)
	sum, _, err := record.HashFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	m := map[string]string{"tk": tkManifest, "tkv": tkManifest, "kagi": kagiManifest, "webctl": webctlManifest, "p3bot": selfManifest}[name]
	m = strings.ReplaceAll(m, "DATA", h.data)
	if err := h.store.Write(record.Record{Tool: name, Module: tool.Module, Path: path, Installed: &record.Build{
		Package: tool.Module + "/cmd/" + name, Version: "v0.4.0", SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: m,
	}}); err != nil {
		h.t.Fatal(err)
	}
	return path
}

func (h *harness) run(args ...string) (report.Report, error) {
	h.t.Helper()
	all := slices.Contains(args, "--all")
	args = slices.DeleteFunc(args, func(a string) bool { return a == "--all" })
	req, err := uninstall.Parse(args, all)
	if err != nil {
		h.t.Fatalf("Parse(%q) = %v", args, err)
	}
	g := gotooltest.NewRules(h.t, gotooltest.Response{Exit: 1, Stderr: "go: unexpected command\n"})
	u := uninstall.Uninstaller{
		Engine:  txn.Engine{Store: h.store, Runner: gotool.Runner{Env: []string{"PATH=" + g.Path()}}, GOOS: "linux", GOARCH: "amd64"},
		Probe:   probe.Runner{Env: []string{"PATH=/usr/bin:/bin"}},
		PATH:    h.path,
		Force:   h.force,
		Timeout: h.timeout,
	}
	r := u.Run(context.Background(), req)
	return r, r.Err(func(tools []string) string { return "p3bot uninstall " + strings.Join(tools, " ") }, nil)
}

func (h *harness) tool(r report.Report, name string) report.Tool {
	h.t.Helper()
	for _, t := range r.Tools {
		if t.Name == name {
			return t
		}
	}
	h.t.Fatalf("no result for %s in %+v", name, r.Tools)
	return report.Tool{}
}

func (h *harness) recorded(name string) bool {
	h.t.Helper()
	_, err := os.Stat(h.store.File(name))
	return err == nil
}

func (h *harness) ran(name string) []string {
	b, err := os.ReadFile(filepath.Join(h.bin, name+".ran"))
	if err != nil {
		return nil
	}
	return strings.Fields(strings.ReplaceAll(string(b), " ", "_"))
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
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

func requireCode(t *testing.T, err error, code string, exit int) *fault.ErrorPayload {
	t.Helper()
	p := fault.Payload(err)
	if p == nil || p.Code != code || p.Exit() != exit {
		t.Fatalf("error = %+v, want %s exit %d", p, code, exit)
	}
	if p.Message == "" || p.Fix == "" {
		t.Errorf("error lacks a message or fix: %+v", p)
	}
	return p
}

func warningCodes(r report.Report) []string {
	var out []string
	for _, w := range r.Warnings {
		out = append(out, w.Code)
	}
	return out
}

func TestParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		args []string
		all  bool
		code string
	}{
		{nil, false, fault.CodeInputRequired.String()},
		{[]string{"tk"}, true, fault.CodeInvalidArgument.String()},
		{[]string{"tk", "nosuchtool"}, false, fault.CodeNotFound.String()},
	}
	for _, tt := range tests {
		_, err := uninstall.Parse(tt.args, tt.all)
		p := requireCode(t, err, tt.code, fault.ErrorPayload{Code: tt.code}.Exit())
		if tt.code != fault.CodeInvalidArgument.String() && !reflect.DeepEqual(p.ValidValues, index.Names()) {
			t.Errorf("%v: valid values = %v", tt.args, p.ValidValues)
		}
	}
	req, err := uninstall.Parse([]string{"tkv", "tk", "tkv"}, false)
	if err != nil || len(req.Tools) != 2 || req.Tools[0].Name != "tkv" || req.Tools[1].Name != "tk" {
		t.Errorf("Parse = %+v, %v, want tkv then tk once each", req, err)
	}
}

// Removing tk deletes its binary and record, names its data, and leaves
// tkv and the data alone.
func TestRemoved(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tk := h.install("tk", script(noSkill, stopped))
	tkv := h.install("tkv", script(noSkill, stopped))
	r, err := h.run("tk")
	if err != nil {
		t.Fatal(err)
	}
	got := h.tool(r, "tk")
	want := report.Tool{Name: "tk", Status: report.Removed, Version: "v0.4.0", Path: tk, KeptData: []string{filepath.Join(h.data, "tk")}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("tk = %+v, want %+v", got, want)
	}
	if exists(tk) || h.recorded("tk") {
		t.Error("tk's binary or record remains")
	}
	if !exists(tkv) || !h.recorded("tkv") || h.ran("tkv") != nil {
		t.Error("uninstalling tk touched tkv")
	}
	if !exists(filepath.Join(h.data, "tk")) {
		t.Error("tk's data was removed")
	}
	if !reflect.DeepEqual(h.ran("tk"), []string{"skill_list"}) {
		t.Errorf("tk ran %v, want only skill list", h.ran("tk"))
	}
	if !reflect.DeepEqual(warningCodes(r), []string{codes.LocalSkillsUnchecked}) {
		t.Errorf("warnings = %+v", r.Warnings)
	}
}

func TestAlreadyDeleted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	r, err := h.run("kagi")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "kagi"); got.Status != report.Absent || got.Err != nil || got.Path != filepath.Join(h.bin, "kagi") {
		t.Errorf("kagi = %+v", got)
	}
	if !reflect.DeepEqual(warningCodes(r), []string{fault.WarningAlreadyDeleted}) {
		t.Errorf("warnings = %+v", r.Warnings)
	}
}

// A copy elsewhere on PATH never changes the result, and is named.
func TestCopyOnPath(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	other := filepath.Join(h.root, "usr", "bin", "tk")
	write(t, other, []byte("#!/bin/sh\ntouch \"$0.ran\"\n"))
	h.path = strings.Join([]string{filepath.Dir(other), h.bin}, string(os.PathListSeparator))

	r, err := h.run("tk")
	if err != nil {
		t.Fatalf("no record, no file: %v", err)
	}
	if got := h.tool(r, "tk"); got.Status != report.Absent {
		t.Errorf("tk = %+v", got)
	}
	if !reflect.DeepEqual(warningCodes(r), []string{fault.WarningAlreadyDeleted, codes.StillOnPath}) || !strings.Contains(r.Warnings[1].Message, other) {
		t.Errorf("warnings = %+v, want ALREADY_DELETED then STILL_ON_PATH naming %s", r.Warnings, other)
	}

	h.install("tk", script(noSkill, stopped))
	r, err = h.run("tk")
	if err != nil {
		t.Fatalf("removed: %v", err)
	}
	if got := h.tool(r, "tk"); got.Status != report.Removed {
		t.Errorf("tk = %+v", got)
	}
	if !slices.Contains(warningCodes(r), codes.StillOnPath) {
		t.Errorf("warnings = %+v", r.Warnings)
	}
	if b, err := os.ReadFile(other); err != nil || !strings.Contains(string(b), "touch") || exists(other+".ran") {
		t.Errorf("the other copy was changed or run: %v", err)
	}
}

// A file p3bot did not record is kept, even with --force.
func TestUnrecordedKept(t *testing.T) {
	t.Parallel()
	for _, force := range []bool{false, true} {
		h := newHarness(t)
		h.force = force
		path := filepath.Join(h.bin, "kagi")
		write(t, path, binfotest.Exe(t, binfo.Info{Package: "example.com/kagi", Module: "example.com/kagi", Version: "v9.0.0", GoVersion: "go1.27.3"}, ""))
		r, err := h.run("kagi")
		p := requireCode(t, err, fault.CodeConflict.String(), fault.ExitConflict)
		if !strings.Contains(p.Message, path) || !strings.Contains(p.Message, "example.com/kagi@v9.0.0") {
			t.Errorf("message = %q, want the path and build info", p.Message)
		}
		if got := h.tool(r, "kagi"); got.Status != report.Kept {
			t.Errorf("force %v: kagi = %+v", force, got)
		}
		if !exists(path) {
			t.Errorf("force %v: removed a file p3bot did not install", force)
		}
	}
}

// A recorded file that was replaced is kept, even with --force, and is
// never executed.
func TestModifiedKept(t *testing.T) {
	t.Parallel()
	for _, force := range []bool{false, true} {
		h := newHarness(t)
		h.force = force
		path := h.install("webctl", script(noSkill, stopped))
		write(t, path, []byte("#!/bin/sh\ntouch \"$0.marker\"\n"))
		r, err := h.run("webctl")
		p := requireCode(t, err, fault.CodeConflict.String(), fault.ExitConflict)
		if p.Fix != "p3bot doctor" {
			t.Errorf("fix = %q", p.Fix)
		}
		if got := h.tool(r, "webctl"); got.Status != report.Kept {
			t.Errorf("webctl = %+v", got)
		}
		if exists(path+".marker") || h.ran("webctl") != nil {
			t.Error("the replaced file was executed")
		}
		if !exists(path) || !h.recorded("webctl") {
			t.Error("the replaced file or its record was removed")
		}
	}
}

// A recorded file already gone: the record goes, nothing runs, and a
// warning says what may remain. This is also where a crash after deleting
// the binary and before deleting the record leaves a retry.
func TestMissingFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, name := range []string{"tk", "tkv"} {
		if err := os.Remove(h.install(name, script(noSkill, stopped))); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(h.root, "usr", "bin", "tkv")
	write(t, other, []byte("#!/bin/sh\n"))
	h.path = strings.Join([]string{h.bin, filepath.Dir(other)}, string(os.PathListSeparator))
	r, err := h.run("tk", "tkv")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tk", "tkv"} {
		if got := h.tool(r, name); got.Status != report.Absent || got.Version != "v0.4.0" || len(got.KeptData) != 1 {
			t.Errorf("%s = %+v", name, got)
		}
		if h.recorded(name) {
			t.Errorf("%s's record remains", name)
		}
	}
	want := []string{fault.WarningAlreadyDeleted, codes.SkillRemains, fault.WarningAlreadyDeleted, codes.ProcessRemains, codes.StillOnPath}
	if !reflect.DeepEqual(warningCodes(r), want) {
		t.Errorf("warnings = %v, want %v", warningCodes(r), want)
	}

	r, err = h.run("tk")
	if err != nil || h.tool(r, "tk").Status != report.Absent {
		t.Errorf("retry: %+v, %v", r, err)
	}
}

func TestSkillGuard(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := h.install("tk", script(hasSkill, stopped))
	r, err := h.run("tk")
	p := requireCode(t, err, fault.CodeConflict.String(), fault.ExitConflict)
	if !strings.HasPrefix(p.Fix, "tk skill uninstall, then p3bot uninstall tk") || !strings.Contains(p.Fix, "--force") {
		t.Errorf("fix = %q", p.Fix)
	}
	if got := h.tool(r, "tk"); got.Status != report.Failed || !exists(path) || !h.recorded("tk") {
		t.Errorf("tk = %+v, want it failed and kept", got)
	}

	// When PATH would not run the recorded file, the fix names it by path.
	h.path = filepath.Join(h.root, "elsewhere")
	write(t, filepath.Join(h.path, "tk"), []byte("#!/bin/sh\n"))
	_, err = h.run("tk")
	if p := requireCode(t, err, fault.CodeConflict.String(), fault.ExitConflict); !strings.HasPrefix(p.Fix, path+" skill uninstall, then") {
		t.Errorf("fix = %q, want the recorded path", p.Fix)
	}
	h.path = h.bin

	h.force = true
	r, err = h.run("tk")
	if err != nil || h.tool(r, "tk").Status != report.Removed || exists(path) {
		t.Fatalf("--force: %+v, %v", r.Tools, err)
	}
	if !reflect.DeepEqual(warningCodes(r), []string{codes.SkillRemains, codes.LocalSkillsUnchecked}) ||
		!strings.Contains(r.Warnings[0].Message, "/home/u/.claude/skills/tk/SKILL.md") {
		t.Errorf("warnings = %+v", r.Warnings)
	}
}

func TestSkillCheckFailed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := h.install("tk", script(noCommand, stopped))
	_, err := h.run("tk")
	requireCode(t, err, codes.SkillCheckFailed.String(), 1)
	if !exists(path) || !h.recorded("tk") {
		t.Error("tk was removed although its skill check failed")
	}
	h.force = true
	r, err := h.run("tk")
	if err != nil || exists(path) || !slices.Contains(warningCodes(r), codes.SkillRemains) {
		t.Errorf("--force: %+v %+v, %v", r.Tools, r.Warnings, err)
	}
}

// A running process blocks its tool only: the rest of the run continues.
func TestServiceRunning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	tkv := h.install("tkv", script(noSkill, running))
	kagi := h.install("kagi", script(noSkill, stopped))
	r, err := h.run("tkv", "kagi")
	requireCode(t, err, fault.CodePartialFailure.String(), 1)
	p := requireCode(t, h.tool(r, "tkv").Err, fault.CodeConflict.String(), fault.ExitConflict)
	if !strings.Contains(p.Message, "v0.4.0") || !strings.HasPrefix(p.Fix, "stop it with tkv stop, then p3bot uninstall tkv") || !strings.Contains(p.Fix, "--force") {
		t.Errorf("tkv error = %+v", p)
	}
	if !exists(tkv) || exists(kagi) || h.tool(r, "kagi").Status != report.Removed {
		t.Errorf("tkv kept %v, kagi removed %v", exists(tkv), !exists(kagi))
	}

	h.force = true
	r, err = h.run("tkv")
	if err != nil || exists(tkv) {
		t.Fatalf("--force: %+v, %v", r.Tools, err)
	}
	if !reflect.DeepEqual(warningCodes(r), []string{codes.ProcessRemains}) || !strings.Contains(r.Warnings[0].Message, "running") ||
		!strings.Contains(r.Warnings[0].Message, "removed the binary") ||
		r.Warnings[0].Fix != "find it with pgrep -lx -- tkv (or pgrep -fl -- "+tkv+"), check each pid is that tkv, then end it with kill <pid>" {
		t.Errorf("warnings = %+v", r.Warnings)
	}

	// The skill check deletes the binary after the probe reported it running.
	// The warning must not claim that p3bot removed the binary.
	h = newHarness(t)
	h.force = true
	webctl := h.install("webctl", script(`rm "$0"`, running))
	r, err = h.run("webctl")
	if err != nil || exists(webctl) || h.recorded("webctl") || h.tool(r, "webctl").Status != report.Absent {
		t.Fatalf("skill deleted the binary: %+v, %v", r.Tools, err)
	}
	var proc string
	for _, w := range r.Warnings {
		if w.Code == codes.ProcessRemains {
			proc = w.Message
		}
	}
	if !strings.Contains(proc, "version v0.4.0") || !strings.Contains(proc, "already gone") || strings.Contains(proc, "removed the binary") {
		t.Errorf("process warning = %q", proc)
	}
}

func TestServiceCheckFailed(t *testing.T) {
	t.Parallel()
	for _, status := range []string{badJSON, probeFails} {
		h := newHarness(t)
		path := h.install("webctl", script(noSkill, status))
		_, err := h.run("webctl")
		p := requireCode(t, err, codes.ServiceCheckFailed.String(), 1)
		if !strings.HasPrefix(p.Fix, "run webctl status --json to see why") {
			t.Errorf("fix = %q, want the probe command", p.Fix)
		}
		if !exists(path) || h.ran("webctl") == nil || slices.Contains(h.ran("webctl"), "skill_list") {
			t.Errorf("ran %v; file kept %v", h.ran("webctl"), exists(path))
		}
		h.force = true
		r, err := h.run("webctl")
		if err != nil || exists(path) || !slices.Contains(warningCodes(r), codes.ProcessRemains) {
			t.Errorf("--force: %+v %+v, %v", r.Tools, r.Warnings, err)
		}
	}
}

// A file that changes after the checks and before the removal is kept.
func TestRecheckUnderLock(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := h.install("tk", script(`echo '# changed' >> "$0"`, stopped))
	r, err := h.run("tk")
	p := requireCode(t, err, fault.CodeConflict.String(), fault.ExitConflict)
	if p.Fix != "p3bot doctor" || h.tool(r, "tk").Status != report.Kept || len(r.Warnings) > 0 {
		t.Errorf("tk = %+v, warnings %+v", h.tool(r, "tk"), r.Warnings)
	}
	if !exists(path) || !h.recorded("tk") {
		t.Error("a changed file was removed")
	}
}

func TestSelf(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	self := h.install("p3bot", script(noSkill, stopped))
	h.install("kagi", script(noSkill, stopped))
	h.install("tk", script(noSkill, stopped))

	r, err := h.run("p3bot")
	p := requireCode(t, err, fault.CodeConflict.String(), fault.ExitConflict)
	if p.Fix != "p3bot uninstall --all, then p3bot uninstall p3bot; or p3bot uninstall p3bot --force, which keeps their records for a later p3bot" ||
		!reflect.DeepEqual(p.ValidValues, []string{"tk", "kagi"}) {
		t.Errorf("error = %+v", p)
	}
	if !exists(self) || h.tool(r, "p3bot").Status != report.Failed {
		t.Error("p3bot was removed while other tools were recorded")
	}

	r, err = h.run("--all")
	if err != nil {
		t.Fatalf("--all: %v", err)
	}
	var statuses []string
	for _, tool := range r.Tools {
		statuses = append(statuses, tool.Name+"="+string(tool.Status))
	}
	if !reflect.DeepEqual(statuses, []string{"tk=removed", "kagi=removed", "p3bot=kept"}) {
		t.Errorf("--all = %v", statuses)
	}
	if got := h.tool(r, "p3bot"); got.Path != self || got.Version != "v0.4.0" || len(got.Next) != 1 || got.Next[0].Command != "p3bot uninstall p3bot" {
		t.Errorf("p3bot = %+v", got)
	}
	if !exists(self) {
		t.Error("--all removed p3bot")
	}

	r, err = h.run("p3bot")
	if err != nil || h.tool(r, "p3bot").Status != report.Removed {
		t.Fatalf("uninstall p3bot: %+v, %v", r.Tools, err)
	}
	for _, tool := range index.Names() {
		if h.recorded(tool) {
			t.Errorf("%s is still recorded", tool)
		}
	}
	if r, err := h.run("--all"); err != nil || len(r.Tools) != 0 {
		t.Errorf("--all with nothing recorded: %+v, %v", r.Tools, err)
	}
}

// Named with other tools, p3bot is removed after them.
func TestSelfLast(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.install("p3bot", script(noSkill, stopped))
	h.install("kagi", script(noSkill, stopped))
	r, err := h.run("p3bot", "kagi")
	if err != nil {
		t.Fatal(err)
	}
	if r.Tools[0].Name != "p3bot" || r.Tools[0].Status != report.Removed || r.Tools[1].Status != report.Removed {
		t.Errorf("tools = %+v", r.Tools)
	}
}

// --force removes p3bot and leaves the other records for a later p3bot.
func TestSelfForced(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	self := h.install("p3bot", script(noSkill, stopped))
	kagi := h.install("kagi", script(noSkill, stopped))
	h.force = true
	if _, err := h.run("p3bot"); err != nil {
		t.Fatal(err)
	}
	if exists(self) || h.recorded("p3bot") || !exists(kagi) || !h.recorded("kagi") {
		t.Error("--force did not remove p3bot alone")
	}
}

// An interrupted install is settled first, and uninstall follows the
// settled state.
func TestPendingSettled(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := h.install("kagi", script(noSkill, stopped))
	old, err := h.store.Read(index.Tool{Name: "kagi", Module: "github.com/p3bot/kagi"})
	if err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(h.bin, ".p3bot-staging-x", "kagi")
	write(t, staged, append(script(noSkill, stopped), "# v0.5.0\n"...))
	sum, _, err := record.HashFile(staged)
	if err != nil {
		t.Fatal(err)
	}
	next := *old.Installed
	next.Version, next.SHA256 = "v0.5.0", sum
	pending := *old
	pending.Pending = &record.Pending{Build: next, Staging: staged, PreviousSHA256: old.Installed.SHA256, Binaries: []string{"kagi"}}
	if err := h.store.Write(pending); err != nil {
		t.Fatal(err)
	}

	r, err := h.run("kagi")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "kagi"); got.Status != report.Removed || got.Version != "v0.5.0" {
		t.Errorf("kagi = %+v, want the settled v0.5.0 removed", got)
	}
	if exists(path) || exists(filepath.Dir(staged)) || h.recorded("kagi") {
		t.Error("files, staging, or record remain")
	}
}

// An untrustworthy record fails its tool, even with --force, and --all
// reports it.
func TestRecordInvalid(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"kagi"}, {"--all"}} {
		h := newHarness(t)
		h.force = true
		path := filepath.Join(h.bin, "kagi")
		write(t, path, script(noSkill, stopped))
		write(t, h.store.File("kagi"), []byte("{"))
		r, err := h.run(args...)
		requireCode(t, err, codes.RecordInvalid.String(), 1)
		if got := h.tool(r, "kagi"); got.Status != report.Failed || !exists(path) {
			t.Errorf("%v: kagi = %+v, file kept %v", args, got, exists(path))
		}
	}
}

func TestInterrupted(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := h.install("kagi", script(noSkill, stopped))
	req, err := uninstall.Parse([]string{"kagi"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := uninstall.Uninstaller{Engine: txn.Engine{Store: h.store}}.Run(ctx, req)
	if got := h.tool(r, "kagi"); got.Status != report.Failed || !exists(path) {
		t.Errorf("kagi = %+v", got)
	}
}

// A file a check finds missing or replaced after the tool was found intact
// follows that state's row: here webctl's probe deletes or changes its own
// file, and the skill check that follows finds it so.
func TestFileChangedDuringChecks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.install("webctl", script(noSkill, `rm "$0"; `+stopped))
	r, err := h.run("webctl")
	if err != nil {
		t.Fatalf("missing: %v", err)
	}
	if got := h.tool(r, "webctl"); got.Status != report.Absent || h.recorded("webctl") {
		t.Errorf("missing: webctl = %+v, recorded %v", got, h.recorded("webctl"))
	}
	if got, want := warningCodes(r), []string{fault.WarningAlreadyDeleted, codes.SkillRemains}; !reflect.DeepEqual(got, want) {
		t.Errorf("missing: warnings = %v, want %v", got, want)
	}

	// A running process stays a definite warning, with its version, when the
	// binary disappears before the skill check. --force is what lets the run
	// continue past the running process.
	h = newHarness(t)
	h.force = true
	h.install("webctl", script(noSkill, `echo '{"running":true,"version":"v0.4.0"}'; rm "$0"`))
	r, err = h.run("webctl")
	if err != nil {
		t.Fatalf("running: %v", err)
	}
	if got := h.tool(r, "webctl"); got.Status != report.Absent || h.recorded("webctl") {
		t.Errorf("running: webctl = %+v, recorded %v", got, h.recorded("webctl"))
	}
	if got, want := warningCodes(r), []string{fault.WarningAlreadyDeleted, codes.ProcessRemains, codes.SkillRemains}; !reflect.DeepEqual(got, want) {
		t.Errorf("running: warnings = %v, want %v", got, want)
	}
	if !strings.Contains(r.Warnings[1].Message, "version v0.4.0") || strings.Contains(r.Warnings[1].Message, "may still") {
		t.Errorf("running: process warning = %q", r.Warnings[1].Message)
	}

	h = newHarness(t)
	path := h.install("webctl", script(noSkill, `echo '# changed' >> "$0"; `+stopped))
	r, err = h.run("webctl")
	if p := requireCode(t, err, fault.CodeConflict.String(), fault.ExitConflict); p.Fix != "p3bot doctor" {
		t.Errorf("modified: fix = %q", p.Fix)
	}
	if got := h.tool(r, "webctl"); got.Status != report.Kept || !exists(path) || !h.recorded("webctl") || slices.Contains(h.ran("webctl"), "skill_list") {
		t.Errorf("modified: webctl = %+v, ran %v", got, h.ran("webctl"))
	}
}

// Another run changing the record before the removal is a retryable failure,
// not a file kept by rule.
func TestRecordChangedBeforeRemoval(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	rec := h.store.File("tk")
	path := h.install("tk", script(`sed -i 's/2026-12-06T09/2026-12-06T10/' '`+rec+`'`, stopped))
	r, err := h.run("tk")
	p := requireCode(t, err, fault.CodeConflict.String(), fault.ExitConflict)
	if !strings.HasPrefix(p.Fix, "retry: p3bot uninstall tk") || h.tool(r, "tk").Status != report.Failed || !exists(path) {
		t.Errorf("tk = %+v, fix %q", h.tool(r, "tk"), p.Fix)
	}
}

// Work on a module that outlasts its timeout is TIMEOUT, and nothing is
// removed: here once waiting for a held state lock, and once for a probe
// that never answers.
func TestModuleTimeout(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.timeout = 200 * time.Millisecond
	kagi := h.install("kagi", script(noSkill, stopped))
	lock, err := h.store.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r, err := h.run("kagi")
	if time.Since(start) > 5*time.Second {
		t.Errorf("held lock: took %s", time.Since(start))
	}
	if rerr := lock.Release(); rerr != nil {
		t.Fatal(rerr)
	}
	p := requireCode(t, err, codes.Timeout.String(), 75)
	if p.Fix != "retry: p3bot uninstall kagi" || h.tool(r, "kagi").Status != report.Failed || !exists(kagi) || !h.recorded("kagi") {
		t.Errorf("held lock: kagi = %+v", h.tool(r, "kagi"))
	}

	h.force = true
	tkv := h.install("tkv", script(noSkill, "sleep 30"))
	start = time.Now()
	r, err = h.run("tkv")
	requireCode(t, err, codes.Timeout.String(), 75)
	if time.Since(start) > 5*time.Second || !exists(tkv) || len(r.Warnings) > 0 {
		t.Errorf("hung probe: took %s, kept %v, warnings %+v", time.Since(start), exists(tkv), r.Warnings)
	}
}

// TestManifestUnreadable covers the guard for a recorded manifest p3bot
// cannot parse: whether the binary has a skill or background process is
// unknown, so it is refused, and --force removes it with both warnings.
func TestManifestUnreadable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	webctl := h.install("webctl", script(noSkill, stopped))
	tool, _ := index.Lookup("webctl")
	rec, err := h.store.Read(tool)
	if err != nil || rec == nil {
		t.Fatalf("Read = %+v, %v", rec, err)
	}
	rec.Installed.Manifest = "schema: [unterminated"
	if err := h.store.Write(*rec); err != nil {
		t.Fatal(err)
	}

	r, err := h.run("webctl")
	requireCode(t, err, codes.ManifestInvalid.String(), 1)
	if got := h.tool(r, "webctl"); got.Status != report.Failed || !exists(webctl) || !h.recorded("webctl") || h.ran("webctl") != nil {
		t.Errorf("refused: webctl = %+v, file kept %v, ran %v", got, exists(webctl), h.ran("webctl"))
	}

	h.force = true
	r, err = h.run("webctl")
	if err != nil || exists(webctl) || h.recorded("webctl") || h.tool(r, "webctl").Status != report.Removed {
		t.Fatalf("--force: %+v, %v", r.Tools, err)
	}
	if !reflect.DeepEqual(warningCodes(r), []string{codes.ProcessRemains, codes.SkillRemains}) {
		t.Errorf("warnings = %+v", r.Warnings)
	}
	for _, w := range r.Warnings {
		if w.Message == "" || w.Fix == "" {
			t.Errorf("warning lacks a message or fix: %+v", w)
		}
	}
}

// TestRemoveFails covers a binary that cannot be deleted: the run reports
// PERMISSION_DENIED naming the directory, and the record is kept.
func TestRemoveFails(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root can unlink in a read-only directory")
	}
	h := newHarness(t)
	// kagi has no skill or service, so nothing runs while the bin dir is
	// read-only and the removal itself is what fails.
	kagi := h.install("kagi", script(noSkill, stopped))
	if err := os.Chmod(h.bin, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chmod(h.bin, 0o755); err != nil {
			t.Error(err)
		}
	})

	r, err := h.run("kagi")
	p := requireCode(t, err, fault.CodePermissionDenied.String(), 4)
	if !strings.Contains(p.Fix, h.bin) {
		t.Errorf("fix %q does not name %s", p.Fix, h.bin)
	}
	if h.tool(r, "kagi").Status != report.Failed || !exists(kagi) || !h.recorded("kagi") {
		t.Errorf("kagi = %+v, file kept %v, recorded %v", h.tool(r, "kagi"), exists(kagi), h.recorded("kagi"))
	}
}

// With no home directory, uninstall still names the data it can resolve. Its
// fix is not a rerun, which would find no record to name the rest from.
func TestKeptDataHomeUnknown(t *testing.T) {
	t.Parallel()
	for _, gone := range []bool{false, true} {
		h := newHarness(t)
		path := h.install("kagi", script(noSkill, stopped))
		tool, _ := index.Lookup("kagi")
		rec, err := h.store.Read(tool)
		if err != nil || rec == nil {
			t.Fatalf("Read = %v, %v", rec, err)
		}
		known := filepath.Join(h.data, "tk")
		rec.Installed.Manifest += "data: paths: [\"~/.kagi\", \"" + known + "\"]\n"
		if err := h.store.Write(*rec); err != nil {
			t.Fatal(err)
		}
		if gone {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		r, err := h.run("kagi")
		if err != nil {
			t.Fatalf("gone %v: %v", gone, err)
		}
		if got := h.tool(r, "kagi").KeptData; !slices.Equal(got, []string{known}) {
			t.Errorf("gone %v: kept data = %q, want %q", gone, got, known)
		}
		i := slices.IndexFunc(r.Warnings, func(w fault.WarningPayload) bool { return w.Code == codes.HomeUnknown.String() })
		if i < 0 {
			t.Fatalf("gone %v: warnings = %+v, want HOME_UNKNOWN", gone, r.Warnings)
		}
		if w := r.Warnings[i]; w.Message == "" || !strings.Contains(w.Fix, "p3bot get kagi") || strings.Contains(w.Fix, "rerun") {
			t.Errorf("gone %v: warning = %+v", gone, w)
		}
	}
}

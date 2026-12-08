package update_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/report"
	"github.com/p3bot/p3bot/internal/txn"
	"github.com/p3bot/p3bot/internal/update"
)

const (
	tkMod   = "github.com/p3bot/tk"
	kagiMod = "github.com/p3bot/kagi"
	selfMod = "github.com/p3bot/p3bot"
	// tkCUE gives tk a skill and tkv a background process.
	tkCUE = `schema: 1
platforms: ["linux/amd64"]
binaries: {
	tk: {package: "./cmd/tk", skill: true}
	tkv: {package: "./cmd/tkv", service: {probe: ["tkv", "status"], stop: ["tkv", "stop"]}}
}
`
	tkPlainCUE = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: {\n\ttk: {package: \"./cmd/tk\"}\n\ttkv: {package: \"./cmd/tkv\"}\n}\n"
	tkOnlyCUE  = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: tk: {package: \"./cmd/tk\"}\n"
	kagiCUE    = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: kagi: {package: \".\"}\n"
	selfCUE    = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: p3bot: {package: \"./cmd/p3bot\"}\n"
	upstream   = "go: github.com/p3bot/tk@latest: Get \"https://proxy.golang.org/github.com/p3bot/tk/@v/list\": dial tcp: lookup proxy.golang.org: no such host\n"
	pseudo     = "v0.4.1-0.20261201000000-abcdefabcdef"
)

// Probe replies of a fake tool.
const (
	stopped = `echo '{"running":false}'`
	running = `echo '{"running":true,"version":"v0.4.0"}'`
	broken  = `echo 'cannot reach daemon' >&2; exit 3`
)

type harness struct {
	t     *testing.T
	root  string
	bin   string
	store record.Store
	g     *gotooltest.Go
	path  string
	force bool
	pin   time.Duration
	exec  func(path string, h update.Handoff) error
	hand  *update.Handoff
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{t: t, root: root, bin: filepath.Join(root, "bin")}
	h.store = record.Store{Dir: filepath.Join(root, "state"), BinDir: h.bin}
	h.g = gotooltest.NewRules(t, gotooltest.Response{Exit: 1, Stderr: "go: unexpected command\n"})
	h.path = h.bin
	return h
}

// publish makes version of path, with manifest cue, the answer to go mod
// download and go install. An empty cue publishes a version with no
// p3bot.cue.
func (h *harness) publish(path, version, cue string) {
	h.t.Helper()
	dir := filepath.Join(h.root, "modcache", strings.ReplaceAll(path, "/", "_")+"@"+version)
	if cue != "" {
		write(h.t, filepath.Join(dir, "p3bot.cue"), []byte(cue))
	}
	gomod := filepath.Join(dir, "go.mod")
	write(h.t, gomod, []byte("module "+path+"\n\ngo 1.27.1\n"))
	out, err := json.Marshal(map[string]string{"Path": path, "Version": version, "Dir": dir, "GoMod": gomod})
	if err != nil {
		h.t.Fatal(err)
	}
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "mod", Module: path, Response: gotooltest.Response{Stdout: string(out)}})
	if cue == "" {
		return
	}
	m, err := manifest.Parse([]byte(cue))
	if err != nil {
		h.t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, bin := range m.Binaries {
		pkg := path + strings.TrimPrefix(bin.Package, ".")
		files[pkg[strings.LastIndex(pkg, "/")+1:]] = binfotest.Exe(h.t,
			binfo.Info{Package: pkg, Module: path, Version: version, Sum: "h1:x=", GoVersion: "go1.27.3"}, "")
	}
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "install", Module: path, Response: gotooltest.Response{Files: files}})
}

// latest makes version the answer to go list for path@latest.
func (h *harness) latest(path, version string) {
	h.t.Helper()
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "list", Module: path, Response: gotooltest.Response{Stdout: `{"Path":"` + path + `","Version":"` + version + `"}`}})
}

func (h *harness) fail(cmd, path, stderr string) {
	h.g.Answer(h.t, gotooltest.Rule{Cmd: cmd, Module: path, Response: gotooltest.Response{Exit: 1, Stderr: stderr}})
}

// script is a fake tool that logs each run to <name>.ran beside it and
// answers its status probe with status.
func script(status string) []byte {
	return []byte(`#!/bin/sh
d=$(dirname "$0"); n=$(basename "$0")
printf '%s\n' "$*" >> "$d/$n.ran"
case "$*" in
status) ` + status + ` ;;
*) echo "unexpected: $*" >&2; exit 1 ;;
esac
`)
}

// place puts body in the bin dir as name and records it at version, built
// from cue.
func (h *harness) place(name, version, cue string, body []byte) string {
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
	if err := h.store.Write(record.Record{Tool: name, Module: tool.Module, Path: path, Installed: &record.Build{
		Package: tool.Module + "/cmd/" + name, Version: version, SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: cue,
	}}); err != nil {
		h.t.Fatal(err)
	}
	return path
}

// placeTK records tk and tkv at version from tkCUE, with tkv answering its
// probe with status.
func (h *harness) placeTK(version, status string) {
	h.t.Helper()
	h.place("tk", version, tkCUE, []byte("tk "+version))
	h.place("tkv", version, tkCUE, script(status))
}

func (h *harness) updater() update.Updater {
	runner := gotool.Runner{Env: []string{"PATH=" + h.g.Path(), "TMPDIR=" + h.root}}
	return update.Updater{
		Engine: txn.Engine{Store: h.store, Runner: runner, GOOS: "linux", GOARCH: "amd64",
			Now: func() time.Time { return time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC) }},
		Probe:   probe.Runner{Env: []string{"PATH=/usr/bin:/bin"}},
		Latest:  runner.Latest,
		PATH:    h.path,
		Home:    filepath.Join(h.root, "home"),
		Force:   h.force,
		Timeout: h.pin,
		Exec:    h.exec,
		Handoff: h.hand,
	}
}

func (h *harness) run(args ...string) (report.Report, error) {
	h.t.Helper()
	req, err := update.Parse(args)
	if err != nil {
		h.t.Fatalf("Parse(%q) = %v", args, err)
	}
	r, handedOff := h.updater().Run(context.Background(), req)
	if handedOff {
		h.t.Fatalf("update %q handed off unexpectedly", args)
	}
	return r, r.Err(func(tools []string) string { return "p3bot update " + strings.Join(tools, " ") }, nil)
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

func (h *harness) record(name string) *record.Record {
	h.t.Helper()
	tool, _ := index.Lookup(name)
	r, err := h.store.Read(tool)
	if err != nil {
		h.t.Fatal(err)
	}
	return r
}

func (h *harness) version(name string) string {
	h.t.Helper()
	if r := h.record(name); r != nil && r.Installed != nil {
		return r.Installed.Version
	}
	return ""
}

// calls returns the fake go's runs whose command is cmd.
func (h *harness) calls(cmd string) []string {
	var out []string
	for _, c := range h.g.Calls(h.t) {
		if strings.HasPrefix(c, cmd+" ") {
			out = append(out, c)
		}
	}
	return out
}

// tkvRan returns the commands tkv's fake binary ran.
func (h *harness) tkvRan() []string {
	b, err := os.ReadFile(filepath.Join(h.bin, "tkv.ran"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (h *harness) unchanged(paths map[string][]byte) {
	h.t.Helper()
	for path, want := range paths {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != string(want) {
			h.t.Errorf("%s changed: %v", path, err)
		}
	}
}

func (h *harness) snapshot(names ...string) map[string][]byte {
	h.t.Helper()
	out := map[string][]byte{}
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(h.bin, n))
		if err != nil {
			h.t.Fatal(err)
		}
		out[filepath.Join(h.bin, n)] = b
	}
	return out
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

func TestTarget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                string
		recorded, available string
		pinned              bool
		want                string
	}{
		{"newer latest", "v0.3.0", "v0.4.0", false, "v0.4.0"},
		{"same latest", "v0.4.0", "v0.4.0", false, "v0.4.0"},
		{"older latest never downgrades", "v0.5.0", "v0.4.0", false, "v0.5.0"},
		{"pseudo-version ahead of the latest tag stays", pseudo, "v0.4.0", false, pseudo},
		{"tag ahead of a pseudo-version", "v0.4.1-0.20261101000000-abcdefabcdef", "v0.4.1", false, "v0.4.1"},
		{"newer pseudo-version as latest", "v0.4.0", pseudo, false, pseudo},
		{"pin moves down", "v0.5.0", "v0.3.0", true, "v0.3.0"},
		{"pin moves up", "v0.3.0", "v0.5.0", true, "v0.5.0"},
		{"pin equal to recorded", "v0.4.0", "v0.4.0", true, "v0.4.0"},
		{"pin below a pseudo-version", pseudo, "v0.4.0", true, "v0.4.0"},
	}
	for _, tt := range tests {
		if got := update.Target(tt.recorded, tt.available, tt.pinned); got != tt.want {
			t.Errorf("%s: Target(%s, %s, %v) = %s, want %s", tt.name, tt.recorded, tt.available, tt.pinned, got, tt.want)
		}
	}
}

func TestParse(t *testing.T) {
	t.Parallel()
	req, err := update.Parse(nil)
	if err != nil || !req.All() || !req.Includes("p3bot") || !req.Includes("tk") {
		t.Errorf("no names = %+v, %v; want every recorded tool", req, err)
	}
	_, err = update.Parse([]string{"tk", "nosuchtool"})
	if p := requireCode(t, err, fault.CodeNotFound.String(), 3); !reflect.DeepEqual(p.ValidValues, index.Names()) {
		t.Errorf("valid values = %v", p.ValidValues)
	}
	_, err = update.Parse([]string{"tk@v1", "tkv@v2"})
	if p := requireCode(t, err, fault.CodeInvalidArgument.String(), 2); !strings.Contains(p.Fix, "p3bot update tk@v1 tkv@v1") {
		t.Errorf("fix = %q", p.Fix)
	}
	req, err = update.Parse([]string{"tk@v1", "tkv"})
	if err != nil || req.Includes("p3bot") || !req.Includes("tkv") {
		t.Errorf("tk@v1 tkv = %+v, %v", req, err)
	}
}

// An unknown name fails before any tool changes.
func TestUnknownNameChangesNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.3.0", stopped)
	h.publish(tkMod, "v0.4.0", tkCUE)
	h.latest(tkMod, "v0.4.0")
	if _, err := update.Parse([]string{"tk", "nosuchtool"}); err == nil {
		t.Fatal("Parse accepted an unknown tool")
	}
	if h.g.Ran() || h.version("tk") != "v0.3.0" {
		t.Error("work ran before the names were validated")
	}
}

func TestMovesInstalledSiblings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.3.0", stopped)
	h.publish(tkMod, "v0.4.0", tkCUE)
	h.latest(tkMod, "v0.4.0")
	r, err := h.run("tk")
	if err != nil {
		t.Fatal(err)
	}
	want := []report.Tool{
		{Name: "tk", Status: report.Updated, Version: "v0.4.0", Path: filepath.Join(h.bin, "tk"), Next: []report.Next{report.SkillHint("tk")}},
		{Name: "tkv", Status: report.Updated, Version: "v0.4.0", Path: filepath.Join(h.bin, "tkv")},
	}
	if !reflect.DeepEqual(r.Tools, want) {
		t.Errorf("tools = %+v\nwant %+v", r.Tools, want)
	}
	if b := h.calls("install"); len(b) != 1 || !strings.Contains(b[0], tkMod+"/cmd/tk@v0.4.0") || !strings.Contains(b[0], tkMod+"/cmd/tkv@v0.4.0") {
		t.Errorf("builds = %q, want one build of both binaries", b)
	}
	if h.version("tk") != "v0.4.0" || h.version("tkv") != "v0.4.0" {
		t.Errorf("records at %s and %s, want both v0.4.0", h.version("tk"), h.version("tkv"))
	}
	if ran := h.tkvRan(); !reflect.DeepEqual(ran, []string{"status"}) {
		t.Errorf("tkv ran %q, want its recorded probe once", ran)
	}
}

func TestAbsentSiblingIsNotInstalled(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.place("tk", "v0.3.0", tkCUE, []byte("tk"))
	h.publish(tkMod, "v0.4.0", tkCUE)
	h.latest(tkMod, "v0.4.0")
	r, err := h.run("tk")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != 1 || h.tool(r, "tk").Status != report.Updated {
		t.Errorf("tools = %+v, want tk updated alone", r.Tools)
	}
	if _, err := os.Stat(filepath.Join(h.bin, "tkv")); !errors.Is(err, os.ErrNotExist) || h.record("tkv") != nil {
		t.Error("update installed the absent sibling tkv")
	}
}

func TestPseudoVersionStays(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK(pseudo, running)
	h.latest(tkMod, "v0.4.0")
	r, err := h.run("tk")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "tk"); got.Status != report.Existing || got.Version != pseudo || got.Next != nil {
		t.Errorf("tk = %+v, want existing at %s with no hint", got, pseudo)
	}
	if len(h.calls("mod"))+len(h.calls("install")) != 0 || h.tkvRan() != nil {
		t.Errorf("an update with nothing newer downloaded, built, or probed: %q", h.g.Calls(t))
	}
}

func TestPinMovesDown(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.4.0", stopped)
	h.publish(tkMod, "v0.3.0", tkCUE)
	r, err := h.run("tk@v0.3.0")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "tk"); got.Status != report.Updated || got.Version != "v0.3.0" {
		t.Errorf("tk = %+v, want updated to v0.3.0", got)
	}
	if h.version("tk") != "v0.3.0" || h.version("tkv") != "v0.3.0" {
		t.Error("the pin did not move both siblings down")
	}
	if len(h.calls("list")) != 0 {
		t.Error("a pinned update looked up the latest version")
	}
}

// A pin equal to the recorded version is existing with nothing asked of go,
// even while a newer tag exists.
func TestPinEqualToRecordedIsExisting(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.4.0", running)
	h.publish(tkMod, "v0.5.0", tkCUE)
	h.latest(tkMod, "v0.5.0")
	r, err := h.run("tk@v0.4.0")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "tk"); got.Status != report.Existing || got.Version != "v0.4.0" || got.Next != nil {
		t.Errorf("tk = %+v, want existing v0.4.0 with no skill hint", got)
	}
	if h.g.Ran() {
		t.Errorf("go ran: %q", h.g.Calls(t))
	}
}

func TestPinsCombine(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.3.0", stopped)
	h.publish(tkMod, "v0.4.0", tkCUE)
	if _, err := h.run("tk@v0.4.0", "tkv"); err != nil {
		t.Fatal(err)
	}
	if b := h.calls("install"); len(b) != 1 || !strings.Contains(b[0], "@v0.4.0") {
		t.Errorf("builds = %q, want one build at v0.4.0", b)
	}
}

// A modified sibling blocks its module, with or without --force, and is
// never executed.
func TestModifiedSiblingBlocks(t *testing.T) {
	t.Parallel()
	for _, force := range []bool{false, true} {
		h := newHarness(t)
		h.force = force
		h.placeTK("v0.3.0", running)
		write(t, filepath.Join(h.bin, "tkv"), script(running)[:40])
		h.publish(tkMod, "v0.4.0", tkCUE)
		h.latest(tkMod, "v0.4.0")
		before := h.snapshot("tk", "tkv")
		r, err := h.run("tk")
		p := requireCode(t, err, fault.CodeConflict.String(), 5)
		if !strings.Contains(p.Message, "tkv") || p.Fix != "p3bot doctor" {
			t.Errorf("force %v: error = %+v", force, p)
		}
		if got := h.tool(r, "tk"); got.Status != report.Failed {
			t.Errorf("force %v: tk = %+v", force, got)
		}
		h.unchanged(before)
		if h.tkvRan() != nil || h.g.Ran() {
			t.Errorf("force %v: the modified tkv ran (%q) or go ran (%q)", force, h.tkvRan(), h.g.Calls(t))
		}
	}
}

// Package paths come from the target version's manifest, and the new
// record carries that package and manifest.
func TestPackageMovesWithVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.place("tk", "v0.3.0", tkOnlyCUE, []byte("tk"))
	moved := "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: tk: {package: \"./tools/tk\"}\n"
	h.publish(tkMod, "v0.4.0", moved)
	h.latest(tkMod, "v0.4.0")
	if _, err := h.run("tk"); err != nil {
		t.Fatal(err)
	}
	if b := h.calls("install"); len(b) != 1 || !strings.Contains(b[0], tkMod+"/tools/tk@v0.4.0") {
		t.Errorf("builds = %q, want the moved package", b)
	}
	if rec := h.record("tk"); rec.Installed.Package != tkMod+"/tools/tk" || rec.Installed.Manifest != moved {
		t.Errorf("record = %+v", rec.Installed)
	}
}

func TestPinWithoutManifest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.4.0", stopped)
	h.publish(tkMod, "v0.1.0", "")
	before := h.snapshot("tk", "tkv")
	_, err := h.run("tk@v0.1.0")
	requireCode(t, err, codes.ManifestMissing.String(), 3)
	h.unchanged(before)
	if h.version("tk") != "v0.4.0" {
		t.Error("the record changed")
	}
}

func TestPinNotFound(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.4.0", stopped)
	h.fail("mod", tkMod, "go: github.com/p3bot/tk@v9.9.9: invalid version: unknown revision v9.9.9\n")
	_, err := h.run("tk@v9.9.9")
	requireCode(t, err, fault.CodeNotFound.String(), 3)
}

func TestNotRecorded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	_, err := h.run("kagi")
	if p := requireCode(t, err, fault.CodeNotFound.String(), 3); p.Fix != "p3bot install kagi" {
		t.Errorf("fix = %q", p.Fix)
	}
}

// A failed lookup is never existing.
func TestLookupFailureIsTransient(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.4.0", stopped)
	h.fail("list", tkMod, upstream)
	r, err := h.run("tk")
	requireCode(t, err, fault.CodeUpstreamError.String(), 75)
	if got := h.tool(r, "tk"); got.Status != report.Failed {
		t.Errorf("tk = %+v, want failed", got)
	}
}

func TestRestoresMissingAtNewerVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.place("tk", "v0.4.0", tkPlainCUE, []byte("tk"))
	h.place("tkv", "v0.4.0", tkPlainCUE, []byte("tkv"))
	if err := os.Remove(filepath.Join(h.bin, "tk")); err != nil {
		t.Fatal(err)
	}
	h.publish(tkMod, "v0.5.0", tkPlainCUE)
	h.latest(tkMod, "v0.5.0")
	r, err := h.run("tk")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "tk"); got.Status != report.Updated || got.Version != "v0.5.0" {
		t.Errorf("tk = %+v", got)
	}
	if h.version("tk") != "v0.5.0" || h.version("tkv") != "v0.5.0" {
		t.Error("siblings are not on one version")
	}
}

// With nothing newer, only the missing binary is rebuilt, at the recorded
// version, and its present sibling is neither built nor probed.
func TestRestoresMissingAtRecordedVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.4.0", running)
	if err := os.Remove(filepath.Join(h.bin, "tk")); err != nil {
		t.Fatal(err)
	}
	h.publish(tkMod, "v0.4.0", tkCUE)
	h.latest(tkMod, "v0.4.0")
	before := h.snapshot("tkv")
	r, err := h.run("tk")
	if err != nil {
		t.Fatal(err)
	}
	want := []report.Tool{{Name: "tk", Status: report.Updated, Version: "v0.4.0", Path: filepath.Join(h.bin, "tk"), Next: []report.Next{report.SkillHint("tk")}}}
	if !reflect.DeepEqual(r.Tools, want) {
		t.Errorf("tools = %+v\nwant %+v", r.Tools, want)
	}
	if b := h.calls("install"); len(b) != 1 || strings.Contains(b[0], "cmd/tkv") {
		t.Errorf("builds = %q, want tk alone", b)
	}
	h.unchanged(before)
	if h.tkvRan() != nil {
		t.Error("tkv was probed though it does not change")
	}
	if h.version("tk") != "v0.4.0" || h.version("tkv") != "v0.4.0" {
		t.Error("siblings are not on one version")
	}
}

func TestMissingServiceSibling(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.4.0", stopped)
	if err := os.Remove(filepath.Join(h.bin, "tkv")); err != nil {
		t.Fatal(err)
	}
	h.publish(tkMod, "v0.4.0", tkCUE)
	h.latest(tkMod, "v0.4.0")
	_, err := h.run("tk")
	if p := requireCode(t, err, codes.ServiceCheckFailed.String(), 1); !strings.Contains(p.Fix, "--force") {
		t.Errorf("fix = %q", p.Fix)
	}
	if _, err := os.Stat(filepath.Join(h.bin, "tkv")); !errors.Is(err, os.ErrNotExist) {
		t.Error("tkv was restored without --force")
	}

	h.force = true
	r, err := h.run("tk")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "tkv"); got.Status != report.Updated || got.Version != "v0.4.0" {
		t.Errorf("tkv = %+v, want restored", got)
	}
	if got := h.tool(r, "tk"); got.Status != report.Existing {
		t.Errorf("tk = %+v, want existing", got)
	}
	if !slices.Contains(warningCodes(r), codes.ProcessRemains) {
		t.Errorf("warnings = %v, want %s", warningCodes(r), codes.ProcessRemains)
	}
}

func TestUndeclaredRecordedBinary(t *testing.T) {
	t.Parallel()
	for _, force := range []bool{false, true} {
		h := newHarness(t)
		h.force = force
		h.placeTK("v0.3.0", stopped)
		h.publish(tkMod, "v0.4.0", tkOnlyCUE)
		h.latest(tkMod, "v0.4.0")
		before := h.snapshot("tk", "tkv")
		_, err := h.run("tk")
		if p := requireCode(t, err, fault.CodeConflict.String(), 5); !strings.Contains(p.Fix, "p3bot uninstall tkv") {
			t.Errorf("force %v: fix = %q", force, p.Fix)
		}
		h.unchanged(before)
		if len(h.calls("install")) != 0 || h.version("tkv") != "v0.3.0" {
			t.Errorf("force %v: something was built or recorded", force)
		}
	}
}

func TestRunningService(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.3.0", running)
	h.publish(tkMod, "v0.4.0", tkCUE)
	h.latest(tkMod, "v0.4.0")
	before := h.snapshot("tk", "tkv")
	r, err := h.run("tk")
	if p := requireCode(t, err, fault.CodeConflict.String(), 5); !strings.Contains(p.Fix, "tkv stop") || !strings.Contains(p.Fix, "--force") {
		t.Errorf("fix = %q", p.Fix)
	}
	if got := h.tool(r, "tk"); got.Status != report.Failed {
		t.Errorf("tk = %+v", got)
	}
	h.unchanged(before)

	h.force = true
	r, err = h.run("tk")
	if err != nil {
		t.Fatal(err)
	}
	if h.tool(r, "tk").Status != report.Updated || h.tool(r, "tkv").Status != report.Updated {
		t.Errorf("tools = %+v", r.Tools)
	}
	if !slices.Contains(warningCodes(r), codes.ProcessRemains) {
		t.Errorf("warnings = %v", warningCodes(r))
	}
}

func TestProbeFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.3.0", broken)
	h.publish(tkMod, "v0.4.0", tkCUE)
	h.latest(tkMod, "v0.4.0")
	_, err := h.run("tk")
	requireCode(t, err, codes.ServiceCheckFailed.String(), 1)
	if h.version("tk") != "v0.3.0" {
		t.Error("tk changed after a failed probe")
	}
}

// The probe and the stop command come from the recorded manifest, which
// describes the binary on disk, never from the target's.
func TestRecordedProbeIsUsed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.placeTK("v0.3.0", running)
	h.publish(tkMod, "v0.4.0", strings.ReplaceAll(strings.ReplaceAll(tkCUE, `"status"`, `"health"`), `"stop"`, `"halt"`))
	h.latest(tkMod, "v0.4.0")
	_, err := h.run("tk")
	if p := requireCode(t, err, fault.CodeConflict.String(), 5); !strings.Contains(p.Fix, "tkv stop") || strings.Contains(p.Fix, "halt") {
		t.Errorf("fix = %q, want the recorded stop command", p.Fix)
	}
	if ran := h.tkvRan(); !reflect.DeepEqual(ran, []string{"status"}) {
		t.Errorf("tkv ran %q, want the recorded probe", ran)
	}
}

func TestPathCheckAfterCommit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.place("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	h.publish(kagiMod, "v1.1.0", kagiCUE)
	h.latest(kagiMod, "v1.1.0")
	h.path = filepath.Join(h.root, "elsewhere")
	r, err := h.run("kagi")
	requireCode(t, err, codes.NotOnPath.String(), 78)
	if got := h.tool(r, "kagi"); got.Status != report.Updated || h.version("kagi") != "v1.1.0" {
		t.Errorf("kagi = %+v, want updated and kept", got)
	}
}

// A pinned update that times out names that pin, quoted when the query is
// a shell metacharacter, and a forced run repeats --force.
func TestTimeoutKeepsPin(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.place("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	h.publish(kagiMod, "v1.1.0", kagiCUE)
	h.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: kagiMod, Response: gotooltest.Response{Hang: true}})
	h.pin = 300 * time.Millisecond
	h.force = true
	_, err := h.run("kagi@<v1.2.0")
	p := requireCode(t, err, codes.Timeout.String(), 75)
	if !strings.Contains(p.Fix, "p3bot update 'kagi@<v1.2.0'") || !strings.HasSuffix(p.Fix, "--force") {
		t.Errorf("fix = %q, want the quoted pin and one --force", p.Fix)
	}
}

func TestTimeout(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.place("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	h.publish(kagiMod, "v1.1.0", kagiCUE)
	h.latest(kagiMod, "v1.1.0")
	h.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: kagiMod, Response: gotooltest.Response{Hang: true}})
	h.pin = 300 * time.Millisecond
	_, err := h.run("kagi")
	if p := requireCode(t, err, codes.Timeout.String(), 75); !strings.HasPrefix(p.Fix, "retry with a longer --timeout: p3bot update kagi --timeout") {
		t.Errorf("fix = %q", p.Fix)
	}
	if h.version("kagi") != "v1.0.0" {
		t.Error("kagi changed")
	}
	if m, _ := filepath.Glob(filepath.Join(h.bin, ".p3bot-staging-*")); len(m) > 0 {
		t.Errorf("staging left: %v", m)
	}
}

// A change a crash left in flight is settled first, so the retry completes
// that update and reports it as this run's. The staged binary survived, so
// settling finishes it and nothing is built.
func TestRetryAfterCrash(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	path := h.place("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	old := h.record("kagi")
	staging := filepath.Join(h.bin, ".p3bot-staging-crashed")
	write(t, filepath.Join(staging, "kagi"), []byte("new kagi"))
	sum, _, _ := record.HashFile(filepath.Join(staging, "kagi"))
	rec := *old
	rec.Pending = &record.Pending{Build: record.Build{Package: kagiMod, Version: "v1.1.0", SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: old.Installed.InstalledAt, Manifest: kagiCUE}, Staging: filepath.Join(staging, "kagi"),
		PreviousSHA256: old.Installed.SHA256, Binaries: []string{"kagi"}}
	if err := h.store.Write(rec); err != nil {
		t.Fatal(err)
	}
	h.publish(kagiMod, "v1.1.0", kagiCUE)
	h.latest(kagiMod, "v1.1.0")
	r, err := h.run("kagi")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "kagi"); got.Status != report.Updated || got.Version != "v1.1.0" {
		t.Errorf("kagi = %+v, want updated to the settled version", got)
	}
	if len(h.calls("install")) != 0 {
		t.Errorf("builds = %q", h.calls("install"))
	}
	if rec := h.record("kagi"); rec.Pending != nil || rec.Installed.Version != "v1.1.0" {
		t.Errorf("record = %+v", rec)
	}
	if b, _ := os.ReadFile(path); string(b) != "new kagi" {
		t.Errorf("%s holds %q, want the staged binary", path, b)
	}
}

func TestUnmanagedSelf(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.place("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	h.publish(kagiMod, "v1.1.0", kagiCUE)
	h.latest(kagiMod, "v1.1.0")
	r, err := h.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != 2 || r.Tools[0].Name != "p3bot" || r.Tools[1].Name != "kagi" {
		t.Fatalf("tools = %+v, want p3bot then kagi", r.Tools)
	}
	self := r.Tools[0]
	if self.Status != report.Unmanaged || self.Err != nil || len(self.Next) != 1 || self.Next[0].Command != "p3bot install p3bot" {
		t.Errorf("p3bot = %+v", self)
	}
	if r.Tools[1].Status != report.Updated {
		t.Errorf("kagi = %+v", r.Tools[1])
	}
}

// selfHarness records p3bot at from and kagi at v1.0.0, with p3bot v0.2.0
// and kagi v1.1.0 published as latest.
func selfHarness(t *testing.T, from string) *harness {
	t.Helper()
	h := newHarness(t)
	h.place("p3bot", from, selfCUE, []byte("p3bot "+from))
	h.place("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	h.publish(selfMod, "v0.2.0", selfCUE)
	h.latest(selfMod, "v0.2.0")
	h.publish(kagiMod, "v1.1.0", kagiCUE)
	h.latest(kagiMod, "v1.1.0")
	return h
}

// A self-update to a newer p3bot commits p3bot first, whatever the argument
// order, and hands the rest to it before changing anything else.
func TestSelfUpdateHandsOff(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.1.0")
	var gotPath string
	var gotSelf report.Tool
	h.exec = func(path string, ho update.Handoff) error {
		gotPath, gotSelf = path, ho.Self
		return nil
	}
	req, _ := update.Parse([]string{"kagi", "p3bot"})
	r, handedOff := h.updater().Run(context.Background(), req)
	if !handedOff || len(r.Tools) != 0 {
		t.Fatalf("Run = %+v, %v; want a hand-off", r, handedOff)
	}
	self := filepath.Join(h.bin, "p3bot")
	if gotPath != self || gotSelf.Status != report.Updated || gotSelf.Version != "v0.2.0" || gotSelf.Path != self {
		t.Errorf("exec(%s, %+v)", gotPath, gotSelf)
	}
	if h.version("p3bot") != "v0.2.0" || h.version("kagi") != "v1.0.0" {
		t.Errorf("p3bot at %s, kagi at %s; want p3bot committed and kagi untouched", h.version("p3bot"), h.version("kagi"))
	}
	for _, c := range h.g.Calls(t) {
		if strings.Contains(c, kagiMod) {
			t.Errorf("the old p3bot worked on kagi: %q", c)
		}
	}
}

// With a hand-off result, p3bot is not updated again, and its result leads.
func TestHandedOffRun(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.2.0")
	self := report.Tool{Name: "p3bot", Status: report.Updated, Version: "v0.2.0", Path: filepath.Join(h.bin, "p3bot")}
	warning := fault.WarningPayload{Code: codes.ProcessRemains, Message: "p3bot's process runs the old version", Fix: "restart it"}
	h.hand = &update.Handoff{Self: self, Warnings: []fault.WarningPayload{warning}}
	h.exec = func(string, update.Handoff) error {
		t.Error("a handed-off run handed off again")
		return nil
	}
	r, err := h.run()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Tools) != 2 || !reflect.DeepEqual(r.Tools[0], self) || r.Tools[1].Name != "kagi" || r.Tools[1].Status != report.Updated {
		t.Errorf("tools = %+v", r.Tools)
	}
	if len(r.Warnings) == 0 || !reflect.DeepEqual(r.Warnings[0], warning) {
		t.Errorf("warnings = %+v, want the handed-off warning first", r.Warnings)
	}
	for _, c := range h.g.Calls(t) {
		if strings.Contains(c, selfMod) {
			t.Errorf("p3bot was updated again: %q", c)
		}
	}
}

func TestSelfPinOlderDoesNotHandOff(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.2.0")
	h.publish(selfMod, "v0.1.0", selfCUE)
	h.exec = func(string, update.Handoff) error {
		t.Error("an older p3bot was handed the run")
		return nil
	}
	r, err := h.run("p3bot@v0.1.0", "kagi")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "p3bot"); got.Status != report.Updated || got.Version != "v0.1.0" {
		t.Errorf("p3bot = %+v", got)
	}
	if got := h.tool(r, "kagi"); got.Status != report.Updated {
		t.Errorf("kagi = %+v", got)
	}
}

func TestSelfCurrentDoesNotHandOff(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.2.0")
	h.exec = func(string, update.Handoff) error {
		t.Error("a current p3bot handed off")
		return nil
	}
	r, err := h.run()
	if err != nil {
		t.Fatal(err)
	}
	if h.tool(r, "p3bot").Status != report.Existing || h.tool(r, "kagi").Status != report.Updated {
		t.Errorf("tools = %+v", r.Tools)
	}
}

// A failed self-update leaves the old p3bot in place, and the running one
// updates the rest and reports the failure.
func TestSelfUpdateFailure(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.1.0")
	h.fail("install", selfMod, "# github.com/p3bot/p3bot/cmd/p3bot\ncmd/p3bot/main.go:1:1: syntax error\n")
	h.exec = func(string, update.Handoff) error {
		t.Error("a failed self-update handed off")
		return nil
	}
	before := h.snapshot("p3bot")
	r, err := h.run()
	requireCode(t, err, fault.CodePartialFailure.String(), 1)
	if got := h.tool(r, "p3bot"); got.Status != report.Failed || fault.Payload(got.Err).Code != codes.BuildFailed.String() {
		t.Errorf("p3bot = %+v", got)
	}
	if h.tool(r, "kagi").Status != report.Updated {
		t.Errorf("kagi = %+v", h.tool(r, "kagi"))
	}
	h.unchanged(before)
}

func TestSelfHandOffFailureContinues(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.1.0")
	h.exec = func(string, update.Handoff) error { return errors.New("exec format error") }
	r, err := h.run()
	if err != nil {
		t.Fatal(err)
	}
	if h.tool(r, "p3bot").Status != report.Updated || h.tool(r, "kagi").Status != report.Updated {
		t.Errorf("tools = %+v", r.Tools)
	}
	if !slices.Contains(warningCodes(r), codes.HandoffFailed) {
		t.Errorf("warnings = %v", warningCodes(r))
	}
}

func TestSelfMissingIsRefused(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.1.0")
	if err := os.Remove(filepath.Join(h.bin, "p3bot")); err != nil {
		t.Fatal(err)
	}
	_, err := h.run("p3bot")
	if p := requireCode(t, err, codes.Shadowed.String(), 78); p.Fix != "p3bot install p3bot" {
		t.Errorf("fix = %q", p.Fix)
	}
	if _, err := os.Stat(filepath.Join(h.bin, "p3bot")); !errors.Is(err, os.ErrNotExist) {
		t.Error("update restored p3bot")
	}
}

// An interrupt while p3bot updates itself ends the run there: p3bot fails,
// nothing is handed on, and no further module starts.
func TestSelfUpdateInterruptedDoesNotHandOff(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.1.0")
	ctx, cancel := context.WithCancel(context.Background())
	h.exec = func(string, update.Handoff) error {
		t.Error("an interrupted run handed off")
		return nil
	}
	u := h.updater()
	u.Progress = func(msg string) {
		if strings.HasPrefix(msg, "resolving "+selfMod) {
			cancel()
		}
	}
	req, _ := update.Parse(nil)
	r, handedOff := u.Run(ctx, req)
	if handedOff {
		t.Fatal("handed off")
	}
	if got := h.tool(r, "kagi"); got.Status != report.Failed || !errors.Is(got.Err, context.Canceled) {
		t.Errorf("kagi = %+v, want not started", got)
	}
	if h.version("kagi") != "v1.0.0" {
		t.Error("kagi changed after the interrupt")
	}
}

// A sibling whose interrupted change settling finished is reported with the
// named tool, with its skill hint.
func TestRetryAfterCrashReportsSiblings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.place("tk", "v0.4.0", tkPlainCUE, []byte("tk"))
	h.place("tkv", "v0.4.0", tkPlainCUE, []byte("tkv"))
	staging := filepath.Join(h.bin, ".p3bot-staging-crashed")
	for _, name := range []string{"tk", "tkv"} {
		old := h.record(name)
		write(t, filepath.Join(staging, name), []byte("new "+name))
		sum, _, _ := record.HashFile(filepath.Join(staging, name))
		rec := *old
		rec.Pending = &record.Pending{Build: record.Build{Package: tkMod + "/cmd/" + name, Version: "v0.5.0", SHA256: sum, GoVersion: "go1.27.3",
			InstalledAt: old.Installed.InstalledAt, Manifest: tkCUE}, Staging: filepath.Join(staging, name),
			PreviousSHA256: old.Installed.SHA256, Binaries: []string{"tk", "tkv"}}
		if err := h.store.Write(rec); err != nil {
			t.Fatal(err)
		}
	}
	h.latest(tkMod, "v0.5.0")
	r, err := h.run("tkv")
	if err != nil {
		t.Fatal(err)
	}
	want := []report.Tool{
		{Name: "tkv", Status: report.Updated, Version: "v0.5.0", Path: filepath.Join(h.bin, "tkv")},
		{Name: "tk", Status: report.Updated, Version: "v0.5.0", Path: filepath.Join(h.bin, "tk"), Next: []report.Next{report.SkillHint("tk")}},
	}
	if !reflect.DeepEqual(r.Tools, want) {
		t.Errorf("tools = %+v\nwant %+v", r.Tools, want)
	}
	if len(h.calls("install"))+len(h.calls("mod")) != 0 {
		t.Errorf("go calls = %q", h.g.Calls(t))
	}
}

// A retry that finishes an interrupted self-update hands the rest to the
// newer p3bot, as the interrupted run would have.
func TestRetryAfterSelfCrashHandsOff(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.1.0")
	old := h.record("p3bot")
	staged := filepath.Join(h.bin, ".p3bot-staging-crashed", "p3bot")
	write(t, staged, []byte("p3bot v0.2.0"))
	sum, _, _ := record.HashFile(staged)
	rec := *old
	rec.Pending = &record.Pending{Build: record.Build{Package: selfMod + "/cmd/p3bot", Version: "v0.2.0", SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: old.Installed.InstalledAt, Manifest: selfCUE}, Staging: staged, PreviousSHA256: old.Installed.SHA256, Binaries: []string{"p3bot"}}
	if err := h.store.Write(rec); err != nil {
		t.Fatal(err)
	}
	var self report.Tool
	h.exec = func(_ string, ho update.Handoff) error {
		self = ho.Self
		return nil
	}
	req, _ := update.Parse(nil)
	if _, handedOff := h.updater().Run(context.Background(), req); !handedOff {
		t.Fatal("no hand-off")
	}
	if self.Status != report.Updated || self.Version != "v0.2.0" {
		t.Errorf("self = %+v", self)
	}
	if len(h.calls("install")) != 0 {
		t.Errorf("builds = %q", h.calls("install"))
	}
}

// The warnings p3bot's own update raised cross the hand-off, so the one
// report the new p3bot prints holds them: here, finishing an interrupted
// self-update whose recorded manifest this p3bot cannot read.
func TestHandOffCarriesSelfWarnings(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.1.0")
	old := h.record("p3bot")
	staged := filepath.Join(h.bin, ".p3bot-staging-crashed", "p3bot")
	write(t, staged, []byte("p3bot v0.2.0"))
	sum, _, _ := record.HashFile(staged)
	rec := *old
	rec.Pending = &record.Pending{Build: record.Build{Package: selfMod + "/cmd/p3bot", Version: "v0.2.0", SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: old.Installed.InstalledAt, Manifest: "schema: 9\n"}, Staging: staged, PreviousSHA256: old.Installed.SHA256, Binaries: []string{"p3bot"}}
	if err := h.store.Write(rec); err != nil {
		t.Fatal(err)
	}
	var handed update.Handoff
	h.exec = func(_ string, ho update.Handoff) error {
		handed = ho
		return nil
	}
	req, _ := update.Parse(nil)
	if _, handedOff := h.updater().Run(context.Background(), req); !handedOff {
		t.Fatal("no hand-off")
	}
	if len(handed.Warnings) != 1 || handed.Warnings[0].Code != codes.ManifestInvalid.String() || handed.Warnings[0].Message == "" {
		t.Errorf("hand-off warnings = %+v, want p3bot's MANIFEST_INVALID", handed.Warnings)
	}
}

// An unreadable recorded manifest refuses without --force, with a fix that
// can work: updating p3bot first for a tool, never for p3bot itself.
func TestUnreadableRecordedManifest(t *testing.T) {
	t.Parallel()
	const unreadable = "schema: 9\n"
	h := newHarness(t)
	h.place("kagi", "v1.0.0", unreadable, []byte("kagi"))
	h.place("p3bot", "v0.1.0", unreadable, []byte("p3bot"))
	h.publish(kagiMod, "v1.1.0", kagiCUE)
	h.latest(kagiMod, "v1.1.0")
	h.publish(selfMod, "v0.2.0", selfCUE)
	h.latest(selfMod, "v0.2.0")
	h.exec = func(string, update.Handoff) error { return errors.New("not in this test") }

	r, _ := h.run("kagi", "p3bot")
	if p := fault.Payload(h.tool(r, "kagi").Err); p == nil || p.Code != codes.ManifestInvalid.String() || !strings.HasPrefix(p.Fix, "p3bot update p3bot") {
		t.Errorf("kagi error = %+v", p)
	}
	if p := fault.Payload(h.tool(r, "p3bot").Err); p == nil || p.Code != codes.ManifestInvalid.String() ||
		strings.Contains(p.Fix, "p3bot update p3bot,") || !strings.Contains(p.Fix, record.SelfInstall) {
		t.Errorf("p3bot error = %+v", p)
	}

	h.force = true
	r, err := h.run("kagi")
	if err != nil || h.tool(r, "kagi").Status != report.Updated || !slices.Contains(warningCodes(r), codes.ProcessRemains) {
		t.Errorf("--force: %+v, %v", r, err)
	}
}

// onRecord is a slog handler that calls fn for every record, so a test can
// act at a point the code under test logs.
type onRecord func(r slog.Record)

func (onRecord) Enabled(context.Context, slog.Level) bool { return true }
func (f onRecord) Handle(_ context.Context, r slog.Record) error {
	f(r)
	return nil
}
func (f onRecord) WithAttrs([]slog.Attr) slog.Handler { return f }
func (f onRecord) WithGroup(string) slog.Handler      { return f }

// An interrupt that lands after the new p3bot is committed, before the
// exec, ends the run: the committed p3bot stands, nothing is handed on, and
// no further module starts. Without the cancellation the exec would fail
// the test.
func TestInterruptAfterSelfCommitDoesNotHandOff(t *testing.T) {
	t.Parallel()
	h := selfHarness(t, "v0.1.0")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.exec = func(string, update.Handoff) error {
		t.Error("an interrupted run handed off")
		return nil
	}
	u := h.updater()
	u.Engine.Log = slog.New(onRecord(func(r slog.Record) {
		r.Attrs(func(a slog.Attr) bool {
			if r.Message == "change committed" && a.Key == "module" && a.Value.String() == selfMod {
				cancel()
			}
			return true
		})
	}))
	req, _ := update.Parse(nil)
	r, handedOff := u.Run(ctx, req)
	if handedOff {
		t.Fatal("handed off")
	}
	if got := h.tool(r, "p3bot"); got.Status != report.Updated || got.Version != "v0.2.0" {
		t.Errorf("p3bot = %+v, want the committed update", got)
	}
	if got := h.tool(r, "kagi"); got.Status != report.Failed || !errors.Is(got.Err, context.Canceled) {
		t.Errorf("kagi = %+v, want not started", got)
	}
}

// When the run fails after settling finished an interrupted change, the
// failure stands and the row still shows the version now on disk, with the
// skill hint, and a changed sibling reports updated.
func TestSettledChangeShownOnFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.place("tk", "v0.4.0", tkPlainCUE, []byte("tk"))
	h.place("tkv", "v0.4.0", tkPlainCUE, []byte("tkv"))
	staging := filepath.Join(h.bin, ".p3bot-staging-crashed")
	for _, name := range []string{"tk", "tkv"} {
		old := h.record(name)
		write(t, filepath.Join(staging, name), []byte("new "+name))
		sum, _, _ := record.HashFile(filepath.Join(staging, name))
		rec := *old
		rec.Pending = &record.Pending{Build: record.Build{Package: tkMod + "/cmd/" + name, Version: "v0.5.0", SHA256: sum, GoVersion: "go1.27.3",
			InstalledAt: old.Installed.InstalledAt, Manifest: tkCUE}, Staging: filepath.Join(staging, name),
			PreviousSHA256: old.Installed.SHA256, Binaries: []string{"tk", "tkv"}}
		if err := h.store.Write(rec); err != nil {
			t.Fatal(err)
		}
	}
	h.fail("list", tkMod, upstream)
	r, err := h.run("tk")
	requireCode(t, err, fault.CodeUpstreamError.String(), 75)
	if got := h.tool(r, "tk"); got.Status != report.Failed || got.Version != "v0.5.0" || got.Path != filepath.Join(h.bin, "tk") ||
		!reflect.DeepEqual(got.Next, []report.Next{report.SkillHint("tk")}) {
		t.Errorf("tk = %+v, want failed at the settled v0.5.0 with the skill hint", got)
	}
	if got := h.tool(r, "tkv"); got.Status != report.Updated || got.Version != "v0.5.0" {
		t.Errorf("tkv = %+v, want updated by settling", got)
	}
}

// A settled change whose recorded manifest this p3bot cannot read is still
// reported, with a warning that its skill and dependencies went unchecked.
func TestSettledChangeWithUnreadableManifest(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.place("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	old := h.record("kagi")
	staged := filepath.Join(h.bin, ".p3bot-staging-crashed", "kagi")
	write(t, staged, []byte("new kagi"))
	sum, _, _ := record.HashFile(staged)
	rec := *old
	rec.Pending = &record.Pending{Build: record.Build{Package: kagiMod, Version: "v1.1.0", SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: old.Installed.InstalledAt, Manifest: "schema: 9\n"}, Staging: staged, PreviousSHA256: old.Installed.SHA256, Binaries: []string{"kagi"}}
	if err := h.store.Write(rec); err != nil {
		t.Fatal(err)
	}
	h.latest(kagiMod, "v1.1.0")
	r, err := h.run("kagi")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "kagi"); got.Status != report.Updated || got.Version != "v1.1.0" {
		t.Errorf("kagi = %+v", got)
	}
	if len(r.Warnings) != 1 || r.Warnings[0].Code != codes.ManifestInvalid.String() || r.Warnings[0].Fix == "" ||
		!strings.Contains(r.Warnings[0].Message, "kagi v1.1.0") {
		t.Errorf("warnings = %+v", r.Warnings)
	}
}

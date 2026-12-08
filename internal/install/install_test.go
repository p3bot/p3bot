package install_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/duration"
	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/binfo"
	"github.com/p3bot/p3bot/internal/binfo/binfotest"
	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/install"
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/report"
	"github.com/p3bot/p3bot/internal/request"
	"github.com/p3bot/p3bot/internal/shellquote"
	"github.com/p3bot/p3bot/internal/txn"
)

const (
	tkMod    = "github.com/p3bot/tk"
	snagMod  = "github.com/p3bot/snag"
	selfMod  = "github.com/p3bot/p3bot"
	tkCUE    = "schema: 1\nplatforms: [\"linux/amd64\", \"darwin/arm64\"]\nbinaries: {\n\ttk: {package: \"./cmd/tk\", skill: true}\n\ttkv: {package: \"./cmd/tkv\"}\n}\n"
	tkOnly   = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: tk: {package: \"./cmd/tk\"}\n"
	snagCUE  = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: snag: {package: \".\"}\n"
	selfCUE  = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: p3bot: {package: \"./cmd/p3bot\"}\n"
	upstream = "go: github.com/p3bot/snag@v1.0.0: Get \"https://proxy.golang.org/github.com/p3bot/snag/@v/v1.0.0.zip\": dial tcp: lookup proxy.golang.org: no such host\n"
)

type harness struct {
	t     *testing.T
	root  string
	bin   string
	store record.Store
	g     *gotooltest.Go
	tmp   string
	path  string
	exe   string
	goenv []string
	cache map[string]string
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	root := t.TempDir()
	h := &harness{t: t, root: root, bin: filepath.Join(root, "bin"), tmp: t.TempDir(), cache: map[string]string{}}
	h.store = record.Store{Dir: filepath.Join(root, "state"), BinDir: h.bin}
	h.g = gotooltest.NewRules(t, gotooltest.Response{Exit: 1, Stderr: "go: unexpected command\n"})
	h.path = h.bin
	h.goenv = []string{"PATH=" + h.g.Path(), "TMPDIR=" + h.tmp}
	return h
}

// module publishes path at version with manifest cue: go mod download
// answers with it, and go install writes its declared binaries.
func (h *harness) module(path, version, cue string, mutate ...func(b *binfo.Info)) {
	h.t.Helper()
	dir := filepath.Join(h.root, "modcache", strings.ReplaceAll(path, "/", "_")+"@"+version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	write(h.t, filepath.Join(dir, "p3bot.cue"), []byte(cue))
	gomod := filepath.Join(dir, "go.mod")
	write(h.t, gomod, []byte("module "+path+"\n\ngo 1.27.1\n"))
	out, err := json.Marshal(map[string]string{"Path": path, "Version": version, "Dir": dir, "GoMod": gomod})
	if err != nil {
		h.t.Fatal(err)
	}
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "mod", Module: path, Response: gotooltest.Response{Stdout: string(out)}})
	m, err := manifest.Parse([]byte(cue))
	if err != nil {
		h.t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, bin := range m.Binaries {
		info := binfo.Info{Package: path + strings.TrimPrefix(bin.Package, "."), Module: path, Version: version, Sum: "h1:x=", GoVersion: "go1.27.3"}
		for _, mut := range mutate {
			mut(&info)
		}
		files[execName(info.Package)] = binfotest.Exe(h.t, info, "")
	}
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "install", Module: path, Response: gotooltest.Response{Files: files}})
}

func execName(pkg string) string { return pkg[strings.LastIndex(pkg, "/")+1:] }

func (h *harness) fail(cmd, path string, stderr string) {
	h.g.Answer(h.t, gotooltest.Rule{Cmd: cmd, Module: path, Response: gotooltest.Response{Exit: 1, Stderr: stderr}})
}

func (h *harness) installer() install.Installer {
	return install.Installer{
		Engine: txn.Engine{
			Store:  h.store,
			Runner: gotool.Runner{Env: h.goenv},
			GOOS:   "linux", GOARCH: "amd64",
			Now: func() time.Time { return time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC) },
		},
		PATH:       h.path,
		Home:       filepath.Join(h.root, "home"),
		Executable: h.exe,
		Latest:     func(m string) string { return h.cache[m] },
	}
}

func (h *harness) run(args ...string) (report.Report, error) {
	h.t.Helper()
	specs, err := install.Parse(args, false)
	if err != nil {
		h.t.Fatalf("Parse(%q) = %v", args, err)
	}
	r := h.installer().Run(context.Background(), specs)
	return r, r.Err(func(tools []string) string { return "p3bot install " + strings.Join(tools, " ") }, nil)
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

func (h *harness) builds() []string {
	var out []string
	for _, c := range h.g.Calls(h.t) {
		if strings.HasPrefix(c, "install ") {
			out = append(out, c)
		}
	}
	return out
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

func (h *harness) noStaging(dirs ...string) {
	h.t.Helper()
	for _, d := range append(dirs, h.bin) {
		if m, _ := filepath.Glob(filepath.Join(d, ".p3bot-staging-*")); len(m) > 0 {
			h.t.Errorf("staging left: %v", m)
		}
	}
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

func TestFreshInstall(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	r, err := h.run("tk")
	if err != nil {
		t.Fatal(err)
	}
	got := h.tool(r, "tk")
	want := report.Tool{Name: "tk", Status: report.Installed, Version: "v0.4.0", Path: filepath.Join(h.bin, "tk"),
		Next: []report.Next{{Command: "tk skill install", Reason: "install the agent skill"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("result = %+v, want %+v", got, want)
	}
	rec := h.record("tk")
	if rec.Installed.Version != "v0.4.0" || rec.Installed.Package != tkMod+"/cmd/tk" || rec.Installed.Manifest != tkCUE {
		t.Errorf("record = %+v", rec.Installed)
	}
	if h.record("tkv") != nil {
		t.Error("tkv was recorded though not requested")
	}
	h.noStaging()
}

// The toolchain that built a binary and the go line it requires are
// recorded separately.
func TestRecordsToolchain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE, func(b *binfo.Info) { b.GoVersion = "go1.28.0" })
	if _, err := h.run("tk"); err != nil {
		t.Fatal(err)
	}
	if rec := h.record("tk"); rec.Installed.GoVersion != "go1.28.0" || rec.Installed.GoRequires != "1.27.1" {
		t.Errorf("go_version %q go_requires %q, want go1.28.0 and 1.27.1", rec.Installed.GoVersion, rec.Installed.GoRequires)
	}
}

func TestExistingOffline(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	if _, err := h.run("tk"); err != nil {
		t.Fatal(err)
	}
	h.goenv = []string{"PATH=" + t.TempDir(), "TMPDIR=" + h.tmp, "GOPROXY=http://127.0.0.1:1"}
	h.cache[tkMod] = "v0.5.0"
	r, err := h.run("tk")
	if err != nil {
		t.Fatalf("install of an intact tool with no go: %v", err)
	}
	got := h.tool(r, "tk")
	if got.Status != report.Existing || got.Version != "v0.4.0" {
		t.Errorf("result = %+v, want existing v0.4.0", got)
	}
	if len(got.Next) != 1 || got.Next[0].Command != "p3bot update tk" {
		t.Errorf("next = %+v, want p3bot update tk for a newer cached version", got.Next)
	}
}

func TestExactPinConflictOffline(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	if _, err := h.run("tk"); err != nil {
		t.Fatal(err)
	}
	h.goenv = []string{"PATH=" + t.TempDir(), "TMPDIR=" + h.tmp}
	_, err := h.run("tk@v9.9.9")
	if p := requireCode(t, err, fault.CodeConflict.String(), 5); p.Fix != "p3bot update tk@v9.9.9" {
		t.Errorf("fix = %q", p.Fix)
	}
}

func TestPinnedQueryResolvesToRecorded(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	if _, err := h.run("tk"); err != nil {
		t.Fatal(err)
	}
	r, err := h.run("tk@latest")
	if err != nil || h.tool(r, "tk").Status != report.Existing {
		t.Fatalf("tk@latest resolving to the recorded version: %+v, %v", r, err)
	}
	h.module(tkMod, "v0.5.0", tkCUE)
	_, err = h.run("tk@latest")
	if p := requireCode(t, err, fault.CodeConflict.String(), 5); p.Fix != "p3bot update tk@v0.5.0" {
		t.Errorf("fix = %q", p.Fix)
	}
}

// A recorded tool goes back to its recorded path, even outside the bin dir.
func TestReinstallAtRecordedPath(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	other := filepath.Join(h.root, "other")
	h.store.BinDir = other
	h.path = other
	if _, err := h.run("tk"); err != nil {
		t.Fatal(err)
	}
	h.store.BinDir = h.bin
	path := filepath.Join(other, "tk")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r, err := h.run("tk")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "tk"); got.Status != report.Installed || got.Path != path {
		t.Errorf("result = %+v, want installed at %s", got, path)
	}
	if _, err := os.Stat(filepath.Join(h.bin, "tk")); !errors.Is(err, os.ErrNotExist) {
		t.Error("tk was placed in the current bin dir")
	}
	h.noStaging(other)
}

func TestSiblingsSplitDirectories(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	other := filepath.Join(h.root, "other")
	h.store.BinDir = other
	h.path = h.bin + string(os.PathListSeparator) + other
	if _, err := h.run("tk"); err != nil {
		t.Fatal(err)
	}
	h.store.BinDir = h.bin
	if err := os.Remove(filepath.Join(other, "tk")); err != nil {
		t.Fatal(err)
	}
	before := len(h.builds())
	r, err := h.run("tk", "tkv")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(h.builds()) - before; got != 1 {
		t.Errorf("builds = %d, want 1", got)
	}
	if h.tool(r, "tk").Path != filepath.Join(other, "tk") || h.tool(r, "tkv").Path != filepath.Join(h.bin, "tkv") {
		t.Errorf("paths = %s, %s", h.tool(r, "tk").Path, h.tool(r, "tkv").Path)
	}
	h.noStaging(other)
}

func TestPathCheck(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	h.path = t.TempDir()
	r, err := h.run("tk")
	p := requireCode(t, err, codes.NotOnPath.String(), 78)
	if !strings.Contains(p.Fix, shellquote.ExportPath(h.bin)) {
		t.Errorf("fix %q lacks the export line", p.Fix)
	}
	if got := h.tool(r, "tk"); got.Status != report.Installed || got.Version == "" || got.Path == "" {
		t.Errorf("result = %+v, want installed with version and path", got)
	}
	r, err = h.run("tk")
	requireCode(t, err, codes.NotOnPath.String(), 78)
	if got := h.tool(r, "tk"); got.Status != report.Existing || got.Err == nil {
		t.Errorf("retry = %+v, want existing with the error", got)
	}
	if h.record("tk") == nil {
		t.Error("the record was lost")
	}
}

func TestShadowed(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	stray := filepath.Join(h.root, "stray")
	write(t, filepath.Join(stray, "tk"), []byte("old"))

	h.path = stray + string(os.PathListSeparator) + h.bin
	_, err := h.run("tk")
	p := requireCode(t, err, codes.Shadowed.String(), 78)
	if !strings.Contains(p.Message, filepath.Join(stray, "tk")) || !strings.Contains(p.Message, filepath.Join(h.bin, "tk")) {
		t.Errorf("message %q does not name both paths", p.Message)
	}
	if strings.Contains(p.Fix, "export PATH") {
		t.Errorf("fix %q has an export line though the bin dir is on PATH", p.Fix)
	}
	if h.record("tk") == nil {
		t.Fatal("the record was not kept")
	}

	h.path = stray
	_, err = h.run("tk")
	p = requireCode(t, err, codes.Shadowed.String(), 78)
	if !strings.Contains(p.Fix, shellquote.ExportPath(h.bin)) || !strings.Contains(p.Fix, filepath.Join(stray, "tk")) {
		t.Errorf("fix %q lacks the export line or the stray path", p.Fix)
	}
}

func TestRecordedElsewherePathCheck(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	other := filepath.Join(h.root, "other")
	h.store.BinDir = other
	h.path = h.bin
	_, err := h.run("tk")
	if p := requireCode(t, err, codes.NotOnPath.String(), 78); !strings.Contains(p.Fix, shellquote.ExportPath(other)) {
		t.Errorf("fix %q, want an export line for %s", p.Fix, other)
	}
	links := filepath.Join(h.root, "links")
	if err := os.MkdirAll(links, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "tk"), filepath.Join(links, "tk")); err != nil {
		t.Fatal(err)
	}
	h.path = links
	if _, err := h.run("tk"); err != nil {
		t.Errorf("a symlink on PATH reaching the recorded file: %v", err)
	}
}

func TestUnrecordedFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	path := filepath.Join(h.bin, "tk")
	write(t, path, binfotest.Exe(t, binfo.Info{Package: tkMod + "/cmd/tk", Module: tkMod, Version: "v0.3.0", GoVersion: "go1.25.0"}, ""))
	before, _ := os.ReadFile(path)
	_, err := h.run("tk")
	p := requireCode(t, err, fault.CodeConflict.String(), 5)
	if !strings.Contains(p.Message, path) || !strings.Contains(p.Message, tkMod+"@v0.3.0") {
		t.Errorf("message %q does not name the file and its build info", p.Message)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Error("the unrecorded file changed")
	}
	if h.record("tk") != nil {
		t.Error("the unrecorded file was recorded")
	}
}

func TestPartialFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	h.module(snagMod, "v1.0.0", snagCUE)
	h.fail("install", snagMod, "# github.com/p3bot/snag\n./main.go:3:2: undefined: x\n")
	r, err := h.run("tk", "snag")
	requireCode(t, err, fault.CodePartialFailure.String(), 1)
	if h.tool(r, "tk").Status != report.Installed {
		t.Errorf("tk = %+v, want installed", h.tool(r, "tk"))
	}
	if s := h.tool(r, "snag"); s.Status != report.Failed || fault.Payload(s.Err).Code != codes.BuildFailed.String() {
		t.Errorf("snag = %+v, want failed with BUILD_FAILED", s)
	}
}

func TestTransientFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	h.module(snagMod, "v1.0.0", snagCUE)
	h.fail("install", snagMod, upstream)
	r, err := h.run("tk", "snag")
	if p := requireCode(t, err, fault.CodeUpstreamError.String(), 75); p.Fix != "p3bot install snag" {
		t.Errorf("fix = %q", p.Fix)
	}
	if h.tool(r, "tk").Status != report.Installed {
		t.Errorf("tk = %+v", h.tool(r, "tk"))
	}
}

// A proxy failure while resolving is UPSTREAM_ERROR, never a missing tool.
func TestProxyFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("mod", snagMod, upstream)
	_, err := h.run("snag")
	requireCode(t, err, fault.CodeUpstreamError.String(), 75)
}

func TestUnrecognisedBuildFailure(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(snagMod, "v1.0.0", snagCUE)
	h.fail("install", snagMod, "go: the moon is in the wrong phase\n")
	_, err := h.run("snag")
	requireCode(t, err, fault.CodeUnknown.String(), 1)
}

func TestWrongBuildRejected(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(snagMod, "v1.0.0", snagCUE, func(b *binfo.Info) { b.Version = "v0.9.0" })
	_, err := h.run("snag")
	requireCode(t, err, codes.BuildMismatch.String(), 1)
	if h.record("snag") != nil {
		t.Error("a wrong build was recorded")
	}
	if _, err := os.Stat(filepath.Join(h.bin, "snag")); !errors.Is(err, os.ErrNotExist) {
		t.Error("a wrong build was placed")
	}
}

func TestSiblingsOneBuild(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	if _, err := h.run("tk", "tkv"); err != nil {
		t.Fatal(err)
	}
	if b := h.builds(); len(b) != 1 || !strings.Contains(b[0], "cmd/tk@v0.4.0") || !strings.Contains(b[0], "cmd/tkv@v0.4.0") {
		t.Errorf("builds = %q, want one building both", b)
	}
}

func TestSiblingTakesPin(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v1.0.0", tkCUE)
	r, err := h.run("tk@v1", "tkv")
	if err != nil {
		t.Fatal(err)
	}
	if b := h.builds(); len(b) != 1 || !strings.Contains(b[0], "cmd/tkv@v1.0.0") {
		t.Errorf("builds = %q, want one at v1.0.0", b)
	}
	if !strings.HasSuffix(h.g.Calls(t)[0], tkMod+"@v1") {
		t.Errorf("resolved %q, want the pin v1", h.g.Calls(t)[0])
	}
	if h.tool(r, "tkv").Version != "v1.0.0" {
		t.Errorf("tkv = %+v", h.tool(r, "tkv"))
	}
}

func TestParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		args []string
		all  bool
		code string
	}{
		{[]string{"tk@v1", "tkv@v2"}, false, fault.CodeInvalidArgument.String()},
		{[]string{"tk", "nope", "zip"}, false, fault.CodeNotFound.String()},
		{nil, false, fault.CodeInputRequired.String()},
		{[]string{"tk"}, true, fault.CodeInvalidArgument.String()},
		{[]string{"tk@"}, false, fault.CodeInvalidArgument.String()},
		{[]string{"tk@v1 x"}, false, fault.CodeInvalidArgument.String()},
		{[]string{"tk@v1", "tk@v2"}, false, fault.CodeInvalidArgument.String()},
	}
	for _, tt := range tests {
		_, err := install.Parse(tt.args, tt.all)
		p := fault.Payload(err)
		if p == nil || p.Code != tt.code || p.Fix == "" || p.Message == "" {
			t.Errorf("Parse(%q, %v) = %+v, want %s", tt.args, tt.all, p, tt.code)
		}
	}
	_, err := install.Parse([]string{"nope"}, false)
	if p := fault.Payload(err); !reflect.DeepEqual(p.ValidValues, index.Names()) {
		t.Errorf("valid values = %v", p.ValidValues)
	}
	specs, err := install.Parse([]string{"tk@v1", "tkv@v1", "tk@v1"}, false)
	if err != nil || len(specs) != 2 {
		t.Errorf("identical pins: %v, %v", specs, err)
	}
	specs, err = install.Parse(nil, true)
	if err != nil || !reflect.DeepEqual(request.Names(specs), index.Names()) {
		t.Errorf("--all = %v, %v; want every tool in index order", request.Names(specs), err)
	}
}

func TestSiblingRecordVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v1.0.0", tkCUE)
	if _, err := h.run("tk"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(h.bin, "tk")); err != nil {
		t.Fatal(err)
	}
	h.cache[tkMod] = "v2.0.0"
	before := len(h.g.Calls(t))
	r, err := h.run("tkv")
	if err != nil {
		t.Fatal(err)
	}
	if calls := h.g.Calls(t)[before:]; !slices.Contains(calls, "mod download -json "+tkMod+"@v1.0.0") || slices.Contains(calls, "mod download -json "+tkMod+"@latest") {
		t.Errorf("go calls = %q, want tkv resolved at tk's recorded v1.0.0", calls)
	}
	if got := h.tool(r, "tkv"); got.Version != "v1.0.0" || len(got.Next) != 1 || got.Next[0].Command != "p3bot update tkv" {
		t.Errorf("tkv = %+v, want v1.0.0 with an update hint", got)
	}
	if _, err := os.Stat(filepath.Join(h.bin, "tk")); !errors.Is(err, os.ErrNotExist) {
		t.Error("tk was reinstalled though not named")
	}

	if err := os.Remove(filepath.Join(h.bin, "tkv")); err != nil {
		t.Fatal(err)
	}
	_, err = h.run("tk@v2.0.0")
	if p := requireCode(t, err, fault.CodeConflict.String(), 5); p.Fix != "p3bot update tk@v2.0.0" {
		t.Errorf("fix = %q", p.Fix)
	}
	if h.record("tk").Installed.Version != "v1.0.0" || h.record("tkv").Installed.Version != "v1.0.0" {
		t.Error("a record changed")
	}
}

func TestNotDeclared(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkOnly)
	r, err := h.run("tk", "tkv")
	if err == nil {
		t.Fatal("no error for an undeclared binary")
	}
	if h.tool(r, "tk").Status != report.Installed {
		t.Errorf("tk = %+v", h.tool(r, "tk"))
	}
	p := fault.Payload(h.tool(r, "tkv").Err)
	if p.Code != fault.CodeNotFound.String() || !reflect.DeepEqual(p.ValidValues, []string{"tk"}) {
		t.Errorf("tkv error = %+v, want NOT_FOUND listing tk", p)
	}
	if b := h.builds(); len(b) != 1 || strings.Contains(b[0], "tkv") {
		t.Errorf("builds = %q, want tk only", b)
	}
}

func TestPlatformUnsupported(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(snagMod, "v1.0.0", strings.Replace(snagCUE, "linux/amd64", "darwin/arm64", 1))
	_, err := h.run("snag")
	if p := requireCode(t, err, codes.PlatformUnsupported.String(), 1); !reflect.DeepEqual(p.ValidValues, []string{"darwin/arm64"}) {
		t.Errorf("valid values = %v", p.ValidValues)
	}
	if len(h.builds()) > 0 {
		t.Error("an unsupported platform was built")
	}
}

func TestDependencies(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(snagMod, "v1.0.0", snagCUE+`dependencies: {
	browser: {description: "A Chromium-family browser", any_of: ["chromium"], obtain: {linux: "pacman -S chromium", darwin: "brew install chromium"}}
	control: {description: "Browser control", tool: "webctl"}
}
`)
	r, err := h.run("snag")
	if err != nil {
		t.Fatalf("missing dependencies failed the install: %v", err)
	}
	if h.tool(r, "snag").Status != report.Installed {
		t.Errorf("snag = %+v", h.tool(r, "snag"))
	}
	var fixes []string
	for _, w := range r.Warnings {
		if w.Code != codes.DependencyMissing || !strings.HasPrefix(w.Message, "snag ") {
			t.Errorf("warning %+v", w)
		}
		fixes = append(fixes, w.Fix)
	}
	sort.Strings(fixes)
	if want := []string{"p3bot install webctl", "pacman -S chromium"}; !reflect.DeepEqual(fixes, want) {
		t.Errorf("fixes = %q, want %q", fixes, want)
	}
}

func TestMalformedSiblingRecord(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	write(t, h.store.File("tk"), []byte("{"))
	r, err := h.run("tkv")
	p := requireCode(t, err, codes.RecordInvalid.String(), 1)
	if !strings.Contains(p.Fix, h.store.File("tk")) || !strings.Contains(p.Fix, filepath.Join(h.bin, "tk")) || strings.Contains(p.Fix, "tkv") {
		t.Errorf("fix %q must name tk's record and binary only", p.Fix)
	}
	if h.tool(r, "tkv").Status != report.Failed || len(h.g.Calls(t)) > 0 {
		t.Error("work was done despite the malformed record")
	}

	// Following the fix ends with tk installed and a valid record.
	if err := os.Remove(h.store.File("tk")); err != nil {
		t.Fatal(err)
	}
	if _, err := h.run("tk"); err != nil {
		t.Fatal(err)
	}
	if h.record("tk") == nil {
		t.Error("no record after following the fix")
	}
}

// A file that cannot be read fails only its own binary: it hides no version.
func TestUnreadableSiblingFile(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	if err := os.MkdirAll(filepath.Join(h.bin, "tkv"), 0o755); err != nil {
		t.Fatal(err)
	}
	r, err := h.run("tk")
	if err != nil {
		t.Fatalf("install tk = %v with a directory at tkv's path", err)
	}
	if got := h.tool(r, "tk"); got.Status != report.Installed {
		t.Errorf("tk = %+v", got)
	}

	r, _ = h.run("tk", "tkv")
	p := requireCode(t, h.tool(r, "tkv").Err, fault.CodeConflict.String(), 5)
	if !strings.Contains(p.Message, filepath.Join(h.bin, "tkv")) || p.Fix == "" {
		t.Errorf("tkv error = %+v, want its own path named", p)
	}
	if got := h.tool(r, "tk"); got.Status != report.Existing {
		t.Errorf("tk = %+v, want existing", got)
	}
}

// A pinned install that times out names that pin, quoted when the query
// would be a shell redirection.
func TestTimeoutKeepsPin(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(snagMod, "v1.0.0", snagCUE)
	h.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: snagMod, Response: gotooltest.Response{Hang: true}})
	in := h.installer()
	in.Timeout = 200 * time.Millisecond
	specs, err := install.Parse([]string{"snag@<v1.2.0"}, false)
	if err != nil {
		t.Fatal(err)
	}
	r := in.Run(context.Background(), specs)
	p := requireCode(t, r.Err(nil, nil), codes.Timeout.String(), 75)
	if !strings.Contains(p.Fix, "p3bot install 'snag@<v1.2.0' --timeout") {
		t.Errorf("fix = %q, want the quoted pin", p.Fix)
	}
	h.noStaging()
}

func TestTimeout(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(snagMod, "v1.0.0", snagCUE)
	h.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: snagMod, Response: gotooltest.Response{Hang: true}})
	in := h.installer()
	in.Timeout = 200 * time.Millisecond
	specs, _ := install.Parse([]string{"snag"}, false)
	r := in.Run(context.Background(), specs)
	p := requireCode(t, r.Err(nil, nil), codes.Timeout.String(), 75)
	if !strings.Contains(p.Fix, "--timeout") {
		t.Errorf("fix %q does not suggest a longer --timeout", p.Fix)
	}
	limit := duration.Format(in.Timeout)
	if _, err := duration.Parse(limit); err != nil {
		t.Fatalf("timeout text %q is not a flag duration: %v", limit, err)
	}
	if !strings.HasPrefix(p.Message, "installing snag did not finish within --timeout "+limit+", so this run did not install it") {
		t.Errorf("message = %q", p.Message)
	}
	h.noStaging()
}

func TestInterruptStopsLaterModules(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(tkMod, "v0.4.0", tkCUE)
	h.module(snagMod, "v1.0.0", snagCUE)
	dead := filepath.Join(h.bin, ".p3bot-staging-dead")
	if err := os.MkdirAll(dead, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	in := h.installer()
	in.Progress = func(msg string) {
		if strings.Contains(msg, tkMod) {
			cancel()
		}
	}
	specs, _ := install.Parse([]string{"snag", "tk"}, false)
	r := in.Run(ctx, specs)
	if s := r.Tools[0]; s.Status != report.Installed {
		t.Errorf("snag = %+v, want installed before the interrupt", s)
	}
	if tk := r.Tools[1]; tk.Status != report.Failed || !errors.Is(tk.Err, context.Canceled) {
		t.Errorf("tk = %+v, want not started", tk)
	}
	if _, err := os.Stat(dead); err != nil {
		t.Errorf("an interrupted run swept a dead run's staging: %v", err)
	}
}

func p3botExe(t *testing.T, version, sum string) []byte {
	return binfotest.Exe(t, binfo.Info{Package: selfMod + "/cmd/p3bot", Module: selfMod, Version: version, Sum: sum, GoVersion: "go1.27.3"}, "")
}

// A file that changes after the claim was planned is a conflict whose fix
// is the same retry line as a built install, including a pin.
func TestClaimChangedTargetNamesRetry(t *testing.T) {
	t.Parallel()
	for _, pin := range []string{"", "@v0.2.0"} {
		t.Run("pin"+pin, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.module(selfMod, "v0.2.0", selfCUE)
			path := filepath.Join(h.bin, "p3bot")
			write(t, path, p3botExe(t, "v0.2.0", "h1:abc="))
			h.exe = path
			h.alterOnDownload(path)
			_, err := h.run("p3bot" + pin)
			p := requireCode(t, err, fault.CodeConflict.String(), 5)
			want := "retry: p3bot install p3bot" + pin
			if p.Fix != want || !strings.Contains(p.Message, "changed while") {
				t.Errorf("message %q fix %q, want fix %q", p.Message, p.Fix, want)
			}
			if h.record("p3bot") != nil {
				t.Error("a conflicted claim left a record")
			}
		})
	}
}

// alterOnDownload appends to path while go mod download runs, so a claim's
// recheck sees a file that is no longer the one it planned to record.
func (h *harness) alterOnDownload(path string) {
	h.t.Helper()
	orig := filepath.Join(h.g.BinDir, "go")
	realGo := filepath.Join(h.g.BinDir, "go.real")
	if err := os.Rename(orig, realGo); err != nil {
		h.t.Fatal(err)
	}
	script := "#!/bin/sh\nif [ \"$1\" = mod ]; then\n\tprintf x >> " + shellquote.Word(path) + "\nfi\nexec " + shellquote.Word(realGo) + " \"$@\"\n"
	if err := os.WriteFile(orig, []byte(script), 0o755); err != nil {
		h.t.Fatal(err)
	}
}

func TestBootstrapClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(selfMod, "v0.2.0", selfCUE)
	h.exe = filepath.Join(h.bin, "p3bot")
	write(t, h.exe, p3botExe(t, "v0.2.0", "h1:abc="))
	r, err := h.run("p3bot")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "p3bot"); got.Status != report.Installed || got.Version != "v0.2.0" {
		t.Errorf("result = %+v", got)
	}
	if len(h.builds()) > 0 {
		t.Error("the claim built")
	}
	if rec := h.record("p3bot"); rec == nil || rec.Installed.Manifest != selfCUE || rec.Installed.Package != selfMod+"/cmd/p3bot" {
		t.Errorf("record = %+v", rec)
	}
}

func TestBootstrapRefusals(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		exe     []byte
		pin     string
		running bool
		fix     string
	}{
		{"not the running binary", p3botExe(t, "v0.2.0", "h1:abc="), "", false, "remove or move"},
		{"another module", binfotest.Exe(t, binfo.Info{Package: tkMod + "/cmd/p3bot", Module: tkMod, Version: "v0.2.0", Sum: "h1:x=", GoVersion: "go1.27.3"}, ""), "", true, "remove or move"},
		{"local build", p3botExe(t, "(devel)", ""), "", true, "GOBIN="},
		{"no checksum", p3botExe(t, "v0.2.0", ""), "", true, "GOBIN="},
		{"pin to another version", p3botExe(t, "v0.2.0", "h1:abc="), "@v0.3.0", true, "p3bot install p3bot, then p3bot update p3bot@v0.3.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.module(selfMod, "v0.2.0", selfCUE)
			path := filepath.Join(h.bin, "p3bot")
			write(t, path, tt.exe)
			h.exe = path
			if !tt.running {
				h.exe = filepath.Join(h.root, "elsewhere", "p3bot")
				write(t, h.exe, tt.exe)
			}
			_, err := h.run("p3bot" + tt.pin)
			p := requireCode(t, err, fault.CodeConflict.String(), 5)
			if !strings.Contains(p.Fix, tt.fix) || !strings.Contains(p.Message, path) {
				t.Errorf("message %q fix %q, want the path and a fix containing %q", p.Message, p.Fix, tt.fix)
			}
			if h.record("p3bot") != nil {
				t.Error("a refused claim left a record")
			}
		})
	}
}

func TestBootstrapUnknownVersion(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.fail("mod", selfMod, "go: github.com/p3bot/p3bot@v0.2.0: invalid version: unknown revision v0.2.0\n")
	h.exe = filepath.Join(h.bin, "p3bot")
	write(t, h.exe, p3botExe(t, "v0.2.0", "h1:abc="))
	_, err := h.run("p3bot")
	if p := requireCode(t, err, fault.CodeConflict.String(), 5); !strings.HasPrefix(p.Fix, "GOBIN="+h.bin+" go install") ||
		!strings.HasSuffix(p.Fix, h.exe+" install p3bot") {
		t.Errorf("fix = %q", p.Fix)
	}
}

// Following the fix for a locally built p3bot ends with p3bot recorded.
func TestBootstrapFollowFix(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(selfMod, "v0.2.0", selfCUE)
	h.exe = filepath.Join(h.bin, "p3bot")
	write(t, h.exe, p3botExe(t, "(devel)", ""))
	if _, err := h.run("p3bot"); err == nil {
		t.Fatal("a local build was claimed")
	}
	write(t, h.exe, p3botExe(t, "v0.2.0", "h1:abc="))
	if _, err := h.run("p3bot"); err != nil {
		t.Fatal(err)
	}
	if h.record("p3bot") == nil {
		t.Error("p3bot is not recorded")
	}
}

// Run from a copy outside the bin dir, install p3bot builds into the bin dir.
func TestBootstrapFromElsewhere(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.module(selfMod, "v0.2.0", selfCUE)
	h.exe = filepath.Join(h.root, "gopath", "bin", "p3bot")
	write(t, h.exe, p3botExe(t, "v0.2.0", "h1:abc="))
	r, err := h.run("p3bot")
	if err != nil {
		t.Fatal(err)
	}
	if got := h.tool(r, "p3bot"); got.Status != report.Installed || got.Path != filepath.Join(h.bin, "p3bot") {
		t.Errorf("result = %+v", got)
	}
}

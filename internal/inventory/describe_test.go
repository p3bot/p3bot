package inventory_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/xdg"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/inventory"
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/resolve"
)

const snagCUE = `schema: 1
platforms: ["linux/amd64"]
binaries: snag: {package: "."}
data: xdg: snag: ["config"]
dependencies: {
	browser: {
		description: "A Chromium-family browser"
		any_of: ["chromium"]
		obtain: {linux: "install chromium", darwin: "brew install --cask chromium"}
	}
	control: {description: "Browser control", tool: "webctl"}
}
`

// script is a fake binary that appends its arguments to "ran" beside it,
// then runs body. It uses only shell builtins.
func script(body string) string {
	return "#!/bin/sh\necho \"$*\" >> \"${0%/*}/ran\"\n" + body + "\n"
}

func ran(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "ran"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func (f *fixture) describer(resolveFn func(ctx context.Context, module, version string) (resolve.Module, error)) inventory.Describer {
	return inventory.Describer{
		Lister:  f.lister(),
		Probe:   probe.Runner{},
		Resolve: resolveFn,
		Deps:    deps.Env{PATH: f.store.BinDir, GOOS: "linux", Owned: f.store.Owns},
		Dirs:    xdg.Env{HomeDir: func() (string, error) { return "/home/u", nil }, GOOS: "linux"},
	}
}

func noResolve(t *testing.T) func(context.Context, string, string) (resolve.Module, error) {
	return func(context.Context, string, string) (resolve.Module, error) {
		t.Error("resolve called")
		return resolve.Module{}, fault.CodeUnknown.New("unexpected", "none")
	}
}

func TestDescribeUnknownTool(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	_, err := f.describer(noResolve(t)).Describe(context.Background(), "nope")
	p := fault.Payload(err)
	if p.Code != fault.CodeNotFound.String() || !slices.Contains(p.ValidValues, "tk") || p.Message == "" || p.Fix == "" {
		t.Errorf("error = %+v, want NOT_FOUND listing the tools", p)
	}
}

func TestDescribeRecorded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.latest[tkModule] = "v0.3.0"
	skillDir := filepath.Join(t.TempDir(), "skills", "tk")
	tk := f.record("tk", "v0.3.0", script(`[ "$1 $2" = "skill list" ] && printf '%s\tclaude\n' "`+skillDir+`"`))
	f.record("tkv", "v0.3.0", script(`[ "$1" = status ] && echo '{"running":true,"version":"v0.3.0"}'`))

	d, err := f.describer(noResolve(t)).Describe(context.Background(), "tk")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != inventory.Current || d.Source != inventory.FromRecord || d.ManifestVersion != "v0.3.0" || d.Path != tk || d.Found != tk {
		t.Errorf("detail = %+v", d)
	}
	if !slices.Equal(d.Siblings, []string{"tkv"}) {
		t.Errorf("siblings = %v", d.Siblings)
	}
	if !d.Skill.Declared || !d.Skill.Asked || d.Skill.Result.Answer != probe.Yes || !slices.Equal(d.Skill.Result.Copies, []string{skillDir}) {
		t.Errorf("skill = %+v", d.Skill)
	}
	if d.Service.Declared || d.Service.Asked {
		t.Errorf("tk declares no service: %+v", d.Service)
	}
	if !slices.Equal(d.Data, []string{"/home/u/.local/state/tk"}) {
		t.Errorf("data = %v", d.Data)
	}
	if len(d.Warnings) != 0 {
		t.Errorf("warnings = %+v", d.Warnings)
	}

	d, err = f.describer(noResolve(t)).Describe(context.Background(), "tkv")
	if err != nil {
		t.Fatal(err)
	}
	if !d.Service.Declared || d.Service.Result.Answer != probe.Yes || d.Service.Result.Version != "v0.3.0" {
		t.Errorf("service = %+v", d.Service)
	}
	if want := (manifest.Service{Probe: []string{"tkv", "status"}, Stop: []string{"tkv", "stop"}}); !slices.Equal(d.Service.Service.Probe, want.Probe) {
		t.Errorf("service declaration = %+v", d.Service.Service)
	}
}

// A file that differs from its record is never run, and says so.
func TestDescribeModified(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.latest[tkModule] = "v0.3.0"
	f.record("tk", "v0.3.0", script("exit 0"))
	f.place("tk", script("echo replaced"))
	d, err := f.describer(noResolve(t)).Describe(context.Background(), "tk")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != inventory.Modified || d.Skill.Result.Answer != probe.Modified {
		t.Errorf("state %s, skill %+v; want modified", d.State, d.Skill)
	}
	if got := ran(t, f.store.BinDir); got != nil {
		t.Errorf("ran %v", got)
	}
	if len(d.Warnings) != 1 || d.Warnings[0].Code != fault.CodeConflict.String() || !strings.Contains(d.Warnings[0].Message, "agent skill was not checked") || strings.Contains(d.Warnings[0].Message, "background process") {
		t.Errorf("warnings = %+v", d.Warnings)
	}
	if len(f.looked) != 0 {
		t.Errorf("a modified tool consulted the latest version: %v", f.looked)
	}
}

func TestDescribeMissing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := f.record("tk", "v0.3.0", script("exit 0"))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	d, err := f.describer(noResolve(t)).Describe(context.Background(), "tk")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != inventory.Missing || d.Skill.Result.Answer != probe.Missing {
		t.Errorf("state %s, skill %+v; want missing", d.State, d.Skill)
	}
	if len(d.Warnings) != 1 || d.Warnings[0].Fix != "p3bot update tk restores it" || !strings.Contains(d.Warnings[0].Message, "agent skill was not checked") || strings.Contains(d.Warnings[0].Message, "background process") {
		t.Errorf("warnings = %+v", d.Warnings)
	}

	// tkv declares a background process and no skill.
	path = f.record("tkv", "v0.3.0", script("exit 0"))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	d, err = f.describer(noResolve(t)).Describe(context.Background(), "tkv")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Warnings) != 1 || !strings.Contains(d.Warnings[0].Message, "background process was not checked") || strings.Contains(d.Warnings[0].Message, "agent skill") {
		t.Errorf("tkv warnings = %+v", d.Warnings)
	}
}

func TestDescribeSkillUnknown(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.latest[tkModule] = "v0.3.0"
	f.record("tk", "v0.3.0", script("echo broken >&2; exit 3"))
	d, err := f.describer(noResolve(t)).Describe(context.Background(), "tk")
	if err != nil {
		t.Fatal(err)
	}
	if d.Skill.Result.Answer != probe.Unknown {
		t.Errorf("skill = %+v", d.Skill)
	}
	if len(d.Warnings) != 1 || d.Warnings[0].Code != codes.SkillCheckFailed.String() || !strings.HasPrefix(d.Warnings[0].Fix, "run ") {
		t.Errorf("warnings = %+v", d.Warnings)
	}
}

// A tool with no record is described from the latest manifest, and only
// declared: nothing is run.
func TestDescribeUnrecorded(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.latest["github.com/p3bot/snag"] = "v1.2.0"
	f.place("chromium", "#!/bin/sh\n")
	m, err := manifest.Parse([]byte(snagCUE))
	if err != nil {
		t.Fatal(err)
	}
	d, err := f.describer(func(_ context.Context, module, version string) (resolve.Module, error) {
		if module != "github.com/p3bot/snag" || version != "v1.2.0" {
			t.Errorf("resolve %s@%s", module, version)
		}
		return resolve.Module{Path: module, Version: version, Manifest: m}, nil
	}).Describe(context.Background(), "snag")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != inventory.NotInstalled || d.Source != inventory.FromLatest || d.Latest != "v1.2.0" || d.Package != "github.com/p3bot/snag" {
		t.Errorf("detail = %+v", d)
	}
	if len(d.Dependencies) != 2 {
		t.Fatalf("dependencies = %+v", d.Dependencies)
	}
	if b := d.Dependencies[0]; b.Name != "browser" || !b.Found || b.Path != filepath.Join(f.store.BinDir, "chromium") {
		t.Errorf("browser = %+v", b)
	}
	if c := d.Dependencies[1]; c.Name != "control" || c.Found || c.Fix("linux") != "p3bot install webctl" {
		t.Errorf("control = %+v", c)
	}
	if d.Skill.Asked || d.Service.Asked {
		t.Errorf("an unrecorded tool was asked: %+v %+v", d.Skill, d.Service)
	}
	if len(d.Warnings) != 0 {
		t.Errorf("warnings = %+v", d.Warnings)
	}
}

func TestDescribeUnrecordedOffline(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.offline = fault.CodeUpstreamError.New("go: dial tcp: lookup proxy.golang.org: no such host", "check the network")
	d, err := f.describer(noResolve(t)).Describe(context.Background(), "tk")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != inventory.NotInstalled || d.Source != inventory.ManifestUnknown || d.Manifest != nil || d.Skill != nil || d.Service != nil {
		t.Errorf("detail = %+v, want index facts only", d)
	}
	if d.Tool.Module != tkModule || !slices.Equal(d.Siblings, []string{"tkv"}) {
		t.Errorf("index facts = %s %v", d.Tool.Module, d.Siblings)
	}
	if len(d.Warnings) != 1 || d.Warnings[0].Code != fault.CodeUpstreamError.String() || d.Warnings[0].Fix == "" {
		t.Errorf("warnings = %+v", d.Warnings)
	}
}

func TestDescribeInvalid(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := os.MkdirAll(filepath.Dir(f.store.File("tk")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.store.File("tk"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := f.describer(noResolve(t)).Describe(context.Background(), "tk")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != inventory.Invalid || d.Manifest != nil || d.Record != nil {
		t.Errorf("detail = %+v", d)
	}
	if len(d.Warnings) != 1 || d.Warnings[0].Code != codes.RecordInvalid.String() {
		t.Errorf("warnings = %+v", d.Warnings)
	}
}

// A change in flight leaves the file's identity in doubt, so nothing runs.
func TestDescribePending(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	tk, _ := index.Lookup("tk")
	body := script("exit 0")
	path := f.place("tk", body)
	old, next := build("v0.2.0", f.sum("old")), build("v0.3.0", f.sum(body))
	if err := f.store.Write(record.Record{Tool: "tk", Module: tk.Module, Path: path, Installed: &old,
		Pending: &record.Pending{Build: next, Staging: filepath.Join(f.store.BinDir, ".staging", "tk"), PreviousSHA256: old.SHA256, Binaries: []string{"tk"}}}); err != nil {
		t.Fatal(err)
	}
	d, err := f.describer(noResolve(t)).Describe(context.Background(), "tk")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != inventory.Pending || d.Pending != "v0.3.0" || d.Source != inventory.FromRecord || d.ManifestVersion != "v0.2.0" || !d.Skill.Declared || d.Skill.Asked {
		t.Errorf("detail = %+v, skill %+v", d, d.Skill)
	}
	if got := ran(t, f.store.BinDir); got != nil {
		t.Errorf("ran %v", got)
	}
	if len(d.Warnings) != 1 || d.Warnings[0].Code != codes.ChangePending || !strings.Contains(d.Warnings[0].Message, "change to v0.3.0") {
		t.Errorf("warnings = %+v", d.Warnings)
	}
}

func TestDescribeServiceUnknown(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.latest[tkModule] = "v0.3.0"
	f.record("tkv", "v0.3.0", script("echo 'not json'"))
	d, err := f.describer(noResolve(t)).Describe(context.Background(), "tkv")
	if err != nil {
		t.Fatal(err)
	}
	if d.Service.Result.Answer != probe.Unknown {
		t.Errorf("service = %+v", d.Service)
	}
	if len(d.Warnings) != 1 || d.Warnings[0].Code != codes.ServiceCheckFailed.String() || d.Warnings[0].Fix == "" ||
		!strings.Contains(d.Warnings[0].Fix, "status") {
		t.Errorf("warnings = %+v", d.Warnings)
	}
}

// A latest version that no longer builds the binary says how to get it.
func TestDescribeUndeclared(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.latest[tkModule] = "v0.6.0"
	m, err := manifest.Parse([]byte("schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: tk: {package: \"./cmd/tk\"}\n"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := f.describer(func(_ context.Context, module, version string) (resolve.Module, error) {
		return resolve.Module{Path: module, Version: version, Manifest: m}, nil
	}).Describe(context.Background(), "tkv")
	if err != nil {
		t.Fatal(err)
	}
	if d.Skill.Declared || d.Service.Declared || d.Package != "" {
		t.Errorf("detail = %+v", d)
	}
	want := "p3bot update p3bot, whose index may have dropped tkv; or install a version that still declares it: p3bot install tkv@<version>"
	if len(d.Warnings) != 1 || d.Warnings[0].Code != fault.CodeNotFound.String() || d.Warnings[0].Fix != want {
		t.Errorf("warnings = %+v", d.Warnings)
	}
}

// A file that cannot be read is reported once, not again by each check.
func TestDescribeUnreadable(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := f.record("tkv", "v0.3.0", script("exit 0"))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := f.describer(noResolve(t)).Describe(context.Background(), "tkv")
	if err != nil {
		t.Fatal(err)
	}
	if d.State != inventory.Unknown || !d.Service.Declared || d.Service.Asked {
		t.Errorf("state %s, service %+v; want unknown and not asked", d.State, d.Service)
	}
	if len(d.Warnings) != 1 || !strings.HasPrefix(d.Warnings[0].Message, "cannot tell the state of tkv: ") {
		t.Errorf("warnings = %+v", d.Warnings)
	}
}

func TestDescribeHomeUnknown(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.latest["github.com/p3bot/snag"] = "v1.2.0"
	m, err := manifest.Parse([]byte(strings.Replace(snagCUE, `any_of: ["chromium"]`, `any_of: ["chromium"]
		paths: linux: ["~/apps/chrome"]`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	dsc := f.describer(func(_ context.Context, module, version string) (resolve.Module, error) {
		return resolve.Module{Path: module, Version: version, Manifest: m}, nil
	})
	d, err := dsc.Describe(context.Background(), "snag")
	if err != nil {
		t.Fatal(err)
	}
	if b := d.Dependencies[0]; b.Name != "browser" || b.Found || !b.Unknown {
		t.Errorf("browser = %+v, want unknown", b)
	}
	if len(d.Warnings) != 1 || d.Warnings[0].Code != codes.HomeUnknown.String() || d.Warnings[0].Fix == "" {
		t.Errorf("warnings = %+v, want one HOME_UNKNOWN", d.Warnings)
	}
}

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
)

const tkServiceCUE = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: {\n\ttk: {package: \"./cmd/tk\", skill: true}\n\ttkv: {package: \"./cmd/tkv\", service: {probe: [\"tkv\", \"status\"], stop: [\"tkv\", \"stop\"]}}\n}\ndata: xdg: tk: [\"state\"]\n"

// toolScript is a fake binary that records each run in "ran" beside it,
// then runs body. The harness PATH holds no system directories, so it uses
// only shell builtins.
func toolScript(body string) []byte {
	return []byte("#!/bin/sh\necho \"$*\" >> \"${0%/*}/ran\"\n" + body + "\n")
}

func decodeGet(t *testing.T, env wireEnvelope) getResult {
	t.Helper()
	var g getResult
	if err := json.Unmarshal(env.Data, &g); err != nil {
		t.Fatalf("data is not a tool: %v\n%s", err, env.Data)
	}
	return g
}

func TestGetRecordedJSON(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.latest(tkModule, "v0.5.0")
	copyDir := filepath.Join(h.root, "skills", "tk")
	tk := h.recordAt("tk", "v0.4.0", tkServiceCUE, toolScript(`[ "$1 $2" = "skill list" ] && printf '%s\tclaude-code\n' "`+copyDir+`"`))
	h.recordAt("tkv", "v0.4.0", tkServiceCUE, toolScript(`[ "$1" = status ] && echo '{"running":true,"version":"v0.4.0"}'`))

	r := h.run("get", "tk", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" || len(env.Warnings) != 0 {
		t.Fatalf("exit %d: %s", r.exit, r.stdout)
	}
	g := decodeGet(t, env)
	want := getResult{
		Tool: "tk", Module: tkModule, State: "outdated", Installed: ptr("v0.4.0"), Latest: ptr("v0.5.0"), Source: ptr("go"),
		Package: ptr(tkModule + "/cmd/tk"), GoVersion: ptr("go1.27.3"), GoRequires: ptr(""), Path: ptr(tk), Found: tk,
		Pending: ptr(""), Siblings: []string{"tkv"}, Manifest: "record", ManifestVersion: ptr("v0.4.0"), Dependencies: []dependency{},
		Skill: &skillResult{Declared: true, Installed: "yes", Copies: []string{copyDir}}, Service: &serviceResult{},
		Data: []string{filepath.Join(h.env["XDG_STATE_HOME"], "tk")},
	}
	if !reflect.DeepEqual(g, want) {
		t.Errorf("tk =\n%+v\nwant\n%+v", g, want)
	}

	r = h.run("view", "tkv", "--json")
	g = decodeGet(t, decodeOne(t, r.stdout))
	wantSvc := &serviceResult{Declared: true, Probe: []string{"tkv", "status"}, Stop: []string{"tkv", "stop"}, Running: "yes", Version: "v0.4.0"}
	if !reflect.DeepEqual(g.Service, wantSvc) || g.Skill.Declared {
		t.Errorf("tkv service %+v skill %+v, want %+v", g.Service, g.Skill, wantSvc)
	}
}

func TestGetText(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.latest(tkModule, "v0.4.0")
	h.recordAt("tk", "v0.4.0", tkServiceCUE, quietTool)
	r := h.run("get", "tk")
	if r.exit != 0 {
		t.Fatalf("exit %d: %s", r.exit, r.stderr)
	}
	for _, line := range []string{"tool: tk", "state: current", "pending:", "siblings: tkv", "manifest: record (v0.4.0)", "dependencies:", "skill: declared; installed: no", "service:", "data: " + filepath.Join(h.env["XDG_STATE_HOME"], "tk")} {
		if !hasLine(r.stdout, line) {
			t.Errorf("no line %q:\n%s", line, r.stdout)
		}
	}
}

// A modified file is reported and never run.
func TestGetModified(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	tk := h.recordAt("tk", "v0.4.0", tkServiceCUE, quietTool)
	writeFile(t, tk, toolScript("exit 0"))
	r := h.run("get", "tk", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 {
		t.Fatalf("exit %d: %s", r.exit, r.stdout)
	}
	if g := decodeGet(t, env); g.State != "modified" || g.Skill.Installed != "modified" || g.Latest != nil {
		t.Errorf("tk = %+v %+v", g, g.Skill)
	}
	if _, err := os.Stat(filepath.Join(h.bin, "ran")); err == nil {
		t.Error("the modified file was run")
	}
	if len(env.Warnings) != 1 || env.Warnings[0].Code != fault.CodeConflict.String() {
		t.Errorf("warnings = %+v", env.Warnings)
	}
}

func TestGetUnrecorded(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	cue := kagiCUE + "dependencies: control: {description: \"Browser control\", tool: \"webctl\"}\n"
	h.publish(kagiModule, "v1.1.0", cue, map[string]string{"kagi": kagiModule})
	h.latest(kagiModule, "v1.1.0")
	r := h.run("get", "kagi", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || len(env.Warnings) != 0 {
		t.Fatalf("exit %d: %s", r.exit, r.stdout)
	}
	g := decodeGet(t, env)
	if g.State != "not-installed" || g.Manifest != "latest" || *g.Path != "" || *g.Installed != "" || g.Pending == nil || *g.Pending != "" || *g.Latest != "v1.1.0" || *g.Package != kagiModule {
		t.Errorf("kagi = %+v", g)
	}
	want := []dependency{{Name: "control", Description: "Browser control", Kind: "tool", Tool: "webctl", State: ptr("missing"), Fix: "p3bot install webctl"}}
	if !reflect.DeepEqual(g.Dependencies, want) {
		t.Errorf("dependencies = %+v, want %+v", g.Dependencies, want)
	}
	if g.Skill.Installed != "" || g.Service.Running != "" {
		t.Errorf("an unrecorded tool was asked: %+v %+v", g.Skill, g.Service)
	}

	r = h.run("get", "kagi")
	if !hasLine(r.stdout, "dependency control: missing: Browser control; fix: p3bot install webctl") || !hasLine(r.stdout, "manifest: latest (v1.1.0)") {
		t.Errorf("text:\n%s", r.stdout)
	}
}

// With the proxy unreachable, a tool with no record still prints its index
// facts, and what its manifest says is unknown.
func TestGetUnrecordedOffline(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.offline(tkModule)
	r := h.run("get", "tk", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("exit %d: %s", r.exit, r.stdout)
	}
	if !strings.Contains(string(env.Data), `"dependencies": null`) || !strings.Contains(string(env.Data), `"skill": null`) {
		t.Errorf("manifest fields are not null:\n%s", env.Data)
	}
	g := decodeGet(t, env)
	if g.Module != tkModule || !slices.Equal(g.Siblings, []string{"tkv"}) || g.Manifest != "unknown" || g.Latest != nil {
		t.Errorf("tk = %+v", g)
	}
	if len(env.Warnings) != 1 || env.Warnings[0].Code != fault.CodeUpstreamError.String() {
		t.Errorf("warnings = %+v", env.Warnings)
	}

	r = h.run("get", "tk")
	for _, line := range []string{"module: github.com/p3bot/tk", "path:", "installed:", "manifest: unknown", "dependencies: unknown", "skill: unknown", "service: unknown", "data: unknown"} {
		if !hasLine(r.stdout, line) {
			t.Errorf("no line %q:\n%s", line, r.stdout)
		}
	}
	if r.exit != 0 || !strings.Contains(r.stderr, "Warning: cannot read the manifest") {
		t.Errorf("exit %d, stderr %q", r.exit, r.stderr)
	}
}

func TestGetUnknownTool(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	env := requireErrorEnvelope(t, h.run("get", "nope", "--json"), fault.CodeNotFound.String())
	if !slices.Contains(env.Error.ValidValues, "tk") {
		t.Errorf("valid values = %v", env.Error.ValidValues)
	}
	requireErrorEnvelope(t, h.run("get", "--json"), fault.CodeInvalidArgument.String())
}

func TestGetInvalidRecord(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	writeFile(t, filepath.Join(h.env["XDG_STATE_HOME"], "p3bot", "records", "tk.json"), []byte("{broken"))
	r := h.run("get", "tk", "--json")
	env := decodeOne(t, r.stdout)
	g := decodeGet(t, env)
	if r.exit != 0 || g.State != "invalid" || g.Installed != nil || g.Pending != nil || g.Path != nil || g.Manifest != "unknown" {
		t.Errorf("exit %d, tk = %+v", r.exit, g)
	}
	if len(env.Warnings) != 1 || env.Warnings[0].Code != codes.RecordInvalid.String() {
		t.Errorf("warnings = %+v", env.Warnings)
	}
}

// A change in flight reports its target version without claiming the new
// file is the finished install.
func TestGetPending(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.recordAt("tk", "v0.4.0", tkServiceCUE, quietTool)
	store := record.Store{Dir: filepath.Join(h.env["XDG_STATE_HOME"], "p3bot"), BinDir: h.bin}
	tk, _ := index.Lookup("tk")
	rec, err := store.Read(tk)
	if err != nil {
		t.Fatal(err)
	}
	next := *rec.Installed
	next.Version = "v0.5.0"
	rec.Pending = &record.Pending{Build: next, Staging: filepath.Join(h.bin, ".staging", "tk"),
		PreviousSHA256: rec.Installed.SHA256, Binaries: []string{"tk"}}
	if err := store.Write(*rec); err != nil {
		t.Fatal(err)
	}

	r := h.run("get", "tk", "--json")
	env := decodeOne(t, r.stdout)
	g := decodeGet(t, env)
	if r.exit != 0 || g.State != "pending" || g.Installed == nil || *g.Installed != "v0.4.0" || g.Pending == nil || *g.Pending != "v0.5.0" {
		t.Fatalf("exit %d, update = %+v", r.exit, g)
	}
	if len(env.Warnings) != 1 || env.Warnings[0].Code != codes.ChangePending || !strings.Contains(env.Warnings[0].Message, "change to v0.5.0") {
		t.Errorf("warnings = %+v", env.Warnings)
	}
	r = h.run("get", "tk")
	if !hasLine(r.stdout, "installed: v0.4.0") || !hasLine(r.stdout, "pending: v0.5.0") {
		t.Errorf("text:\n%s", r.stdout)
	}

	// A first install has no finished version. The file may already be the
	// new one, so installed stays unknown and pending names the target.
	h = newInstallHarness(t)
	path := filepath.Join(h.bin, "tk")
	writeFile(t, path, quietTool)
	sum, _, err := record.HashFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tk, _ = index.Lookup("tk")
	pending := record.Build{Package: tk.Module + "/cmd/tk", Version: "v0.3.0", SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: rec.Installed.InstalledAt, Manifest: tkServiceCUE}
	store = record.Store{Dir: filepath.Join(h.env["XDG_STATE_HOME"], "p3bot"), BinDir: h.bin}
	if err := store.Write(record.Record{Tool: "tk", Module: tk.Module, Path: path,
		Pending: &record.Pending{Build: pending, Staging: filepath.Join(h.bin, ".staging", "tk"), Binaries: []string{"tk"}}}); err != nil {
		t.Fatal(err)
	}
	r = h.run("get", "tk", "--json")
	env = decodeOne(t, r.stdout)
	g = decodeGet(t, env)
	if r.exit != 0 || g.State != "pending" || g.Installed != nil || g.GoVersion != nil || g.Pending == nil || *g.Pending != "v0.3.0" {
		t.Fatalf("exit %d, first install = %+v", r.exit, g)
	}
	if len(env.Warnings) != 1 || !strings.Contains(env.Warnings[0].Message, "change to v0.3.0") {
		t.Errorf("warnings = %+v", env.Warnings)
	}
}

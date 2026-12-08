package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/report"
	"github.com/p3bot/p3bot/internal/update"
)

const (
	selfModule = "github.com/p3bot/p3bot"
	kagiModule = "github.com/p3bot/kagi"
	kagiCUE    = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: kagi: {package: \".\"}\n"
)

// latest makes version the answer to go list for module@latest.
func (h *installHarness) latest(module, version string) {
	h.t.Helper()
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "list", Module: module, Response: gotooltest.Response{
		Stdout: `{"Path":"` + module + `","Version":"` + version + `"}`,
	}})
}

// recordAt places body in the bin dir as name and records it at version,
// built from cue.
func (h *installHarness) recordAt(name, version, cue string, body []byte) string {
	h.t.Helper()
	tool, _ := index.Lookup(name)
	path := filepath.Join(h.bin, name)
	writeFile(h.t, path, body)
	sum, _, err := record.HashFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	store := record.Store{Dir: filepath.Join(h.env["XDG_STATE_HOME"], "p3bot"), BinDir: h.bin}
	if err := store.Write(record.Record{Tool: name, Module: tool.Module, Path: path, Installed: &record.Build{
		Package: tool.Module + "/cmd/" + name, Version: version, SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: cue,
	}}); err != nil {
		h.t.Fatal(err)
	}
	return path
}

// selfAt records a p3bot at version in the bin dir and runs as it, with
// p3bot v0.2.0 and kagi v1.1.0 published as latest and kagi recorded at
// v1.0.0.
func selfAt(t *testing.T, version string) *installHarness {
	t.Helper()
	h := newInstallHarness(t)
	h.exe = h.recordAt("p3bot", version, selfManifest, []byte("p3bot "+version))
	h.recordAt("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	h.publish(selfModule, "v0.2.0", selfManifest, map[string]string{"p3bot": selfModule + "/cmd/p3bot"})
	h.latest(selfModule, "v0.2.0")
	h.publish(kagiModule, "v1.1.0", kagiCUE, map[string]string{"kagi": kagiModule})
	h.latest(kagiModule, "v1.1.0")
	return h
}

func TestUpdateJSON(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.recordTool("tk", tkManifest, []byte("tk"))
	h.recordTool("tkv", tkManifest, []byte("tkv"))
	h.publish(tkModule, "v0.5.0", tkManifest, map[string]string{"tk": tkModule + "/cmd/tk", "tkv": tkModule + "/cmd/tkv"})
	h.latest(tkModule, "v0.5.0")
	r := h.run("update", "tk", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("exit %d: %s%s", r.exit, r.stdout, r.stderr)
	}
	want := []wireTool{
		{Tool: "tk", Status: "updated", Version: "v0.5.0", Path: filepath.Join(h.bin, "tk"), NextCommands: []string{"tk skill install"}},
		{Tool: "tkv", Status: "updated", Version: "v0.5.0", Path: filepath.Join(h.bin, "tkv")},
	}
	if got := tools(t, env); !reflect.DeepEqual(got, want) {
		t.Errorf("tools = %+v\nwant %+v", got, want)
	}
}

func TestUpdateText(t *testing.T) {
	t.Parallel()
	h := selfAt(t, "v0.2.0")
	h.env["HOME"] = h.root
	r := h.run("update", "kagi")
	if r.exit != 0 || r.stdout != "updated  kagi  v1.1.0  ~/bin/kagi\n" {
		t.Errorf("exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
}

func TestUpdateUnknownTool(t *testing.T) {
	t.Parallel()
	h := selfAt(t, "v0.1.0")
	env := requireErrorEnvelope(t, h.run("update", "kagi", "nosuchtool", "--json"), fault.CodeNotFound.String())
	if !reflect.DeepEqual(env.Error.ValidValues, index.Names()) {
		t.Errorf("valid_values = %v", env.Error.ValidValues)
	}
	if h.g.Ran() {
		t.Error("work ran before the names were validated")
	}
	requireErrorEnvelope(t, h.run("update", "tk@v1", "tkv@v2", "--json"), fault.CodeInvalidArgument.String())
}

// With no p3bot record, every recorded tool updates and p3bot reports
// unmanaged, with its hint once.
func TestUpdateUnmanaged(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.recordAt("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	h.publish(kagiModule, "v1.1.0", kagiCUE, map[string]string{"kagi": kagiModule})
	h.latest(kagiModule, "v1.1.0")
	r := h.run("update", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("exit %d: %s%s", r.exit, r.stdout, r.stderr)
	}
	want := []wireTool{
		{Tool: "p3bot", Status: "unmanaged", NextCommands: []string{"p3bot install p3bot"}},
		{Tool: "kagi", Status: "updated", Version: "v1.1.0", Path: filepath.Join(h.bin, "kagi")},
	}
	if got := tools(t, env); !reflect.DeepEqual(got, want) {
		t.Errorf("tools = %+v\nwant %+v", got, want)
	}
}

// The unmanaged row's next command is the start-of-command hint too, so it
// is printed once.
func TestUpdateUnmanagedHintOnce(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.recordAt("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	h.latest(kagiModule, "v1.0.0")
	r := h.run("update")
	if r.exit != 0 || strings.Count(r.stderr, "p3bot install p3bot") != 1 {
		t.Errorf("exit %d stderr = %q, want the install hint once", r.exit, r.stderr)
	}
}

// A p3bot other than the recorded one refuses, and so does any p3bot when
// the recorded file is gone, naming the repair.
func TestUpdateStrayRefuses(t *testing.T) {
	t.Parallel()
	h := selfAt(t, "v0.1.0")
	recorded := h.exe
	h.exe = filepath.Join(h.root, "gopath", "bin", "p3bot")
	writeFile(t, h.exe, []byte("stray"))
	for _, args := range [][]string{{"update"}, {"update", "p3bot"}, {"update", "kagi"}} {
		env := requireDomainErrorEnvelope(t, h.run(append(args, "--json")...), codes.Shadowed.String(), 78)
		if !strings.Contains(env.Error.Fix, recorded) {
			t.Errorf("%v: fix = %q, want the recorded copy", args, env.Error.Fix)
		}
	}
	if err := os.Remove(recorded); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"update"}, {"update", "p3bot"}} {
		env := requireDomainErrorEnvelope(t, h.run(append(args, "--json")...), codes.Shadowed.String(), 78)
		if !strings.HasSuffix(env.Error.Fix, "install p3bot") {
			t.Errorf("%v: fix = %q, want p3bot install p3bot", args, env.Error.Fix)
		}
	}
	if h.g.Ran() {
		t.Errorf("the stray copy did work: %q", h.g.Calls(t))
	}
	if _, err := os.Stat(recorded); err == nil {
		t.Error("update restored the recorded p3bot")
	}
}

func TestUpdateHandoffHidden(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	if r := h.run("update", "--help"); strings.Contains(r.stdout, handoffFlag) || !strings.Contains(r.stdout, "--force") {
		t.Errorf("help = %s", r.stdout)
	}
	if r := h.run("__complete", "update", "--"); strings.Contains(r.stdout, handoffFlag) || !strings.Contains(r.stdout, "--timeout") {
		t.Errorf("completion = %s", r.stdout)
	}
}

func TestUpdateBadHandoff(t *testing.T) {
	t.Parallel()
	h := selfAt(t, "v0.2.0")
	for _, payload := range []string{"", "{", `{"format":99}`} {
		env := requireErrorEnvelope(t, h.run("update", "--json", "--"+handoffFlag+"="+payload), fault.CodeInvalidArgument.String())
		if env.Error.Fix == "" {
			t.Errorf("%q: no fix", payload)
		}
	}
	valid := `{"format":1,"tool":"p3bot","status":"updated","version":"v0.2.0","path":"` + h.exe + `"}`
	requireErrorEnvelope(t, h.run("update", "kagi", "--json", "--"+handoffFlag+"="+valid), fault.CodeInvalidArgument.String())
	if h.g.Ran() {
		t.Error("work ran with a bad hand-off")
	}
}

// A self-update to a newer p3bot execs the recorded binary with the user's
// arguments and environment unchanged plus the hand-off, and the new p3bot
// prints the one report.
func TestUpdateHandsOff(t *testing.T) {
	t.Parallel()
	h := selfAt(t, "v0.1.0")
	var argv, env []string
	execs := 0
	h.exec = func(path string, gotArgv, gotEnv []string) error {
		execs++
		if path != h.exe {
			t.Errorf("exec path %s, want %s", path, h.exe)
		}
		argv, env = gotArgv, gotEnv
		return nil
	}
	r := h.run("update", "kagi", "p3bot", "--json")
	if execs != 1 || r.exit != 0 || r.stdout != "" {
		t.Fatalf("execs %d exit %d stdout %q stderr %q", execs, r.exit, r.stdout, r.stderr)
	}
	if len(argv) != 6 || !reflect.DeepEqual(argv[:5], []string{h.exe, "update", "kagi", "p3bot", "--json"}) ||
		!strings.HasPrefix(argv[5], "--"+handoffFlag+"=") {
		t.Fatalf("argv = %q", argv)
	}
	handed, err := update.DecodeHandoff(strings.TrimPrefix(argv[5], "--"+handoffFlag+"="))
	self := handed.Self
	if err != nil || self.Status != report.Updated || self.Version != "v0.2.0" || self.Path != h.exe {
		t.Errorf("hand-off = %+v, %v", self, err)
	}
	want := testSystem(h.env, nil, nil).environ()
	slices.Sort(env)
	slices.Sort(want)
	if !reflect.DeepEqual(env, want) {
		t.Errorf("env = %q, want the run's own", env)
	}
	for _, c := range h.g.Calls(t) {
		if strings.Contains(c, kagiModule) {
			t.Errorf("the old p3bot worked on kagi: %q", c)
		}
	}

	// The new p3bot, run as exec would run it.
	h.exec = func(string, []string, []string) error {
		t.Error("the new p3bot handed off again")
		return nil
	}
	r = h.run(argv[1:]...)
	out := decodeOne(t, r.stdout)
	if r.exit != 0 || out.Status != "ok" {
		t.Fatalf("exit %d: %s%s", r.exit, r.stdout, r.stderr)
	}
	got := tools(t, out)
	if len(got) != 2 || got[0].Tool != "p3bot" || got[0].Status != "updated" || got[1].Tool != "kagi" || got[1].Status != "updated" {
		t.Errorf("tools = %+v", got)
	}
}

// A hand-off result folds into the exit roll-up like any other.
func TestUpdateHandoffResultRollsUp(t *testing.T) {
	t.Parallel()
	h := selfAt(t, "v0.2.0")
	payload, err := update.EncodeHandoff(update.Handoff{Self: report.Tool{Name: "p3bot", Status: report.Updated, Version: "v0.2.0", Path: h.exe,
		Err: codes.NotOnPath.New("p3bot is not on PATH", "export PATH")}})
	if err != nil {
		t.Fatal(err)
	}
	env := requireDomainErrorEnvelope(t, h.run("update", "--json", "--"+handoffFlag+"="+payload), codes.NotOnPath.String(), 78)
	if got := tools(t, env); got[0].Tool != "p3bot" || got[0].Error == nil || got[1].Tool != "kagi" || got[1].Status != "updated" {
		t.Errorf("tools = %+v", got)
	}
}

// The warnings the old p3bot's own update raised reach the one report the
// new p3bot prints.
func TestUpdateHandoffWarningsReachReport(t *testing.T) {
	t.Parallel()
	h := selfAt(t, "v0.2.0")
	warning := fault.WarningPayload{Code: codes.ProcessRemains, Message: "p3bot's background process runs the old version",
		Fix: "restart it", Details: fault.Details{{"tool", "p3bot"}}}
	payload, err := update.EncodeHandoff(update.Handoff{
		Self:     report.Tool{Name: "p3bot", Status: report.Updated, Version: "v0.2.0", Path: h.exe},
		Warnings: []fault.WarningPayload{warning},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := h.run("update", "--json", "--"+handoffFlag+"="+payload)
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("exit %d: %s%s", r.exit, r.stdout, r.stderr)
	}
	if !slices.ContainsFunc(env.Warnings, func(w fault.WarningPayload) bool { return reflect.DeepEqual(w, warning) }) {
		t.Errorf("warnings = %+v, want %+v", env.Warnings, warning)
	}
}

func TestUpdateOlderPinDoesNotHandOff(t *testing.T) {
	t.Parallel()
	h := selfAt(t, "v0.2.0")
	h.publish(selfModule, "v0.1.0", selfManifest, map[string]string{"p3bot": selfModule + "/cmd/p3bot"})
	h.exec = func(string, []string, []string) error {
		t.Error("an older p3bot was handed the run")
		return nil
	}
	r := h.run("update", "p3bot@v0.1.0", "kagi", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 {
		t.Fatalf("exit %d: %s%s", r.exit, r.stdout, r.stderr)
	}
	got := tools(t, env)
	if len(got) != 2 || got[0].Version != "v0.1.0" || got[0].Status != "updated" || got[1].Status != "updated" {
		t.Errorf("tools = %+v", got)
	}
}

func TestWithHandoff(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ args, want []string }{
		{[]string{"update"}, []string{"update", "--handoff=P"}},
		{[]string{"--json", "update", "tk"}, []string{"--json", "update", "tk", "--handoff=P"}},
		{[]string{"update", "--", "tk"}, []string{"update", "--handoff=P", "--", "tk"}},
	} {
		if got := withHandoff(tt.args, "P"); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("withHandoff(%q) = %q, want %q", tt.args, got, tt.want)
		}
	}
}

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
)

// doctorHarness has a go whose go env reports go1.27.3 under
// GOTOOLCHAIN=auto and a proxy that knows p3bot.
func doctorHarness(t *testing.T) *installHarness {
	t.Helper()
	h := newInstallHarness(t)
	h.g = gotooltest.New(t, gotooltest.Response{Stdout: goEnvJSON})
	h.setPath(h.bin)
	h.latest(selfModule, "v0.2.0")
	return h
}

func decodeDoctor(t *testing.T, data json.RawMessage) doctorResult {
	t.Helper()
	var d doctorResult
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatalf("data is not a doctor report: %v\n%s", err, data)
	}
	return d
}

func TestDoctorHealthy(t *testing.T) {
	t.Parallel()
	h := doctorHarness(t)
	h.recordAt("kagi", "v1.0.0", kagiCUE, quietTool)
	r := h.run("doctor", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("exit %d: %s\n%s", r.exit, r.stdout, r.stderr)
	}
	d := decodeDoctor(t, env.Data)
	if len(d.Checks) != 13 || len(d.Problems) != 0 || len(d.Unchecked) != 0 {
		t.Errorf("report %+v", d)
	}
	for _, c := range d.Checks {
		if c.Status != "ok" {
			t.Errorf("%s = %s", c.Check, c.Status)
		}
	}
	r = h.run("doctor")
	if r.exit != 0 || !hasLine(r.stdout, "proxy ok") || !hasLine(r.stdout, "shadowing ok") {
		t.Errorf("text:\n%s", r.stdout)
	}
}

func TestDoctorProblems(t *testing.T) {
	t.Parallel()
	h := doctorHarness(t)
	h.recordAt("kagi", "v1.0.0", kagiCUE, quietTool)
	other := filepath.Join(h.root, "usr", "local", "bin")
	writeFile(t, filepath.Join(other, "kagi"), quietTool)
	h.setPath(other, h.bin)

	r := h.run("doctor", "--json")
	env := requireDomainErrorEnvelope(t, r, codes.ProblemsFound.String(), codes.ProblemsFound.Exit())
	d := decodeDoctor(t, env.Data)
	if len(d.Problems) != 1 {
		t.Fatalf("problems %+v", d.Problems)
	}
	p := d.Problems[0]
	if p.Check != "shadowing" || p.Code != codes.Shadowed.String() || !reflect.DeepEqual(p.Tools, []string{"kagi"}) ||
		p.Problem == "" || p.Fix == "" || p.Evidence.IsZero() {
		t.Errorf("problem %+v", p)
	}

	r = h.run("doctor")
	want := []string{"shadowing problem", "problem SHADOWED shadowing for kagi"}
	for _, w := range want {
		if !hasLine(r.stdout, w) {
			t.Errorf("no line %q:\n%s", w, r.stdout)
		}
	}
	if !strings.Contains(r.stdout, "  Evidence: Tool: kagi; Recorded: ") || !strings.Contains(r.stdout, "  Fix: remove "+filepath.Join(other, "kagi")) {
		t.Errorf("text:\n%s", r.stdout)
	}
	if r.exit != 1 || !strings.Contains(r.stderr, "PROBLEMS_FOUND") {
		t.Errorf("exit %d stderr %q", r.exit, r.stderr)
	}
}

// Only an unreachable proxy exits 75 with its own transient code.
func TestDoctorProxyUnreachable(t *testing.T) {
	t.Parallel()
	h := doctorHarness(t)
	h.offline(selfModule)
	r := h.run("doctor", "--json")
	env := requireErrorEnvelope(t, r, fault.CodeUpstreamError.String())
	if r.exit != 75 || env.Error.Transient == nil || !*env.Error.Transient {
		t.Errorf("exit %d error %+v", r.exit, env.Error)
	}
	d := decodeDoctor(t, env.Data)
	if len(d.Unchecked) != 1 || d.Unchecked[0].Check != "proxy" || d.Unchecked[0].Error.Code != fault.CodeUpstreamError.String() {
		t.Errorf("unchecked %+v", d.Unchecked)
	}
}

// Bare p3bot is offline: with every go command failing, a pending record
// is its one problem, and it runs no go and no tool.
func TestSummaryOffline(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.offline(selfModule, kagiModule)
	h.recordAt("tk", "v0.4.0", tkManifest, toolScript(""))
	h.recordAt("tkv", "v0.4.0", tkManifest, toolScript(""))
	store := record.Store{Dir: filepath.Join(h.env["XDG_STATE_HOME"], "p3bot"), BinDir: h.bin}
	if err := store.Write(record.Record{Tool: "kagi", Module: kagiModule, Path: filepath.Join(h.bin, "kagi"), Pending: &record.Pending{
		Build: record.Build{
			Package: kagiModule, Version: "v1.1.0", SHA256: strings.Repeat("ab", 32), GoVersion: "go1.27.3",
			InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: kagiCUE,
		},
		Staging: filepath.Join(h.bin, ".p3bot-staging-gone", "kagi"), Binaries: []string{"kagi"},
	}}); err != nil {
		t.Fatal(err)
	}
	agents := filepath.Join(h.root, "agents")
	writeFile(t, filepath.Join(agents, "codex"), []byte("#!/bin/sh\n"))
	writeFile(t, filepath.Join(agents, "claude"), []byte("#!/bin/sh\n"))
	h.setPath(h.bin, agents)

	r := h.run()
	want := "p3bot " + testVersion + fmt.Sprintf("\nTools: 2 of %d installed\n", len(index.Tools())) + "Problems: 1 (p3bot doctor)\nAgents: claude-code, codex\n"
	if r.exit != 0 || r.stdout != want {
		t.Errorf("exit %d stdout:\n%s\nwant:\n%s\nstderr: %s", r.exit, r.stdout, want, r.stderr)
	}
	if calls := h.g.Calls(t); len(calls) != 0 {
		t.Errorf("go ran: %v", calls)
	}
	if _, err := os.Stat(filepath.Join(h.bin, "ran")); !os.IsNotExist(err) {
		t.Errorf("a tool ran: %v", err)
	}

	r = h.run("--json")
	env := decodeOne(t, r.stdout)
	var got summaryResult
	if err := json.Unmarshal(env.Data, &got); err != nil {
		t.Fatal(err)
	}
	one := 1
	if wantRes := (summaryResult{Version: testVersion, Installed: 2, Managed: len(index.Tools()), Problems: &one, Agents: []string{"claude-code", "codex"}}); !reflect.DeepEqual(got, wantRes) {
		t.Errorf("summary %+v, want %+v", got, wantRes)
	}
}

// A counted check that could not run, with no problem, makes the count
// unknown.
func TestSummaryUnknown(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.recordAt("snag", "v1.0.0", "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: snag: {package: \".\"}\n"+
		"dependencies: browser: {description: \"A browser\", any_of: [\"no-such-browser\"], paths: linux: [\"~/browser\"], obtain: {linux: \"a\", darwin: \"b\"}}\n", quietTool)
	delete(h.env, "HOME")
	r := h.run()
	if r.exit != 0 || !hasLine(r.stdout, "Problems: unknown (p3bot doctor)") || !hasLine(r.stdout, "Agents: none found") {
		t.Errorf("exit %d:\n%s%s", r.exit, r.stdout, r.stderr)
	}
	var got map[string]any
	if err := json.Unmarshal(decodeOne(t, h.run("--json").stdout).Data, &got); err != nil {
		t.Fatal(err)
	}
	if v, ok := got["problems"]; !ok || v != nil {
		t.Errorf("problems = %v, want null", v)
	}
}

// doctor and bare p3bot change no binary, record, or config file, and
// doctor leaves staging in place.
func TestDoctorChangesNothing(t *testing.T) {
	t.Parallel()
	h := doctorHarness(t)
	h.recordAt("tk", "v0.4.0", tkServiceCUE, toolScript(`[ "$1 $2" = "skill list" ] && exit 0`))
	h.recordAt("tkv", "v0.4.0", tkServiceCUE, toolScript(`[ "$1" = status ] && echo '{"running":false}'`))
	writeFile(t, filepath.Join(h.env["XDG_STATE_HOME"], "p3bot", "records", "kagi.json"), []byte("{broken"))
	writeFile(t, filepath.Join(h.bin, ".p3bot-staging-left", "tk"), quietTool)
	writeConfigFile(t, h.env, "version_cache_ttl: \"2h\"\n")
	dirs := []string{h.bin, filepath.Join(h.env["XDG_STATE_HOME"], "p3bot"), filepath.Join(h.env["XDG_CONFIG_HOME"], "p3bot")}
	// The tools log each run beside themselves; that log is the only file
	// a run may add.
	snap := func() map[string]string {
		s := snapshot(t, dirs)
		delete(s, filepath.Join(h.bin, "ran"))
		return s
	}
	before := snap()
	for _, args := range [][]string{{"doctor"}, {"doctor", "--json"}, {}, {"--json"}} {
		r := h.run(args...)
		if r.exit != 1 && r.exit != 0 {
			t.Errorf("%v: exit %d: %s%s", args, r.exit, r.stdout, r.stderr)
		}
		if after := snap(); !reflect.DeepEqual(after, before) {
			t.Fatalf("%v changed files:\nbefore %v\nafter  %v", args, before, after)
		}
	}
	if _, err := os.Stat(filepath.Join(h.bin, ".p3bot-staging-left")); err != nil {
		t.Errorf("staging removed: %v", err)
	}
}

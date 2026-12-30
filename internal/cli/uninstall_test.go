package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
)

// quietTool answers every command with exit 0 and no output: no skill
// installed. It uses only shell builtins, because the harness PATH holds no
// system directories.
var quietTool = []byte("#!/bin/sh\nexit 0\n")

// recordTool places body in the bin dir as name and records it as
// installed from manifest.
func (h *installHarness) recordTool(name, manifest string, body []byte) string {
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
		Package: tool.Module + "/cmd/" + name, Version: "v0.4.0", SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: manifest,
	}}); err != nil {
		h.t.Fatal(err)
	}
	return path
}

func (h *installHarness) recorded() []string {
	h.t.Helper()
	entries, _ := os.ReadDir(filepath.Join(h.env["XDG_STATE_HOME"], "p3bot", "records"))
	var out []string
	for _, e := range entries {
		out = append(out, strings.TrimSuffix(e.Name(), ".json"))
	}
	return out
}

const selfManifest = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: p3bot: {package: \"./cmd/p3bot\"}\n"

func TestUninstallJSON(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	tk := h.recordTool("tk", strings.Replace(tkManifest, "binaries:", "data: xdg: tk: [\"config\", \"data\"]\nbinaries:", 1), quietTool)
	// Only the data tier was ever used.
	data := filepath.Join(h.env["XDG_DATA_HOME"], "tk")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	r := h.run("uninstall", "tk", "kagi", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" || r.stderr != "" {
		t.Fatalf("exit %d: %s%s", r.exit, r.stdout, r.stderr)
	}
	want := []wireTool{
		{Tool: "tk", Status: "removed", Version: "v0.4.0", Path: tk, KeptData: []string{data}},
		{Tool: "kagi", Status: "absent", Path: filepath.Join(h.bin, "kagi")},
	}
	if got := tools(t, env); !reflect.DeepEqual(got, want) {
		t.Errorf("tools = %+v, want %+v", got, want)
	}
	var got []string
	for _, w := range env.Warnings {
		got = append(got, w.Code)
	}
	if want := []string{codes.LocalSkillsUnchecked, fault.WarningAlreadyDeleted}; !reflect.DeepEqual(got, want) {
		t.Errorf("warnings = %v, want %v", got, want)
	}
	if _, err := os.Stat(tk); err == nil {
		t.Error("tk remains")
	}
}

func TestUninstallText(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.env["HOME"] = h.root
	h.recordTool("kagi", "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: kagi: {package: \".\"}\ndata: paths: [\"~/.kagi\"]\n", quietTool)
	if err := os.MkdirAll(filepath.Join(h.root, ".kagi"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := h.run("remove", "kagi")
	if r.exit != 0 {
		t.Fatalf("exit %d: %s", r.exit, r.stderr)
	}
	if want := "removed  kagi  v0.4.0  ~/bin/kagi\n  Data kept: ~/.kagi\n"; r.stdout != want {
		t.Errorf("stdout =\n%s\nwant\n%s", r.stdout, want)
	}
}

// An unknown name fails the whole command before any work.
func TestUninstallUnknownTool(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	tk := h.recordTool("tk", tkManifest, quietTool)
	env := requireErrorEnvelope(t, h.run("uninstall", "tk", "nosuchtool", "--json"), fault.CodeNotFound.String())
	if !reflect.DeepEqual(env.Error.ValidValues, index.Names()) {
		t.Errorf("valid values = %v", env.Error.ValidValues)
	}
	if _, err := os.Stat(tk); err != nil || !reflect.DeepEqual(h.recorded(), []string{"tk"}) {
		t.Error("tk was touched")
	}
}

func TestUninstallArguments(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		args []string
		code string
	}{
		{[]string{"uninstall"}, fault.CodeInputRequired.String()},
		{[]string{"uninstall", "--all", "tk"}, fault.CodeInvalidArgument.String()},
		{[]string{"uninstall", "--bogus"}, fault.CodeInvalidArgument.String()},
	} {
		requireErrorEnvelope(t, newInstallHarness(t).run(append(tt.args, "--json")...), tt.code)
	}
}

// A conflict keeps its exit code and carries every tool's result.
func TestUninstallConflict(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	path := filepath.Join(h.bin, "kagi")
	writeFile(t, path, quietTool)
	env := requireErrorEnvelope(t, h.run("uninstall", "kagi", "--force", "--json"), fault.CodeConflict.String())
	if got := tools(t, env); len(got) != 1 || got[0].Status != "kept" || got[0].Error == nil {
		t.Errorf("tools = %+v", got)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("--force removed a file p3bot did not install")
	}
}

// uninstall --all, then uninstall p3bot, each exit 0, ends with no records.
func TestUninstallAllThenSelf(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.exe = h.recordTool("p3bot", selfManifest, quietTool)
	h.recordTool("tk", tkManifest, quietTool)
	h.recordTool("tkv", tkManifest, quietTool)

	env := requireErrorEnvelope(t, h.run("uninstall", "p3bot", "--json"), fault.CodeConflict.String())
	if !strings.HasPrefix(env.Error.Fix, "p3bot uninstall --all, then p3bot uninstall p3bot") {
		t.Errorf("fix = %q", env.Error.Fix)
	}

	r := h.run("uninstall", "--all", "--json")
	env = decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("--all: exit %d\n%s", r.exit, r.stdout)
	}
	var statuses []string
	for _, tool := range tools(t, env) {
		statuses = append(statuses, tool.Tool+"="+tool.Status)
	}
	if !reflect.DeepEqual(statuses, []string{"tk=removed", "tkv=removed", "p3bot=kept"}) {
		t.Errorf("--all = %v", statuses)
	}
	if got := tools(t, env)[2].NextCommands; !reflect.DeepEqual(got, []string{"p3bot uninstall p3bot"}) {
		t.Errorf("p3bot next commands = %v", got)
	}
	if got := h.recorded(); !reflect.DeepEqual(got, []string{"p3bot"}) {
		t.Errorf("records after --all = %v", got)
	}
	r = h.run("uninstall", "p3bot")
	if r.exit != 0 || len(h.recorded()) != 0 {
		t.Fatalf("uninstall p3bot: exit %d records %v\n%s", r.exit, h.recorded(), r.stderr)
	}
	if _, err := os.Stat(h.exe); err == nil {
		t.Error("p3bot remains")
	}
}

// A p3bot other than the recorded one refuses to uninstall anything.
func TestUninstallStrayRefuses(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.recordTool("p3bot", selfManifest, quietTool)
	kagi := h.recordTool("kagi", "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: kagi: {package: \".\"}\n", quietTool)
	h.exe = filepath.Join(h.root, "elsewhere", "p3bot")
	writeFile(t, h.exe, []byte("stray"))
	requireDomainErrorEnvelope(t, h.run("uninstall", "kagi", "--json"), codes.Shadowed.String(), 78)
	if _, err := os.Stat(kagi); err != nil {
		t.Error("a stray p3bot removed kagi")
	}
}

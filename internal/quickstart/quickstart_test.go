package quickstart_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/p3bot/x/skill/catalog"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/quickstart"
	"github.com/p3bot/p3bot/internal/record"
)

const (
	tkCUE = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: {\n\ttk: {package: \"./cmd/tk\", skill: true}\n\ttkv: {package: \"./cmd/tkv\"}\n}\n"
	// snagCUE declares a browser that is never on the test PATH, and one
	// only a home-relative path could provide.
	snagCUE = `schema: 1
platforms: ["linux/amd64"]
binaries: snag: {package: ".", skill: true}
dependencies: {
	browser: {
		description: "A Chromium-family browser"
		any_of: ["qs-test-chromium"]
		obtain: {linux: "install chromium with your package manager", darwin: "brew install --cask chromium"}
	}
	profile: {
		description: "A browser profile"
		any_of: ["qs-test-profile"]
		paths: linux: ["~/apps/profile"]
		obtain: {linux: "create the profile", darwin: "create the profile"}
	}
}
`
	kagiCUE = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: kagi: {package: \".\", skill: true}\n"
)

// machine is a state tier, a bin dir, a home, and a directory of agent
// binaries.
type machine struct {
	t      *testing.T
	store  record.Store
	home   string
	agents string
	path   string
}

func newMachine(t *testing.T) *machine {
	t.Helper()
	root := t.TempDir()
	m := &machine{t: t, store: record.Store{Dir: filepath.Join(root, "state"), BinDir: filepath.Join(root, "bin")},
		home: filepath.Join(root, "home"), agents: filepath.Join(root, "agents")}
	m.path = m.store.BinDir + string(os.PathListSeparator) + m.agents
	m.write(filepath.Join(m.agents, "claude"), "#!/bin/sh\n")
	return m
}

func (m *machine) write(path, body string) {
	m.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		m.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		m.t.Fatal(err)
	}
}

// record places name in the bin dir and records it at version with cue
// as its manifest.
func (m *machine) record(name, version, cue string) string {
	m.t.Helper()
	tool, _ := index.Lookup(name)
	path := filepath.Join(m.store.BinDir, name)
	m.write(path, name+" "+version)
	sum, _, err := record.HashFile(path)
	if err != nil {
		m.t.Fatal(err)
	}
	if err := m.store.Write(record.Record{Tool: name, Module: tool.Module, Path: path, Installed: &record.Build{
		Package: tool.Module + "/cmd/" + name, Version: version, SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: cue,
	}}); err != nil {
		m.t.Fatal(err)
	}
	return path
}

// pending adds an unfinished change to version to name's record.
func (m *machine) pending(name, version string) {
	m.t.Helper()
	tool, _ := index.Lookup(name)
	r, err := m.store.Read(tool)
	if err != nil {
		m.t.Fatal(err)
	}
	next := *r.Installed
	next.Version = version
	r.Pending = &record.Pending{Build: next, Staging: filepath.Join(m.store.BinDir, ".staging", name),
		PreviousSHA256: r.Installed.SHA256, Binaries: []string{name}}
	if err := m.store.Write(*r); err != nil {
		m.t.Fatal(err)
	}
}

func (m *machine) env() quickstart.Env {
	look := func(name string) (string, error) {
		if p, ok := pathcheck.Find(name, m.path); ok {
			return p, nil
		}
		return "", os.ErrNotExist
	}
	return quickstart.Env{
		Store:  m.store,
		PATH:   m.path,
		Deps:   deps.Env{PATH: m.path, Home: m.home, GOOS: "linux", Owned: m.store.Owns},
		Agents: catalog.Env{Home: m.home, LookPath: look, GOOS: "linux"},
	}
}

func (m *machine) prompt() string {
	m.t.Helper()
	p, w := quickstart.Prompt(context.Background(), m.env())
	if len(w) > 0 {
		m.t.Errorf("warnings = %+v, want none", w)
	}
	return p
}

// attention returns the prompt's needs-attention section.
func attention(prompt string) string {
	_, rest, ok := strings.Cut(prompt, "Needs attention")
	if !ok {
		return ""
	}
	section, _, _ := strings.Cut(rest, "\n\n")
	return section
}

func requireContains(t *testing.T, prompt string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(prompt, w) {
			t.Errorf("prompt lacks %q:\n%s", w, prompt)
		}
	}
}

func TestPromptInstalled(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	tk := m.record("tk", "v0.4.0", tkCUE)
	m.record("tkv", "v0.4.0", tkCUE)
	m.record("snag", "v1.2.0", snagCUE)
	m.write(filepath.Join(m.home, "apps", "profile"), "#!/bin/sh\n")
	p := m.prompt()
	requireContains(t, p,
		"Agents on PATH: claude-code\n",
		"  tk v0.4.0 at "+tk+"\n",
		"  tk skill install",
		"  snag skill install",
		"snag needs browser (A Chromium-family browser)",
		"Fix: install chromium with your package manager",
		"Not installed: start, kagi, webctl, hotseat, kb, p3bot\n",
		"  p3bot get start    #",
		"  p3bot get p3bot    #",
		"  p3bot install start kagi webctl hotseat kb p3bot    #",
		"p3bot install --all",
	)
	// The manifest declares no skill for tkv, and the profile is found
	// under home.
	if strings.Contains(p, "tkv skill install") || strings.Contains(p, "profile") {
		t.Errorf("prompt:\n%s", p)
	}
	if strings.Contains(p, "p3bot doctor") {
		t.Errorf("a healthy machine needs no doctor:\n%s", p)
	}
}

// Every binary needing attention is listed apart, with p3bot doctor and no
// command that runs it.
func TestPromptAttention(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	kagi := m.record("kagi", "v1.0.1", kagiCUE)
	m.write(kagi, "edited")
	snag := m.record("snag", "v1.2.0", snagCUE)
	if err := os.Remove(snag); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(snag, 0o755); err != nil {
		t.Fatal(err)
	}
	webctl := m.record("webctl", "v0.2.1", kagiCUE)
	if err := os.Remove(webctl); err != nil {
		t.Fatal(err)
	}
	m.write(m.store.File("hotseat"), "{not json")
	tk := m.record("tk", "v0.4.0", tkCUE)
	m.pending("tk", "v0.5.0")

	p := m.prompt()
	att := attention(p)
	requireContains(t, att, "kagi (modified): "+kagi, "snag (unknown): "+snag+" cannot be read", "webctl (missing)", "hotseat (invalid)",
		"tk (pending): a change to v0.5.0 at "+tk+" has not finished")
	requireContains(t, p, "  p3bot doctor")
	if strings.Contains(p, "Installed by p3bot") {
		t.Errorf("prompt lists a tool needing attention as installed:\n%s", p)
	}
	for _, tool := range []string{"kagi", "snag", "webctl", "hotseat", "tk"} {
		if strings.Contains(p, tool+" skill") {
			t.Errorf("prompt runs %s:\n%s", tool, p)
		}
	}
}

// With the bin dir off PATH, the skill install runs the recorded path,
// and the prompt sends the agent to p3bot doctor for PATH.
func TestPromptBinDirOffPath(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	tk := m.record("tk", "v0.4.0", tkCUE)
	m.path = m.agents
	p := m.prompt()
	requireContains(t, p, "  "+tk+" skill install", "PATH does not run this file, so fix PATH as p3bot doctor says", "  p3bot doctor")
	if strings.Contains(p, "\n  tk skill install") {
		t.Errorf("skill install by name when PATH does not run the recorded file:\n%s", p)
	}
}

func TestPromptAllInstalled(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	for _, tool := range index.Tools() {
		m.record(tool.Name, "v1.0.0", "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: "+tool.Name+": {package: \".\"}\n")
	}
	p := m.prompt()
	if strings.Contains(p, "Not installed") || strings.Contains(p, "p3bot install ") || strings.Contains(p, "p3bot get") {
		t.Errorf("prompt:\n%s", p)
	}
	requireContains(t, p, "p3bot list")
}

// Each binary is judged from its own recorded manifest. The module's
// dependency check keeps the first installed binary's parse, including a
// failure, so a later sibling does not supply it.
func TestPromptSiblingManifests(t *testing.T) {
	t.Parallel()
	const (
		tkManifest = `schema: 1
platforms: ["linux/amd64"]
binaries: tk: {package: "./cmd/tk", skill: true}
dependencies: editor: {
	description: "An editor"
	any_of: ["qs-test-editor"]
	obtain: {linux: "install the editor", darwin: "install the editor"}
}
`
		tkvManifest = `schema: 1
platforms: ["linux/amd64"]
binaries: tkv: {package: "./cmd/tkv", skill: true}
dependencies: pager: {
	description: "A pager"
	any_of: ["qs-test-pager"]
	obtain: {linux: "install the pager", darwin: "install the pager"}
}
`
		broken = "schema: {"
	)
	tests := []struct {
		name       string
		tk, tkv    string
		want, lack []string
	}{
		{
			name: "tk readable, tkv unreadable",
			tk:   tkManifest, tkv: broken,
			want: []string{
				"  tk v0.4.0 at ",
				"  tkv v0.4.0 at ",
				"tk skill install",
				"Skill and dependencies unknown:\n  tkv: the manifest p3bot recorded for it cannot be read\n",
				"qs-test-editor",
				"install the editor",
				"  p3bot doctor",
			},
			lack: []string{"tkv skill", "Needs attention", "qs-test-pager"},
		},
		{
			name: "tk unreadable, tkv readable",
			tk:   broken, tkv: tkvManifest,
			want: []string{
				"  tk v0.4.0 at ",
				"  tkv v0.4.0 at ",
				"tkv skill install",
				"Skill and dependencies unknown:\n  tk: the manifest p3bot recorded for it cannot be read\n",
				"  p3bot doctor",
			},
			lack: []string{"tk skill", "Needs attention", "qs-test-editor", "qs-test-pager"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.record("tk", "v0.4.0", tt.tk)
			m.record("tkv", "v0.4.0", tt.tkv)
			p := m.prompt()
			requireContains(t, p, tt.want...)
			for _, bad := range tt.lack {
				if strings.Contains(p, bad) {
					t.Errorf("prompt contains %q:\n%s", bad, p)
				}
			}
		})
	}
}

// An unreadable recorded manifest leaves the tool installed, with its
// skill and dependencies unknown.
func TestPromptManifestUnreadable(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.record("kagi", "v1.0.1", "schema: {")
	p := m.prompt()
	requireContains(t, p, "  kagi v1.0.1 at ",
		"Skill and dependencies unknown:\n  kagi: the manifest p3bot recorded for it cannot be read\n", "  p3bot doctor")
	if strings.Contains(p, "Needs attention") || strings.Contains(p, "kagi skill install") {
		t.Errorf("prompt:\n%s", p)
	}
}

// With the home directory unreadable, agents on PATH are still named, and
// what lies under home is reported unknown with HOME_UNKNOWN.
func TestPromptHomeUnknown(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.record("snag", "v1.2.0", snagCUE)
	env := m.env()
	homeErr := errors.New("$HOME is not defined")
	env.Agents.Home, env.Agents.HomeErr = "", homeErr
	env.Deps.Home, env.Deps.HomeErr = "", homeErr
	p, warnings := quickstart.Prompt(context.Background(), env)
	requireContains(t, p, "Agents on PATH: claude-code\n", "skills roots are unknown", "p3bot env", "cannot tell whether profile is present")
	if len(warnings) != 2 {
		t.Fatalf("warnings = %+v, want HOME_UNKNOWN for skills roots and dependencies", warnings)
	}
	for _, w := range warnings {
		if w.Code != codes.HomeUnknown.String() || w.Message == "" || w.Fix == "" {
			t.Errorf("warning = %+v", w)
		}
	}
}

func TestPromptNoAgents(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.path = m.store.BinDir
	requireContains(t, m.prompt(), "Agents on PATH: none found\n")
}

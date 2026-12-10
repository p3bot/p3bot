package deps_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/manifest"
)

const src = `schema: 1
platforms: ["linux/amd64"]
binaries: snag: {package: "."}
dependencies: {
	browser: {
		description: "A Chromium-family browser"
		any_of: ["google-chrome", "chromium"]
		paths: linux: ["~/apps/chrome"]
		obtain: {linux: "install chromium with your package manager", darwin: "brew install --cask chromium"}
	}
	control: {description: "Browser control", tool: "webctl"}
	future: {description: "A tool this p3bot does not know", tool: "zzz"}
}
`

func parse(t *testing.T) manifest.Manifest {
	t.Helper()
	m, err := manifest.Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMissing(t *testing.T) {
	t.Parallel()
	m := parse(t)
	env := deps.Env{PATH: t.TempDir(), Home: t.TempDir(), GOOS: "linux", Owned: func(string) bool { return false }}
	got := deps.Missing(m, []string{"snag"}, env)
	if len(got) != 3 {
		t.Fatalf("warnings = %+v, want three", got)
	}
	want := map[string]string{
		"browser": "install chromium with your package manager",
		"control": "p3bot install webctl",
		"future":  "p3bot update p3bot, then p3bot install zzz",
	}
	for _, w := range got {
		dep := w.Details[0][1]
		if w.Code != codes.DependencyMissing || w.Fix != want[dep] || !strings.HasPrefix(w.Message, "snag needs ") {
			t.Errorf("warning %+v, want fix %q naming snag", w, want[dep])
		}
	}
	if !strings.Contains(got[0].Message, "A Chromium-family browser") {
		t.Errorf("message %q lacks the description", got[0].Message)
	}
	env.GOOS = "darwin"
	if w := deps.Missing(m, []string{"snag"}, env)[0]; w.Fix != "brew install --cask chromium" {
		t.Errorf("darwin fix = %q", w.Fix)
	}
}

func TestFound(t *testing.T) {
	t.Parallel()
	m := parse(t)
	bin, home := t.TempDir(), t.TempDir()
	owned := func(tool string) bool { return tool == "webctl" || tool == "zzz" }
	env := deps.Env{PATH: bin, Home: home, GOOS: "linux", Owned: owned}

	exe := func(p string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	exe(filepath.Join(home, "apps", "chrome"))
	if got := deps.Missing(m, []string{"snag"}, env); len(got) != 0 {
		t.Errorf("with the browser at a manifest path: %+v", got)
	}
	if err := os.RemoveAll(filepath.Join(home, "apps")); err != nil {
		t.Fatal(err)
	}
	exe(filepath.Join(bin, "chromium"))
	if got := deps.Missing(m, []string{"snag"}, env); len(got) != 0 {
		t.Errorf("with chromium on PATH: %+v", got)
	}
}

// A manifest path this user cannot execute is not a found dependency.
func TestPathThisUserCannotRun(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can execute a file that has any execute bit")
	}
	t.Parallel()
	m := parse(t)
	home := t.TempDir()
	p := filepath.Join(home, "apps", "chrome")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, nil, 0o001); err != nil {
		t.Fatal(err)
	}
	got := deps.Missing(m, []string{"snag"}, deps.Env{Home: home, GOOS: "linux", Owned: func(string) bool { return true }})
	if len(got) != 1 || got[0].Details[0][1] != "browser" {
		t.Fatalf("warnings = %+v, want the browser still missing", got)
	}
}

// A tool dependency is a record, never a name on PATH.
func TestToolDependencyIgnoresPath(t *testing.T) {
	t.Parallel()
	m := parse(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "webctl"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	got := deps.Missing(m, []string{"snag", "other"}, deps.Env{PATH: bin, GOOS: "linux", Owned: func(string) bool { return false }})
	found := false
	for _, w := range got {
		if w.Details[0][1] == "control" {
			found = true
			if !strings.HasPrefix(w.Message, "snag, other need ") {
				t.Errorf("message %q", w.Message)
			}
		}
	}
	if !found {
		t.Error("webctl on PATH satisfied a tool dependency")
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	m := parse(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "chromium"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	env := deps.Env{PATH: bin, GOOS: "linux", Owned: func(tool string) bool { return tool == "webctl" }}
	got := deps.Check(m, env)
	if len(got) != 3 {
		t.Fatalf("statuses = %+v, want three", got)
	}
	want := []struct {
		name  string
		found bool
		path  string
	}{
		{"browser", true, filepath.Join(bin, "chromium")},
		{"control", true, ""},
		{"future", false, ""},
	}
	for i, w := range want {
		if s := got[i]; s.Name != w.name || s.Found != w.found || s.Path != w.path {
			t.Errorf("status %d = %+v, want %+v", i, s, w)
		}
	}
	if fix := got[2].Fix("linux"); fix != "p3bot update p3bot, then p3bot install zzz" {
		t.Errorf("fix = %q", fix)
	}
	if fix := got[0].Fix("darwin"); fix != "brew install --cask chromium" {
		t.Errorf("darwin fix = %q", fix)
	}
}

func TestCheckHomeUnknown(t *testing.T) {
	t.Parallel()
	m := parse(t)
	env := deps.Env{PATH: t.TempDir(), GOOS: "linux", HomeErr: errors.New("$HOME is not defined"), Owned: func(string) bool { return true }}
	got := deps.Check(m, env)
	if b := got[0]; b.Name != "browser" || b.Found || !b.Unknown {
		t.Errorf("browser = %+v, want unknown", b)
	}
	if w := deps.Missing(m, []string{"snag"}, env); len(w) != 0 {
		t.Errorf("Missing = %+v, want no warning for an unchecked dependency", w)
	}
	w := fault.Payload(deps.HomeUnknown(got, env))
	if w == nil || w.Code != codes.HomeUnknown.String() || w.Fix == "" || !strings.Contains(w.Message, "browser") || !strings.Contains(w.Message, "$HOME is not defined") {
		t.Errorf("HomeUnknown = %+v", w)
	}

	env.Home = t.TempDir()
	got = deps.Check(m, env)
	if b := got[0]; b.Found || b.Unknown {
		t.Errorf("browser with a home = %+v, want missing", b)
	}
	if w := deps.HomeUnknown(got, env); w != nil {
		t.Errorf("HomeUnknown with a home = %+v", w)
	}
}

package cli

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
)

const goEnvJSON = `{"GOBIN":"","GOFLAGS":"","GOPROXY":"https://proxy.golang.org,direct","GOTOOLCHAIN":"auto","GOVERSION":"go1.27.3"}`

func TestEnvJSON(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.g = gotooltest.New(t, gotooltest.Response{Stdout: goEnvJSON})
	agents := filepath.Join(h.root, "agents")
	writeFile(t, filepath.Join(agents, "claude"), []byte("#!/bin/sh\n"))
	h.setPath(h.bin, agents)
	r := h.run("env", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || len(env.Warnings) != 0 {
		t.Fatalf("exit %d: %s", r.exit, r.stdout)
	}
	var got envResult
	if err := json.Unmarshal(env.Data, &got); err != nil {
		t.Fatal(err)
	}
	if got.Directories.Bin != h.bin || got.Directories.BinSource != "P3BOT_BIN_DIR" || got.VersionCacheTTL != "1h" || got.Platform != "linux/amd64" {
		t.Errorf("env = %+v", got)
	}
	if !slices.Equal(got.Path, []string{h.bin, agents, h.g.BinDir}) {
		t.Errorf("path = %v", got.Path)
	}
	wantGo := &goFacts{Path: filepath.Join(h.g.BinDir, "go"), Version: "go1.27.3", GOPROXY: "https://proxy.golang.org,direct", GOTOOLCHAIN: "auto"}
	if !reflect.DeepEqual(got.Go, wantGo) {
		t.Errorf("go = %+v, want %+v", got.Go, wantGo)
	}
	if len(got.Agents) != 1 {
		t.Fatalf("agents = %+v, want one", got.Agents)
	}
	wantAgents := []agent{{ID: "claude-code", Name: got.Agents[0].Name, Path: filepath.Join(agents, "claude"), SkillsRoot: ptr(filepath.Join(h.env["HOME"], ".claude", "skills"))}}
	if !reflect.DeepEqual(got.Agents, wantAgents) {
		t.Errorf("agents = %+v, want %+v", got.Agents, wantAgents)
	}

	r = h.run("env")
	want := "agent claude-code: " + filepath.Join(agents, "claude") + "; skills: " + filepath.Join(h.env["HOME"], ".claude", "skills")
	if !hasLine(r.stdout, want) || !hasLine(r.stdout, "go version: go1.27.3") {
		t.Errorf("no line %q:\n%s", want, r.stdout)
	}
}

// With no go on PATH, env prints every other fact and exits 0.
func TestEnvNoGo(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.env["PATH"] = h.bin
	r := h.run("env")
	if r.exit != 0 {
		t.Fatalf("exit %d: %s", r.exit, r.stderr)
	}
	for _, line := range []string{"bin: " + h.bin + " (from P3BOT_BIN_DIR)", "PATH: " + h.bin, "go: unknown", "go version: unknown", "GOPROXY: unknown", "agents: none found"} {
		if !hasLine(r.stdout, line) {
			t.Errorf("no line %q:\n%s", line, r.stdout)
		}
	}
	if !strings.Contains(r.stderr, "Warning: Go's settings are unknown: no go command found on PATH") {
		t.Errorf("stderr = %q", r.stderr)
	}

	r = h.run("env", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || !strings.Contains(string(env.Data), `"go": null`) {
		t.Errorf("exit %d: %s", r.exit, r.stdout)
	}
	if len(env.Warnings) != 1 || env.Warnings[0].Code != codes.GoMissing.String() {
		t.Errorf("warnings = %+v", env.Warnings)
	}
}

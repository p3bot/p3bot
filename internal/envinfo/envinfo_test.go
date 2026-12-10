package envinfo_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/p3bot/x/skill/catalog"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/config"
	"github.com/p3bot/p3bot/internal/envinfo"
)

func lookIn(dir string) func(string) (string, error) {
	return func(name string) (string, error) {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err != nil {
			return "", err
		}
		return p, nil
	}
}

func TestRead(t *testing.T) {
	t.Parallel()
	bin, home := t.TempDir(), t.TempDir()
	for _, name := range []string{"go", "claude"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	var asked []string
	r := envinfo.Reader{
		Config:   config.Config{Dirs: config.Dirs{Bin: "/b"}},
		Platform: "linux/amd64",
		PATH:     bin + ":/usr/bin",
		GoEnv: func(_ context.Context, names ...string) (map[string]string, error) {
			asked = names
			return map[string]string{"GOVERSION": "go1.27.3", "GOBIN": "", "GOPROXY": "https://proxy.golang.org,direct", "GOTOOLCHAIN": "auto", "GOFLAGS": "-mod=mod"}, nil
		},
		Agents: catalog.Env{Home: home, LookPath: lookIn(bin), GOOS: "linux"},
	}
	f := r.Read(context.Background())
	if !slices.Equal(f.PATH, []string{bin, "/usr/bin"}) {
		t.Errorf("PATH = %v", f.PATH)
	}
	want := envinfo.Go{Path: filepath.Join(bin, "go"), Version: "go1.27.3", GOPROXY: "https://proxy.golang.org,direct", GOTOOLCHAIN: "auto", GOFLAGS: "-mod=mod"}
	if f.Go == nil || *f.Go != want {
		t.Errorf("go = %+v, want %+v", f.Go, want)
	}
	if !slices.Equal(asked, []string{"GOVERSION", "GOBIN", "GOPROXY", "GOTOOLCHAIN", "GOFLAGS"}) {
		t.Errorf("asked go env for %v", asked)
	}
	if len(f.Agents) != 1 || f.Agents[0].ID != "claude-code" || f.Agents[0].Path != filepath.Join(bin, "claude") ||
		!f.Agents[0].SkillsRootKnown || f.Agents[0].SkillsRoot != filepath.Join(home, ".claude", "skills") {
		t.Errorf("agents = %+v", f.Agents)
	}
	if len(f.Warnings) != 0 {
		t.Errorf("warnings = %+v", f.Warnings)
	}
}

// Facts that cannot be read are unknown with a warning, and the rest stand.
func TestReadUnknown(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := envinfo.Reader{
		Config: config.Config{Dirs: config.Dirs{Bin: "/b"}},
		PATH:   bin,
		GoEnv: func(context.Context, ...string) (map[string]string, error) {
			return nil, codes.GoMissing.New("no go command found on PATH", "install Go")
		},
		Agents: catalog.Env{HomeErr: errors.New("$HOME is not defined"), LookPath: lookIn(bin), GOOS: "linux"},
	}
	f := r.Read(context.Background())
	if f.Go != nil || f.Config.Dirs.Bin != "/b" || !slices.Equal(f.PATH, []string{bin}) {
		t.Errorf("facts = %+v", f)
	}
	if len(f.Agents) != 1 || f.Agents[0].SkillsRootKnown {
		t.Errorf("agents = %+v, want claude with an unknown skills root", f.Agents)
	}
	var got []string
	for _, w := range f.Warnings {
		got = append(got, w.Code)
		if w.Message == "" || w.Fix == "" {
			t.Errorf("warning %+v lacks a message or fix", w)
		}
	}
	if want := []string{codes.GoMissing.String(), codes.HomeUnknown.String()}; !slices.Equal(got, want) {
		t.Errorf("warnings = %v, want %v", got, want)
	}
}

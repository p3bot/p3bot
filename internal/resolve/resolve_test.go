package resolve_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
	"github.com/p3bot/p3bot/internal/resolve"
)

const validManifest = `schema: 1
platforms: ["linux/amd64", "darwin/arm64"]
binaries: tk: {package: "./cmd/tk", skill: true}
// A go requirement here is an unknown field, and never the requirement.
go: "1.20"
`

// fakeModule lays out a downloaded module and a fake go that reports it.
func fakeModule(t *testing.T, manifest, goMod string) gotool.Runner {
	t.Helper()
	dir, cache := t.TempDir(), t.TempDir()
	if manifest != "" {
		write(t, filepath.Join(dir, "p3bot.cue"), manifest)
	}
	modPath := filepath.Join(cache, "v0.4.0.mod")
	write(t, modPath, goMod)
	out, err := json.Marshal(map[string]string{
		"Path": "github.com/p3bot/tk", "Version": "v0.4.0", "Dir": dir, "GoMod": modPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	g := gotooltest.New(t, gotooltest.Response{Stdout: string(out)})
	return gotool.Runner{Env: []string{"PATH=" + g.Path(), "TMPDIR=" + t.TempDir()}}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	r := fakeModule(t, validManifest, "module github.com/p3bot/tk\n\ngo 1.27.1\n\nrequire github.com/p3bot/x v0.1.1\n")
	m, err := resolve.Load(context.Background(), r, "github.com/p3bot/tk", "latest")
	if err != nil {
		t.Fatal(err)
	}
	if m.Path != "github.com/p3bot/tk" || m.Version != "v0.4.0" {
		t.Errorf("module = %s@%s, want github.com/p3bot/tk@v0.4.0", m.Path, m.Version)
	}
	if m.GoRequires != "1.27.1" {
		t.Errorf("GoRequires = %q, want the go.mod line 1.27.1", m.GoRequires)
	}
	if b := m.Manifest.Binaries["tk"]; b.Package != "./cmd/tk" || !b.Skill {
		t.Errorf("manifest binary tk = %+v", b)
	}
}

func TestLoadNoGoLine(t *testing.T) {
	t.Parallel()
	r := fakeModule(t, validManifest, "module github.com/p3bot/tk\n")
	m, err := resolve.Load(context.Background(), r, "github.com/p3bot/tk", "v0.4.0")
	if err != nil || m.GoRequires != "" {
		t.Fatalf("Load() = %+v, %v; want no go requirement", m, err)
	}
}

func TestLoadFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		manifest string
		goMod    string
		code     string
	}{
		{"manifest missing", "", "module github.com/p3bot/tk\n\ngo 1.25.0\n", codes.ManifestMissing.String()},
		{"manifest invalid", "schema: 1\n", "module github.com/p3bot/tk\n\ngo 1.25.0\n", codes.ManifestInvalid.String()},
		{"manifest newer", "schema: 2\n", "module github.com/p3bot/tk\n\ngo 1.25.0\n", codes.ManifestInvalid.String()},
		{"go.mod unreadable", validManifest, "module github.com/p3bot/tk\n\ngo {\n", fault.CodeUnknown.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := fakeModule(t, tt.manifest, tt.goMod)
			_, err := resolve.Load(context.Background(), r, "github.com/p3bot/tk", "v0.4.0")
			p := fault.Payload(err)
			if p.Code != tt.code {
				t.Fatalf("code = %s, want %s (%v)", p.Code, tt.code, err)
			}
			if p.Fix == "" || !strings.Contains(p.Message, "github.com/p3bot/tk@v0.4.0") {
				t.Errorf("payload %+v lacks a fix or does not name the module version", p)
			}
		})
	}
}

// When go refuses the version it returns no source directory, so nothing is
// read and go's classified error comes back unchanged.
func TestLoadGoTooOld(t *testing.T) {
	t.Parallel()
	g := gotooltest.New(t, gotooltest.Response{Exit: 1, Stdout: `{
	"Path": "github.com/p3bot/tk",
	"Version": "v0.4.0",
	"Error": "github.com/p3bot/tk@v0.4.0 requires go >= 1.99.0 (running go 1.27.1; GOTOOLCHAIN=local)",
	"GoMod": "/nonexistent/v0.4.0.mod"
}`})
	r := gotool.Runner{Env: []string{"PATH=" + g.Path(), "TMPDIR=" + t.TempDir()}}
	_, err := resolve.Load(context.Background(), r, "github.com/p3bot/tk", "v0.4.0")
	p := fault.Payload(err)
	if p.Code != codes.GoTooOld.String() || p.Exit() != fault.ExitConfig {
		t.Fatalf("payload %+v, want GO_TOO_OLD exit 78", p)
	}
}

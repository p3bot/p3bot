package gotool_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
)

func installBuild(gobin string) gotool.Build {
	return gotool.Build{
		Module: "github.com/p3bot/tk", Version: "v0.4.0",
		Packages: []string{"github.com/p3bot/tk/cmd/tk", "github.com/p3bot/tk/cmd/tkv"},
		GOBIN:    gobin, GOOS: "linux", GOARCH: "amd64",
	}
}

func TestInstall(t *testing.T) {
	t.Parallel()
	g := gotooltest.NewRules(t, gotooltest.Response{Exit: 1, Stderr: "unexpected"},
		gotooltest.Rule{Cmd: "install", Module: "github.com/p3bot/tk", Response: gotooltest.Response{
			Files: map[string][]byte{"tk": []byte("tk"), "tkv": []byte("tkv")},
		}})
	gobin := t.TempDir()
	r := runner(t, g, "GOPROXY=https://goproxy.example", "GOFLAGS=-trimpath", "CGO_ENABLED=1", "GOOS=windows", "GOBIN=/elsewhere")
	if err := r.Install(context.Background(), installBuild(gobin)); err != nil {
		t.Fatal(err)
	}
	c := g.Last(t)
	want := []string{"install", "github.com/p3bot/tk/cmd/tk@v0.4.0", "github.com/p3bot/tk/cmd/tkv@v0.4.0"}
	if !reflect.DeepEqual(c.Args, want) {
		t.Errorf("args = %q, want %q", c.Args, want)
	}
	for k, v := range map[string]string{
		"GOBIN": gobin, "CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "amd64",
		"GOPROXY": "https://goproxy.example", "GOFLAGS": "-trimpath",
	} {
		if c.Env[k] != v {
			t.Errorf("%s = %q, want %q", k, c.Env[k], v)
		}
	}
	if len(c.Dup) > 0 {
		t.Errorf("variables set more than once: %v", c.Dup)
	}
	for _, name := range []string{"tk", "tkv"} {
		if fi, err := os.Stat(filepath.Join(gobin, name)); err != nil || fi.Mode().Perm()&0o111 == 0 {
			t.Errorf("%s not written executable to GOBIN: %v", name, err)
		}
	}
}

func TestInstallFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		stderr string
		code   string
	}{
		{"compile", "# github.com/p3bot/tk/cmd/tk\ncmd/tk/main.go:3:2: undefined: x\n", codes.BuildFailed.String()},
		{"network", "go: github.com/p3bot/tk/cmd/tk@v0.4.0: Get \"https://proxy.golang.org/github.com/p3bot/tk/@v/v0.4.0.info\": dial tcp: lookup proxy.golang.org: no such host\n", fault.CodeUpstreamError.String()},
		{"unrecognised", "go: something new went wrong\n", fault.CodeUnknown.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := gotooltest.New(t, gotooltest.Response{Exit: 1, Stderr: tt.stderr})
			err := runner(t, g).Install(context.Background(), installBuild(t.TempDir()))
			p := fault.Payload(err)
			if p.Code != tt.code || p.Fix == "" || p.Message == "" {
				t.Errorf("payload %+v, want %s with a message and fix", p, tt.code)
			}
		})
	}
}

func TestInstallVerbose(t *testing.T) {
	t.Parallel()
	g := gotooltest.New(t, gotooltest.Response{Stderr: "go: downloading github.com/p3bot/tk v0.4.0\n"})
	var log bytes.Buffer
	r := runner(t, g)
	r.Verbose = &log
	if err := r.Install(context.Background(), installBuild(t.TempDir())); err != nil {
		t.Fatal(err)
	}
	if log.String() != "go: downloading github.com/p3bot/tk v0.4.0\n" {
		t.Errorf("verbose log = %q", log.String())
	}
}

func TestInstallRefusesForeignPackage(t *testing.T) {
	t.Parallel()
	g := gotooltest.New(t, gotooltest.Response{})
	b := installBuild(t.TempDir())
	b.Packages = []string{"github.com/p3bot/tkx/cmd/tk"}
	if err := runner(t, g).Install(context.Background(), b); err == nil || g.Ran() {
		t.Errorf("Install() = %v, ran go: %v; want a refusal before go runs", err, g.Ran())
	}
}

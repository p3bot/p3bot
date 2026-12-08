package gotool_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
)

const downloadOK = `{
	"Path": "github.com/p3bot/tk",
	"Version": "v0.3.0",
	"Info": "/mc/cache/download/github.com/p3bot/tk/@v/v0.3.0.info",
	"GoMod": "/mc/cache/download/github.com/p3bot/tk/@v/v0.3.0.mod",
	"Zip": "/mc/cache/download/github.com/p3bot/tk/@v/v0.3.0.zip",
	"Dir": "/mc/github.com/p3bot/tk@v0.3.0",
	"Sum": "h1:jxhHplPnxZ9O2Odcb/rYucZpu6aoWZ+wD5hdAGhQrLM=",
	"GoModSum": "h1:6a3Xd/hoAqMaW0wCbPLuil3hfDNVdZpMuDNDow1ROyk="
}
`

func runner(t *testing.T, g *gotooltest.Go, env ...string) gotool.Runner {
	t.Helper()
	return gotool.Runner{Env: append([]string{"PATH=" + g.Path(), "TMPDIR=" + t.TempDir()}, env...)}
}

func TestRunnerEnvironment(t *testing.T) {
	t.Parallel()
	g := gotooltest.New(t, gotooltest.Response{Stdout: downloadOK})
	r := runner(t, g,
		"GOMODCACHE=/home/u/modcache",
		"HTTPS_PROXY=http://proxy.example:3128",
		"GOPROXY=https://goproxy.example,direct",
		"GOFLAGS=-mod=mod -modcacherw",
		"GOTOOLCHAIN=go1.27.1+auto",
		"GONOSUMDB=example.com",
		"GOWORK=/home/u/go.work",
		"GO111MODULE=off",
		"GOWORK=/home/u/other.work",
	)
	if _, err := r.Download(context.Background(), "github.com/p3bot/tk", "v0.3.0"); err != nil {
		t.Fatal(err)
	}
	c := g.Last(t)
	want := map[string]string{
		"GOMODCACHE":  "/home/u/modcache",
		"HTTPS_PROXY": "http://proxy.example:3128",
		"GOPROXY":     "https://goproxy.example,direct",
		"GOFLAGS":     "-mod=mod -modcacherw",
		"GOTOOLCHAIN": "go1.27.1+auto",
		"GONOSUMDB":   "example.com",
		"GOWORK":      "off",
		"GO111MODULE": "on",
		"PATH":        g.Path(),
	}
	for k, v := range want {
		if c.Env[k] != v {
			t.Errorf("%s = %q, want %q", k, c.Env[k], v)
		}
	}
	if len(c.Dup) > 0 {
		t.Errorf("variables set more than once: %v", c.Dup)
	}
	if want := []string{"mod", "download", "-json", "github.com/p3bot/tk@v0.3.0"}; !reflect.DeepEqual(c.Args, want) {
		t.Errorf("args = %q, want %q", c.Args, want)
	}
}

func TestRunnerWorkingDirectory(t *testing.T) {
	t.Parallel()
	g := gotooltest.New(t, gotooltest.Response{Stdout: downloadOK})
	tmp := t.TempDir()
	r := runner(t, g, "TMPDIR="+tmp)
	if _, err := r.Download(context.Background(), "github.com/p3bot/tk", "v0.3.0"); err != nil {
		t.Fatal(err)
	}
	c := g.Last(t)
	if want := []string{"go.mod"}; !reflect.DeepEqual(c.DirEntries, want) {
		t.Errorf("working directory held %q, want %q", c.DirEntries, want)
	}
	if filepath.Dir(c.Dir) != tmp && filepath.Dir(c.Dir) != resolved(t, tmp) {
		t.Errorf("working directory %s is not under the given TMPDIR %s", c.Dir, tmp)
	}
	if _, err := os.Stat(c.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("working directory %s was left behind: %v", c.Dir, err)
	}
}

func resolved(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDownload(t *testing.T) {
	t.Parallel()
	g := gotooltest.New(t, gotooltest.Response{Stdout: downloadOK})
	got, err := runner(t, g).Download(context.Background(), "github.com/p3bot/tk", "latest")
	if err != nil {
		t.Fatal(err)
	}
	want := gotool.Download{
		Path: "github.com/p3bot/tk", Version: "v0.3.0",
		Dir: "/mc/github.com/p3bot/tk@v0.3.0", GoMod: "/mc/cache/download/github.com/p3bot/tk/@v/v0.3.0.mod",
	}
	if got != want {
		t.Errorf("Download() = %+v, want %+v", got, want)
	}
}

func TestDownloadFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		resp gotooltest.Response
		code string
	}{
		{
			name: "unknown revision",
			resp: gotooltest.Response{Exit: 1, Stdout: `{"Path":"github.com/p3bot/tk","Version":"v9.9.9","Error":"github.com/p3bot/tk@v9.9.9: invalid version: unknown revision v9.9.9"}`},
			code: fault.CodeNotFound.String(),
		},
		{
			name: "no matching versions",
			resp: gotooltest.Response{Exit: 1, Stdout: `{"Path":"github.com/p3bot/tk","Version":"v1.99","Error":"module github.com/p3bot/tk: no matching versions for query \"v1.99\""}`},
			code: fault.CodeNotFound.String(),
		},
		{
			// Real output: go reports where the .mod is but returns no Dir.
			name: "too old under GOTOOLCHAIN=local",
			resp: gotooltest.Response{Exit: 1, Stdout: `{
	"Path": "github.com/p3bot/tk",
	"Version": "v9.9.9",
	"Error": "github.com/p3bot/tk@v9.9.9 requires go >= 1.99.0 (running go 1.27.1; GOTOOLCHAIN=local)",
	"Info": "/mc/cache/download/github.com/p3bot/tk/@v/v9.9.9.info",
	"GoMod": "/mc/cache/download/github.com/p3bot/tk/@v/v9.9.9.mod",
	"Zip": "/mc/cache/download/github.com/p3bot/tk/@v/v9.9.9.zip"
}`},
			code: codes.GoTooOld.String(),
		},
		{
			name: "toolchain switch failed on the network",
			resp: gotooltest.Response{
				Exit:   1,
				Stdout: `{"Path":"github.com/p3bot/tk","Version":"v9.9.9","Error":"github.com/p3bot/tk@v9.9.9 requires go >= 1.99.0 (running go 1.27.1)"}`,
				Stderr: "go: github.com/p3bot/tk@v9.9.9 requires go >= 1.99.0 (running go 1.27.1)\ngo: switching to go >= 1.99.0: module golang.org/toolchain: reading https://proxy.golang.org/golang.org/toolchain/@v/list: 502 Bad Gateway\n",
			},
			code: fault.CodeUpstreamError.String(),
		},
		{
			name: "no JSON, message on stderr",
			resp: gotooltest.Response{Exit: 1, Stderr: "go: unknown flag -json\n"},
			code: fault.CodeUnknown.String(),
		},
		{
			name: "success with unreadable output",
			resp: gotooltest.Response{Stdout: "not json"},
			code: fault.CodeUnknown.String(),
		},
		{
			name: "success for another module",
			resp: gotooltest.Response{Stdout: `{"Path":"github.com/p3bot/kagi","Version":"v0.3.0","Dir":"/d","GoMod":"/m"}`},
			code: fault.CodeUnknown.String(),
		},
		{
			name: "success without a directory",
			resp: gotooltest.Response{Stdout: `{"Path":"github.com/p3bot/tk","Version":"v9.9.9","GoMod":"/m"}`},
			code: fault.CodeUnknown.String(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := gotooltest.New(t, tt.resp)
			_, err := runner(t, g).Download(context.Background(), "github.com/p3bot/tk", "v9.9.9")
			requireCode(t, err, tt.code)
		})
	}
}

func TestLatest(t *testing.T) {
	t.Parallel()
	t.Run("resolved", func(t *testing.T) {
		t.Parallel()
		g := gotooltest.New(t, gotooltest.Response{Stdout: `{"Path":"github.com/p3bot/tk","Version":"v0.3.0","Query":"latest","GoVersion":"1.25.0"}`})
		got, err := runner(t, g).Latest(context.Background(), "github.com/p3bot/tk")
		if err != nil || got != "v0.3.0" {
			t.Fatalf("Latest() = %q, %v", got, err)
		}
		if want := []string{"list", "-m", "-json", "github.com/p3bot/tk@latest"}; !reflect.DeepEqual(g.Last(t).Args, want) {
			t.Errorf("args = %q, want %q", g.Last(t).Args, want)
		}
	})
	t.Run("rate limited", func(t *testing.T) {
		t.Parallel()
		g := gotooltest.New(t, gotooltest.Response{Exit: 1, Stderr: "go: module github.com/p3bot/tk: reading https://proxy.golang.org/github.com/p3bot/tk/@v/list: 429 Too Many Requests\n"})
		_, err := runner(t, g).Latest(context.Background(), "github.com/p3bot/tk")
		requireCode(t, err, fault.CodeRateLimited.String())
	})
	t.Run("invalid version reported", func(t *testing.T) {
		t.Parallel()
		g := gotooltest.New(t, gotooltest.Response{Stdout: `{"Path":"github.com/p3bot/tk","Version":"latest"}`})
		_, err := runner(t, g).Latest(context.Background(), "github.com/p3bot/tk")
		requireCode(t, err, fault.CodeUnknown.String())
	})
}

func TestGoMissing(t *testing.T) {
	t.Parallel()
	notExec := t.TempDir()
	if err := os.WriteFile(filepath.Join(notExec, "go"), []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	// A real fake go reached only through a relative PATH entry.
	relative, err := filepath.Rel(cwd, gotooltest.New(t, gotooltest.Response{}).BinDir)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		env  []string
	}{
		{"no PATH", nil},
		{"empty PATH", []string{"PATH="}},
		{"no go on PATH", []string{"PATH=" + t.TempDir()}},
		{"go not executable", []string{"PATH=" + notExec}},
		{"relative entry", []string{"PATH=" + relative}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := gotool.Runner{Env: tt.env}
			_, err := r.Latest(context.Background(), "github.com/p3bot/tk")
			p := requireCode(t, err, codes.GoMissing.String())
			if p.Exit() != fault.ExitConfig {
				t.Errorf("exit = %d, want %d", p.Exit(), fault.ExitConfig)
			}
		})
	}
}

func TestContext(t *testing.T) {
	t.Parallel()
	t.Run("deadline is TIMEOUT", func(t *testing.T) {
		t.Parallel()
		g := gotooltest.New(t, gotooltest.Response{Hang: true})
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := runner(t, g).Download(ctx, "github.com/p3bot/tk", "v0.3.0")
		p := requireCode(t, err, codes.Timeout.String())
		if !p.Transient() {
			t.Error("TIMEOUT is not transient")
		}
		if strings.Contains(p.Fix, "--") {
			t.Errorf("fix %q names a flag; the runner cannot know which command set the deadline", p.Fix)
		}
		// A child left alive would hold the output open for the 5s wait delay.
		if d := time.Since(start); d > 4*time.Second {
			t.Errorf("returned after %s; the hung go and its child were not killed promptly", d)
		}
	})
	t.Run("cancellation kills go's children", func(t *testing.T) {
		t.Parallel()
		g := gotooltest.New(t, gotooltest.Response{Hang: true})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := runner(t, g)
		done := make(chan error, 1)
		go func() {
			_, err := r.Latest(ctx, "github.com/p3bot/tk")
			done <- err
		}()
		var child int
		waitFor(t, "the fake go to start its child", func() (ok bool) {
			child, ok = g.Child()
			return ok
		})
		// Do not leave the child behind when the runner fails to kill it.
		t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
		start := time.Now()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
		if d := time.Since(start); d > 4*time.Second {
			t.Errorf("returned %s after cancellation; the wait delay ran out", d)
		}
		// A killed child lingers until its new parent reaps it.
		waitFor(t, "go's child to be gone", func() bool {
			return errors.Is(syscall.Kill(child, 0), syscall.ESRCH)
		})
	})
	t.Run("cancellation keeps its cause", func(t *testing.T) {
		t.Parallel()
		g := gotooltest.New(t, gotooltest.Response{Hang: true})
		cause := errors.New("interrupted")
		ctx, cancel := context.WithCancelCause(context.Background())
		time.AfterFunc(200*time.Millisecond, func() { cancel(cause) })
		_, err := runner(t, g).Latest(ctx, "github.com/p3bot/tk")
		if !errors.Is(err, cause) {
			t.Fatalf("error = %v, want the cancellation cause", err)
		}
		if p := fault.Payload(err); p.Code != fault.CodeUnknown.String() {
			t.Errorf("code = %s, want none", p.Code)
		}
	})
}

// waitFor polls until done reports true, failing the test after 10s.
func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestInvalidInput(t *testing.T) {
	t.Parallel()
	g := gotooltest.New(t, gotooltest.Response{Stdout: downloadOK})
	r := runner(t, g)
	for _, q := range []string{"", "v1 .0", "v1\n"} {
		_, err := r.Download(context.Background(), "github.com/p3bot/tk", q)
		requireCode(t, err, fault.CodeInvalidArgument.String())
	}
	_, err := r.Download(context.Background(), "-x", "v1.0.0")
	requireCode(t, err, fault.CodeUnknown.String())
	if g.Ran() {
		t.Error("go ran for invalid input")
	}
}

func requireCode(t *testing.T, err error, code string) *fault.ErrorPayload {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s", code)
	}
	p := fault.Payload(err)
	if p.Code != code {
		t.Fatalf("code = %s, want %s (%v)", p.Code, code, err)
	}
	if p.Message == "" || p.Fix == "" {
		t.Fatalf("payload %+v lacks a message or fix", p)
	}
	return p
}

func TestGoEnv(t *testing.T) {
	t.Parallel()
	t.Run("values", func(t *testing.T) {
		t.Parallel()
		g := gotooltest.New(t, gotooltest.Response{Stdout: `{"GOBIN":"","GOPROXY":"https://proxy.golang.org,direct","GOVERSION":"go1.27.1"}`})
		got, err := runner(t, g).GoEnv(context.Background(), "GOVERSION", "GOBIN", "GOPROXY", "GOFLAGS")
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"GOVERSION": "go1.27.1", "GOBIN": "", "GOPROXY": "https://proxy.golang.org,direct", "GOFLAGS": ""}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("GoEnv() = %v, want %v", got, want)
		}
		if want := []string{"env", "-json", "GOVERSION", "GOBIN", "GOPROXY", "GOFLAGS"}; !reflect.DeepEqual(g.Last(t).Args, want) {
			t.Errorf("args = %q, want %q", g.Last(t).Args, want)
		}
	})
	t.Run("go fails", func(t *testing.T) {
		t.Parallel()
		g := gotooltest.New(t, gotooltest.Response{Exit: 1, Stderr: "go: GOPROXY list is not the empty string, but contains no entries\n"})
		_, err := runner(t, g).GoEnv(context.Background(), "GOVERSION")
		requireCode(t, err, fault.CodeUnknown.String())
		if p := fault.Payload(err); !strings.Contains(p.Message, "GOPROXY list") || p.Fix == "" {
			t.Errorf("payload = %+v, want go's text and a fix", p)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		t.Parallel()
		g := gotooltest.New(t, gotooltest.Response{Stdout: "not json"})
		_, err := runner(t, g).GoEnv(context.Background(), "GOVERSION")
		requireCode(t, err, fault.CodeUnknown.String())
	})
}

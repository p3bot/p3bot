// Package gotool runs the Go toolchain on p3bot's behalf and classifies its
// failures into p3bot's error codes.
//
// Go runs with the caller's whole environment, so every proxy, checksum, cache,
// and toolchain setting the user has applies here as it does to their own go
// commands. Only module mode is pinned: GOWORK=off and GO111MODULE=on.
package gotool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/pathcheck"
)

// pinned are set on every invocation, after the caller's environment and
// overrides, so no workspace or module-mode setting can alter a module query.
var pinned = []string{"GOWORK=off", "GO111MODULE=on"}

// scratchMod is the only file in each scratch directory. p3bot.invalid is a
// reserved name, so the file cannot name a real module, and the go line is
// old enough that the scratch module never asks Go to switch toolchains.
// A target module's own go line still does. One file, rather than an empty
// directory, is what stops Go walking up into a parent project.
const scratchMod = "module p3bot.invalid/scratch\n\ngo 1.16\n"

// waitDelay bounds how long a go command's output pipes may stay open once go
// has exited or been cancelled, for a child that left go's process group.
const waitDelay = 5 * time.Second

// Runner runs go commands.
type Runner struct {
	// Env is the caller's full environment as KEY=VALUE pairs. go is found
	// on its PATH, and each command's working directory is made in its
	// TMPDIR, not the process's. The directory holds only a throwaway go.mod,
	// so Go does not walk up into a parent module.
	Env []string
	// Log receives one debug record per command. Nil discards.
	Log *slog.Logger
	// Verbose, when set, receives a copy of everything go writes to stderr,
	// such as the build log, as it is written. A write to it that fails
	// stops the copy for that command and changes nothing else.
	Verbose io.Writer
}

// output is what a finished go command wrote. exited is set when go ran and
// exited non-zero. stdoutOver is set when go wrote more than stdoutMax to
// stdout; stdout is then empty, and a caller that parses stdout reports
// overflow instead.
type output struct {
	what       string
	stdout     []byte
	stderr     goText
	exited     bool
	stdoutOver bool
}

// overflow is the error for a stdout too large to parse.
func (o output) overflow() error {
	return fault.CodeUnknown.New(
		fmt.Sprintf("%s wrote more than %d bytes to stdout, more than p3bot reads", o.what, stdoutMax),
		"run the same go command yourself to see what it prints, and report it at https://github.com/p3bot/p3bot/issues")
}

// run runs go with args from a fresh directory that holds only a throwaway
// go.mod. extra adds per-invocation variables, such as GOBIN, over the
// caller's environment.
//
// The error is GO_MISSING when PATH has no go, TIMEOUT when ctx's deadline
// passed, ctx's cause when it was cancelled, and UNKNOWN when go could not
// be started. A non-zero exit is not an error here: it is reported in
// output.exited for the caller to classify with what go wrote. Nor is a
// stdout over stdoutMax: only a caller that parses stdout fails on it.
//
// go runs in a process group of its own, and cancelling ctx kills the whole
// group, so git, ssh, and compilers go started die with it. The group is not
// the terminal's foreground group: Ctrl-C reaches go only through ctx, so the
// caller must cancel it on a signal, and a child that reads the terminal is
// stopped instead of prompting. p3bot never prompts.
func (r Runner) run(ctx context.Context, extra []string, args ...string) (output, error) {
	env := mergeEnv(r.Env, extra, pinned)
	goBin, err := lookGo(lookup(env, "PATH"))
	if err != nil {
		return output{}, err
	}
	dir, err := os.MkdirTemp(tempParent(lookup(env, "TMPDIR")), "p3bot-go-")
	if err != nil {
		return output{}, fault.CodeUnknown.New("creating a working directory for go: "+err.Error(),
			"check that the temporary directory is writable, or set TMPDIR").WithCause(err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			r.logger().Debug("go working directory left behind", "dir", dir, "error", err)
		}
	}()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(scratchMod), 0o644); err != nil {
		return output{}, fault.CodeUnknown.New("writing a go.mod for go's working directory: "+err.Error(),
			"check that the temporary directory is writable, or set TMPDIR").WithCause(err)
	}

	var stdout stdoutBuffer
	var stderr transcript
	cmd := exec.CommandContext(ctx, goBin, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if r.Verbose != nil {
		cmd.Stderr = io.MultiWriter(&stderr, &bestEffort{w: r.Verbose, log: r.logger()})
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd.Process.Pid) }
	cmd.WaitDelay = waitDelay
	start := time.Now()
	err = cmd.Run()
	r.logger().Debug("go command", "go", goBin, "args", args, "duration", time.Since(start), "stdout_over_limit", stdout.over, "error", err)

	what := "go " + strings.Join(args, " ")
	// A killed go always fails, so a clean exit stands even if the deadline
	// passed a moment later.
	if err != nil && ctx.Err() != nil {
		return output{}, contextError(ctx, what)
	}
	out := output{what: what, stdout: stdout.b, stderr: stderr.finish(), stdoutOver: stdout.over}
	if _, ok := errors.AsType[*exec.ExitError](err); ok {
		out.exited = true
		return out, nil
	}
	if err != nil {
		return output{}, fault.CodeUnknown.New(fmt.Sprintf("running %s: %v", goBin, err), unknownFix).WithCause(err)
	}
	return out, nil
}

// killGroup kills every process in the group led by pid. A group with no
// processes left is os.ErrProcessDone, which exec does not report as a failure
// to cancel.
func killGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}

func (r Runner) logger() *slog.Logger {
	if r.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return r.Log
}

// contextError reports why ctx ended: TIMEOUT for a deadline, otherwise the
// cancellation cause unchanged, so an interrupt keeps its own exit code.
func contextError(ctx context.Context, what string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return codes.Timeout.New(what+" did not finish in the time allowed",
			"retry; if it keeps timing out, check the network and proxy settings (GOPROXY, HTTPS_PROXY)").
			WithCause(context.Cause(ctx))
	}
	return fmt.Errorf("%s: %w", what, context.Cause(ctx))
}

// Download is a module version in the module cache.
type Download struct {
	Path    string
	Version string
	// Dir is the extracted source. Read only.
	Dir string
	// GoMod is the version's go.mod file.
	GoMod string
}

// Download resolves path at query, a version or a query such as "latest",
// and fetches its source with go mod download.
func (r Runner) Download(ctx context.Context, path, query string) (Download, error) {
	target, err := target(path, query)
	if err != nil {
		return Download{}, err
	}
	out, err := r.run(ctx, nil, "mod", "download", "-json", target)
	if err != nil {
		return Download{}, err
	}
	if out.stdoutOver {
		// go's Error field is in the stdout that was not kept, so a failure
		// is classified from stderr alone.
		if out.exited {
			return Download{}, classify(target, out.stderr)
		}
		return Download{}, out.overflow()
	}
	var d struct {
		Path, Version, Dir, GoMod, Error string
	}
	jsonErr := json.Unmarshal(out.stdout, &d)
	if out.exited || d.Error != "" {
		return Download{}, classify(target, joinText(scanText(d.Error), out.stderr))
	}
	if jsonErr != nil {
		return Download{}, unknown(target, fmt.Sprintf("unreadable go mod download output: %v", jsonErr))
	}
	if d.Path != path || !semver.IsValid(d.Version) || d.Dir == "" || d.GoMod == "" {
		return Download{}, unknown(target, fmt.Sprintf("go mod download reported path %q version %q dir %q go.mod %q", d.Path, d.Version, d.Dir, d.GoMod))
	}
	return Download{Path: d.Path, Version: d.Version, Dir: d.Dir, GoMod: d.GoMod}, nil
}

// Latest returns the version go resolves path@latest to. Retracted versions
// are skipped, as go does.
func (r Runner) Latest(ctx context.Context, path string) (string, error) {
	target, err := target(path, "latest")
	if err != nil {
		return "", err
	}
	out, err := r.run(ctx, nil, "list", "-m", "-json", target)
	if err != nil {
		return "", err
	}
	if out.exited {
		return "", classify(target, out.stderr)
	}
	if out.stdoutOver {
		return "", out.overflow()
	}
	var m struct{ Path, Version string }
	if err := json.Unmarshal(out.stdout, &m); err != nil {
		return "", unknown(target, fmt.Sprintf("unreadable go list output: %v", err))
	}
	if m.Path != path || !semver.IsValid(m.Version) {
		return "", unknown(target, fmt.Sprintf("go list reported path %q version %q", m.Path, m.Version))
	}
	return m.Version, nil
}

// GoEnv returns go's values for the named variables, as go env reports them
// in this environment. Every name is in the result; one go does not know is
// empty.
func (r Runner) GoEnv(ctx context.Context, names ...string) (map[string]string, error) {
	what := "go env " + strings.Join(names, " ")
	out, err := r.run(ctx, nil, append([]string{"env", "-json"}, names...)...)
	if err != nil {
		return nil, err
	}
	if out.exited {
		return nil, classify(what, out.stderr)
	}
	if out.stdoutOver {
		return nil, out.overflow()
	}
	vals := map[string]string{}
	if err := json.Unmarshal(out.stdout, &vals); err != nil {
		return nil, unknown(what, fmt.Sprintf("unreadable go env output: %v", err))
	}
	res := make(map[string]string, len(names))
	for _, n := range names {
		res[n] = vals[n]
	}
	return res, nil
}

// Build is one go install of packages from a single module version.
type Build struct {
	Module  string
	Version string
	// Packages are import paths inside Module.
	Packages []string
	// GOBIN is the directory go writes the binaries to.
	GOBIN string
	// GOOS and GOARCH pin the platform, so a GOOS or GOARCH in the caller's
	// environment cannot build a binary for another machine.
	GOOS, GOARCH string
}

// Install runs go install for b with cgo off. A failure is classified from
// go's text: only a recognised compile failure is BUILD_FAILED.
func (r Runner) Install(ctx context.Context, b Build) error {
	at, err := target(b.Module, b.Version)
	if err != nil {
		return err
	}
	if len(b.Packages) == 0 || !filepath.IsAbs(b.GOBIN) || b.GOOS == "" || b.GOARCH == "" {
		return unknown(at, fmt.Sprintf("incomplete build request: packages %q, GOBIN %q, platform %s/%s", b.Packages, b.GOBIN, b.GOOS, b.GOARCH))
	}
	args := []string{"install"}
	for _, p := range b.Packages {
		if p != b.Module && !strings.HasPrefix(p, b.Module+"/") {
			return unknown(at, fmt.Sprintf("package %q is not inside module %s", p, b.Module))
		}
		if err := module.CheckImportPath(p); err != nil {
			return unknown(at, fmt.Sprintf("invalid package path %q: %v", p, err))
		}
		args = append(args, p+"@"+b.Version)
	}
	extra := []string{"GOBIN=" + b.GOBIN, "CGO_ENABLED=0", "GOOS=" + b.GOOS, "GOARCH=" + b.GOARCH}
	out, err := r.run(ctx, extra, args...)
	if err != nil {
		return err
	}
	if out.exited {
		return classify(at, out.stderr)
	}
	return nil
}

// target validates a module path and version query at the boundary, before
// either reaches go's command line.
func target(path, query string) (string, error) {
	if err := module.CheckPath(path); err != nil {
		return "", fault.CodeUnknown.New(fmt.Sprintf("invalid module path %q: %v", path, err),
			"report this p3bot bug at https://github.com/p3bot/p3bot/issues").WithCause(err)
	}
	if query == "" || strings.ContainsFunc(query, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return "", fault.CodeInvalidArgument.New(
			fmt.Sprintf("version %q for %s is empty or contains spaces or control characters", query, path),
			"give a version such as v1.2.3, or leave it out for the latest")
	}
	return path + "@" + query, nil
}

// tempParent is the directory for scratch directories given the TMPDIR
// value tmpdir. A relative value is ignored, as an unset one is.
func tempParent(tmpdir string) string {
	if filepath.IsAbs(tmpdir) {
		return tmpdir
	}
	return "/tmp"
}

// lookGo finds an executable go in the directories of pathList. Relative
// entries are skipped, so go is never run from the working directory.
func lookGo(pathList string) (string, error) {
	for _, dir := range filepath.SplitList(pathList) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if p := filepath.Join(dir, "go"); pathcheck.Runnable(p) {
			return p, nil
		}
	}
	return "", codes.GoMissing.New("no go command found on PATH",
		"install Go from https://go.dev/dl/ or your package manager, and put its bin directory on PATH")
}

// mergeEnv returns base with each later list's variables applied in turn: a
// key already present keeps its position and takes the new value, and a new
// key is appended. Each key appears once.
func mergeEnv(base []string, overrides ...[]string) []string {
	out := make([]string, 0, len(base))
	at := make(map[string]int, len(base))
	for _, list := range append([][]string{base}, overrides...) {
		for _, kv := range list {
			k, _, _ := strings.Cut(kv, "=")
			if i, ok := at[k]; ok {
				out[i] = kv
				continue
			}
			at[k] = len(out)
			out = append(out, kv)
		}
	}
	return out
}

func lookup(env []string, key string) string {
	v := ""
	for _, kv := range env {
		if k, val, ok := strings.Cut(kv, "="); ok && k == key {
			v = val
		}
	}
	return v
}

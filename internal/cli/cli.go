// Package cli is p3bot's Cobra command tree. It parses arguments, calls the
// operational packages, and renders their results and errors. It holds no
// operational logic of its own.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/interrupt"
	"github.com/p3bot/x/clikit/mode"
	"github.com/p3bot/x/clikit/version"
	"github.com/p3bot/x/clikit/xdg"
	"github.com/spf13/cobra"
)

// system is the process state a run sees, captured once at the edge so tests
// can supply their own. The mode and directory environments both derive from
// it, so they read the same variables.
type system struct {
	stdout    io.Writer
	stderr    io.Writer
	lookupEnv func(string) (string, bool)
	stdinTTY  bool
	stdoutTTY bool
	stderrTTY bool
	homeDir   func() (string, error)
	// workingDir is the working directory, where project-local skills
	// roots lie.
	workingDir func() (string, error)
	goos       string
	goarch     string
	version    version.Info
	// environ is the whole environment, which go runs with.
	environ func() []string
	// executable is the running binary's path.
	executable func() (string, error)
	// exec replaces the process with the program at path, as
	// syscall.Exec, returning only when it failed.
	exec func(path string, argv, env []string) error
}

func osSystem() system {
	m, d := mode.ProcessEnv(), xdg.ProcessEnv()
	return system{
		stdout:     os.Stdout,
		stderr:     os.Stderr,
		lookupEnv:  m.LookupEnv,
		stdinTTY:   m.StdinTerminal,
		stdoutTTY:  m.StdoutTerminal,
		stderrTTY:  m.StderrTerminal,
		homeDir:    d.HomeDir,
		workingDir: os.Getwd,
		goos:       d.GOOS,
		goarch:     runtime.GOARCH,
		version:    version.Resolve(""),
		environ:    os.Environ,
		executable: os.Executable,
		exec:       execBinary,
	}
}

func (s system) getenv(key string) string {
	if s.lookupEnv == nil {
		return ""
	}
	v, _ := s.lookupEnv(key)
	return v
}

func (s system) modeEnv() mode.Env {
	return mode.Env{
		LookupEnv:      s.lookupEnv,
		StdinTerminal:  s.stdinTTY,
		StdoutTerminal: s.stdoutTTY,
		StderrTerminal: s.stderrTTY,
	}
}

func (s system) xdgEnv() xdg.Env {
	return xdg.Env{Getenv: s.getenv, HomeDir: s.homeDir, GOOS: s.goos}
}

// Execute runs p3bot with the process arguments under ctx. Every error it
// returns has been printed once, is marked printed, and carries its exit code.
// A run that fails after a signal cancelled ctx reports INTERRUPTED.
// interrupt.Run sets the 128+signum exit code for any run a signal interrupts,
// successful ones included.
func Execute(ctx context.Context) error {
	return run(ctx, os.Args[1:], osSystem())
}

func run(ctx context.Context, args []string, sys system) error {
	a := newApp(sys)
	return a.execute(ctx, a.newRoot(), args)
}

func (a *app) execute(ctx context.Context, root *cobra.Command, args []string) error {
	a.args = args
	root.SetArgs(args)
	root.SetOut(a.stdout)
	root.SetErr(a.sys.stderr)
	cmd, err := root.ExecuteContextC(ctx)
	if err == nil && versionRequested(cmd) {
		err = a.data(versionResult{Version: cmd.Version})
	}
	if err == nil && a.stdout.err != nil {
		err = fmt.Errorf("writing to stdout: %w", a.stdout.err)
	}
	if err == nil {
		a.flushNotes()
		return nil
	}
	var coded fault.Coder
	if u, ok := errors.AsType[*usageError](err); ok {
		// Parsing stopped early, so the raw arguments decide the modes, and a
		// usage error outranks any mode error.
		_ = a.configure(a.rawFlags(args))
		err = fault.CodeInvalidArgument.New(u.Error(), u.cmd+" --help").WithCause(u)
	} else if !errors.As(err, &coded) {
		msg := err.Error()
		if msg == "" {
			msg = fmt.Sprintf("unclassified failure (%T)", err)
		}
		err = fault.CodeUnknown.New(msg, "rerun with --debug for details").WithCause(err)
	}
	err = a.withWarnings(interrupt.Outcome(ctx, err))
	out := a.output()
	a.log.Debug("command failed", "code", fault.Payload(err).Code, "error", err)
	err = out.Err(err)
	a.flushNotes()
	return err
}

// versionRequested reports whether Cobra handled --version for cmd. Help
// outranks it, as in Cobra, and Cobra's own version template prints nothing.
func versionRequested(cmd *cobra.Command) bool {
	if cmd == nil || cmd.Flags().Lookup("version") == nil {
		return false
	}
	help, _ := cmd.Flags().GetBool("help")
	v, _ := cmd.Flags().GetBool("version")
	return v && !help
}

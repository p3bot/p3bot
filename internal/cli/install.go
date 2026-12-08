package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/p3bot/x/clikit/duration"
	"github.com/p3bot/x/clikit/fault"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/config"
	"github.com/p3bot/p3bot/internal/gotool"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/install"
	"github.com/p3bot/p3bot/internal/latest"
	"github.com/p3bot/p3bot/internal/report"
	"github.com/p3bot/p3bot/internal/request"
	"github.com/p3bot/p3bot/internal/txn"
)

func (a *app) newInstallCmd() *cobra.Command {
	var all bool
	timeout := duration.Format(txn.DefaultTimeout)
	cmd := &cobra.Command{
		Use:   "install <tool>[@version]... | --all",
		Short: "Install tools",
		Long: `Install p3bot tools into the bin dir with go install, and record each one so
p3bot can update, uninstall, and diagnose it later.

A version is any query go accepts, such as v1.2.3, v1.2, or latest; the
resolved version is recorded. Binaries built from one module, such as tk and
tkv, always run one version. A tool already installed by p3bot is reported
as existing and left alone; use p3bot update to change its version. p3bot
never replaces a file it did not install.

Each install is a transaction: it ends with the new binaries in place or
with nothing changed, even after a crash or Ctrl-C. Afterwards, each tool
is checked against this environment's PATH, and a copy that PATH finds
first is reported as SHADOWED.`,
		Example: `  p3bot install tk
  p3bot install tk tkv kagi
  p3bot install start@v0.9.0
  p3bot install --all --json`,
		Args:              cobra.ArbitraryArgs,
		Annotations:       map[string]string{access: mutating},
		ValidArgsFunction: toolNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := duration.Parse(timeout)
			if err != nil || d <= 0 {
				return fault.CodeInvalidArgument.New(fmt.Sprintf("--timeout %q is not a positive duration", timeout),
					"give a duration such as --timeout 10m")
			}
			return a.runInstall(cmd.Context(), args, all, d)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "Install every tool p3bot manages")
	cmd.Flags().StringVar(&timeout, "timeout", timeout, "Time allowed for each module, such as 10m")
	return cmd
}

func toolNames(_ *cobra.Command, args []string, _ string) ([]cobra.Completion, cobra.ShellCompDirective) {
	var out []cobra.Completion
	for _, name := range index.Names() {
		if !slices.ContainsFunc(args, func(a string) bool { return strings.Split(a, "@")[0] == name }) {
			out = append(out, name)
		}
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

func (a *app) runInstall(ctx context.Context, args []string, all bool, timeout time.Duration) error {
	specs, err := install.Parse(args, all)
	if err != nil {
		return err
	}
	out := a.output()
	exe, err := a.sys.executable()
	if err != nil {
		a.log.Debug("running executable unknown", "error", err)
		exe = ""
	}
	home, _ := a.sys.homeDir()
	cache := latest.Cache{Dir: a.cfg.Dirs.Cache, TTL: a.cfg.VersionCacheTTL, Log: a.log}
	in := install.Installer{
		Engine:     a.engine(),
		PATH:       a.sys.getenv("PATH"),
		Home:       home,
		Executable: exe,
		Latest:     func(module string) string { return cache.Cached(module).Version },
		Timeout:    timeout,
		Progress:   out.Notice,
		Log:        a.log,
	}
	r := in.Run(ctx, specs)

	var deferred error
	if !slices.Contains(request.Names(specs), config.Name) {
		deferred = a.self.deferred
	}
	return a.report(r, home, "p3bot install", deferred)
}

// engine is the transaction engine for this run's state tier and platform.
func (a *app) engine() txn.Engine {
	runner := gotool.Runner{Env: a.sys.environ(), Log: a.log}
	if a.flags.verbose {
		runner.Verbose = a.sys.stderr
	}
	return txn.Engine{
		Store: a.store(), Runner: runner, GOOS: a.sys.goos, GOARCH: a.sys.goarch,
		Log: a.log, Progress: a.output().Notice,
	}
}

// report renders the outcome of a command that acts on several tools: its
// result, with the failures rolled up into the run's error, and each tool's
// next steps as hints. retry is the command that retries failed tools by
// name. deferred is as for report.Report.Err.
func (a *app) report(r report.Report, home, retry string, deferred error) error {
	res := newToolsResult(r, home)
	for _, t := range r.Tools {
		for _, n := range t.Next {
			a.hint(n.Reason + ": " + n.Command)
		}
	}
	retryFn := func(tools []string) string { return retry + " " + strings.Join(tools, " ") }
	if err := r.Err(retryFn, deferred); err != nil {
		return fault.WithResult(err, res, r.Warnings...)
	}
	return a.data(res, r.Warnings...)
}

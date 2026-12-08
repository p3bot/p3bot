package cli

import (
	"context"
	"fmt"
	"slices"
	"syscall"
	"time"

	"github.com/p3bot/x/clikit/duration"
	"github.com/p3bot/x/clikit/fault"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/busy"
	"github.com/p3bot/p3bot/internal/config"
	"github.com/p3bot/p3bot/internal/latest"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/txn"
	"github.com/p3bot/p3bot/internal/update"
)

// handoffFlag carries p3bot's own result and warnings from a p3bot that updated itself
// to the new one it starts for the rest. It is hidden from help and
// completion; its payload format is a contract between p3bot versions.
const handoffFlag = "handoff"

func (a *app) newUpdateCmd() *cobra.Command {
	var force bool
	var handoff string
	timeout := duration.Format(txn.DefaultTimeout)
	cmd := &cobra.Command{
		Use:   "update [tool[@version]...]",
		Short: "Update installed tools",
		Long: `Update tools p3bot installed to their latest version, or to a pinned one.
With no tools named, update every recorded tool and p3bot.

Without a pin, a tool never moves to an older version, so a pseudo-version
newer than the latest tag stays. A pin, such as tk@v0.3.0, moves in either
direction. Binaries built from one module, such as tk and tkv, move
together: updating one moves every installed sibling, and never installs
one that is absent. A recorded binary whose file is missing is restored.

p3bot never replaces a file it cannot vouch for: a binary changed since
p3bot installed it is CONFLICT, even with --force, and blocks its module.
Before replacing a binary with a background process, p3bot asks whether it
runs; a running one is CONFLICT and a check that cannot tell is
SERVICE_CHECK_FAILED. --force proceeds past both and leaves the process
running the old version. p3bot never stops or restarts a process.

p3bot updates itself first. When it moves to a newer version, the new p3bot
updates the rest, and the run prints one report.

Each module's update is a transaction: it ends with the new binaries in
place or with nothing changed, even after a crash or Ctrl-C. Afterwards,
each tool is checked against this environment's PATH.`,
		Example: `  p3bot update
  p3bot update tk
  p3bot update tk@v0.3.0 --json
  p3bot update webctl --force`,
		Args:              cobra.ArbitraryArgs,
		Annotations:       map[string]string{access: mutating},
		ValidArgsFunction: toolNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			d, err := duration.Parse(timeout)
			if err != nil || d <= 0 {
				return fault.CodeInvalidArgument.New(fmt.Sprintf("--timeout %q is not a positive duration", timeout),
					"give a duration such as --timeout 10m")
			}
			var self *update.Handoff
			if cmd.Flags().Changed(handoffFlag) {
				h, err := update.DecodeHandoff(handoff)
				if err != nil {
					return err
				}
				self = &h
			}
			return a.runUpdate(cmd.Context(), args, force, d, self)
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "Update past a running or unknown background process, leaving it running the old version; never past a file p3bot cannot vouch for")
	cmd.Flags().StringVar(&timeout, "timeout", timeout, "Time allowed for each module, such as 10m")
	cmd.Flags().StringVar(&handoff, handoffFlag, "", "p3bot's result from the p3bot that updated itself")
	if err := cmd.Flags().MarkHidden(handoffFlag); err != nil {
		panic(err)
	}
	return cmd
}

func (a *app) runUpdate(ctx context.Context, args []string, force bool, timeout time.Duration, self *update.Handoff) error {
	req, err := update.Parse(args)
	if err != nil {
		return err
	}
	if self != nil && !req.Includes(config.Name) {
		return fault.CodeInvalidArgument.New("the self-update hand-off belongs only to a run that updates p3bot",
			"the hand-off is internal to p3bot update; run p3bot update without it")
	}
	home, _ := a.sys.homeDir()
	engine := a.engine()
	// A zero TTL always looks up, and the answer refreshes the cache that
	// install and list read. The lookup is part of a module's work, so
	// --timeout bounds it.
	cache := latest.Cache{Dir: a.cfg.Dirs.Cache, Lookup: engine.Runner.Latest, Timeout: timeout, Log: a.log}
	u := update.Updater{
		Engine: engine,
		Probe:  probe.Runner{Env: a.sys.environ(), Log: a.log},
		Latest: func(ctx context.Context, module string) (string, error) {
			e, err := cache.Get(ctx, module)
			return e.Version, err
		},
		PATH:     a.sys.getenv("PATH"),
		Home:     home,
		Force:    force,
		Timeout:  timeout,
		Progress: a.output().Notice,
		Log:      a.log,
		Exec:     a.handOff,
		Handoff:  self,
	}
	r, handedOff := u.Run(ctx, req)
	if handedOff {
		// The new p3bot printed the run's report and every note.
		a.warnings, a.hints = nil, nil
		return nil
	}
	var deferred error
	if !req.Includes(config.Name) {
		deferred = a.self.deferred
	}
	return a.report(r, home, "p3bot update", deferred)
}

// handOff replaces this process with the p3bot at path, run with this run's
// arguments unchanged and the hand-off flag carrying h. It returns only
// when that failed.
func (a *app) handOff(path string, h update.Handoff) error {
	payload, err := update.EncodeHandoff(h)
	if err != nil {
		return err
	}
	argv := append([]string{path}, withHandoff(a.args, payload)...)
	a.log.Debug("exec", "path", path, "args", argv[1:])
	return a.sys.exec(path, argv, a.sys.environ())
}

// withHandoff is args with the hand-off flag added where flags are still
// parsed: before a "--" that ends them, or at the end.
func withHandoff(args []string, payload string) []string {
	flag := "--" + handoffFlag + "=" + payload
	if i := slices.Index(args, "--"); i >= 0 {
		return slices.Insert(slices.Clone(args), i, flag)
	}
	return append(slices.Clone(args), flag)
}

// execBinary replaces the process with path, retrying while the kernel
// reports the just-committed binary as busy.
func execBinary(path string, argv, env []string) error {
	return busy.Retry(context.Background(), func() error { return syscall.Exec(path, argv, env) })
}

package cli

import (
	"context"
	"slices"

	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/config"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/uninstall"
)

func (a *app) newUninstallCmd() *cobra.Command {
	var all, force bool
	cmd := &cobra.Command{
		Use:     "uninstall <tool>... | --all",
		Aliases: []string{"remove"},
		Short:   "Uninstall tools",
		Long: `Uninstall p3bot tools: delete each binary p3bot installed, and its record.

p3bot removes only a file whose hash matches its record. A file p3bot did
not install, or one changed since, is kept and reported as CONFLICT, even
with --force. A tool with no record and no file reports ALREADY_DELETED and
exits 0, so an uninstall is safe to retry. A copy that PATH still finds
elsewhere is named in a warning and left alone.

Before removing a binary, p3bot asks it whether its agent skill is installed
(<tool> skill list) and whether its background process is running, because
the commands that remove or stop them are lost with the binary. Either one
is CONFLICT, and a check that cannot tell is SKILL_CHECK_FAILED or
SERVICE_CHECK_FAILED. Project-local skill copies cannot be discovered. p3bot
never stops a process.

--all removes every recorded tool except p3bot, which is kept. Uninstall
p3bot last: while other tools are recorded, uninstalling p3bot is CONFLICT.
Uninstalling tk leaves tkv. Tool data is always kept, and the paths that
exist are named in the result.`,
		Example: `  p3bot uninstall kagi
  p3bot uninstall tk tkv --json
  p3bot uninstall --all && p3bot uninstall p3bot
  p3bot uninstall webctl --force`,
		Args:              cobra.ArbitraryArgs,
		Annotations:       map[string]string{access: mutating},
		ValidArgsFunction: toolNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runUninstall(cmd.Context(), args, all, force)
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "Uninstall every recorded tool except p3bot")
	cmd.Flags().BoolVar(&force, "force", false, "Uninstall past an installed skill, a running or unknown background process, or other recorded tools when removing p3bot; never past a file p3bot cannot vouch for")
	return cmd
}

func (a *app) runUninstall(ctx context.Context, args []string, all, force bool) error {
	req, err := uninstall.Parse(args, all)
	if err != nil {
		return err
	}
	home, _ := a.sys.homeDir()
	u := uninstall.Uninstaller{
		Engine: a.engine(),
		Probe:  probe.Runner{Env: a.sys.environ(), Log: a.log},
		PATH:   a.sys.getenv("PATH"),
		Dirs:   a.sys.xdgEnv(),
		Force:  force,
		Log:    a.log,
	}
	r := u.Run(ctx, req)
	var deferred error
	if !slices.ContainsFunc(req.Tools, func(t index.Tool) bool { return t.Name == config.Name }) {
		deferred = a.self.deferred
	}
	return a.report(r, home, "p3bot uninstall", deferred)
}

package cli

import (
	"context"
	"io"

	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/quickstart"
)

func (a *app) newQuickstartCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "quickstart",
		Short: "Print an onboarding prompt for an AI agent",
		Long: `Print a prompt for an AI agent to act on: the agents on PATH, the tools p3bot
installed, the missing dependencies of those tools, the tools that need
attention, and the exact commands to run next, including each installed
tool's agent skill install.

quickstart never touches the network and runs no go and no tool, so it is
fast and always works. It judges each tool from its install record and
file alone, so it does not say which tools are outdated: p3bot list does.
A tool whose file is missing, changed, or unreadable, or whose record is
unfinished or invalid, is listed apart with p3bot doctor as the next step.

When the home directory cannot be read, the agents found on PATH are still
named, their skills roots are unknown, and the run warns HOME_UNKNOWN and
exits 0. With --json, data is {"prompt": "..."}. quickstart changes nothing.`,
		Example: `  p3bot quickstart
  p3bot quickstart --json`,
		Args:        usageArgs(cobra.NoArgs),
		Annotations: map[string]string{access: readOnly},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runQuickstart(cmd.Context())
		},
	}
}

func (a *app) runQuickstart(ctx context.Context) error {
	prompt, warnings := quickstart.Prompt(ctx, quickstart.Env{
		Store:  a.store(),
		PATH:   a.sys.getenv("PATH"),
		Deps:   a.depsEnv(),
		Agents: a.agentEnv(),
	})
	return a.data(quickstartResult{Prompt: prompt}, warnings...)
}

// quickstartResult is the prompt, as written or under "prompt" in the
// envelope.
type quickstartResult struct {
	Prompt string `json:"prompt"`
}

func (r quickstartResult) RenderText(w io.Writer) error {
	_, err := io.WriteString(w, r.Prompt)
	return err
}

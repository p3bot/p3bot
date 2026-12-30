package cli

import (
	_ "embed"
	"io"
	"strings"

	"github.com/p3bot/x/clikit/output"
	"github.com/p3bot/x/skill"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/config"
)

//go:embed SKILL.md
var skillText string

func p3botSkill() (skill.Skill, error) {
	return skill.New(config.Name, skillText)
}

func (a *app) newSkillCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "skill",
		Aliases: []string{"skills"},
		Short:   "Print or install p3bot's agent skill",
		Long: `Print p3bot's agent skill, the SKILL.md built into this binary, to stdout,
frontmatter included. It needs no configuration and no network.

The subcommands install, list, and uninstall copies of it in the skills
directories of AI coding agents. Installed copies are snapshots of the p3bot
that wrote them: rerun p3bot skill install after updating p3bot.

The skill commands print text and have no JSON output: --json on one is
INVALID_ARGUMENT.`,
		Example: `  p3bot skill
  p3bot skill install
  p3bot skill list`,
		Args:        usageArgs(cobra.NoArgs),
		Annotations: map[string]string{skipConfig: "", textOnly: ""},
		RunE: func(*cobra.Command, []string) error {
			s, err := p3botSkill()
			if err != nil {
				return err
			}
			return a.data(text(s.Text()))
		},
	}
	cmd.AddCommand(a.newSkillInstallCmd(), a.newSkillListCmd(), a.newSkillUninstallCmd())
	return cmd
}

const skillAgentsHelp = `A named agent need not be installed. An unknown agent is AGENT_UNKNOWN,
with the valid agents listed, and an agent with no skills concept is
NO_SKILLS_CONCEPT.

--local acts on the project-local skills roots under the working directory
instead of the global ones under the home directory.`

func (a *app) newSkillInstallCmd() *cobra.Command {
	var local bool
	cmd := &cobra.Command{
		Use:   "install [agents...]",
		Short: "Install p3bot's agent skill",
		Long: `Write p3bot's SKILL.md to <root>/p3bot/SKILL.md in each target agent's
skills root, and print each written path. A root shared by several agents is
written once.

With no agents named, the targets are the installed agents that have a
skills concept, each at its primary skills root, and NO_AGENTS when there
are none. A named agent's target is its own skills root, else the shared
agents root. A skills root that cannot be read or written is
NO_SKILLS_ROOT.

` + skillAgentsHelp + `

A copy p3bot owns, one whose frontmatter name is p3bot, is replaced. Any
other file at that path is a foreign copy: install fails with CONFLICT
naming it and writes nothing to any root. So does a SKILL.md your user may
not read, with PERMISSION_DENIED.`,
		Example: `  p3bot skill install
  p3bot skill install claude-code codex
  p3bot skill install --local`,
		Args:        cobra.ArbitraryArgs,
		Annotations: map[string]string{access: mutating, textOnly: ""},
		RunE: func(_ *cobra.Command, args []string) error {
			s, err := p3botSkill()
			if err != nil {
				return err
			}
			written, err := s.Install(a.agentEnv(), location(local), args)
			if werr := a.data(lines(written)); err == nil {
				err = werr
			}
			if err != nil {
				return err
			}
			return a.self.deferred
		},
	}
	cmd.Flags().BoolVar(&local, "local", false, "Use the project-local skills roots under the working directory")
	return cmd
}

func (a *app) newSkillListCmd() *cobra.Command {
	var local bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List installed copies of p3bot's agent skill",
		Long: `Print each installed copy of p3bot's skill as <path>\t<agents>: the path of
its SKILL.md, then the installed agents whose skills roots include it,
comma-separated. The skills roots of every known agent are searched, and
the agents are empty when none found on this machine claims the copy. A
copy p3bot does not own is not listed. A root that cannot be read is an
error, printed after the copies that were found: PERMISSION_DENIED when
your user has no access to it.

With nothing installed, list prints nothing on stdout, a note on stderr,
and exits 0. --local lists the project-local skills roots under the working
directory instead of the global ones.`,
		Example: `  p3bot skill list
  p3bot skill list --local`,
		Args:        usageArgs(cobra.NoArgs),
		Annotations: map[string]string{access: readOnly, textOnly: ""},
		RunE: func(*cobra.Command, []string) error {
			s, err := p3botSkill()
			if err != nil {
				return err
			}
			copies, err := s.List(a.agentEnv(), location(local))
			out := make([]string, len(copies))
			for i, c := range copies {
				out[i] = c.Path + "\t" + strings.Join(c.Agents, ",")
			}
			if len(out) == 0 && err == nil {
				a.hint("p3bot's skill is not installed at the " + location(local).String() + " skills roots: p3bot skill install" + localFlag(local))
			}
			if werr := a.data(lines(out)); err == nil {
				err = werr
			}
			return err
		},
	}
	cmd.Flags().BoolVar(&local, "local", false, "List the project-local skills roots under the working directory")
	return cmd
}

func (a *app) newSkillUninstallCmd() *cobra.Command {
	var local bool
	cmd := &cobra.Command{
		Use:   "uninstall [agents...]",
		Short: "Uninstall p3bot's agent skill",
		Long: `Remove the copies of p3bot's skill that p3bot owns from every skills root of
the target agents, and print one line per root: removed or absent and the
directory, or kept, the directory, and why.

With no agents named, every copy p3bot owns is removed, whether or not its
agent is installed.

` + skillAgentsHelp + `

A directory is removed only when it holds SKILL.md alone and that file's
frontmatter name is p3bot. With agents named, a root that another installed
agent also uses is kept, naming that agent. An absent copy exits 0, so
uninstall is safe to retry. A root your user has no access to is
PERMISSION_DENIED, printed after the other roots' lines.`,
		Example: `  p3bot skill uninstall
  p3bot skill uninstall claude-code
  p3bot skill uninstall --local`,
		Args:        cobra.ArbitraryArgs,
		Annotations: map[string]string{access: mutating, textOnly: ""},
		RunE: func(_ *cobra.Command, args []string) error {
			s, err := p3botSkill()
			if err != nil {
				return err
			}
			removals, err := s.Uninstall(a.agentEnv(), location(local), args)
			out := make([]string, len(removals))
			for i, r := range removals {
				out[i] = string(r.Outcome) + "\t" + r.Dir
				if r.Reason != "" {
					out[i] += "\t" + r.Reason
				}
			}
			if werr := a.data(lines(out)); err == nil {
				err = werr
			}
			if err != nil {
				return err
			}
			return a.self.deferred
		},
	}
	cmd.Flags().BoolVar(&local, "local", false, "Use the project-local skills roots under the working directory")
	return cmd
}

func location(local bool) skill.Location {
	if local {
		return skill.Local
	}
	return skill.Global
}

func localFlag(local bool) string {
	if local {
		return " --local"
	}
	return ""
}

// text is output written as it is.
type text string

func (t text) RenderText(w io.Writer) error {
	_, err := io.WriteString(w, string(t))
	return err
}

var _ output.TextRenderer = lines(nil)

// lines is output written one entry per line.
type lines []string

func (l lines) RenderText(w io.Writer) error {
	var b strings.Builder
	for _, s := range l {
		b.WriteString(s + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

package cli

import (
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/p3bot/x/clikit/duration"
	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/mode"
	"github.com/p3bot/x/clikit/output"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/config"
)

const rootLong = `p3bot manages the p3bot command-line tools and reports problems with their
installation, for people and AI agents. It never prompts.

Run with no command, p3bot prints an offline summary: its version, how many
tools are installed, the problems p3bot doctor's local checks find, and the
AI agents on PATH. It never touches the network.

AI agents: run p3bot skill for p3bot's agent contract, and p3bot quickstart
for what to do next on this machine.

Results go to stdout; warnings, hints, progress, and debug output go to
stderr. With --json, stdout carries one envelope, which p3bot skill describes.

Exit codes: 0 ok, 1 failure, 2 usage, 3 not found, 4 permission, 5 conflict,
75 retry may help, 78 configuration, 130 interrupted (SIGINT),
143 terminated (SIGTERM).

Environment: P3BOT_DEBUG=1 turns on --debug and P3BOT_NO_INPUT=1 turns on
--no-input. Each accepts 1, 0, true, false, yes, or no; any other value is a
configuration error.

Configuration: P3BOT_BIN_DIR sets the install directory (default ~/.local/bin)
ahead of bin_dir in config.cue, which also accepts version_cache_ttl (such as
1h). config.cue lives in ~/.config/p3bot on Linux and
~/Library/Application Support/p3bot/config on macOS; p3bot env shows the
directories in use.`

const rootExample = `  p3bot quickstart
  p3bot install tk snag
  p3bot update`

// Help lists commands in the order they are added. Cobra's switch is for the
// whole process, so setting it for each tree would be a race.
func init() {
	cobra.EnableCommandSorting = false
}

// skipConfig marks a command that must work with a broken configuration.
// It applies to that command alone, not its subcommands.
const skipConfig = "p3bot.skip-config"

// textOnly marks a command whose output is text an agent reads directly, so
// --json is a usage error rather than an envelope wrapping prose.
const textOnly = "p3bot.text-only"

// access is the annotation every command that resolves configuration sets
// to readOnly or mutating. It decides how the start-of-command path check
// treats a p3bot other than the recorded one.
const (
	access   = "p3bot.access"
	readOnly = "read-only"
	mutating = "mutating"
)

type globalFlags struct {
	json    bool
	quiet   bool
	noInput bool
	color   string
	verbose bool
	debug   bool
}

func (f globalFlags) modeFlags() mode.Flags {
	return mode.Flags{Color: f.color, NoInput: f.noInput, JSON: f.json, Quiet: f.quiet, Debug: f.debug}
}

// app is the state of one invocation. A fresh app and command tree per run
// keeps flag values from leaking between runs.
type app struct {
	sys system
	// args are the run's arguments, which a self-update passes on.
	args   []string
	stdout *stickyWriter
	flags  globalFlags
	modes  mode.Modes
	out    *output.Output
	log    *slog.Logger
	cfg    config.Config
	// self is what the start-of-command path check found for p3bot.
	self selfCheck
	// warnings join the run's reply: its envelope under --json.
	warnings []fault.WarningPayload
	// hints are written after the run's reply, so they follow its result.
	hints []string
}

func newApp(sys system) *app {
	out := &stickyWriter{w: sys.stdout}
	sys.stdout = out
	return &app{sys: sys, stdout: out, log: slog.New(slog.DiscardHandler)}
}

// configure detects the run's modes from f and builds its one Output and
// logger from them. On a detection error the modes still carry the json,
// quiet, and decoration settings, so the caller can render that error.
func (a *app) configure(f globalFlags) error {
	m, err := mode.Detect(config.Name, f.modeFlags(), a.sys.modeEnv())
	a.modes = m
	a.out = output.New(a.stdout, a.sys.stderr, m)
	if m.Debug() {
		a.log = slog.New(slog.NewTextHandler(a.sys.stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	} else {
		a.log = slog.New(slog.DiscardHandler)
	}
	return err
}

// output returns the run's Output, configuring it from the parsed flags on
// the paths Cobra takes before setup, where a mode error is dropped.
func (a *app) output() *output.Output {
	if a.out == nil {
		_ = a.configure(a.flags)
	}
	return a.out
}

// rawFlags is the parsed flags with --json, --quiet, and --debug read from
// the raw arguments, for a parse that failed before reaching them.
func (a *app) rawFlags(args []string) globalFlags {
	f := a.flags
	f.json = flagRequested(args, "json")
	f.quiet = flagRequested(args, "quiet")
	f.debug = flagRequested(args, "debug")
	return f
}

func (a *app) newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:               config.Name,
		Short:             "Manage the p3bot tools",
		Long:              rootLong,
		Example:           rootExample,
		Version:           a.sys.version.Version,
		SilenceUsage:      true,
		SilenceErrors:     true,
		Args:              usageArgs(cobra.NoArgs),
		Annotations:       map[string]string{access: readOnly},
		PersistentPreRunE: a.setup,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runSummary(cmd.Context())
		},
	}
	root.CompletionOptions.DisableDefaultCmd = true

	pf := root.PersistentFlags()
	pf.BoolVar(&a.flags.json, "json", false, "Emit a JSON envelope on stdout")
	pf.BoolVar(&a.flags.quiet, "quiet", false, "Drop warnings and hints from stderr")
	pf.BoolVar(&a.flags.noInput, "no-input", false, "Never prompt (p3bot never prompts; accepted for consistency)")
	pf.StringVar(&a.flags.color, "color", mode.ColorAuto, "Colour on stderr: auto, always, never")
	pf.BoolVar(&a.flags.verbose, "verbose", false, "Show more detail, such as go's build log, on stderr")
	pf.BoolVar(&a.flags.debug, "debug", false, "Diagnostic logging on stderr")
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return &usageError{cmd: cmd.CommandPath(), err: err}
	})

	defaultHelp := root.HelpFunc()
	root.SetHelpFunc(func(c *cobra.Command, args []string) {
		var b strings.Builder
		prev := c.OutOrStdout()
		c.SetOut(&b)
		defaultHelp(c, args)
		c.SetOut(prev)
		// A failed write is kept by the sticky stdout and fails the run.
		_ = a.data(helpResult{Help: b.String()})
	})
	// execute renders --version through the run's Output once Cobra returns.
	root.SetVersionTemplate(`{{""}}`)

	const setupSection = "Setup and help:"
	addSection(root, "Manage tools:", a.newInstallCmd(), a.newUpdateCmd(), a.newUninstallCmd())
	addSection(root, "Inspect:", a.newListCmd(), a.newGetCmd(), a.newDoctorCmd(), a.newEnvCmd())
	addSection(root, setupSection, a.newQuickstartCmd(), a.newSkillCmd(), a.newCompletionCmd())
	root.SetHelpCommandGroupID(setupSection)
	return root
}

// addSection adds cmds to root under a heading of its help. Sections, and the
// commands in each, are listed in the order they are added.
func addSection(root *cobra.Command, title string, cmds ...*cobra.Command) {
	root.AddGroup(&cobra.Group{ID: title, Title: title})
	for _, cmd := range cmds {
		cmd.GroupID = title
	}
	root.AddCommand(cmds...)
}

// setup detects the modes and resolves configuration before any command
// runs. An invalid --color fails every command, then --json fails a
// text-only one; a malformed P3BOT_DEBUG or P3BOT_NO_INPUT fails only those
// that resolve configuration.
func (a *app) setup(cmd *cobra.Command, args []string) error {
	err := a.configure(a.flags)
	if err != nil && fault.Payload(err).Code == fault.CodeInvalidColor.String() {
		return err
	}
	// A usage error outranks a malformed variable, as it does for a parse failure.
	if _, ok := cmd.Annotations[textOnly]; ok && a.modes.JSON() {
		return fault.CodeInvalidArgument.New(cmd.CommandPath()+" prints text and has no JSON output",
			cmd.CommandPath()+" without --json")
	}
	if err != nil && needsConfig(cmd) {
		return err
	}
	a.log.Debug("run", "command", cmd.CommandPath(), "version", a.sys.version.Version, "revision", a.sys.version.Revision, "goos", a.sys.goos)
	if !needsConfig(cmd) {
		return nil
	}
	cfg, err := config.Resolve(a.sys.xdgEnv())
	if err != nil {
		return err
	}
	a.cfg = cfg
	a.log.Debug("config resolved",
		"file", cfg.File,
		"bin", cfg.Dirs.Bin,
		"bin_source", cfg.BinSource,
		"config", cfg.Dirs.Config,
		"data", cfg.Dirs.Data,
		"state", cfg.Dirs.State,
		"cache", cfg.Dirs.Cache,
		"version_cache_ttl", duration.Format(cfg.VersionCacheTTL),
	)
	return a.checkSelf(cmd, args)
}

// data writes the run's successful reply with the queued warnings.
func (a *app) data(v any, warnings ...fault.WarningPayload) error {
	w := a.takeWarnings(warnings)
	return a.output().Data(v, w...)
}

// withWarnings returns err carrying the queued warnings, ahead of any it
// already carries, so a failed run's reply holds them too.
func (a *app) withWarnings(err error) error {
	if len(a.warnings) == 0 {
		return err
	}
	v, carried, _ := fault.Result(err)
	return fault.WithResult(err, v, a.takeWarnings(carried)...)
}

// takeWarnings empties the queue and returns it followed by more, each
// warning once: p3bot's invalid record, say, is found by the
// start-of-command check and again by list.
func (a *app) takeWarnings(more []fault.WarningPayload) []fault.WarningPayload {
	var out []fault.WarningPayload
	for _, x := range slices.Concat(a.warnings, more) {
		if !slices.ContainsFunc(out, func(y fault.WarningPayload) bool { return reflect.DeepEqual(x, y) }) {
			out = append(out, x)
		}
	}
	a.warnings = nil
	return out
}

// hint queues msg to follow the run's reply.
func (a *app) hint(msg string) { a.hints = append(a.hints, msg) }

// flushNotes writes any warning no reply carried, then the hints.
func (a *app) flushNotes() {
	out := a.output()
	for _, w := range a.warnings {
		out.Warning(w)
	}
	for _, h := range a.hints {
		out.Hint(h)
	}
	a.warnings, a.hints = nil, nil
}

func needsConfig(cmd *cobra.Command) bool {
	switch cmd.Name() {
	case "help", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd:
		return false
	}
	_, skip := cmd.Annotations[skipConfig]
	return !skip
}

// usageError is a parser-level failure: unknown command or flag, bad flag
// value, or wrong argument count.
type usageError struct {
	cmd string
	err error
}

func (e *usageError) Error() string { return e.err.Error() }
func (e *usageError) Unwrap() error { return e.err }

// usageArgs marks a positional-argument validator's failure as a usage error.
func usageArgs(v cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := v(cmd, args); err != nil {
			return &usageError{cmd: cmd.CommandPath(), err: err}
		}
		return nil
	}
}

// flagRequested reports whether the boolean flag --name is set in raw
// arguments; the last occurrence wins, as in pflag.
func flagRequested(args []string, name string) bool {
	found := false
	for _, arg := range args {
		if arg == "--" {
			break
		}
		switch {
		case arg == "--"+name:
			found = true
		case strings.HasPrefix(arg, "--"+name+"="):
			v, err := strconv.ParseBool(strings.TrimPrefix(arg, "--"+name+"="))
			found = err == nil && v
		}
	}
	return found
}

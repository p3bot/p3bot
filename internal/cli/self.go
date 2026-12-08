package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/p3bot/x/clikit/fault"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/config"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/shellquote"
)

// selfCheck is what the start-of-command path check found for p3bot.
type selfCheck struct {
	// deferred is a PATH problem a mutating command reports once its work
	// is done, because the work itself is sound.
	deferred error
}

func (a *app) store() record.Store {
	return record.Store{Dir: a.cfg.Dirs.State, BinDir: a.cfg.Dirs.Bin}
}

// checkSelf compares the running p3bot with p3bot's record as it is when
// the command starts. A read-only command only warns. A mutating command
// refuses when the record is invalid, holds only an unfinished first
// install, or another copy is running, because a stale copy must not manage
// the machine. Installing p3bot is the exception for an unfinished first
// install, which it settles, and for another copy reinstalling a recorded
// p3bot whose file is gone.
func (a *app) checkSelf(cmd *cobra.Command, args []string) error {
	mut := cmd.Annotations[access] == mutating
	self, _ := index.Lookup(config.Name)
	r, err := a.store().Read(self)
	if err != nil {
		if mut {
			return err
		}
		a.warnings = append(a.warnings, asWarning(err))
		return nil
	}
	if r == nil {
		// Install and an update of p3bot report it themselves.
		if !installs(cmd, args, config.Name, false) && !updates(cmd, args, config.Name) {
			a.hint("p3bot did not install this p3bot, so it cannot update itself: p3bot install p3bot")
		}
		return nil
	}
	if r.Installed == nil {
		// A first install of p3bot is in flight or was interrupted. Which
		// copy is p3bot's is in doubt until it settles, and installing p3bot
		// settles it.
		unfinished := unfinishedSelfErr(r.Path)
		switch {
		case !mut:
			a.warnings = append(a.warnings, asWarning(unfinished))
			return nil
		case installs(cmd, args, config.Name, false):
			return nil
		}
		return unfinished
	}

	running, err := a.sys.executable()
	if err != nil || !pathcheck.SameFile(running, r.Path) {
		_, statErr := os.Stat(r.Path)
		gone := errors.Is(statErr, fs.ErrNotExist)
		stray := strayErr(running, err, r.Path, gone)
		switch {
		case !mut:
			a.warnings = append(a.warnings, asWarning(stray))
			return nil
		case gone && installs(cmd, args, config.Name, true):
			a.log.Debug("another p3bot repairs the recorded one", "running", running, "recorded", r.Path)
			return nil
		}
		return stray
	}
	if f := pathcheck.Check(config.Name, r.Path, a.sys.getenv("PATH")); f != nil {
		a.warnings = append(a.warnings, asWarning(f.Err()))
		if mut {
			a.self.deferred = f.Err()
		}
	}
	return nil
}

// unfinishedSelfErr reports p3bot's record holding a first install that has
// not finished, so no copy of p3bot is recorded yet.
func unfinishedSelfErr(path string) error {
	return fault.CodeConflict.New(
		fmt.Sprintf("p3bot's first install at %s has not finished, so no copy of p3bot is recorded yet; only p3bot install p3bot may change anything until it does", path),
		"finish it: p3bot install p3bot").WithDetails([2]string{"recorded", path})
}

func strayErr(running string, runErr error, recorded string, gone bool) error {
	if runErr != nil {
		running = "a p3bot whose path cannot be read (" + runErr.Error() + ")"
	}
	details := [][2]string{{"running", running}, {"recorded", recorded}}
	if gone {
		return codes.Shadowed.New(
			fmt.Sprintf("this p3bot is %s, and the recorded copy %s is missing; only p3bot install p3bot may run from another copy", running, recorded),
			"restore the recorded copy: "+shellquote.Word(running)+" install p3bot").WithDetails(details...)
	}
	return codes.Shadowed.New(
		fmt.Sprintf("this p3bot is %s, not the recorded copy %s, so it does not change anything", running, recorded),
		fmt.Sprintf("run the recorded copy %s instead, and remove %s if nothing else needs it", shellquote.Word(recorded), shellquote.Word(running))).
		WithDetails(details...)
}

// installs reports whether cmd installs tool: among others, or, when only
// is set, as the sole tool named.
func installs(cmd *cobra.Command, args []string, tool string, only bool) bool {
	if cmd.Name() != "install" {
		return false
	}
	if all, _ := cmd.Flags().GetBool("all"); all {
		return !only
	}
	named := 0
	for _, arg := range args {
		if name, _, _ := strings.Cut(arg, "@"); name == tool {
			named++
		}
	}
	if only {
		return named > 0 && named == len(args)
	}
	return named > 0
}

// updates reports whether cmd updates tool: named, or with no tools named.
func updates(cmd *cobra.Command, args []string, tool string) bool {
	if cmd.Name() != "update" {
		return false
	}
	return len(args) == 0 || slices.ContainsFunc(args, func(arg string) bool {
		name, _, _ := strings.Cut(arg, "@")
		return name == tool
	})
}

func asWarning(err error) fault.WarningPayload {
	p := fault.Payload(err)
	return fault.WarningPayload{Code: p.Code, Message: p.Message, Fix: p.Fix, Details: p.Details}
}

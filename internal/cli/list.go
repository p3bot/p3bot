package cli

import (
	"context"
	"strings"

	"github.com/p3bot/x/clikit/output"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/inventory"
	"github.com/p3bot/p3bot/internal/latest"
)

// listFields are list's columns, in order.
var listFields = []string{"tool", "installed", "latest", "state"}

func (a *app) newListCmd() *cobra.Command {
	var fields []string
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List every managed tool and its state",
		Long: `List every tool p3bot manages, one row per binary, with the version p3bot
installed, the latest version, and its state:

  current        installed by p3bot, intact, and at or ahead of the latest
  outdated       installed by p3bot, intact, and behind the latest; the
                 tools an unpinned p3bot update would move
  not-installed  p3bot has no record of it; a copy p3bot did not install
                 shows this too, because a name on PATH is no evidence
  unknown        installed by p3bot, but the latest version could not be
                 determined, or the file could not be read
  modified       the file differs from what p3bot installed
  missing        the file p3bot installed is gone
  invalid        the install record is malformed or in a newer format
  pending        a change has not finished; another p3bot run may still be
                 making it

Latest versions come from a cache, refreshed with a short timeout. A lookup
that fails shows unknown with a warning and still exits 0, as do an invalid
or pending row. list changes nothing but caches.

With --json, data is an array of rows. A null installed or latest means
p3bot could not tell; an empty one means there is none. --fields picks
columns and prints them as tab-separated values without a header.`,
		Example: `  p3bot list
  p3bot list --json
  p3bot list --fields tool,state`,
		Args:        usageArgs(cobra.NoArgs),
		Annotations: map[string]string{access: readOnly},
		RunE: func(cmd *cobra.Command, _ []string) error {
			sel, err := output.SelectFields(fields, listFields)
			if err != nil {
				return err
			}
			return a.runList(cmd.Context(), sel)
		},
	}
	cmd.Flags().StringSliceVar(&fields, "fields", nil, "Columns to print, from: "+strings.Join(listFields, ", "))
	return cmd
}

// lister is the run's inventory, reading latest versions through the cache.
func (a *app) lister() inventory.Lister {
	runner := a.engine().Runner
	// The Lister bounds each lookup with inventory.LookupTimeout.
	cache := latest.Cache{Dir: a.cfg.Dirs.Cache, TTL: a.cfg.VersionCacheTTL, Lookup: runner.Latest, Log: a.log}
	return inventory.Lister{Store: a.store(), Latest: func(ctx context.Context, module string) (string, error) {
		e, err := cache.Get(ctx, module)
		return e.Version, err
	}}
}

func (a *app) runList(ctx context.Context, sel output.Selection) error {
	entries := a.lister().List(ctx)
	for _, e := range entries {
		a.log.Debug("tool state", "tool", e.Tool.Name, "state", e.State, "installed", e.Installed, "latest", e.Latest)
	}
	table := output.NewTable(sel, entries, func(e inventory.Entry) map[string]any {
		return map[string]any{
			"tool":      e.Tool.Name,
			"installed": known(e.Installed, e.State != inventory.Invalid && (e.Record == nil || e.Record.Installed != nil)),
			"latest":    known(e.Latest, e.Latest != ""),
			"state":     string(e.State),
		}
	})
	return a.data(table, inventory.Warnings(entries)...)
}

// known is v when p3bot knows it, and nil, which encodes as null, when not.
func known(v string, ok bool) any {
	if !ok {
		return nil
	}
	return v
}

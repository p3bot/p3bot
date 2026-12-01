// Package resolve answers what a tool's module is at a version: the version
// Go resolves, the manifest that version ships, and the go requirement in its
// go.mod. Everything comes through the Go toolchain, so it shares the proxy,
// checksum database, and module cache a build uses.
package resolve

import (
	"context"
	"fmt"
	"os"

	"golang.org/x/mod/modfile"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/gotool"
	"github.com/p3bot/p3bot/internal/manifest"
)

// Module is a module at a resolved version.
type Module struct {
	Path    string
	Version string
	// Manifest is the version's p3bot.cue.
	Manifest manifest.Manifest
	// GoRequires is the go line of the version's go.mod, which is
	// authoritative over anything a manifest says. Empty when there is none.
	GoRequires string
}

// Load resolves path at query, a version or "latest", and reads that
// version's manifest and go requirement. When go refuses the version, for
// example because it needs a newer toolchain, the classified error from go is
// returned and nothing is read.
func Load(ctx context.Context, r gotool.Runner, path, query string) (Module, error) {
	d, err := r.Download(ctx, path, query)
	if err != nil {
		return Module{}, err
	}
	at := d.Path + "@" + d.Version
	m, err := manifest.Load(d.Dir)
	if err != nil {
		return Module{}, fmt.Errorf("%s: %w", at, err)
	}
	goRequires, err := goLine(d.GoMod)
	if err != nil {
		return Module{}, fault.New(fault.CodeUnknown, fmt.Sprintf("%s: reading go.mod: %v", at, err),
			"rerun with --debug for details").WithCause(err)
	}
	return Module{Path: d.Path, Version: d.Version, Manifest: m, GoRequires: goRequires}, nil
}

func goLine(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	f, err := modfile.ParseLax(path, data, nil)
	if err != nil {
		return "", err
	}
	if f.Go == nil {
		return "", nil
	}
	return f.Go.Version, nil
}

// Package datadir finds where a tool keeps its data on this machine, from the
// data its manifest declares.
package datadir

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/p3bot/x/clikit/xdg"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/manifest"
)

// Resolve returns the absolute paths d declares under env: the XDG tiers by
// name and in declared order, then the extra paths. The error is HOME_UNKNOWN
// when some depend on a home directory that cannot be read; the paths that do
// not are still returned.
func Resolve(d manifest.Data, env xdg.Env) ([]string, error) {
	out := []string{}
	var cause error
	add := func(path string, err error) {
		if err != nil {
			cause = err
			return
		}
		out = append(out, path)
	}
	for _, name := range slices.Sorted(maps.Keys(d.XDG)) {
		for _, tier := range d.XDG[name] {
			add(tierDir(name, tier, env))
		}
	}
	for _, p := range d.Paths {
		add(expand(p, env))
	}
	if cause != nil {
		return out, codes.HomeUnknown.New("cannot tell where all of the tool's data is kept: "+cause.Error(),
			"set HOME to your home directory and rerun").WithCause(cause)
	}
	return out, nil
}

// Existing returns the paths that are on disk. One that cannot be checked
// counts, because only a definite answer says there is nothing there. A path
// that runs through a file is a definite answer.
func Existing(paths []string) []string {
	var out []string
	for _, p := range paths {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			out = append(out, p)
		}
	}
	return out
}

func tierDir(name string, tier manifest.Tier, env xdg.Env) (string, error) {
	dirs, err := xdg.New(name, env)
	if err != nil {
		return "", err
	}
	switch tier {
	case manifest.ConfigTier:
		return dirs.Config()
	case manifest.DataTier:
		return dirs.Data()
	case manifest.StateTier:
		return dirs.State()
	case manifest.CacheTier:
		return dirs.Cache()
	}
	return "", fmt.Errorf("unknown XDG tier %q", tier)
}

func expand(path string, env xdg.Env) (string, error) {
	rest, ok := strings.CutPrefix(path, "~/")
	if !ok {
		return filepath.Clean(path), nil
	}
	if env.HomeDir == nil {
		return "", errors.New("home directory is unknown")
	}
	home, err := env.HomeDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("home directory %q is not an absolute path", home)
	}
	return filepath.Join(home, rest), nil
}

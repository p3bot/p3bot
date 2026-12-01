// Package latest finds the newest version of each module and caches it in
// the cache tier, so most listings need no network.
//
// A failed lookup is unknown, never current or missing: the caller learns
// nothing about whether a tool is up to date, and says so.
package latest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/mod/semver"

	"github.com/p3bot/x/clikit/atomicfile"
	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/xdg"
)

// DefaultTimeout bounds a lookup when Cache.Timeout is zero. A hung proxy
// otherwise holds go open indefinitely.
const DefaultTimeout = 10 * time.Second

// subdir is where entries live inside the cache tier.
const subdir = "latest"

// format is the entry file version. An entry in any other format is unusable.
const format = 1

// Entry is a module's latest version and when it was looked up. The zero
// Entry is unknown.
type Entry struct {
	Version   string
	FetchedAt time.Time
}

// Known reports whether e holds a version.
func (e Entry) Known() bool { return e.Version != "" }

// Cache looks up latest versions, keeping one entry file per module.
type Cache struct {
	// Dir is the cache tier directory.
	Dir string
	// TTL is how long an entry answers Get without a lookup.
	TTL time.Duration
	// Timeout bounds each lookup. Zero means DefaultTimeout.
	Timeout time.Duration
	// Lookup resolves a module path's latest version, such as
	// gotool.Runner.Latest.
	Lookup func(ctx context.Context, path string) (string, error)
	// Now reads the clock. Nil means time.Now.
	Now func() time.Time
	// Log receives debug records for lookups and cache writes. Nil discards.
	Log *slog.Logger
}

// Get returns path's latest version. An entry younger than TTL answers
// without a lookup. Otherwise a lookup bounded by Timeout refreshes it. A
// failed lookup returns the unknown Entry with the reason, and leaves any
// cached entry as it was.
func (c Cache) Get(ctx context.Context, path string) (Entry, error) {
	now := c.now()
	if e, ok := c.read(path); ok {
		if age := now.Sub(e.FetchedAt); age >= 0 && age < c.TTL {
			return e, nil
		}
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	lookupCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	version, err := c.Lookup(lookupCtx, path)
	if err == nil && !semver.IsValid(version) {
		err = fault.New(fault.CodeUnknown, fmt.Sprintf("latest version of %s is %q, not a semantic version", path, version),
			"rerun with --debug for details")
	}
	if err != nil {
		c.logger().Debug("latest version lookup failed", "module", path, "error", err)
		return Entry{}, err
	}
	e := Entry{Version: version, FetchedAt: now}
	if err := c.write(path, e); err != nil {
		// The answer stands; only the next run's shortcut is lost.
		c.logger().Debug("latest version not cached", "module", path, "error", err)
	}
	return e, nil
}

// Cached returns path's cached entry whatever its age, without a lookup. It
// is unknown only when there is no usable entry.
func (c Cache) Cached(path string) Entry {
	e, _ := c.read(path)
	return e
}

// file is an entry as stored.
type file struct {
	Format    int       `json:"format"`
	Module    string    `json:"module"`
	Version   string    `json:"version"`
	FetchedAt time.Time `json:"fetched_at"`
}

func (c Cache) path(module string) string {
	return filepath.Join(c.Dir, subdir, url.PathEscape(module)+".json")
}

// read returns the stored entry for module. Anything unreadable, malformed,
// in another format, or for another module is no entry.
func (c Cache) read(module string) (Entry, bool) {
	data, err := os.ReadFile(c.path(module))
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			c.logger().Debug("latest version cache unreadable", "module", module, "error", err)
		}
		return Entry{}, false
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil || f.Format != format || f.Module != module ||
		!semver.IsValid(f.Version) || f.FetchedAt.IsZero() {
		c.logger().Debug("latest version cache entry unusable", "module", module, "error", err)
		return Entry{}, false
	}
	return Entry{Version: f.Version, FetchedAt: f.FetchedAt}, true
}

func (c Cache) write(module string, e Entry) error {
	data, err := json.Marshal(file{Format: format, Module: module, Version: e.Version, FetchedAt: e.FetchedAt.UTC()})
	if err != nil {
		return err
	}
	path := c.path(module)
	if err := xdg.Ensure(filepath.Dir(path)); err != nil {
		return err
	}
	return atomicfile.Write(path, append(data, '\n'), 0o600)
}

func (c Cache) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}

func (c Cache) logger() *slog.Logger {
	if c.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return c.Log
}

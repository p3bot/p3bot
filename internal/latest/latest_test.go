package latest_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/gotool"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
	"github.com/p3bot/p3bot/internal/latest"
)

const mod = "github.com/p3bot/tk"

var t0 = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

func clock(at time.Time) func() time.Time { return func() time.Time { return at } }

// lookups counts calls and answers with version or err.
type lookups struct {
	calls   int
	version string
	err     error
}

func (l *lookups) lookup(_ context.Context, path string) (string, error) {
	l.calls++
	if path != mod {
		return "", errors.New("unexpected module " + path)
	}
	return l.version, l.err
}

func noLookup(t *testing.T) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) {
		t.Error("lookup ran; the network must not be touched")
		return "", errors.New("no lookup")
	}
}

// seed caches v0.3.0 for mod as fetched at.
func seed(t *testing.T, dir string, at time.Time) {
	t.Helper()
	l := &lookups{version: "v0.3.0"}
	c := latest.Cache{Dir: dir, TTL: time.Hour, Lookup: l.lookup, Now: clock(at)}
	if _, err := c.Get(context.Background(), mod); err != nil || l.calls != 1 {
		t.Fatalf("seeding: %v after %d lookups", err, l.calls)
	}
}

func entryFile(dir string) string {
	return filepath.Join(dir, "latest", "github.com%2Fp3bot%2Ftk.json")
}

func TestGetLooksUpAndCaches(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l := &lookups{version: "v0.3.0"}
	c := latest.Cache{Dir: dir, TTL: time.Hour, Lookup: l.lookup, Now: clock(t0)}
	e, err := c.Get(context.Background(), mod)
	if err != nil || e != (latest.Entry{Version: "v0.3.0", FetchedAt: t0}) {
		t.Fatalf("Get() = %+v, %v", e, err)
	}
	if got := c.Cached(mod); !got.FetchedAt.Equal(t0) || got.Version != "v0.3.0" {
		t.Errorf("Cached() = %+v after a lookup", got)
	}
	if fi, err := os.Stat(entryFile(dir)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("entry file: %v, %v", fi, err)
	}
}

func TestGetUsesFreshEntry(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seed(t, dir, t0)
	c := latest.Cache{Dir: dir, TTL: time.Hour, Lookup: noLookup(t), Now: clock(t0.Add(59 * time.Minute))}
	if e, err := c.Get(context.Background(), mod); err != nil || e.Version != "v0.3.0" {
		t.Fatalf("Get() = %+v, %v", e, err)
	}
}

func TestGetRefreshes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		now  time.Time
	}{
		{"at the TTL", t0.Add(time.Hour)},
		{"past the TTL", t0.Add(30 * time.Hour)},
		{"entry from the future", t0.Add(-time.Minute)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			seed(t, dir, t0)
			l := &lookups{version: "v0.4.0"}
			c := latest.Cache{Dir: dir, TTL: time.Hour, Lookup: l.lookup, Now: clock(tt.now)}
			e, err := c.Get(context.Background(), mod)
			if err != nil || e.Version != "v0.4.0" || l.calls != 1 {
				t.Fatalf("Get() = %+v, %v after %d lookups", e, err, l.calls)
			}
			if got := c.Cached(mod); got.Version != "v0.4.0" || !got.FetchedAt.Equal(tt.now) {
				t.Errorf("Cached() = %+v, want the refreshed entry", got)
			}
		})
	}
}

func TestGetFailureIsUnknown(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		version string
		err     error
	}{
		{"lookup failed", "", fault.CodeUpstreamError.New("connection refused", "retry")},
		{"lookup answered nonsense", "latest", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			seed(t, dir, t0)
			before, err := os.ReadFile(entryFile(dir))
			if err != nil {
				t.Fatal(err)
			}
			l := &lookups{version: tt.version, err: tt.err}
			c := latest.Cache{Dir: dir, TTL: time.Hour, Lookup: l.lookup, Now: clock(t0.Add(2 * time.Hour))}
			e, err := c.Get(context.Background(), mod)
			if err == nil || e.Known() {
				t.Fatalf("Get() = %+v, %v; want unknown with a reason", e, err)
			}
			if p := fault.Payload(err); p.Message == "" || p.Fix == "" {
				t.Errorf("payload %+v lacks a message or fix", p)
			}
			after, err := os.ReadFile(entryFile(dir))
			if err != nil || !bytes.Equal(before, after) {
				t.Errorf("cached entry changed: %s -> %s (%v)", before, after, err)
			}
			if got := c.Cached(mod); got.Version != "v0.3.0" || !got.FetchedAt.Equal(t0) {
				t.Errorf("Cached() = %+v, want the earlier entry", got)
			}
		})
	}
}

// A real lookup through go: the fake go is rate limited.
func TestGetThroughGo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seed(t, dir, t0)
	g := gotooltest.New(t, gotooltest.Response{Exit: 1, Stderr: "go: module github.com/p3bot/tk: reading https://proxy.golang.org/github.com/p3bot/tk/@v/list: 429 Too Many Requests\n"})
	r := gotool.Runner{Env: []string{"PATH=" + g.Path(), "TMPDIR=" + t.TempDir()}}
	c := latest.Cache{Dir: dir, TTL: time.Hour, Lookup: r.Latest, Now: clock(t0.Add(2 * time.Hour))}
	e, err := c.Get(context.Background(), mod)
	if e.Known() || fault.Payload(err).Code != fault.CodeRateLimited.String() {
		t.Fatalf("Get() = %+v, %v; want unknown and RATE_LIMITED", e, err)
	}
	if got := c.Cached(mod); got.Version != "v0.3.0" {
		t.Errorf("Cached() = %+v, want the earlier entry", got)
	}
}

func TestGetBoundsLookup(t *testing.T) {
	t.Parallel()
	c := latest.Cache{
		Dir: t.TempDir(), TTL: time.Hour, Timeout: 50 * time.Millisecond, Now: clock(t0),
		Lookup: func(ctx context.Context, _ string) (string, error) {
			deadline, ok := ctx.Deadline()
			if !ok || time.Until(deadline) > 50*time.Millisecond {
				t.Errorf("lookup deadline %v (set %v), want within 50ms", deadline, ok)
			}
			return "v0.3.0", nil
		},
	}
	if _, err := c.Get(context.Background(), mod); err != nil {
		t.Fatal(err)
	}
	c.Timeout = 0
	c.Dir = t.TempDir()
	c.Lookup = func(ctx context.Context, _ string) (string, error) {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > latest.DefaultTimeout {
			t.Errorf("lookup deadline %v (set %v), want within the default", deadline, ok)
		}
		return "v0.3.0", nil
	}
	if _, err := c.Get(context.Background(), mod); err != nil {
		t.Fatal(err)
	}
}

func TestGetUnwritableCache(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "cache")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l := &lookups{version: "v0.3.0"}
	c := latest.Cache{Dir: file, TTL: time.Hour, Lookup: l.lookup, Now: clock(t0)}
	if e, err := c.Get(context.Background(), mod); err != nil || e.Version != "v0.3.0" {
		t.Fatalf("Get() = %+v, %v; want the looked-up version", e, err)
	}
}

func TestCached(t *testing.T) {
	t.Parallel()
	t.Run("stale entry answers offline", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		seed(t, dir, t0)
		c := latest.Cache{Dir: dir, TTL: time.Hour, Lookup: noLookup(t), Now: clock(t0.Add(1000 * time.Hour))}
		if e := c.Cached(mod); e.Version != "v0.3.0" || !e.FetchedAt.Equal(t0) {
			t.Errorf("Cached() = %+v, want v0.3.0 fetched at %s", e, t0)
		}
	})
	unusable := map[string]string{
		"no entry":      "",
		"malformed":     "{",
		"other format":  `{"format":2,"module":"github.com/p3bot/tk","version":"v0.3.0","fetched_at":"2026-12-01T09:00:00Z"}`,
		"other module":  `{"format":1,"module":"github.com/p3bot/kagi","version":"v0.3.0","fetched_at":"2026-12-01T09:00:00Z"}`,
		"bad version":   `{"format":1,"module":"github.com/p3bot/tk","version":"0.3","fetched_at":"2026-12-01T09:00:00Z"}`,
		"no fetch time": `{"format":1,"module":"github.com/p3bot/tk","version":"v0.3.0"}`,
		"a directory":   "dir",
	}
	for name, content := range unusable {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			switch content {
			case "":
			case "dir":
				if err := os.MkdirAll(entryFile(dir), 0o700); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.MkdirAll(filepath.Dir(entryFile(dir)), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(entryFile(dir), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			c := latest.Cache{Dir: dir, TTL: time.Hour, Lookup: noLookup(t), Now: clock(t0)}
			if e := c.Cached(mod); e.Known() || !e.FetchedAt.IsZero() {
				t.Errorf("Cached() = %+v, want unknown", e)
			}
		})
	}
}

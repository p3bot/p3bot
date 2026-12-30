package datadir

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/xdg"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/manifest"
)

func envOf(goos string, vars map[string]string) xdg.Env {
	return xdg.Env{
		Getenv:  func(k string) string { return vars[k] },
		HomeDir: func() (string, error) { return "/home/u", nil },
		GOOS:    goos,
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	d := manifest.Data{
		XDG: map[string][]manifest.Tier{
			"tk": {manifest.CacheTier},
			"kb": {manifest.ConfigTier, manifest.DataTier, manifest.StateTier},
		},
		Paths: []string{"~/.agents/p3bot/kb", "/var/lib/kb"},
	}
	tests := []struct {
		name string
		env  xdg.Env
		want []string
	}{
		{"linux", envOf("linux", nil), []string{
			"/home/u/.config/kb", "/home/u/.local/share/kb", "/home/u/.local/state/kb", "/home/u/.cache/tk",
			"/home/u/.agents/p3bot/kb", "/var/lib/kb",
		}},
		{"darwin", envOf("darwin", nil), []string{
			"/home/u/Library/Application Support/kb/config", "/home/u/Library/Application Support/kb/data",
			"/home/u/Library/Application Support/kb/state", "/home/u/Library/Caches/tk",
			"/home/u/.agents/p3bot/kb", "/var/lib/kb",
		}},
		{"moved", envOf("linux", map[string]string{"XDG_DATA_HOME": "/srv/data"}), []string{
			"/home/u/.config/kb", "/srv/data/kb", "/home/u/.local/state/kb", "/home/u/.cache/tk",
			"/home/u/.agents/p3bot/kb", "/var/lib/kb",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Resolve(d, tt.env)
			if err != nil || !slices.Equal(got, tt.want) {
				t.Errorf("Resolve = %q, %v\nwant %q", got, err, tt.want)
			}
		})
	}
}

func TestResolveNothingDeclared(t *testing.T) {
	t.Parallel()
	if got, err := Resolve(manifest.Data{}, xdg.Env{}); err != nil || got == nil || len(got) != 0 {
		t.Errorf("Resolve = %#v, %v; want empty, not nil", got, err)
	}
}

func TestResolveHomeUnknown(t *testing.T) {
	t.Parallel()
	env := envOf("linux", map[string]string{"XDG_STATE_HOME": "/srv/state"})
	env.HomeDir = func() (string, error) { return "", errors.New("$HOME is not defined") }
	for name, d := range map[string]manifest.Data{
		"tier": {XDG: map[string][]manifest.Tier{"kb": {manifest.ConfigTier, manifest.StateTier}}},
		"path": {XDG: map[string][]manifest.Tier{"kb": {manifest.StateTier}}, Paths: []string{"~/kb"}},
	} {
		got, err := Resolve(d, env)
		p := fault.Payload(err)
		if p == nil || p.Code != codes.HomeUnknown.String() || p.Message == "" || p.Fix == "" {
			t.Errorf("%s: error = %+v", name, p)
		}
		if !slices.Equal(got, []string{"/srv/state/kb"}) {
			t.Errorf("%s: Resolve = %q, want the path that needs no home", name, got)
		}
	}
}

func TestExisting(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got := Existing([]string{dir, file, filepath.Join(dir, "absent"), filepath.Join(file, "below")})
	if !slices.Equal(got, []string{dir, file}) {
		t.Errorf("Existing = %q", got)
	}
}

func TestExistingUnchecked(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.Mkdir(blocked, 0); err != nil {
		t.Fatal(err)
	}
	unchecked := filepath.Join(blocked, "tk")
	if got := Existing([]string{unchecked}); !slices.Equal(got, []string{unchecked}) {
		t.Errorf("Existing = %q, want the path that cannot be checked", got)
	}
}

package cli

import (
	"context"
	"io"
	"os"
	"strings"

	"github.com/p3bot/x/clikit/duration"
	"github.com/p3bot/x/clikit/output"
	"github.com/p3bot/x/skill/catalog"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/envinfo"
	"github.com/p3bot/p3bot/internal/pathcheck"
)

func (a *app) newEnvCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "env",
		Short: "Show the environment p3bot sees",
		Long: `Show the facts p3bot works from: its directories and where the bin dir
setting came from, the version cache TTL, this environment's PATH in order,
the go command PATH finds and its version, GOBIN, GOPROXY, GOTOOLCHAIN, and
GOFLAGS as go env reports them, and the AI agents whose binaries are on
PATH, with each agent's global skills root.

env reports facts, not problems: p3bot doctor judges them. A fact that
cannot be read, such as Go's settings when go is missing, is unknown with a
warning, and env still exits 0. With --json, null means unknown. env changes
nothing.`,
		Example: `  p3bot env
  p3bot env --json`,
		Args:        usageArgs(cobra.NoArgs),
		Annotations: map[string]string{access: readOnly},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runEnv(cmd.Context())
		},
	}
}

func (a *app) runEnv(ctx context.Context) error {
	pathList := a.sys.getenv("PATH")
	home, homeErr := a.sys.homeDir()
	agents := catalog.Env{
		Home: home, HomeErr: homeErr, GOOS: a.sys.goos,
		LookPath: func(name string) (string, error) {
			if p, ok := pathcheck.Find(name, pathList); ok {
				return p, nil
			}
			return "", os.ErrNotExist
		},
	}
	r := envinfo.Reader{
		Config:   a.cfg,
		Platform: a.sys.goos + "/" + a.sys.goarch,
		PATH:     pathList,
		GoEnv:    a.engine().Runner.GoEnv,
		Agents:   agents,
	}
	f := r.Read(ctx)
	return a.data(newEnvResult(f), f.Warnings...)
}

// envResult is the environment's facts. A nil pointer encodes as null:
// p3bot could not tell.
type envResult struct {
	Platform        string      `json:"platform"`
	Directories     directories `json:"directories"`
	ConfigFile      string      `json:"config_file"`
	VersionCacheTTL string      `json:"version_cache_ttl"`
	Path            []string    `json:"path"`
	Go              *goFacts    `json:"go"`
	Agents          []agent     `json:"agents"`
}

type directories struct {
	Bin string `json:"bin"`
	// BinSource is default, P3BOT_BIN_DIR, or the config file path.
	BinSource string `json:"bin_source"`
	Config    string `json:"config"`
	Data      string `json:"data"`
	State     string `json:"state"`
	Cache     string `json:"cache"`
}

type goFacts struct {
	Path        string `json:"path"`
	Version     string `json:"version"`
	GOBIN       string `json:"gobin"`
	GOPROXY     string `json:"goproxy"`
	GOTOOLCHAIN string `json:"gotoolchain"`
	GOFLAGS     string `json:"goflags"`
}

type agent struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Path       string  `json:"path"`
	SkillsRoot *string `json:"skills_root"`
}

func newEnvResult(f envinfo.Facts) envResult {
	d := f.Config.Dirs
	r := envResult{
		Platform: f.Platform,
		Directories: directories{
			Bin: d.Bin, BinSource: f.Config.BinSource, Config: d.Config, Data: d.Data, State: d.State, Cache: d.Cache,
		},
		ConfigFile:      f.Config.File,
		VersionCacheTTL: duration.Format(f.Config.VersionCacheTTL),
		Path:            f.PATH,
		Agents:          []agent{},
	}
	if g := f.Go; g != nil {
		r.Go = &goFacts{Path: g.Path, Version: g.Version, GOBIN: g.GOBIN, GOPROXY: g.GOPROXY, GOTOOLCHAIN: g.GOTOOLCHAIN, GOFLAGS: g.GOFLAGS}
	}
	for _, ag := range f.Agents {
		x := agent{ID: ag.ID, Name: ag.Name, Path: ag.Path}
		if ag.SkillsRootKnown {
			x.SkillsRoot = ptr(ag.SkillsRoot)
		}
		r.Agents = append(r.Agents, x)
	}
	return r
}

// RenderText writes one aligned "label: value" line per fact.
func (r envResult) RenderText(w io.Writer) error {
	var labels []string
	values := map[string]any{}
	add := func(label string, v any) {
		labels = append(labels, label)
		values[label] = v
	}
	d := r.Directories
	add("platform", r.Platform)
	add("bin", d.Bin+" (from "+d.BinSource+")")
	add("config", d.Config)
	add("config file", r.ConfigFile)
	add("data", d.Data)
	add("state", d.State)
	add("cache", d.Cache)
	add("version cache ttl", r.VersionCacheTTL)
	add("PATH", strings.Join(r.Path, string(os.PathListSeparator)))
	if g := r.Go; g != nil {
		add("go", g.Path)
		add("go version", g.Version)
		add("GOBIN", g.GOBIN)
		add("GOPROXY", g.GOPROXY)
		add("GOTOOLCHAIN", g.GOTOOLCHAIN)
		add("GOFLAGS", g.GOFLAGS)
	} else {
		for _, l := range []string{"go", "go version", "GOBIN", "GOPROXY", "GOTOOLCHAIN", "GOFLAGS"} {
			add(l, "unknown")
		}
	}
	if len(r.Agents) == 0 {
		add("agents", "none found")
	}
	for _, ag := range r.Agents {
		v := ag.Path
		if ag.SkillsRoot == nil || *ag.SkillsRoot != "" {
			v += "; skills: " + orUnknown(ag.SkillsRoot)
		}
		add("agent "+ag.ID, v)
	}
	sel, err := output.SelectFields(nil, labels)
	if err != nil {
		return err
	}
	return output.Record{Fields: sel, Values: values}.RenderText(w)
}

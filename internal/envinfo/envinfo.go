// Package envinfo gathers the facts of the environment p3bot runs in: its
// directories, PATH, Go settings, and the AI agents installed. It reports
// facts only; judging them is doctor's work.
package envinfo

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/skill/catalog"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/config"
	"github.com/p3bot/p3bot/internal/pathcheck"
)

// GoTimeout bounds go env.
const GoTimeout = 10 * time.Second

// goVars are the go env variables reported.
var goVars = []string{"GOVERSION", "GOBIN", "GOPROXY", "GOTOOLCHAIN", "GOFLAGS"}

// Facts is the environment as p3bot sees it.
type Facts struct {
	Config config.Config
	// Platform is GOOS/GOARCH.
	Platform string
	// PATH is the PATH entries in order, as set.
	PATH []string
	// Go is nil when go could not be run or go env failed.
	Go     *Go
	Agents []Agent
	// Warnings say why a fact is unknown.
	Warnings []fault.WarningPayload
}

// Go is the go command PATH finds and its settings, as go env reports them.
type Go struct {
	Path        string
	Version     string
	GOBIN       string
	GOPROXY     string
	GOTOOLCHAIN string
	GOFLAGS     string
}

// Agent is an AI agent whose binary is on PATH.
type Agent struct {
	ID   string
	Name string
	Path string
	// SkillsRoot is the agent's global skills root, empty when it has
	// none. SkillsRootKnown is false when the home directory it lies under
	// cannot be read.
	SkillsRoot      string
	SkillsRootKnown bool
}

// Reader gathers Facts.
type Reader struct {
	Config   config.Config
	Platform string
	PATH     string
	// GoEnv runs go env for names, as gotool.Runner.GoEnv does.
	GoEnv func(ctx context.Context, names ...string) (map[string]string, error)
	// Agents is what agent detection reads.
	Agents catalog.Env
}

// Read gathers the facts. A fact that cannot be read is unknown, with a
// warning carrying the cause; every other fact is still reported.
func (r Reader) Read(ctx context.Context) Facts {
	f := Facts{Config: r.Config, Platform: r.Platform, PATH: filepath.SplitList(r.PATH)}
	if f.PATH == nil {
		f.PATH = []string{}
	}
	f.Go, f.Warnings = r.goFacts(ctx)
	agents, w := Agents(r.Agents)
	f.Agents = agents
	f.Warnings = append(f.Warnings, w...)
	return f
}

func (r Reader) goFacts(ctx context.Context) (*Go, []fault.WarningPayload) {
	gctx, cancel := context.WithTimeout(ctx, GoTimeout)
	defer cancel()
	vals, err := r.GoEnv(gctx, goVars...)
	if err != nil {
		w := fault.Payload(err).Warning()
		w.Message = "Go's settings are unknown: " + w.Message
		return nil, []fault.WarningPayload{w}
	}
	g := &Go{Version: vals["GOVERSION"], GOBIN: vals["GOBIN"], GOPROXY: vals["GOPROXY"],
		GOTOOLCHAIN: vals["GOTOOLCHAIN"], GOFLAGS: vals["GOFLAGS"]}
	g.Path, _ = pathcheck.Find("go", r.PATH)
	return g, nil
}

// Agents returns the agents whose binaries env finds, in catalog order,
// with a warning when their skills roots cannot be told. It reads only PATH
// and the home directory.
func Agents(env catalog.Env) ([]Agent, []fault.WarningPayload) {
	homeKnown := filepath.IsAbs(env.Home)
	out := []Agent{}
	unknownRoot := false
	for _, d := range catalog.DetectAll(env) {
		if !d.Binary.Found {
			continue
		}
		a := Agent{ID: d.Agent.ID, Name: d.Agent.Name, Path: d.Binary.Path, SkillsRoot: d.Skills.Global.Primary.Path, SkillsRootKnown: true}
		if d.Agent.Skills.Global.Primary() != "" && a.SkillsRoot == "" && !homeKnown {
			a.SkillsRootKnown = false
			unknownRoot = true
		}
		out = append(out, a)
	}
	if !unknownRoot {
		return out, nil
	}
	cause := env.HomeErr
	if cause == nil {
		cause = errors.New("no home directory is set")
	}
	return out, []fault.WarningPayload{{
		Code:    codes.HomeUnknown.String(),
		Message: "the agents' skills roots are unknown, because the home directory cannot be read: " + cause.Error(),
		Fix:     "set HOME to your home directory and rerun",
	}}
}

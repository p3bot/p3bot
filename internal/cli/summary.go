package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/p3bot/p3bot/internal/config"
	"github.com/p3bot/p3bot/internal/envinfo"
)

// runSummary prints bare p3bot's overview. It never touches the network and
// runs no go or tool binary: the problem count comes from doctor's local
// checks only, and p3bot doctor runs the rest.
func (a *app) runSummary(ctx context.Context) error {
	sum := a.doctor().Summary(ctx)
	res := summaryResult{Version: a.sys.version.Version, Installed: sum.Installed, Managed: sum.Managed, Agents: []string{}}
	if len(sum.Report.Unchecked) == 0 {
		n := len(sum.Report.Problems)
		res.Problems = &n
	}
	for _, d := range sum.Report.Problems {
		a.log.Debug("summary problem", "check", d.Check, "tools", d.Tools, "code", d.Code)
	}
	for _, u := range sum.Report.Unchecked {
		a.log.Debug("summary could not check", "check", u.Check, "tools", u.Tools, "error", u.Err)
	}
	// The agents line lists ids only, so what env warns about skills roots
	// does not apply.
	agents, _ := envinfo.Agents(a.agentEnv())
	for _, ag := range agents {
		res.Agents = append(res.Agents, ag.ID)
	}
	slices.Sort(res.Agents)
	return a.data(res)
}

// summaryResult is bare p3bot's overview. A null problems count means a
// local check could not run.
type summaryResult struct {
	Version   string   `json:"version"`
	Installed int      `json:"installed"`
	Managed   int      `json:"managed"`
	Problems  *int     `json:"problems"`
	Agents    []string `json:"agents"`
}

func (r summaryResult) RenderText(w io.Writer) error {
	problems := "unknown"
	if r.Problems != nil {
		problems = fmt.Sprint(*r.Problems)
	}
	agents := "none found"
	if len(r.Agents) > 0 {
		agents = strings.Join(r.Agents, ", ")
	}
	_, err := fmt.Fprintf(w, "%s %s\nTools: %d of %d installed\nProblems: %s (p3bot doctor)\nAgents: %s\n",
		config.Name, r.Version, r.Installed, r.Managed, problems, agents)
	return err
}

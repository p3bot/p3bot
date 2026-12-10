package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/skill/catalog"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/deps"
	"github.com/p3bot/p3bot/internal/doctor"
	"github.com/p3bot/p3bot/internal/latest"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/probe"
)

func (a *app) newDoctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose the installed tools and their environment",
		Long: `Check the tools p3bot manages and the environment they run in, and report
each problem with the evidence for it and the fix. The checks:

  go               go is on PATH, and new enough for each installed tool's
                   go requirement under GOTOOLCHAIN
  bin-dir          the bin dir is on PATH
  shadowing        PATH runs each installed tool from the file p3bot
                   installed, not another copy
  drift            each installed file is still the one p3bot installed
  outside-bin-dir  no tool is recorded outside the current bin dir
  pending          no change was left unfinished
  records          every install record can be read, and the binaries of one
                   module record one version
  staging          no staging directory was left by an interrupted run
  dependencies     each installed tool's runtime dependencies are present
  homebrew         no copy of a managed tool on PATH came from Homebrew
  skills           each installed agent skill copy matches its tool
  services         each running background process runs the installed
                   version
  proxy            the Go module proxy can be reached

doctor changes nothing but caches. It runs an installed tool only after
checking the file is the one p3bot installed, and never runs a copy found
on PATH.

Exit 0 when every check ran and found nothing. Any problem exits 1 with
PROBLEMS_FOUND. With no problem, a check that could not run fails with its
own code, such as UPSTREAM_ERROR (exit 75) for an unreachable proxy, and
several roll up as p3bot install's failures do. With --json, data holds
each check's status, the problems, and the checks that could not run.`,
		Example: `  p3bot doctor
  p3bot doctor --json`,
		Args:        usageArgs(cobra.NoArgs),
		Annotations: map[string]string{access: readOnly},
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runDoctor(cmd.Context())
		},
	}
}

// doctor is the run's diagnosis, reading everything from the run's system.
func (a *app) doctor() doctor.Doctor {
	runner := a.engine().Runner
	cache := latest.Cache{Dir: a.cfg.Dirs.Cache, Lookup: runner.Latest, Timeout: doctor.ProxyTimeout, Log: a.log}
	return doctor.Doctor{
		Store: a.store(),
		PATH:  a.sys.getenv("PATH"),
		Deps:  a.depsEnv(),
		Probe: probe.Runner{Env: a.sys.environ(), Log: a.log},
		GoEnv: runner.GoEnv,
		// A zero TTL always looks up, and a success refreshes the cache.
		Proxy: func(ctx context.Context, module string) (string, error) {
			e, err := cache.Get(ctx, module)
			return e.Version, err
		},
		Log: a.log,
	}
}

func (a *app) depsEnv() deps.Env {
	home, homeErr := a.sys.homeDir()
	return deps.Env{PATH: a.sys.getenv("PATH"), Home: home, HomeErr: homeErr, GOOS: a.sys.goos, Owned: a.store().Owns}
}

// agentEnv is what agent detection and skills roots read: PATH, searched
// as a shell does, and the home and working directories.
func (a *app) agentEnv() catalog.Env {
	pathList := a.sys.getenv("PATH")
	home, homeErr := a.sys.homeDir()
	wd, wdErr := a.sys.workingDir()
	return catalog.Env{
		Home: home, HomeErr: homeErr, WorkingDir: wd, WorkingDirErr: wdErr, GOOS: a.sys.goos,
		LookPath: func(name string) (string, error) {
			if p, ok := pathcheck.Find(name, pathList); ok {
				return p, nil
			}
			return "", os.ErrNotExist
		},
	}
}

func (a *app) runDoctor(ctx context.Context) error {
	rep := a.doctor().Run(ctx)
	res := newDoctorResult(rep)
	if err := rep.Err(); err != nil {
		return fault.WithResult(err, res)
	}
	return a.data(res)
}

// doctorResult is doctor's report: every check's status, then the problems
// and the checks that could not run, in check order.
type doctorResult struct {
	Checks    []checkStatus `json:"checks"`
	Problems  []problem     `json:"problems"`
	Unchecked []unchecked   `json:"unchecked"`
}

type checkStatus struct {
	Check  doctor.Check  `json:"check"`
	Status doctor.Status `json:"status"`
}

type problem struct {
	Check    doctor.Check  `json:"check"`
	Tools    []string      `json:"tools"`
	Code     string        `json:"code"`
	Problem  string        `json:"problem"`
	Evidence fault.Details `json:"evidence"`
	Fix      string        `json:"fix"`
}

type unchecked struct {
	Check doctor.Check        `json:"check"`
	Tools []string            `json:"tools"`
	Error *fault.ErrorPayload `json:"error"`
}

func newDoctorResult(rep doctor.Report) doctorResult {
	res := doctorResult{Checks: []checkStatus{}, Problems: []problem{}, Unchecked: []unchecked{}}
	for _, c := range rep.Checks {
		res.Checks = append(res.Checks, checkStatus{Check: c, Status: rep.Status(c)})
	}
	for _, f := range rep.Problems {
		res.Problems = append(res.Problems, problem{Check: f.Check, Tools: nonNil(f.Tools), Code: f.Code, Problem: f.Problem, Evidence: f.Evidence, Fix: f.Fix})
	}
	for _, u := range rep.Unchecked {
		res.Unchecked = append(res.Unchecked, unchecked{Check: u.Check, Tools: nonNil(u.Tools), Error: fault.Payload(u.Err)})
	}
	return res
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// RenderText writes one line per check with its status, then each problem
// and each check that could not run, with its message, evidence, and fix
// indented below.
func (r doctorResult) RenderText(w io.Writer) error {
	var b strings.Builder
	width := 0
	for _, c := range r.Checks {
		width = max(width, len(c.Check))
	}
	for _, c := range r.Checks {
		fmt.Fprintf(&b, "%-*s  %s\n", width, c.Check, c.Status)
	}
	for _, p := range r.Problems {
		fmt.Fprintf(&b, "\nproblem %s %s%s\n", p.Code, p.Check, forTools(p.Tools))
		fmt.Fprintf(&b, "  %s\n", oneLine(p.Problem))
		var ev []string
		for _, l := range p.Evidence.Lines() {
			ev = append(ev, l[0]+": "+l[1])
		}
		fmt.Fprintf(&b, "  Evidence: %s\n", strings.Join(ev, "; "))
		fmt.Fprintf(&b, "  Fix: %s\n", oneLine(p.Fix))
	}
	for _, u := range r.Unchecked {
		fmt.Fprintf(&b, "\nunchecked %s %s%s\n", u.Error.Code, u.Check, forTools(u.Tools))
		fmt.Fprintf(&b, "  %s\n", oneLine(u.Error.Message))
		fmt.Fprintf(&b, "  Fix: %s\n", oneLine(u.Error.Fix))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

func forTools(tools []string) string {
	if len(tools) == 0 {
		return ""
	}
	return " for " + strings.Join(tools, ", ")
}

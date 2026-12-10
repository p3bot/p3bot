package doctor

import (
	"context"
	"fmt"
	"go/version"
	"os"
	"path/filepath"
	"strings"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/shellquote"
)

// goCheck compares the go on PATH with each recorded go_requires, the go
// line of the installed version's go.mod. go_version, the toolchain that
// built the binary, is not a requirement. go env reads no network.
func (s *run) goCheck(ctx context.Context) {
	s.ran(CheckGo)
	gctx, cancel := context.WithTimeout(ctx, GoTimeout)
	defer cancel()
	vals, err := s.d.GoEnv(gctx, "GOVERSION", "GOTOOLCHAIN")
	switch {
	case err != nil && fault.Payload(err).Code == codes.GoMissing.String():
		s.problem(fromErr(CheckGo, nil, err, [2]string{"path", s.d.PATH}))
		return
	case err != nil:
		s.unchecked(CheckGo, nil, err)
		return
	}
	running, _, _ := strings.Cut(vals["GOVERSION"], " ")
	toolchain := vals["GOTOOLCHAIN"]
	if !version.IsValid(running) {
		s.unchecked(CheckGo, nil, fault.CodeUnknown.New(
			fmt.Sprintf("go env reports the Go version %q, which p3bot cannot compare with the tools' requirements", vals["GOVERSION"]),
			"use a released Go: https://go.dev/dl/"))
		return
	}
	// GOTOOLCHAIN=auto or <name>+auto lets go download what a module needs.
	// local, path, and a bare toolchain name do not.
	downloads := toolchain == "auto" || strings.HasSuffix(toolchain, "+auto")
	for _, ts := range s.tools {
		r := ts.settled()
		if r == nil || r.Installed.GoRequires == "" {
			continue
		}
		need := "go" + r.Installed.GoRequires
		name := []string{r.Tool}
		switch {
		case !version.IsValid(need):
			s.unchecked(CheckGo, name, fault.CodeUnknown.New(
				fmt.Sprintf("%s's record requires go %q, which is not a Go version", r.Tool, r.Installed.GoRequires),
				s.reinstallFix(ts, "reinstall it: p3bot uninstall "+r.Tool+", then p3bot install "+r.Tool)))
		case version.Compare(running, need) >= 0, downloads:
		default:
			s.problem(Finding{
				Check: CheckGo, Tools: name, Code: codes.GoTooOld.String(),
				Problem: fmt.Sprintf("%s %s requires go >= %s, but the go command is %s and GOTOOLCHAIN=%s does not allow downloading a newer one, so it cannot be rebuilt",
					r.Tool, r.Installed.Version, r.Installed.GoRequires, running, toolchain),
				Evidence: [][2]string{{"tool", r.Tool}, {"go_requires", r.Installed.GoRequires}, {"go_running", running}, {"gotoolchain", toolchain}},
				Fix:      fmt.Sprintf("upgrade Go to %s or later, or set GOTOOLCHAIN=auto so go can download it", r.Installed.GoRequires),
			})
		}
	}
}

// skills compares each installed skill copy with the SKILL.md the recorded
// binary prints. Installed copies are snapshots, so an older binary's copy
// can differ.
func (s *run) skills(ctx context.Context) {
	s.ran(CheckSkills)
	for _, ts := range s.tools {
		r, declared := s.declared(ts, CheckSkills, func(b binaryDecl) bool { return b.skill })
		if !declared {
			continue
		}
		name := []string{r.Tool}
		list := s.d.Probe.Skill(ctx, *r)
		if err := s.answerErr(ts, list, codes.SkillCheckFailed, "agent skill", probe.Command(*r, s.d.PATH, r.Tool, "skill", "list")); err != nil {
			s.unchecked(CheckSkills, name, err)
			continue
		}
		if list.Answer == probe.No {
			continue
		}
		text := s.d.Probe.SkillText(ctx, *r)
		if err := s.answerErr(ts, text, codes.SkillCheckFailed, "agent skill", probe.Command(*r, s.d.PATH, r.Tool, "skill")); err != nil {
			s.unchecked(CheckSkills, name, err)
			continue
		}
		for _, cp := range list.Copies {
			file := cp
			if fi, err := os.Stat(cp); err == nil && fi.IsDir() {
				file = filepath.Join(cp, "SKILL.md")
			}
			b, err := os.ReadFile(file)
			if err != nil {
				s.unchecked(CheckSkills, name, codes.SkillCheckFailed.New(
					fmt.Sprintf("cannot read %s's agent skill copy %s: %v", r.Tool, file, err),
					"make "+file+" readable by your user, then run p3bot doctor again").WithCause(err))
				continue
			}
			if string(b) == text.Text {
				continue
			}
			// skill install writes only each agent's primary root, and a
			// copy can sit in another, so the fix writes over this file.
			s.problem(Finding{
				Check: CheckSkills, Tools: name, Code: codes.SkillStale,
				Problem:  fmt.Sprintf("the agent skill copy %s differs from the skill %s %s installs", file, r.Tool, r.Installed.Version),
				Evidence: [][2]string{{"tool", r.Tool}, {"copy", file}, {"version", r.Installed.Version}},
				Fix:      "rewrite the copy: " + probe.Command(*r, s.d.PATH, r.Tool, "skill") + " > " + shellquote.Word(file),
			})
		}
	}
}

// services reports a background process whose version is not the
// installed one, as after an update forced past a running process.
func (s *run) services(ctx context.Context) {
	s.ran(CheckServices)
	for _, ts := range s.tools {
		r, declared := s.declared(ts, CheckServices, func(b binaryDecl) bool { return b.service })
		if !declared {
			continue
		}
		name := []string{r.Tool}
		svc := *ts.manifest.Binaries[r.Tool].Service
		res := s.d.Probe.Service(ctx, *r, svc)
		probeCmd := probe.Command(*r, s.d.PATH, svc.Probe...)
		if err := s.answerErr(ts, res, codes.ServiceCheckFailed, "background process", probeCmd); err != nil {
			s.unchecked(CheckServices, name, err)
			continue
		}
		switch {
		case res.Answer == probe.No, res.Version == r.Installed.Version:
		case res.Version == "":
			s.unchecked(CheckServices, name, codes.ServiceCheckFailed.New(
				fmt.Sprintf("%s's background process is running, but %s did not say which version it runs", r.Tool, res.Command),
				"run "+probeCmd+" to see what it reports"))
		default:
			s.problem(Finding{
				Check: CheckServices, Tools: name, Code: codes.ProcessMismatch,
				Problem: fmt.Sprintf("%s's background process runs %s, but %s %s is installed", r.Tool, res.Version, r.Tool, r.Installed.Version),
				Evidence: [][2]string{{"tool", r.Tool}, {"running_version", res.Version}, {"installed_version", r.Installed.Version},
					{"probe", probeCmd}},
				Fix: fmt.Sprintf("restart it on the installed version: stop it with %s, then start it again",
					probe.Command(*r, s.d.PATH, svc.Stop...)),
			})
		}
	}
}

type binaryDecl struct{ skill, service bool }

// declared returns ts's record when its manifest declares what want picks,
// so the binary should be asked. A record whose manifest cannot be read is
// could-not-check, because what it declares is unknown.
func (s *run) declared(ts toolState, c Check, want func(binaryDecl) bool) (*record.Record, bool) {
	r := ts.settled()
	if r == nil {
		return nil, false
	}
	if ts.manifest == nil {
		s.unchecked(c, []string{r.Tool}, s.manifestErr(ts))
		return nil, false
	}
	b := ts.manifest.Binaries[r.Tool]
	return r, want(binaryDecl{skill: b.Skill, service: b.Service != nil})
}

// answerErr is the could-not-check error for a check that did not answer
// yes or no. A file that is missing, differs from the record, or cannot be
// read was never run, and the drift check reports it.
func (s *run) answerErr(ts toolState, res probe.Result, code fault.Code, what, command string) error {
	r := ts.st.Record
	switch {
	case ts.err != nil:
		return code.New(fmt.Sprintf("%s's %s was not checked, because its file cannot be read: %v", r.Tool, what, ts.err),
			fault.Payload(ts.err).Fix).WithCause(ts.err)
	case res.Answer == probe.Missing || ts.st.State == record.StateMissing:
		return code.New(fmt.Sprintf("%s's %s was not checked, because %s is missing", r.Tool, what, r.Path),
			s.reinstallFix(ts, "restore it: p3bot install "+r.Tool))
	case res.Answer == probe.Modified || ts.st.State == record.StateModified:
		return code.New(fmt.Sprintf("%s's %s was not checked, because %s is not the binary p3bot installed and p3bot never runs a file it cannot vouch for", r.Tool, what, r.Path),
			"resolve the drift finding for "+r.Tool+", then run p3bot doctor again")
	case res.Answer == probe.Unknown:
		return code.New(fmt.Sprintf("cannot tell about %s's %s: %v", r.Tool, what, res.Err), "run "+command+" to see why").WithCause(res.Err)
	}
	return nil
}

// proxy asks the module proxy for p3bot's latest version, which also
// refreshes the cached answer.
func (s *run) proxy(ctx context.Context) {
	s.ran(CheckProxy)
	pctx, cancel := context.WithTimeout(ctx, ProxyTimeout)
	defer cancel()
	if _, err := s.d.Proxy(pctx, record.SelfModule); err != nil {
		s.unchecked(CheckProxy, nil, fmt.Errorf("cannot look up the latest version of %s through the module proxy: %w", record.SelfModule, err))
	}
}

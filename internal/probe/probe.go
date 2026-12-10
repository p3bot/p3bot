// Package probe asks an installed tool about itself: whether its agent skill
// is installed, and whether its background process is running. Each check
// runs the recorded binary, and only after the file at the recorded path
// matches the record's hash, because that hash is p3bot's only evidence of
// what the file is.
//
// Every check answers yes, no, or cannot tell. A file that is missing or
// differs from the record is its own answer, and nothing is executed.
package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/p3bot/p3bot/internal/busy"
	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/shellquote"
)

// DefaultTimeout bounds one check.
const DefaultTimeout = 10 * time.Second

// outputMax bounds what a check keeps of each output stream. A real answer
// is a few lines.
const outputMax = 64 << 10

// waitDelay bounds how long a check's output pipes may stay open after it
// exits or is killed, for a child that left its process group.
const waitDelay = 2 * time.Second

// Answer is what a check found.
type Answer int

// Answers.
const (
	// No means the check ran and found nothing.
	No Answer = iota
	// Yes means the check ran and found a skill copy or a running process.
	Yes
	// Unknown means the check could not tell. Result.Err says why.
	Unknown
	// Missing means no file is at the recorded path, so nothing ran.
	Missing
	// Modified means the file at the recorded path is not the recorded
	// binary, so nothing ran.
	Modified
)

func (a Answer) String() string {
	switch a {
	case No:
		return "no"
	case Yes:
		return "yes"
	case Unknown:
		return "unknown"
	case Missing:
		return "missing"
	case Modified:
		return "modified"
	}
	return fmt.Sprintf("Answer(%d)", int(a))
}

// Result is the answer of one check.
type Result struct {
	Answer Answer
	// Command is what ran, with the recorded path in place of the binary
	// name, for a message. Empty when nothing ran.
	Command string
	// Copies are the installed skill copies' paths when a skill check
	// answers Yes.
	Copies []string
	// Version is the running process's version when a service check answers
	// Yes, empty when the probe did not say.
	Version string
	// Text is the SKILL.md the binary prints when SkillText answers Yes.
	Text string
	// Err says why the answer is Unknown, and is nil otherwise.
	Err error
}

// Runner runs checks against recorded binaries.
type Runner struct {
	// Env is the environment each binary runs with, as KEY=VALUE pairs.
	Env []string
	// Timeout bounds each check. Zero means DefaultTimeout.
	Timeout time.Duration
	// Log receives one debug record per check. Nil discards.
	Log *slog.Logger
}

// Skill runs "<binary> skill list" for r's finished install and reads its
// text form: exit 0 with empty output is No, and exit 0 with one
// "<path>\t<agents>" line per copy is Yes. Anything else is Unknown. It sees
// the global skills roots only; copies installed with --local cannot be
// found this way.
func (rn Runner) Skill(ctx context.Context, r record.Record) Result {
	res, out := rn.run(ctx, r, []string{r.Tool, "skill", "list"})
	if res.Answer != No {
		return res
	}
	if strings.TrimSpace(string(out)) == "" {
		return res
	}
	// Only line breaks are trimmed: a copy no installed agent claims ends
	// in its tab.
	for line := range strings.SplitSeq(strings.Trim(string(out), "\r\n"), "\n") {
		path, _, ok := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		if !ok || !filepath.IsAbs(path) {
			res.Answer, res.Err = Unknown, fmt.Errorf("%s printed %q, not a <path>\\t<agents> line", res.Command, line)
			res.Copies = nil
			return res
		}
		res.Copies = append(res.Copies, path)
	}
	res.Answer = Yes
	return res
}

// SkillText runs "<binary> skill" for r's finished install, which prints
// the SKILL.md that binary installs. Yes carries it in Text, ending in a
// newline as an installed copy does; empty output is Unknown.
func (rn Runner) SkillText(ctx context.Context, r record.Record) Result {
	res, out := rn.run(ctx, r, []string{r.Tool, "skill"})
	switch {
	case res.Answer != No:
		return res
	case strings.TrimSpace(string(out)) == "":
		res.Answer, res.Err = Unknown, fmt.Errorf("%s printed nothing", res.Command)
		return res
	}
	res.Answer, res.Text = Yes, string(out)
	if !strings.HasSuffix(res.Text, "\n") {
		res.Text += "\n"
	}
	return res
}

// Service runs svc's probe argv for r's finished install, with the recorded
// path in place of the binary name. The probe must exit 0 and print one
// {"running":bool,"version":"..."} object: running true is Yes, false is No,
// and anything else is Unknown.
func (rn Runner) Service(ctx context.Context, r record.Record, svc manifest.Service) Result {
	res, out := rn.run(ctx, r, svc.Probe)
	if res.Answer != No {
		return res
	}
	var reply struct {
		Running *bool  `json:"running"`
		Version string `json:"version"`
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	err := dec.Decode(&reply)
	switch {
	case err != nil:
		res.Answer, res.Err = Unknown, fmt.Errorf("%s printed %s, not a JSON object: %w", res.Command, excerpt(out), err)
	case dec.More() || strings.TrimSpace(string(out[dec.InputOffset():])) != "":
		res.Answer, res.Err = Unknown, fmt.Errorf("%s printed more than one JSON value: %s", res.Command, excerpt(out))
	case reply.Running == nil:
		res.Answer, res.Err = Unknown, fmt.Errorf("%s printed %s, which has no \"running\" field", res.Command, excerpt(out))
	case *reply.Running:
		res.Answer, res.Version = Yes, reply.Version
	}
	return res
}

// Command renders argv, which starts with r's binary name, as a command
// line for a fix that runs the recorded file: by name when pathList finds
// that file, otherwise by its path, so a pasted fix never runs another copy.
func Command(r record.Record, pathList string, argv ...string) string {
	if pathcheck.Check(r.Tool, r.Path, pathList) != nil {
		argv = append([]string{r.Path}, argv[1:]...)
	}
	return shellquote.Join(argv)
}

// run executes argv, whose first element is r's binary name, after checking
// the recorded file. It returns No with stdout when the command exited 0;
// every other answer is final.
func (rn Runner) run(ctx context.Context, r record.Record, argv []string) (Result, []byte) {
	if r.Installed == nil {
		return Result{Answer: Unknown, Err: fmt.Errorf("%s has no finished install to check", r.Tool)}, nil
	}
	if len(argv) == 0 || argv[0] != r.Tool {
		return Result{Answer: Unknown, Err: fmt.Errorf("the command %q does not start with %s", argv, r.Tool)}, nil
	}
	sum, exists, err := record.HashFile(r.Path)
	switch {
	case err != nil:
		return Result{Answer: Unknown, Err: err}, nil
	case !exists:
		return Result{Answer: Missing}, nil
	case sum != r.Installed.SHA256:
		return Result{Answer: Modified}, nil
	}

	timeout := rn.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	res := Result{Command: shellquote.Join(append([]string{r.Path}, argv[1:]...))}
	var stdout, stderr capped
	start := time.Now()
	err = startRetrying(cctx, func() *exec.Cmd {
		cmd := exec.CommandContext(cctx, r.Path, argv[1:]...)
		cmd.Env = rn.Env
		cmd.Dir = filepath.Dir(r.Path)
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		// A group of its own lets a timeout kill whatever the check started.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		cmd.WaitDelay = waitDelay
		return cmd
	})
	rn.logger().Debug("tool check", "tool", r.Tool, "command", res.Command, "duration", time.Since(start), "error", err)
	switch {
	case err != nil && ctx.Err() != nil:
		res.Answer, res.Err = Unknown, fmt.Errorf("%s: %w", res.Command, context.Cause(ctx))
	case err != nil && cctx.Err() != nil:
		res.Answer, res.Err = Unknown, fmt.Errorf("%s did not answer within %s", res.Command, timeout)
	case err != nil:
		msg := fmt.Sprintf("%s failed: %v", res.Command, err)
		if text := strings.TrimSpace(string(stderr.b)); text != "" {
			msg += ": " + excerpt(stderr.b)
		}
		res.Answer, res.Err = Unknown, errors.New(msg)
	case stdout.over:
		res.Answer, res.Err = Unknown, fmt.Errorf("%s printed more than %d bytes", res.Command, outputMax)
	}
	return res, stdout.b
}

// startRetrying starts the command newCmd builds, retrying a start the
// kernel refuses as busy, and waits for it.
func startRetrying(ctx context.Context, newCmd func() *exec.Cmd) error {
	var cmd *exec.Cmd
	if err := busy.Retry(ctx, func() error {
		cmd = newCmd()
		return cmd.Start()
	}); err != nil {
		return err
	}
	return cmd.Wait()
}

func (rn Runner) logger() *slog.Logger {
	if rn.Log == nil {
		return slog.New(slog.DiscardHandler)
	}
	return rn.Log
}

// capped keeps the first outputMax bytes written to it and never fails, so
// a check is never stopped by a broken pipe.
type capped struct {
	b    []byte
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	n := len(p)
	if room := outputMax - len(c.b); n > room {
		c.over = true
		p = p[:max(room, 0)]
	}
	c.b = append(c.b, p...)
	return n, nil
}

// excerpt is text for a one-line message: trimmed, quoted, and cut short.
func excerpt(b []byte) string {
	const side = 200
	s := strings.TrimSpace(string(b))
	if len(s) > side {
		s = s[:side] + "..."
	}
	return fmt.Sprintf("%q", s)
}

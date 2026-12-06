package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/interrupt"
	"github.com/spf13/cobra"
)

// Mode errors are reported only by setup: an invalid --color fails every
// command that reaches it, a malformed P3BOT_* variable only those that
// resolve configuration, and the paths Cobra takes first ignore both.
func TestModeErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		env    map[string]string
		args   []string
		code   string
		stdout string
	}{
		{"invalid color", nil, []string{"--color=bogus"}, fault.CodeInvalidColor.String(), ""},
		{"invalid color on completion", nil, []string{"--color=bogus", "completion", "bash"}, fault.CodeInvalidColor.String(), ""},
		{"malformed debug", map[string]string{"P3BOT_DEBUG": "maybe"}, nil, fault.CodeConfigInvalid.String(), ""},
		{"malformed no-input", map[string]string{"P3BOT_NO_INPUT": "maybe"}, nil, fault.CodeConfigInvalid.String(), ""},
		{"malformed debug on completion", map[string]string{"P3BOT_DEBUG": "maybe"}, []string{"completion", "bash"}, "", "bash completion V2 for p3bot"},
		{"malformed debug on help", map[string]string{"P3BOT_DEBUG": "maybe"}, []string{"help"}, "", "Usage:"},
		{"malformed debug on version", map[string]string{"P3BOT_DEBUG": "maybe"}, []string{"--version"}, "", "p3bot version " + testVersion},
		{"invalid color on version", nil, []string{"--color=bogus", "--version"}, "", "p3bot version " + testVersion},
		{"invalid color on help flag", nil, []string{"--color=bogus", "--help"}, "", "Usage:"},
		{"usage outranks malformed debug", map[string]string{"P3BOT_DEBUG": "maybe"}, []string{"--bogus"}, fault.CodeInvalidArgument.String(), ""},
		{"usage outranks invalid color", nil, []string{"--color=bogus", "--bogus"}, fault.CodeInvalidArgument.String(), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := runWith(t, testEnv(t, tt.env), nil, tt.args...)
			if tt.code == "" {
				if r.exit != 0 || !strings.Contains(r.stdout, tt.stdout) {
					t.Errorf("exit %d stdout %q stderr %q, want success with %q", r.exit, r.stdout, r.stderr, tt.stdout)
				}
				return
			}
			if want := (fault.ErrorPayload{Code: tt.code}).Exit(); r.exit != want || !hasLine(r.stderr, "Code: "+tt.code) {
				t.Errorf("exit %d stderr %q, want %s exit %d", r.exit, r.stderr, tt.code, want)
			}
			requireErrorEnvelope(t, runWith(t, testEnv(t, tt.env), nil, append(tt.args, "--json")...), tt.code)
		})
	}
}

func TestInvalidColorText(t *testing.T) {
	t.Parallel()
	r := runCLI(t, "--color=bogus")
	want := "Error: --color must be one of: auto, always, never\n" +
		"  Code:     INVALID_COLOR\n" +
		"  Accepted: auto, always, never\n" +
		"  Fix:      p3bot --color=auto\n"
	if r.stderr != want || r.exit != 2 {
		t.Errorf("exit %d stderr =\n%s\nwant\n%s", r.exit, r.stderr, want)
	}
}

func TestDebugFromEnvironment(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"--bogus"}} {
		r := runWith(t, testEnv(t, map[string]string{"P3BOT_DEBUG": "1"}), nil, args...)
		if !strings.Contains(r.stderr, "level=DEBUG") {
			t.Errorf("P3BOT_DEBUG=1 %v logged nothing: %q", args, r.stderr)
		}
		if strings.Contains(r.stdout, "level=DEBUG") {
			t.Errorf("P3BOT_DEBUG=1 %v logged to stdout", args)
		}
	}
	r := runWith(t, testEnv(t, map[string]string{"P3BOT_DEBUG": "0"}), nil)
	if strings.Contains(r.stderr, "level=DEBUG") {
		t.Errorf("P3BOT_DEBUG=0 logged: %q", r.stderr)
	}
}

func TestVersionComesFromSystem(t *testing.T) {
	t.Parallel()
	for _, v := range []string{"dev", "v0.4.0", "v0.0.0-20261116000000-abcdef123456+dirty"} {
		var stdout, stderr bytes.Buffer
		sys := testSystem(testEnv(t, nil), &stdout, &stderr)
		sys.version.Version = v
		if err := run(context.Background(), []string{"--version"}, sys); err != nil || stdout.String() != "p3bot version "+v+"\n" {
			t.Errorf("--version = %q, %v; want %s", stdout.String(), err, v)
		}
	}
}

// Without a home directory, every location that defaults under it is named.
func TestMissingHome(t *testing.T) {
	t.Parallel()
	env := testEnv(t, nil)
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		delete(env, k)
	}
	got := requireErrorEnvelope(t, runWith(t, env, nil, "--json"), fault.CodeConfigInvalid.String())
	for _, tier := range []string{"config", "data", "state", "cache", "bin"} {
		if !strings.Contains(got.Error.Message, "cannot locate the "+tier+" directory") {
			t.Errorf("message %q does not name the %s directory", got.Error.Message, tier)
		}
	}
}

// interruptedRun runs a command that signals its own process, waits for the
// cancellation, and returns what work returns for it.
func interruptedRun(t *testing.T, sig syscall.Signal, work func(context.Context) error, args ...string) result {
	t.Helper()
	var stdout, stderr bytes.Buffer
	a := newTestApp(testEnv(t, nil), &stdout, &stderr)
	root := a.newRoot()
	root.AddCommand(&cobra.Command{Use: "wait", Annotations: map[string]string{skipConfig: ""}, RunE: func(cmd *cobra.Command, _ []string) error {
		if err := syscall.Kill(syscall.Getpid(), sig); err != nil {
			return err
		}
		select {
		case <-cmd.Context().Done():
			return work(cmd.Context())
		case <-time.After(5 * time.Second):
			return errors.New("context was not cancelled")
		}
	}})
	var boundary error
	err := interrupt.Run(func(ctx context.Context) error {
		boundary = a.execute(ctx, root, append([]string{"wait"}, args...))
		return boundary
	})
	if !fault.IsPrinted(boundary) {
		t.Errorf("boundary error %v is not marked printed", boundary)
	}
	return result{stdout.String(), stderr.String(), err, fault.ExitCode(err)}
}

// Not parallel: the signal goes to the whole test process.
func TestInterruptedRun(t *testing.T) {
	tests := []struct {
		name   string
		work   func(context.Context) error
		suffix string
	}{
		{"cancellation", func(ctx context.Context) error { return ctx.Err() }, ""},
		{"wrapped cause", func(ctx context.Context) error { return fmt.Errorf("go list: %w", context.Cause(ctx)) }, ""},
		{"uncoded failure", func(context.Context) error { return errors.New("disk full") }, ": disk full"},
		{"coded failure", func(context.Context) error {
			return fault.CodeConflict.New("record changed", "p3bot doctor")
		}, ": record changed"},
		{"failure joined to the cancellation", func(ctx context.Context) error {
			return errors.Join(errors.New("disk full"), ctx.Err())
		}, ": disk full\ncontext canceled"},
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		for _, tt := range tests {
			t.Run(sig.String()+"/"+tt.name, func(t *testing.T) {
				want := fmt.Sprintf("interrupted by signal %d (%s)%s", int(sig), sig, tt.suffix)
				r := interruptedRun(t, sig, tt.work, "--json")
				env := requireDomainErrorEnvelope(t, r, "INTERRUPTED", 128+int(sig))
				if env.Error.Message != want {
					t.Errorf("message = %q, want %q", env.Error.Message, want)
				}

				r = interruptedRun(t, sig, tt.work)
				wantText := "Error: " + strings.ReplaceAll(want, "\n", " ") + "\n" +
					"  Code: INTERRUPTED\n" +
					"  Fix:  rerun the command to finish the interrupted operation\n"
				if r.stdout != "" || r.stderr != wantText {
					t.Errorf("stdout %q stderr =\n%s\nwant\n%s", r.stdout, r.stderr, wantText)
				}
				if r.exit != 128+int(sig) || !fault.IsPrinted(r.err) {
					t.Errorf("text exit %d, printed %v; want exit %d and printed", r.exit, fault.IsPrinted(r.err), 128+int(sig))
				}
			})
		}
	}
}

// Not parallel: the signal goes to the whole test process.
func TestInterruptedUsageError(t *testing.T) {
	for _, args := range [][]string{{"--json", "--bogus"}, {"--bogus", "--json"}} {
		var stdout, stderr bytes.Buffer
		a := newTestApp(testEnv(t, nil), &stdout, &stderr)
		err := interrupt.Run(func(ctx context.Context) error {
			if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return a.execute(ctx, a.newRoot(), args)
			case <-time.After(5 * time.Second):
				return errors.New("context was not cancelled")
			}
		})
		r := result{stdout.String(), stderr.String(), err, fault.ExitCode(err)}
		env := requireDomainErrorEnvelope(t, r, "INTERRUPTED", 130)
		if want := "interrupted by signal 2 (interrupt): unknown flag: --bogus"; env.Error.Message != want {
			t.Errorf("%v: message = %q, want %q", args, env.Error.Message, want)
		}
	}
}

// hasLine reports whether text has a line whose fields are those of want.
func hasLine(text, want string) bool {
	for line := range strings.Lines(text) {
		if strings.Join(strings.Fields(line), " ") == want {
			return true
		}
	}
	return false
}

// Help outranks --version, as in Cobra, so only the help is written.
func TestHelpOutranksVersion(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--version", "--help"}, {"--help", "--version"}} {
		r := runCLI(t, args...)
		if r.exit != 0 || !strings.Contains(r.stdout, "Usage:") || strings.Contains(r.stdout, "p3bot version") {
			t.Errorf("%v: exit %d stdout %q, want help alone", args, r.exit, r.stdout)
		}
		r = runCLI(t, append(args, "--json")...)
		env := decodeOne(t, r.stdout)
		var data map[string]string
		if err := json.Unmarshal(env.Data, &data); err != nil || r.exit != 0 || env.Status != "ok" ||
			len(data) != 1 || !strings.Contains(data["help"], "Usage:") {
			t.Errorf("%v --json: exit %d %s, want the help envelope alone", args, r.exit, r.stdout)
		}
	}
}

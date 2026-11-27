package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
		{"invalid color", nil, []string{"--color=bogus"}, fault.CodeInvalidColor, ""},
		{"invalid color on completion", nil, []string{"--color=bogus", "completion", "bash"}, fault.CodeInvalidColor, ""},
		{"malformed debug", map[string]string{"P3BOT_DEBUG": "maybe"}, nil, fault.CodeConfigInvalid, ""},
		{"malformed no-input", map[string]string{"P3BOT_NO_INPUT": "maybe"}, nil, fault.CodeConfigInvalid, ""},
		{"malformed debug on completion", map[string]string{"P3BOT_DEBUG": "maybe"}, []string{"completion", "bash"}, "", "bash completion V2 for p3bot"},
		{"malformed debug on help", map[string]string{"P3BOT_DEBUG": "maybe"}, []string{"help"}, "", "Usage:"},
		{"malformed debug on version", map[string]string{"P3BOT_DEBUG": "maybe"}, []string{"--version"}, "", "p3bot version " + testVersion},
		{"invalid color on version", nil, []string{"--color=bogus", "--version"}, "", "p3bot version " + testVersion},
		{"invalid color on help flag", nil, []string{"--color=bogus", "--help"}, "", "Usage:"},
		{"usage outranks malformed debug", map[string]string{"P3BOT_DEBUG": "maybe"}, []string{"--bogus"}, fault.CodeInvalidArgument, ""},
		{"usage outranks invalid color", nil, []string{"--color=bogus", "--bogus"}, fault.CodeInvalidArgument, ""},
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
	got := requireErrorEnvelope(t, runWith(t, env, nil, "--json"), fault.CodeConfigInvalid)
	for _, tier := range []string{"config", "data", "state", "cache", "bin"} {
		if !strings.Contains(got.Error.Message, "cannot locate the "+tier+" directory") {
			t.Errorf("message %q does not name the %s directory", got.Error.Message, tier)
		}
	}
}

// Not parallel: the signal goes to the whole test process.
func TestInterruptedRun(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			a := newTestApp(testEnv(t, nil), &stdout, &stderr)
			root := a.newRoot()
			root.AddCommand(&cobra.Command{Use: "wait", RunE: func(cmd *cobra.Command, _ []string) error {
				if err := syscall.Kill(syscall.Getpid(), sig); err != nil {
					return err
				}
				select {
				case <-cmd.Context().Done():
					return cmd.Context().Err()
				case <-time.After(5 * time.Second):
					return errors.New("context was not cancelled")
				}
			}})
			err := interrupt.Run(func(ctx context.Context) error {
				return a.execute(ctx, root, []string{"wait", "--json"})
			})
			if got, want := fault.ExitCode(err), 128+int(sig); got != want {
				t.Errorf("exit = %d (%v), want %d", got, err, want)
			}
			if stdout.Len() != 0 || stderr.Len() != 0 {
				t.Errorf("interrupted run rendered output: stdout %q stderr %q", stdout.String(), stderr.String())
			}
		})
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

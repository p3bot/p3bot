package probe_test

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/p3bot/p3bot/internal/manifest"
	"github.com/p3bot/p3bot/internal/probe"
	"github.com/p3bot/p3bot/internal/record"
)

// fakeTool writes an executable shell script called name that runs body,
// and returns its record. Each run appends its arguments to the file "ran"
// beside it.
func fakeTool(t *testing.T, name, body string) record.Record {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	writeScript(t, path, body)
	sum, _, err := record.HashFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return record.Record{Tool: name, Module: "github.com/p3bot/" + name, Path: path, Installed: &record.Build{
		Package: "github.com/p3bot/" + name, Version: "v1.0.0", SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: "schema: 1\n",
	}}
}

func writeScript(t *testing.T, path, body string) {
	t.Helper()
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$(dirname \"$0\")/ran\"\n" + body + "\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func ran(t *testing.T, r record.Record) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(filepath.Dir(r.Path), "ran"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestSkill(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		body   string
		answer probe.Answer
		copies []string
		errHas string
	}{
		{"none", `echo "no skills installed" >&2`, probe.No, nil, ""},
		{"blank", `echo; echo`, probe.No, nil, ""},
		{"installed", `printf '/home/u/.claude/skills/tk/SKILL.md\tclaude\n/home/u/.agents/skills/tk/SKILL.md\tcodex, gemini\n'`,
			probe.Yes, []string{"/home/u/.claude/skills/tk/SKILL.md", "/home/u/.agents/skills/tk/SKILL.md"}, ""},
		{"no agents", `printf '/home/u/.agents/skills/tk/SKILL.md\t\n'`, probe.Yes, []string{"/home/u/.agents/skills/tk/SKILL.md"}, ""},
		{"prose", `echo "Usage: tk [command]"`, probe.Unknown, nil, "not a <path>"},
		{"relative path", `printf 'skills/tk/SKILL.md\tclaude\n'`, probe.Unknown, nil, "not a <path>"},
		{"one bad line", `printf '/a/SKILL.md\tclaude\nwhat\n'`, probe.Unknown, nil, "not a <path>"},
		{"no command", `echo 'Error: unknown command "skill" for "tk"' >&2; exit 1`, probe.Unknown, nil, `unknown command \"skill\"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := fakeTool(t, "tk", tt.body)
			res := probe.Runner{}.Skill(context.Background(), r)
			if res.Answer != tt.answer || !reflect.DeepEqual(res.Copies, tt.copies) {
				t.Fatalf("Skill = %v %v (%v), want %v %v", res.Answer, res.Copies, res.Err, tt.answer, tt.copies)
			}
			if (res.Err != nil) != (tt.answer == probe.Unknown) || res.Err != nil && !strings.Contains(res.Err.Error(), tt.errHas) {
				t.Errorf("err = %v, want one containing %q only when unknown", res.Err, tt.errHas)
			}
			if got := ran(t, r); !reflect.DeepEqual(got, []string{"skill list"}) {
				t.Errorf("ran %q, want skill list once", got)
			}
			if res.Command != r.Path+" skill list" {
				t.Errorf("command = %q", res.Command)
			}
		})
	}
}

func TestService(t *testing.T) {
	t.Parallel()
	svc := manifest.Service{Probe: []string{"webctl", "status", "--json"}, Stop: []string{"webctl", "stop"}}
	tests := []struct {
		name    string
		body    string
		answer  probe.Answer
		version string
	}{
		{"running", `echo '{"running":true,"version":"v0.3.0"}'`, probe.Yes, "v0.3.0"},
		{"running unversioned", `echo '{"running":true}'`, probe.Yes, ""},
		{"stopped", `echo '{"running":false}'`, probe.No, ""},
		{"extra fields", `echo '{"running":false,"pid":0}'`, probe.No, ""},
		{"malformed", `echo '{"running":'`, probe.Unknown, ""},
		{"prose", `echo 'daemon is up'`, probe.Unknown, ""},
		{"no running field", `echo '{"version":"v1"}'`, probe.Unknown, ""},
		{"running not bool", `echo '{"running":"yes"}'`, probe.Unknown, ""},
		{"two objects", `echo '{"running":false}{"running":true}'`, probe.Unknown, ""},
		{"trailing text", `echo '{"running":false} ok'`, probe.Unknown, ""},
		{"empty", `true`, probe.Unknown, ""},
		{"exit 1", `echo '{"running":false}'; exit 1`, probe.Unknown, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := fakeTool(t, "webctl", tt.body)
			res := probe.Runner{}.Service(context.Background(), r, svc)
			if res.Answer != tt.answer || res.Version != tt.version {
				t.Fatalf("Service = %v %q (%v), want %v %q", res.Answer, res.Version, res.Err, tt.answer, tt.version)
			}
			if (res.Err != nil) != (tt.answer == probe.Unknown) {
				t.Errorf("err = %v", res.Err)
			}
			if got := ran(t, r); !reflect.DeepEqual(got, []string{"status --json"}) {
				t.Errorf("ran %q, want the probe's arguments once", got)
			}
		})
	}
}

// A file that is not the recorded binary is never executed.
func TestUnverifiedFileNeverRuns(t *testing.T) {
	t.Parallel()
	svc := manifest.Service{Probe: []string{"tkv", "status"}, Stop: []string{"tkv", "stop"}}
	r := fakeTool(t, "tkv", `echo '{"running":false}'`)
	writeScript(t, r.Path, `echo '{"running":false}'; touch "$(dirname "$0")/marker"`)
	for _, res := range []probe.Result{probe.Runner{}.Skill(context.Background(), r), probe.Runner{}.Service(context.Background(), r, svc)} {
		if res.Answer != probe.Modified || res.Command != "" || res.Err != nil {
			t.Errorf("result = %+v, want modified and nothing run", res)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(r.Path), "marker")); err == nil || ran(t, r) != nil {
		t.Error("the modified file was executed")
	}

	if err := os.Remove(r.Path); err != nil {
		t.Fatal(err)
	}
	if res := (probe.Runner{}).Skill(context.Background(), r); res.Answer != probe.Missing {
		t.Errorf("missing file: %+v", res)
	}
}

func TestCannotTell(t *testing.T) {
	t.Parallel()
	svc := manifest.Service{Probe: []string{"hotseat", "status"}, Stop: []string{"hotseat", "stop"}}

	slow := fakeTool(t, "hotseat", `sleep 30`)
	start := time.Now()
	res := probe.Runner{Timeout: 200 * time.Millisecond}.Service(context.Background(), slow, svc)
	if res.Answer != probe.Unknown || !strings.Contains(res.Err.Error(), "did not answer within") {
		t.Errorf("slow probe: %+v", res)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("slow probe took %s", time.Since(start))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if res := (probe.Runner{}).Service(ctx, slow, svc); res.Answer != probe.Unknown || res.Err == nil {
		t.Errorf("cancelled: %+v", res)
	}

	loud := fakeTool(t, "hotseat", `head -c 200000 /dev/zero | tr '\0' a`)
	if res := (probe.Runner{}).Skill(context.Background(), loud); res.Answer != probe.Unknown || !strings.Contains(res.Err.Error(), "more than") {
		t.Errorf("loud: %+v", res)
	}

	wrong := fakeTool(t, "hotseat", `true`)
	if res := (probe.Runner{}).Service(context.Background(), wrong, manifest.Service{Probe: []string{"other"}}); res.Answer != probe.Unknown || ran(t, wrong) != nil {
		t.Errorf("argv for another binary: %+v", res)
	}

	pending := wrong
	pending.Installed = nil
	if res := (probe.Runner{}).Skill(context.Background(), pending); res.Answer != probe.Unknown {
		t.Errorf("no finished install: %+v", res)
	}
}

// A binary still open for writing elsewhere cannot start ("text file busy").
// A brief hold is waited out; one that outlasts the retries cannot tell.
func TestTextFileBusy(t *testing.T) {
	t.Parallel()
	brief := fakeTool(t, "tk", "true")
	f, err := os.OpenFile(brief.Path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		_ = f.Close()
	}()
	if res := (probe.Runner{}).Skill(context.Background(), brief); res.Answer != probe.No {
		t.Errorf("brief hold: %+v", res)
	}

	held := fakeTool(t, "tk", "true")
	g, err := os.OpenFile(held.Path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = g.Close() }()
	res := probe.Runner{}.Skill(context.Background(), held)
	if res.Answer != probe.Unknown || !strings.Contains(res.Err.Error(), "text file busy") {
		t.Errorf("held: %+v", res)
	}
}

func TestSkillText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		body   string
		answer probe.Answer
		text   string
	}{
		{"printed", `[ "$1" = skill ] && printf -- '---\nname: tk\n---\nUse tk.\n'`, probe.Yes, "---\nname: tk\n---\nUse tk.\n"},
		{"no final newline", `printf 'Use tk.'`, probe.Yes, "Use tk.\n"},
		{"nothing", `exit 0`, probe.Unknown, ""},
		{"failed", `echo 'Error: unknown command "skill"' >&2; exit 1`, probe.Unknown, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := fakeTool(t, "tk", tt.body)
			res := probe.Runner{}.SkillText(context.Background(), r)
			if res.Answer != tt.answer || res.Text != tt.text {
				t.Fatalf("SkillText = %v %q (%v), want %v %q", res.Answer, res.Text, res.Err, tt.answer, tt.text)
			}
			if (res.Answer == probe.Unknown) != (res.Err != nil) {
				t.Errorf("answer %v with error %v", res.Answer, res.Err)
			}
			if got := ran(t, r); !reflect.DeepEqual(got, []string{"skill"}) {
				t.Errorf("ran %q, want [skill]", got)
			}
		})
	}
}

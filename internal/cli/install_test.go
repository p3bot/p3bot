package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/interrupt"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/binfo"
	"github.com/p3bot/p3bot/internal/binfo/binfotest"
	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/shellquote"
)

const (
	tkModule   = "github.com/p3bot/tk"
	snagModule = "github.com/p3bot/snag"
	tkManifest = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: {\n\ttk: {package: \"./cmd/tk\", skill: true}\n\ttkv: {package: \"./cmd/tkv\"}\n}\n"
)

// installHarness runs p3bot against a fake go, with the bin dir, the fake
// go's directory, and any extra directories as PATH.
type installHarness struct {
	t    *testing.T
	root string
	bin  string
	env  map[string]string
	g    *gotooltest.Go
	exe  string
	// exec stands in for replacing the process, when set.
	exec func(path string, argv, env []string) error
}

func newInstallHarness(t *testing.T) *installHarness {
	t.Helper()
	h := &installHarness{t: t, root: t.TempDir()}
	h.bin = filepath.Join(h.root, "bin")
	h.g = gotooltest.NewRules(t, gotooltest.Response{Exit: 1, Stderr: "go: unexpected command\n"})
	h.env = testEnv(t, map[string]string{"P3BOT_BIN_DIR": h.bin, "TMPDIR": t.TempDir()})
	h.setPath(h.bin)
	return h
}

func (h *installHarness) setPath(dirs ...string) {
	h.env["PATH"] = strings.Join(append(dirs, h.g.BinDir), string(os.PathListSeparator))
}

func (h *installHarness) publish(module, version, cue string, bins map[string]string) {
	h.t.Helper()
	dir := filepath.Join(h.root, "modcache", filepath.Base(module)+"@"+version)
	writeFile(h.t, filepath.Join(dir, "p3bot.cue"), []byte(cue))
	writeFile(h.t, filepath.Join(dir, "go.mod"), []byte("module "+module+"\n\ngo 1.27.1\n"))
	out, err := json.Marshal(map[string]string{"Path": module, "Version": version, "Dir": dir, "GoMod": filepath.Join(dir, "go.mod")})
	if err != nil {
		h.t.Fatal(err)
	}
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "mod", Module: module, Response: gotooltest.Response{Stdout: string(out)}})
	files := map[string][]byte{}
	for name, pkg := range bins {
		files[name] = binfotest.Exe(h.t, binfo.Info{Package: pkg, Module: module, Version: version, Sum: "h1:x=", GoVersion: "go1.27.3"}, "")
	}
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "install", Module: module, Response: gotooltest.Response{Files: files}})
}

func (h *installHarness) publishTK() {
	h.publish(tkModule, "v0.4.0", tkManifest, map[string]string{"tk": tkModule + "/cmd/tk", "tkv": tkModule + "/cmd/tkv"})
}

func (h *installHarness) run(args ...string) result {
	h.t.Helper()
	var stdout, stderr bytes.Buffer
	sys := testSystem(h.env, &stdout, &stderr)
	if h.exe != "" {
		sys.executable = func() (string, error) { return h.exe, nil }
	}
	if h.exec != nil {
		sys.exec = h.exec
	}
	a := newApp(sys)
	err := a.execute(context.Background(), a.newRoot(), args)
	if err != nil && !fault.IsPrinted(err) {
		h.t.Errorf("%v: error %v is not marked printed", args, err)
	}
	return result{stdout.String(), stderr.String(), err, fault.ExitCode(err)}
}

func writeFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o755); err != nil {
		t.Fatal(err)
	}
}

type wireTool struct {
	Tool         string              `json:"tool"`
	Status       string              `json:"status"`
	Version      string              `json:"version"`
	Path         string              `json:"path"`
	Error        *fault.ErrorPayload `json:"error"`
	NextCommands []string            `json:"next_commands"`
	KeptData     []string            `json:"kept_data"`
}

func tools(t *testing.T, env wireEnvelope) []wireTool {
	t.Helper()
	var data struct {
		Tools []wireTool `json:"tools"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("data is not {\"tools\":[...]}: %v", err)
	}
	return data.Tools
}

func TestInstallJSON(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publishTK()
	r := h.run("install", "tk", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("exit %d: %s%s", r.exit, r.stdout, r.stderr)
	}
	want := []wireTool{{Tool: "tk", Status: "installed", Version: "v0.4.0", Path: filepath.Join(h.bin, "tk"), NextCommands: []string{"tk skill install"}}}
	if got := tools(t, env); !reflect.DeepEqual(got, want) {
		t.Errorf("tools = %+v, want %+v", got, want)
	}
	if !strings.Contains(r.stdout, `"tools"`) || strings.Contains(r.stdout, `"error"`) {
		t.Errorf("stdout = %s", r.stdout)
	}
}

func TestInstallText(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publishTK()
	h.env["HOME"] = h.root
	r := h.run("install", "tk", "tkv")
	if r.exit != 0 {
		t.Fatalf("exit %d: %s", r.exit, r.stderr)
	}
	want := "installed  tk   v0.4.0  ~/bin/tk\ninstalled  tkv  v0.4.0  ~/bin/tkv\n"
	if r.stdout != want {
		t.Errorf("stdout =\n%s\nwant\n%s", r.stdout, want)
	}
	if !strings.HasSuffix(r.stderr, selfHint+"Hint: install the agent skill: tk skill install\n") {
		t.Errorf("stderr = %q, want the skill hint after the result", r.stderr)
	}
	if !strings.Contains(r.stderr, "building "+tkModule+"@v0.4.0 (tk, tkv)") {
		t.Errorf("stderr = %q, want a progress line", r.stderr)
	}

	r = h.run("install", "tk", "--quiet")
	if r.stdout != "existing  tk  v0.4.0  ~/bin/tk\n" || r.stderr != "" {
		t.Errorf("existing --quiet: stdout %q stderr %q", r.stdout, r.stderr)
	}
}

func TestInstallVerbose(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publishTK()
	h.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: tkModule, Response: gotooltest.Response{
		Stderr: "go: downloading github.com/p3bot/x v0.4.0\n",
		Files: map[string][]byte{"tk": binfotest.Exe(t, binfo.Info{Package: tkModule + "/cmd/tk", Module: tkModule,
			Version: "v0.4.0", Sum: "h1:x=", GoVersion: "go1.27.3"}, "")},
	}})
	if r := h.run("install", "tk"); strings.Contains(r.stderr, "go: downloading") {
		t.Errorf("build log without --verbose: %q", r.stderr)
	}
	if err := os.Remove(filepath.Join(h.bin, "tk")); err != nil {
		t.Fatal(err)
	}
	if r := h.run("install", "tk", "--verbose"); !strings.Contains(r.stderr, "go: downloading") {
		t.Errorf("no build log with --verbose: %q", r.stderr)
	}
}

// A path check failure keeps the status of the work, and a retry reports
// existing with the same error until PATH is fixed.
func TestInstallPathCheckJSON(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publishTK()
	h.setPath(filepath.Join(h.root, "empty"))
	for _, status := range []string{"installed", "existing"} {
		r := h.run("install", "tk", "--json")
		env := requireDomainErrorEnvelope(t, r, codes.NotOnPath.String(), 78)
		got := tools(t, env)
		if len(got) != 1 || got[0].Status != status || got[0].Version != "v0.4.0" || got[0].Path == "" || got[0].Error == nil ||
			got[0].Error.Code != codes.NotOnPath.String() {
			t.Errorf("%s run: tools = %+v", status, got)
		}
		if !strings.Contains(env.Error.Fix, shellquote.ExportPath(h.bin)) {
			t.Errorf("fix %q lacks the export line", env.Error.Fix)
		}
	}

	r := h.run("install", "tk", "tkv", "--json")
	env := requireDomainErrorEnvelope(t, r, codes.NotOnPath.String(), 78)
	if got := tools(t, env); len(got) != 2 || got[0].Status != "existing" || got[1].Status != "installed" {
		t.Errorf("tools = %+v", got)
	}
}

func TestInstallPathCheckText(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publishTK()
	stray := filepath.Join(h.root, "stray")
	writeFile(t, filepath.Join(stray, "tk"), []byte("stray"))
	h.setPath(stray, h.bin)
	r := h.run("install", "tk")
	if r.exit != 78 {
		t.Fatalf("exit %d, want 78", r.exit)
	}
	lines := strings.Split(r.stdout, "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "installed  tk") || !strings.HasPrefix(lines[1], "  SHADOWED  on this environment's PATH") ||
		!strings.HasPrefix(lines[2], "  Fix: ") {
		t.Errorf("stdout =\n%s", r.stdout)
	}
	if !strings.Contains(r.stderr, "SHADOWED") {
		t.Errorf("stderr = %s", r.stderr)
	}
}

func TestInstallPartialFailure(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publishTK()
	h.publish(snagModule, "v1.0.0", "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: snag: {package: \".\"}\n", map[string]string{"snag": snagModule})
	h.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: snagModule, Response: gotooltest.Response{
		Exit: 1, Stderr: "# github.com/p3bot/snag\n./main.go:1:1: syntax error\n"}})
	r := h.run("install", "tk", "snag", "--json")
	env := requireDomainErrorEnvelope(t, r, fault.CodePartialFailure.String(), 1)
	got := tools(t, env)
	if len(got) != 2 || got[0].Status != "installed" || got[1].Status != "failed" || got[1].Error.Code != codes.BuildFailed.String() ||
		got[1].Error.Fix == "" || got[1].Version != "" {
		t.Errorf("tools = %+v", got)
	}

	r = h.run("install", "tk", "snag")
	if !strings.Contains(r.stdout, "existing  tk") || !strings.Contains(r.stdout, "failed    snag  BUILD_FAILED") ||
		!strings.Contains(r.stdout, "\n  Fix: ") {
		t.Errorf("stdout =\n%s", r.stdout)
	}
}

func TestInstallTransient(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publishTK()
	h.g.Answer(t, gotooltest.Rule{Cmd: "mod", Module: snagModule, Response: gotooltest.Response{
		Exit: 1, Stderr: "go: github.com/p3bot/snag@latest: Get \"https://proxy.golang.org/x\": dial tcp: lookup proxy.golang.org: i/o timeout\n"}})
	r := h.run("install", "tk", "snag", "--json")
	env := requireDomainErrorEnvelope(t, r, fault.CodeUpstreamError.String(), 75)
	if env.Error.Fix != "p3bot install snag" || env.Error.Transient == nil || !*env.Error.Transient {
		t.Errorf("error = %+v", env.Error)
	}
	if got := tools(t, env); got[0].Status != "installed" {
		t.Errorf("tk = %+v", got[0])
	}
}

// Ctrl-C during one module's build rolls that module back and keeps what
// earlier modules installed. Not parallel: the signal goes to the whole test
// process.
func TestInstallInterrupted(t *testing.T) {
	h := newInstallHarness(t)
	h.publishTK()
	h.publish(snagModule, "v1.0.0", "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: snag: {package: \".\"}\n", map[string]string{"snag": snagModule})
	h.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: snagModule, Response: gotooltest.Response{Hang: true}})

	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, ok := h.g.Child(); ok {
				_ = syscall.Kill(syscall.Getpid(), syscall.SIGINT)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	var stdout, stderr bytes.Buffer
	a := newApp(testSystem(h.env, &stdout, &stderr))
	err := interrupt.Run(func(ctx context.Context) error {
		return a.execute(ctx, a.newRoot(), []string{"install", "tk", "snag", "--json", "--timeout", "30s"})
	})
	r := result{stdout.String(), stderr.String(), err, fault.ExitCode(err)}
	env := requireDomainErrorEnvelope(t, r, "INTERRUPTED", 130)
	got := tools(t, env)
	if len(got) != 2 || got[0].Status != "installed" || got[1].Status != "failed" {
		t.Fatalf("tools = %+v", got)
	}
	if _, err := os.Stat(filepath.Join(h.bin, "tk")); err != nil {
		t.Errorf("tk was not kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(h.bin, "snag")); !os.IsNotExist(err) {
		t.Errorf("snag after the interrupt: %v, want no file", err)
	}
}

func TestInstallArguments(t *testing.T) {
	t.Parallel()
	tests := []struct {
		args []string
		code string
	}{
		{[]string{"install"}, fault.CodeInputRequired.String()},
		{[]string{"install", "--all", "tk"}, fault.CodeInvalidArgument.String()},
		{[]string{"install", "nope"}, fault.CodeNotFound.String()},
		{[]string{"install", "tk@v1", "tkv@v2"}, fault.CodeInvalidArgument.String()},
		{[]string{"install", "tk", "--timeout", "soon"}, fault.CodeInvalidArgument.String()},
		{[]string{"install", "tk", "--timeout", "0s"}, fault.CodeInvalidArgument.String()},
	}
	for _, tt := range tests {
		h := newInstallHarness(t)
		r := h.run(append(tt.args, "--json")...)
		requireErrorEnvelope(t, r, tt.code)
		if len(h.g.Calls(t)) > 0 {
			t.Errorf("%v ran go", tt.args)
		}
	}
	h := newInstallHarness(t)
	env := requireErrorEnvelope(t, h.run("install", "--json"), fault.CodeInputRequired.String())
	if !reflect.DeepEqual(env.Error.ValidValues, index.Names()) {
		t.Errorf("valid values = %v", env.Error.ValidValues)
	}
}

func TestInstallDependencyWarnings(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publish(snagModule, "v1.0.0", `schema: 1
platforms: ["linux/amd64"]
binaries: snag: {package: "."}
dependencies: {
	browser: {description: "A Chromium-family browser", any_of: ["chromium"], obtain: {linux: "pacman -S chromium", darwin: "brew install chromium"}}
	control: {description: "Browser control", tool: "webctl"}
}
`, map[string]string{"snag": snagModule})
	r := h.run("install", "snag", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" || len(env.Warnings) != 2 {
		t.Fatalf("exit %d: %s", r.exit, r.stdout)
	}
	for _, w := range env.Warnings {
		if w.Code != codes.DependencyMissing || !strings.HasPrefix(w.Message, "snag ") || w.Fix == "" {
			t.Errorf("warning %+v", w)
		}
	}
}

// selfRecord installs a recorded p3bot at path, as a finished install.
func (h *installHarness) selfRecord(path string) {
	h.t.Helper()
	writeFile(h.t, path, binfotest.Exe(h.t, binfo.Info{Package: "github.com/p3bot/p3bot/cmd/p3bot", Module: "github.com/p3bot/p3bot",
		Version: "v0.2.0", Sum: "h1:x=", GoVersion: "go1.27.3"}, ""))
	sum, _, err := record.HashFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	store := record.Store{Dir: filepath.Join(h.env["XDG_STATE_HOME"], "p3bot"), BinDir: h.bin}
	if err := store.Write(record.Record{Tool: "p3bot", Module: "github.com/p3bot/p3bot", Path: path, Installed: &record.Build{
		Package: "github.com/p3bot/p3bot/cmd/p3bot", Version: "v0.2.0", SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: "schema: 1\n",
	}}); err != nil {
		h.t.Fatal(err)
	}
}

func TestStrayRefusesMutation(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publishTK()
	recorded := filepath.Join(h.bin, "p3bot")
	h.selfRecord(recorded)
	h.exe = filepath.Join(h.root, "gopath", "bin", "p3bot")
	writeFile(t, h.exe, []byte("stray"))

	env := requireDomainErrorEnvelope(t, h.run("install", "tk", "--json"), codes.Shadowed.String(), 78)
	if !strings.Contains(env.Error.Message, h.exe) || !strings.Contains(env.Error.Message, recorded) || !strings.Contains(env.Error.Fix, recorded) {
		t.Errorf("error = %+v, want both paths", env.Error)
	}
	if len(h.g.Calls(t)) > 0 {
		t.Error("the stray copy did work")
	}
	if _, err := os.Stat(filepath.Join(h.bin, "tk")); err == nil {
		t.Error("the stray copy installed tk")
	}

	r := h.run()
	if r.exit != 0 || !strings.Contains(r.stderr, "Warning: this p3bot is "+h.exe) {
		t.Errorf("read-only run: exit %d stderr %q", r.exit, r.stderr)
	}

	// With the recorded file gone, the stray may restore it, and nothing
	// else.
	if err := os.Remove(recorded); err != nil {
		t.Fatal(err)
	}
	requireDomainErrorEnvelope(t, h.run("install", "tk", "--json"), codes.Shadowed.String(), 78)
	requireDomainErrorEnvelope(t, h.run("install", "--all", "--json"), codes.Shadowed.String(), 78)
	h.publish("github.com/p3bot/p3bot", "v0.2.0", "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: p3bot: {package: \"./cmd/p3bot\"}\n",
		map[string]string{"p3bot": "github.com/p3bot/p3bot/cmd/p3bot"})
	r = h.run("install", "p3bot", "--json")
	env = decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("repair: exit %d %s %s", r.exit, r.stdout, r.stderr)
	}
	if got := tools(t, env); got[0].Status != "installed" || got[0].Path != recorded {
		t.Errorf("repair = %+v", got)
	}
}

func TestSelfRecordInvalid(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	writeFile(t, filepath.Join(h.env["XDG_STATE_HOME"], "p3bot", "records", "p3bot.json"), []byte("{"))
	requireDomainErrorEnvelope(t, h.run("install", "tk", "--json"), codes.RecordInvalid.String(), 1)
	if len(h.g.Calls(t)) > 0 {
		t.Error("work was done under an invalid p3bot record")
	}
	if r := h.run(); r.exit != 0 || !strings.Contains(r.stderr, "Warning: the install record") {
		t.Errorf("read-only run: exit %d stderr %q", r.exit, r.stderr)
	}
}

// A p3bot record holding only an unfinished first install is neither "no
// record" nor a recorded copy: read-only commands warn, mutating ones
// refuse, and only installing p3bot proceeds, settling it.
func TestSelfFirstInstallUnfinished(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publishTK()
	recorded := filepath.Join(h.bin, "p3bot")
	store := record.Store{Dir: filepath.Join(h.env["XDG_STATE_HOME"], "p3bot"), BinDir: h.bin}
	if err := store.Write(record.Record{Tool: "p3bot", Module: "github.com/p3bot/p3bot", Path: recorded, Pending: &record.Pending{
		Build: record.Build{
			Package: "github.com/p3bot/p3bot/cmd/p3bot", Version: "v0.2.0", SHA256: strings.Repeat("ab", 32), GoVersion: "go1.27.3",
			InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: "schema: 1\n",
		},
		Staging: filepath.Join(h.bin, ".p3bot-staging-gone", "p3bot"), Binaries: []string{"p3bot"},
	}}); err != nil {
		t.Fatal(err)
	}

	r := h.run()
	if r.exit != 0 || !strings.Contains(r.stderr, "Warning: p3bot's first install at "+recorded+" has not finished") || strings.Contains(r.stderr, "Hint:") {
		t.Errorf("read-only run: exit %d stderr %q", r.exit, r.stderr)
	}
	env := requireErrorEnvelope(t, h.run("install", "tk", "--json"), fault.CodeConflict.String())
	if env.Error.Fix != "finish it: p3bot install p3bot" {
		t.Errorf("fix = %q", env.Error.Fix)
	}
	if len(h.g.Calls(t)) > 0 {
		t.Error("work was done while p3bot's first install was unfinished")
	}

	h.publish("github.com/p3bot/p3bot", "v0.2.0", "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: p3bot: {package: \"./cmd/p3bot\"}\n",
		map[string]string{"p3bot": "github.com/p3bot/p3bot/cmd/p3bot"})
	r = h.run("install", "p3bot", "--json")
	env = decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("settle: exit %d %s %s", r.exit, r.stdout, r.stderr)
	}
	if got := tools(t, env); got[0].Status != "installed" || got[0].Path != recorded {
		t.Errorf("settle = %+v", got)
	}
}

// Running the recorded p3bot while PATH finds another: the install
// finishes, then reports SHADOWED.
func TestSelfShadowedAfterWork(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.publishTK()
	h.exe = filepath.Join(h.bin, "p3bot")
	h.selfRecord(h.exe)
	stray := filepath.Join(h.root, "stray")
	writeFile(t, filepath.Join(stray, "p3bot"), []byte("stray"))
	h.setPath(stray, h.bin)
	r := h.run("install", "tk", "--json")
	env := requireDomainErrorEnvelope(t, r, codes.Shadowed.String(), 78)
	if got := tools(t, env); got[0].Status != "installed" || got[0].Error != nil {
		t.Errorf("tk = %+v", got[0])
	}
	if len(env.Warnings) != 1 || env.Warnings[0].Code != codes.Shadowed.String() || !strings.Contains(env.Warnings[0].Message, filepath.Join(stray, "p3bot")) {
		t.Errorf("warnings = %+v, want p3bot's PATH problem in the envelope", env.Warnings)
	}
}

func TestNoSelfHint(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	for _, args := range [][]string{{"completion", "bash"}, {"--help"}, {"help", "install"}, {"--version"}, {"install", "--help"}} {
		if r := h.run(args...); strings.Contains(r.stderr, "Hint:") {
			t.Errorf("%v: stderr %q", args, r.stderr)
		}
	}
	if r := h.run(); r.stderr != selfHint {
		t.Errorf("bare p3bot: stderr %q, want the hint", r.stderr)
	}
}

// Every command that resolves configuration declares whether it changes
// the machine, because the start-of-command check depends on it.
func TestCommandsDeclareAccess(t *testing.T) {
	t.Parallel()
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if needsConfig(c) {
			if v := c.Annotations[access]; v != readOnly && v != mutating {
				t.Errorf("%s declares access %q", c.CommandPath(), v)
			}
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(newApp(system{}).newRoot())
}

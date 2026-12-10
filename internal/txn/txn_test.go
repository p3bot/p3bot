package txn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/binfo"
	"github.com/p3bot/p3bot/internal/binfo/binfotest"
	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
)

const tkModule = "github.com/p3bot/tk"

var (
	tk  = mustTool("tk")
	tkv = mustTool("tkv")
)

func mustTool(name string) index.Tool {
	t, ok := index.Lookup(name)
	if !ok {
		panic(name)
	}
	return t
}

// helperEnv names the variable that turns the test binary into a helper
// process running one engine operation, which kills itself at a step.
const helperEnv = "P3BOT_TXN_HELPER"

type helperSpec struct {
	State, Bin, Path, Tmp string
	Op                    string // "apply" or "settle"
	Change                Change
	CrashAt               string
}

func TestMain(m *testing.M) {
	if spec := os.Getenv(helperEnv); spec != "" {
		os.Exit(runHelper(spec))
	}
	os.Exit(m.Run())
}

func runHelper(spec string) int {
	var s helperSpec
	if err := json.Unmarshal([]byte(spec), &s); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	e := Engine{
		Store:  record.Store{Dir: s.State, BinDir: s.Bin},
		Runner: gotool.Runner{Env: []string{"PATH=" + s.Path, "TMPDIR=" + s.Tmp}},
		GOOS:   "linux", GOARCH: "amd64",
		step: func(name string) {
			if name == s.CrashAt {
				_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
				select {}
			}
		},
	}
	var err error
	switch s.Op {
	case "apply":
		_, err = e.Apply(context.Background(), s.Change)
	case "settle":
		err = e.Settle(context.Background(), tkModule)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

type fixture struct {
	t     *testing.T
	root  string
	store record.Store
	g     *gotooltest.Go
	tmp   string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	f := &fixture{t: t, root: root, tmp: t.TempDir(),
		store: record.Store{Dir: filepath.Join(root, "state"), BinDir: filepath.Join(root, "bin")}}
	f.g = gotooltest.NewRules(t, gotooltest.Response{Exit: 1, Stderr: "go: unexpected command\n"})
	f.builds("v0.4.0", "")
	return f
}

func exe(t *testing.T, tool, version, extra string) []byte {
	return binfotest.Exe(t, binfo.Info{
		Package: tkModule + "/cmd/" + tool, Module: tkModule, Version: version, Sum: "h1:x=", GoVersion: "go1.27.3",
	}, extra)
}

// builds makes the fake go install write tk and tkv at version, varied by
// extra so a rebuild can differ from the first build.
func (f *fixture) builds(version, extra string) {
	f.g.Answer(f.t, gotooltest.Rule{Cmd: "install", Module: tkModule, Response: gotooltest.Response{
		Files: map[string][]byte{"tk": exe(f.t, "tk", version, extra), "tkv": exe(f.t, "tkv", version, extra)},
	}})
}

func (f *fixture) engine() Engine {
	return Engine{
		Store:  f.store,
		Runner: gotool.Runner{Env: []string{"PATH=" + f.g.Path(), "TMPDIR=" + f.tmp}},
		GOOS:   "linux", GOARCH: "amd64",
		Now: func() time.Time { return time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC) },
	}
}

// change plans tk and tkv at version from what is on disk now. dirs gives
// each binary's directory, defaulting to the bin dir.
func (f *fixture) change(version string, dirs ...string) Change {
	f.t.Helper()
	ch := Change{Module: tkModule, Version: version, GoRequires: "1.27.1", Manifest: "schema: 1\n"}
	for i, tool := range []index.Tool{tk, tkv} {
		dir := f.store.BinDir
		if i < len(dirs) {
			dir = dirs[i]
		}
		r, err := f.store.Read(tool)
		if err != nil {
			f.t.Fatal(err)
		}
		path := filepath.Join(dir, tool.Name)
		if r != nil {
			path = r.Path
		}
		sum, _, err := record.HashFile(path)
		if err != nil {
			f.t.Fatal(err)
		}
		ch.Targets = append(ch.Targets, Target{Tool: tool, Path: path, Package: tkModule + "/cmd/" + tool.Name, Record: r, SHA256: sum})
	}
	return ch
}

func (f *fixture) apply(ch Change) {
	f.t.Helper()
	if _, err := f.engine().Apply(context.Background(), ch); err != nil {
		f.t.Fatal(err)
	}
}

// helper runs op in a child process that kills itself at crashAt, and
// requires that it died there.
func (f *fixture) helper(op string, ch Change, crashAt string) {
	f.t.Helper()
	spec, err := json.Marshal(helperSpec{State: f.store.Dir, Bin: f.store.BinDir, Path: f.g.Path(), Tmp: f.tmp, Op: op, Change: ch, CrashAt: crashAt})
	if err != nil {
		f.t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), helperEnv+"="+string(spec))
	out, err := cmd.CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		f.t.Fatalf("helper %s did not die at %s: %v\n%s", op, crashAt, err, out)
	}
}

// state maps each binary to its recorded version when its file matches, or
// "absent", and fails on any other state.
func (f *fixture) state() map[string]string {
	f.t.Helper()
	out := map[string]string{}
	for _, tool := range []index.Tool{tk, tkv} {
		st, err := f.store.Inspect(tool)
		if err != nil {
			f.t.Fatal(err)
		}
		switch st.State {
		case record.StateOwned:
			out[tool.Name] = st.Record.Installed.Version
		case record.StateAbsent:
			out[tool.Name] = "absent"
		case record.StateUnrecorded, record.StateMissing, record.StateModified, record.StatePending:
			f.t.Fatalf("%s is %v after settling", tool.Name, st.State)
		}
	}
	return out
}

func (f *fixture) staging(dirs ...string) []string {
	f.t.Helper()
	if len(dirs) == 0 {
		dirs = []string{f.store.BinDir}
	}
	var all []string
	for _, d := range dirs {
		m, err := filepath.Glob(filepath.Join(d, stagingPrefix+"*"))
		if err != nil {
			f.t.Fatal(err)
		}
		all = append(all, m...)
	}
	return all
}

func (f *fixture) installCalls() int {
	n := 0
	for _, c := range f.g.Calls(f.t) {
		if strings.HasPrefix(c, "install ") {
			n++
		}
	}
	return n
}

func TestApplyFresh(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	recs, err := f.engine().Apply(context.Background(), f.change("v0.4.0"))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("Apply() returned %d records", len(recs))
	}
	if got := f.state(); got["tk"] != "v0.4.0" || got["tkv"] != "v0.4.0" {
		t.Errorf("state = %v", got)
	}
	r, _ := f.store.Read(tk)
	if r.Installed.GoVersion != "go1.27.3" || r.Installed.GoRequires != "1.27.1" || r.Installed.Package != tkModule+"/cmd/tk" {
		t.Errorf("record = %+v", r.Installed)
	}
	if n := f.installCalls(); n != 1 {
		t.Errorf("go install ran %d times, want 1", n)
	}
	if s := f.staging(); len(s) > 0 {
		t.Errorf("staging left: %v", s)
	}
}

func TestApplyBuildEnvironment(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.apply(f.change("v0.4.0"))
	c := f.g.Last(t)
	if !strings.HasPrefix(c.Env["GOBIN"], filepath.Join(f.store.BinDir, stagingPrefix)) || c.Env["CGO_ENABLED"] != "0" {
		t.Errorf("GOBIN = %q, CGO_ENABLED = %q", c.Env["GOBIN"], c.Env["CGO_ENABLED"])
	}
	if strings.HasPrefix(c.Dir, f.root) {
		t.Errorf("go ran in %s, inside the install tree", c.Dir)
	}
}

func TestApplyReplaces(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.builds("v0.3.0", "")
	f.apply(f.change("v0.3.0"))
	f.builds("v0.4.0", "")
	f.apply(f.change("v0.4.0"))
	if got := f.state(); got["tk"] != "v0.4.0" || got["tkv"] != "v0.4.0" {
		t.Errorf("state = %v", got)
	}
	if s := f.staging(); len(s) > 0 {
		t.Errorf("staging left: %v", s)
	}
}

func TestApplySplitDirectories(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other := filepath.Join(f.root, "elsewhere")
	f.apply(f.change("v0.4.0", f.store.BinDir, other))
	for _, p := range []string{filepath.Join(f.store.BinDir, "tk"), filepath.Join(other, "tkv")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	if n := f.installCalls(); n != 1 {
		t.Errorf("go install ran %d times, want 1", n)
	}
	if s := f.staging(f.store.BinDir, other); len(s) > 0 {
		t.Errorf("staging left: %v", s)
	}
}

func TestApplyRejectsWrongBuild(t *testing.T) {
	t.Parallel()
	for name, file := range map[string][]byte{
		"wrong version": exe(t, "tkv", "v0.3.0", ""),
		"wrong module": binfotest.Exe(t, binfo.Info{Package: "github.com/p3bot/kagi/cmd/tkv", Module: "github.com/p3bot/kagi",
			Version: "v0.4.0", GoVersion: "go1.27.3"}, ""),
		"not go": []byte("#!/bin/sh\n"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: tkModule, Response: gotooltest.Response{
				Files: map[string][]byte{"tk": exe(t, "tk", "v0.4.0", ""), "tkv": file},
			}})
			_, err := f.engine().Apply(context.Background(), f.change("v0.4.0"))
			if p := fault.Payload(err); p.Code != codes.BuildMismatch.String() || p.Fix == "" {
				t.Fatalf("Apply() = %v, want BUILD_MISMATCH", err)
			}
			if got := f.state(); got["tk"] != "absent" || got["tkv"] != "absent" {
				t.Errorf("state = %v, want nothing committed", got)
			}
			if s := f.staging(); len(s) > 0 {
				t.Errorf("staging left: %v", s)
			}
		})
	}
}

func TestApplyRechecksUnderLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ch := f.change("v0.4.0")
	if err := os.MkdirAll(f.store.BinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.store.BinDir, "tkv"), []byte("someone else"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := f.engine().Apply(context.Background(), ch)
	if fault.Payload(err).Code != fault.CodeConflict.String() {
		t.Fatalf("Apply() = %v, want CONFLICT", err)
	}
	if b, _ := os.ReadFile(filepath.Join(f.store.BinDir, "tkv")); string(b) != "someone else" {
		t.Error("the other file was replaced")
	}
	if _, err := os.Stat(filepath.Join(f.store.BinDir, "tk")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("tk was placed: %v", err)
	}
}

// A rename that fails after an earlier one succeeded restores the kept file
// and the records.
func TestApplyUndoesFailedRename(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.builds("v0.3.0", "")
	f.apply(f.change("v0.3.0"))
	before, err := os.ReadFile(filepath.Join(f.store.BinDir, "tk"))
	if err != nil {
		t.Fatal(err)
	}
	f.builds("v0.4.0", "")
	ch := f.change("v0.4.0")
	e := f.engine()
	e.step = func(name string) {
		if name == "renamed:tk" {
			// Renaming a file over a non-empty directory fails.
			p := filepath.Join(f.store.BinDir, "tkv")
			_ = os.Remove(p)
			_ = os.MkdirAll(filepath.Join(p, "x"), 0o755)
		}
	}
	if _, err := e.Apply(context.Background(), ch); err == nil {
		t.Fatal("Apply() succeeded over a directory")
	}
	after, err := os.ReadFile(filepath.Join(f.store.BinDir, "tk"))
	if err != nil || string(after) != string(before) {
		t.Errorf("tk was not restored: %v", err)
	}
	r, err := f.store.Read(tk)
	if err != nil || r.Pending != nil || r.Installed.Version != "v0.3.0" {
		t.Errorf("tk record = %+v, %v; want v0.3.0 with nothing pending", r, err)
	}
	if s := f.staging(); len(s) > 0 {
		t.Errorf("staging left: %v", s)
	}
}

// A file that cannot be restored leaves the pending records and the kept
// previous binary in place, including through the sweep.
func TestUndoRestoreFailureKeepsPending(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.builds("v0.3.0", "")
	f.apply(f.change("v0.3.0"))
	prev, err := os.ReadFile(filepath.Join(f.store.BinDir, "tk"))
	if err != nil {
		t.Fatal(err)
	}
	f.builds("v0.4.0", "")
	records := filepath.Dir(f.store.File(tk.Name))
	t.Cleanup(func() { _ = os.Chmod(records, 0o755) })
	e := f.engine()
	e.step = func(name string) {
		if name != "renamed:tkv" {
			return
		}
		// Renaming the kept tk over a non-empty directory fails. tkv's
		// restore still runs. The finished-record write then fails, so
		// undo runs at all.
		p := filepath.Join(f.store.BinDir, "tk")
		_ = os.Remove(p)
		_ = os.MkdirAll(filepath.Join(p, "x"), 0o755)
		_ = os.Chmod(records, 0o555)
	}
	_, err = e.Apply(context.Background(), f.change("v0.4.0"))
	if chmodErr := os.Chmod(records, 0o755); chmodErr != nil {
		t.Fatal(chmodErr)
	}
	if err == nil || !strings.Contains(err.Error(), "settle") {
		t.Fatalf("Apply() = %v, want a failed undo that defers to settle", err)
	}
	for _, tool := range []index.Tool{tk, tkv} {
		r, rerr := f.store.Read(tool)
		if rerr != nil || r == nil || r.Pending == nil || r.Pending.Version != "v0.4.0" {
			t.Errorf("%s record = %+v, %v; want the pending v0.4.0 change kept", tool.Name, r, rerr)
		}
	}
	dirs := f.staging()
	if len(dirs) != 1 {
		t.Fatalf("staging = %v, want one directory", dirs)
	}
	kept := filepath.Join(dirs[0], "tk.previous")
	if got, err := os.ReadFile(kept); err != nil || string(got) != string(prev) {
		t.Errorf("kept tk = %q, %v; want the previous binary", got, err)
	}
	if err := f.engine().Sweep(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("sweep removed the kept binary: %v", err)
	}
	if s := f.staging(); len(s) != 1 {
		t.Errorf("staging = %v, want the in-flight directory kept", s)
	}
}

// A failure after one binary's record was finished, with a restore that
// then fails, puts every record of the change back in flight, so Settle
// sees the finished one too and leaves each record matching its file.
func TestUndoRestoreFailureAfterFinishedRecord(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.builds("v0.3.0", "")
	f.apply(f.change("v0.3.0"))
	tkPath, tkvPath := filepath.Join(f.store.BinDir, "tk"), filepath.Join(f.store.BinDir, "tkv")
	prev, err := os.ReadFile(tkPath)
	if err != nil {
		t.Fatal(err)
	}
	f.builds("v0.4.0", "")
	records := filepath.Dir(f.store.File(tk.Name))
	t.Cleanup(func() { _ = os.Chmod(records, 0o755) })
	var newTKV []byte
	e := f.engine()
	e.step = func(name string) {
		switch name {
		case "finished:tk":
			// tkv's finished record cannot be written, and its kept
			// binary cannot be renamed back over a non-empty directory.
			newTKV, _ = os.ReadFile(tkvPath)
			_ = os.Remove(tkvPath)
			_ = os.MkdirAll(filepath.Join(tkvPath, "x"), 0o755)
			_ = os.Chmod(records, 0o555)
		case "undo:files":
			_ = os.Chmod(records, 0o755)
		}
	}
	_, err = e.Apply(context.Background(), f.change("v0.4.0"))
	if err == nil || !strings.Contains(err.Error(), "settle") {
		t.Fatalf("Apply() = %v, want a failed undo that defers to settle", err)
	}
	if got, err := os.ReadFile(tkPath); err != nil || string(got) != string(prev) {
		t.Fatalf("tk = %v; want the previous binary restored", err)
	}
	for _, tool := range []index.Tool{tk, tkv} {
		r, rerr := f.store.Read(tool)
		if rerr != nil || r == nil || r.Pending == nil || r.Pending.Version != "v0.4.0" || r.Installed == nil || r.Installed.Version != "v0.3.0" {
			t.Errorf("%s record = %+v, %v; want v0.3.0 with the v0.4.0 change pending", tool.Name, r, rerr)
		}
	}

	// The failed restore left the new tkv in place, as a rename that
	// fails does.
	if err := os.RemoveAll(tkvPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tkvPath, newTKV, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.engine().Settle(context.Background(), tk.Module); err != nil {
		t.Fatalf("Settle() = %v", err)
	}
	for _, tool := range []index.Tool{tk, tkv} {
		st, err := f.store.Inspect(tool)
		if err != nil || st.State != record.StateOwned || st.Record.Installed.Version != "v0.4.0" {
			t.Errorf("%s after settle = %v %+v, %v; want owned at v0.4.0", tool.Name, st.State, st.Record, err)
		}
	}
}

func TestCrashRecovery(t *testing.T) {
	t.Parallel()
	steps := []string{"pending:tk", "pending:tkv", "renamed:tk", "renamed:tkv", "finished:tk", "finished:tkv"}
	for _, fresh := range []bool{true, false} {
		for _, step := range steps {
			t.Run(fmt.Sprintf("fresh=%v/%s", fresh, step), func(t *testing.T) {
				t.Parallel()
				f := newFixture(t)
				prev := "absent"
				if !fresh {
					f.builds("v0.3.0", "")
					f.apply(f.change("v0.3.0"))
					prev = "v0.3.0"
				}
				f.builds("v0.4.0", "")
				f.helper("apply", f.change("v0.4.0"), step)
				if err := f.engine().Settle(context.Background(), tkModule); err != nil {
					t.Fatal(err)
				}
				got := f.state()
				// Until every pending part is written nothing is renamed and
				// the change is dropped; from then on it rolls forward.
				want := "v0.4.0"
				if step == "pending:tk" {
					want = prev
				}
				if got["tk"] != want || got["tkv"] != want {
					t.Errorf("after a crash at %s: %v, want both %s", step, got, want)
				}
				if err := f.engine().Sweep(); err != nil {
					t.Fatal(err)
				}
				if s := f.staging(); len(s) > 0 {
					t.Errorf("staging left after settling and sweeping: %v", s)
				}
			})
		}
	}
}

// With staging lost before any rename, settling drops the change without
// building.
func TestCrashBeforeRenameStagingLost(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.helper("apply", f.change("v0.4.0"), "pending:tkv")
	for _, s := range f.staging() {
		if err := os.RemoveAll(s); err != nil {
			t.Fatal(err)
		}
	}
	builds := f.installCalls()
	if err := f.engine().Settle(context.Background(), tkModule); err != nil {
		t.Fatal(err)
	}
	if got := f.state(); got["tk"] != "absent" || got["tkv"] != "absent" {
		t.Errorf("state = %v, want the previous state", got)
	}
	if f.installCalls() != builds {
		t.Error("settling built")
	}
}

// With tk renamed and tkv's staged file lost, settling rebuilds; a crash
// during that rebuild's commit still settles without a false CONFLICT,
// even though the rebuild hashes differently.
func TestCrashMixedRebuild(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.builds("v0.3.0", "")
	f.apply(f.change("v0.3.0"))
	f.builds("v0.4.0", "")
	f.helper("apply", f.change("v0.4.0"), "renamed:tk")
	r, err := f.store.Read(tkv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(r.Pending.Staging); err != nil {
		t.Fatal(err)
	}
	f.builds("v0.4.0", "rebuilt")
	f.helper("settle", Change{}, "renamed:tk")
	if err := f.engine().Settle(context.Background(), tkModule); err != nil {
		t.Fatalf("Settle() after an interrupted rebuild = %v", err)
	}
	if got := f.state(); got["tk"] != "v0.4.0" || got["tkv"] != "v0.4.0" {
		t.Errorf("state = %v, want both v0.4.0", got)
	}
	if err := f.engine().Sweep(); err != nil {
		t.Fatal(err)
	}
	if s := f.staging(); len(s) > 0 {
		t.Errorf("staging left: %v", s)
	}
}

func TestSettleRebuildFailureKeepsPending(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.builds("v0.3.0", "")
	f.apply(f.change("v0.3.0"))
	f.builds("v0.4.0", "")
	f.helper("apply", f.change("v0.4.0"), "renamed:tk")
	r, _ := f.store.Read(tkv)
	if err := os.Remove(r.Pending.Staging); err != nil {
		t.Fatal(err)
	}
	f.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: tkModule, Response: gotooltest.Response{
		Exit: 1, Stderr: "go: github.com/p3bot/tk/cmd/tk@v0.4.0: dial tcp: lookup proxy.golang.org: no such host\n"}})
	err := f.engine().Settle(context.Background(), tkModule)
	if fault.Payload(err).Code != fault.CodeUpstreamError.String() {
		t.Fatalf("Settle() = %v, want UPSTREAM_ERROR", err)
	}
	for _, tool := range []index.Tool{tk, tkv} {
		if r, _ := f.store.Read(tool); r == nil || r.Pending == nil {
			t.Errorf("%s lost its pending change", tool.Name)
		}
	}
}

func TestSettleConflict(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.helper("apply", f.change("v0.4.0"), "renamed:tk")
	tkPath := filepath.Join(f.store.BinDir, "tk")
	if err := os.WriteFile(tkPath, []byte("edited"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := f.engine().Settle(context.Background(), tkModule)
	if p := fault.Payload(err); p.Code != fault.CodeConflict.String() || p.Fix != "p3bot doctor" {
		t.Fatalf("Settle() = %+v, want CONFLICT with fix p3bot doctor", p)
	}
	if b, _ := os.ReadFile(tkPath); string(b) != "edited" {
		t.Error("the edited file changed")
	}
	if r, _ := f.store.Read(tk); r == nil || r.Pending == nil {
		t.Error("the pending change was dropped")
	}
}

// Ctrl-C between the renames does not stop the commit.
func TestCancelDuringCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := f.engine()
	e.step = func(name string) {
		if name == "renamed:tk" {
			cancel()
		}
	}
	if _, err := e.Apply(ctx, f.change("v0.4.0")); err != nil {
		t.Fatalf("Apply() = %v after a cancel during the commit", err)
	}
	if got := f.state(); got["tk"] != "v0.4.0" || got["tkv"] != "v0.4.0" {
		t.Errorf("state = %v", got)
	}
	if s := f.staging(); len(s) > 0 {
		t.Errorf("staging left: %v", s)
	}
}

// A deadline that passes between the renames does not stop the commit.
func TestDeadlineDuringCommit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	ctx := newExpiring()
	e := f.engine()
	e.step = func(name string) {
		if name == "renamed:tk" {
			ctx.expire()
		}
	}
	if _, err := e.Apply(ctx, f.change("v0.4.0")); err != nil {
		t.Fatalf("Apply() = %v after the deadline passed during the commit", err)
	}
	if got := f.state(); got["tk"] != "v0.4.0" || got["tkv"] != "v0.4.0" {
		t.Errorf("state = %v", got)
	}
}

// expiring is a context whose deadline passes when the test says so, which
// context.WithDeadline cannot do at a chosen step.
type expiring struct {
	context.Context
	deadline time.Time
	done     chan struct{}
}

func newExpiring() *expiring {
	return &expiring{Context: context.Background(), deadline: time.Now().Add(time.Hour), done: make(chan struct{})}
}

func (c *expiring) expire()                     { close(c.done) }
func (c *expiring) Done() <-chan struct{}       { return c.done }
func (c *expiring) Deadline() (time.Time, bool) { return c.deadline, true }

func (c *expiring) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestCancelDuringBuild(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: tkModule, Response: gotooltest.Response{Hang: true}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := f.engine().Apply(ctx, f.change("v0.4.0"))
		done <- err
	}()
	waitForChild(t, f.g)

	// Another run's sweep leaves the live build's staging alone.
	if err := f.engine().Sweep(); err != nil {
		t.Fatal(err)
	}
	if s := f.staging(); len(s) != 1 {
		t.Errorf("staging during the build = %v, want the live run's one", s)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Apply() = %v, want the cancellation", err)
	}
	if s := f.staging(); len(s) > 0 {
		t.Errorf("staging left after a cancelled build: %v", s)
	}
	if got := f.state(); got["tk"] != "absent" || got["tkv"] != "absent" {
		t.Errorf("state = %v", got)
	}
}

func TestTimeoutDuringBuild(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.g.Answer(t, gotooltest.Rule{Cmd: "install", Module: tkModule, Response: gotooltest.Response{Hang: true}})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := f.engine().Apply(ctx, f.change("v0.4.0"))
	if fault.Payload(err).Code != codes.Timeout.String() {
		t.Errorf("Apply() = %v, want TIMEOUT", err)
	}
	if s := f.staging(); len(s) > 0 {
		t.Errorf("staging left: %v", s)
	}
}

func waitForChild(t *testing.T, g *gotooltest.Go) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, ok := g.Child(); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the fake go never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A killed run's staging goes once no pending record names it, and not
// before.
func TestSweepKilledRun(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.helper("apply", f.change("v0.4.0"), "pending:tkv")
	if err := f.engine().Sweep(); err != nil {
		t.Fatal(err)
	}
	if s := f.staging(); len(s) != 1 {
		t.Fatalf("staging named by a pending record = %v, want it kept", s)
	}
	if err := f.engine().Settle(context.Background(), tkModule); err != nil {
		t.Fatal(err)
	}
	if err := f.engine().Sweep(); err != nil {
		t.Fatal(err)
	}
	if s := f.staging(); len(s) > 0 {
		t.Errorf("staging left: %v", s)
	}

	// A run killed while building leaves staging no record names.
	if err := os.MkdirAll(f.store.BinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := newStaging(f.store.BinDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := f.engine().Sweep(); err != nil {
		t.Fatal(err)
	}
	if left := f.staging(); len(left) > 0 {
		t.Errorf("a dead run's staging was left: %v", left)
	}
}

// LeftoverStaging names what Sweep would remove, and removes nothing:
// staging a pending record names or a live run holds is not left over.
func TestLeftoverStaging(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.helper("apply", f.change("v0.4.0"), "pending:tkv")
	named := f.staging()
	live, err := newStaging(f.store.BinDir)
	if err != nil {
		t.Fatal(err)
	}
	dead, err := newStaging(f.store.BinDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := dead.lock.Release(); err != nil {
		t.Fatal(err)
	}
	got, err := LeftoverStaging(context.Background(), f.store)
	if err != nil || !slices.Equal(got, []string{dead.dir}) {
		t.Errorf("LeftoverStaging = %v, %v; want [%s]", got, err, dead.dir)
	}
	if left := f.staging(); len(left) != len(named)+2 {
		t.Errorf("staging after LeftoverStaging = %v, want all %d kept", left, len(named)+2)
	}
	live.remove(f.engine().logger())
}

func TestSweepRecordedDirectories(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	other := filepath.Join(f.root, "elsewhere")
	f.apply(f.change("v0.4.0", other, other))
	s, err := newStaging(other)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.lock.Release()
	if err := f.engine().Sweep(); err != nil {
		t.Fatal(err)
	}
	if left := f.staging(other); len(left) > 0 {
		t.Errorf("staging in a recorded directory was left: %v", left)
	}
}

func TestClaim(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	if err := os.MkdirAll(f.store.BinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.store.BinDir, "tk")
	if err := os.WriteFile(path, exe(t, "tk", "v0.4.0", ""), 0o755); err != nil {
		t.Fatal(err)
	}
	ch := f.change("v0.4.0")
	ch.Targets = ch.Targets[:1]
	r, err := f.engine().Claim(context.Background(), ch)
	if err != nil {
		t.Fatal(err)
	}
	if r.Installed.SHA256 != ch.Targets[0].SHA256 || r.Installed.GoVersion != "go1.27.3" {
		t.Errorf("claimed record = %+v", r.Installed)
	}
	if f.g.Ran() {
		t.Error("claim ran go")
	}
}

func TestWritable(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := Writable(filepath.Join(root, "new", "bin")); err != nil {
		t.Errorf("Writable(missing under writable) = %v", err)
	}
	ro := filepath.Join(root, "ro")
	if err := os.Mkdir(ro, 0o555); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if p := fault.Payload(Writable(filepath.Join(ro, "bin"))); p == nil || p.Code != fault.CodePermissionDenied.String() {
			t.Errorf("Writable(read-only) = %+v, want PERMISSION_DENIED", p)
		}
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if p := fault.Payload(Writable(filepath.Join(file, "bin"))); p == nil || p.Code != fault.CodeConflict.String() {
		t.Errorf("Writable(under a file) = %+v, want CONFLICT", p)
	}
}

func TestExecName(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"github.com/p3bot/tk/cmd/tk": "tk",
		"github.com/p3bot/kagi":      "kagi",
		"github.com/p3bot/kagi/v2":   "kagi",
		"github.com/p3bot/x/v1":      "v1",
		"github.com/p3bot/x/v0":      "v0",
	} {
		if got := execName(in); got != want {
			t.Errorf("execName(%s) = %s, want %s", in, got, want)
		}
	}
}

// The sweep never waits: while another run holds the state lock it leaves
// orphaned staging for a later run, and removes it once the lock is free.
func TestSweepSkipsHeldLock(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	orphan := filepath.Join(f.store.BinDir, ".p3bot-staging-orphan")
	if err := os.MkdirAll(orphan, 0o755); err != nil {
		t.Fatal(err)
	}
	lock, err := f.store.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := f.engine().Sweep(); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > time.Second {
		t.Errorf("sweep waited %s for a held lock", time.Since(start))
	}
	if len(f.staging()) != 1 {
		t.Errorf("staging = %v, want it left while the lock is held", f.staging())
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	if err := f.engine().Sweep(); err != nil {
		t.Fatal(err)
	}
	if s := f.staging(); len(s) > 0 {
		t.Errorf("staging = %v after the lock was released", s)
	}
}

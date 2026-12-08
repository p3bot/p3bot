package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/zip"

	"github.com/p3bot/p3bot/internal/binfo"
	"github.com/p3bot/p3bot/internal/binfo/binfotest"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
	"github.com/p3bot/p3bot/internal/record"
)

// builtVersion is the version the real test binary is built at.
const builtVersion = "v0.2.0"

// buildSelf builds this source tree's p3bot with go install from a local
// module proxy, so its build info names github.com/p3bot/p3bot at
// builtVersion, as a released p3bot's does. Dependencies come from the
// module cache's download directory and nothing reaches the network.
func buildSelf(t *testing.T) string {
	t.Helper()
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatalf("go env GOMODCACHE: %v", err)
	}
	cached := filepath.Join(strings.TrimSpace(string(out)), "cache", "download")

	proxy := t.TempDir()
	dir := filepath.Join(proxy, selfModule, "@v")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var files []zip.File
	for _, root := range []string{"go.mod", "go.sum", "LICENSE", "cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(repo, root), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(repo, path)
			files = append(files, zipFile{path: path, rel: filepath.ToSlash(rel)})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	var z bytes.Buffer
	if err := zip.Create(&z, module.Version{Path: selfModule, Version: builtVersion}, files); err != nil {
		t.Fatal(err)
	}
	gomod, err := os.ReadFile(filepath.Join(repo, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{
		builtVersion + ".zip":  z.Bytes(),
		builtVersion + ".mod":  gomod,
		builtVersion + ".info": []byte(`{"Version":"` + builtVersion + `","Time":"2026-12-01T00:00:00Z"}`),
		"list":                 []byte(builtVersion + "\n"),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	gobin := t.TempDir()
	cmd := exec.Command("go", "install", selfModule+"/cmd/p3bot@"+builtVersion)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "GOENV=off", "GOWORK=off", "GOFLAGS=-modcacherw", "GOTOOLCHAIN=local", "CGO_ENABLED=0",
		"GOMODCACHE="+t.TempDir(), "GOBIN="+gobin, "GOSUMDB=off",
		"GOPROXY=file://"+filepath.ToSlash(proxy)+",file://"+filepath.ToSlash(cached))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building p3bot %s: %v\n%s", builtVersion, err, out)
	}
	bin := filepath.Join(gobin, "p3bot")
	if info, err := binfo.Read(bin); err != nil || info.Module != selfModule || info.Version != builtVersion {
		t.Fatalf("built %+v, %v", info, err)
	}
	return bin
}

type zipFile struct{ path, rel string }

func (f zipFile) Path() string                 { return f.rel }
func (f zipFile) Lstat() (os.FileInfo, error)  { return os.Lstat(f.path) }
func (f zipFile) Open() (io.ReadCloser, error) { return os.Open(f.path) }

// realHarness runs a built p3bot as a process against a fake go.
type realHarness struct {
	t    *testing.T
	root string
	bin  string
	env  []string
	g    *gotooltest.Go
}

func newRealHarness(t *testing.T, built string, selfVersion string) *realHarness {
	t.Helper()
	h := &realHarness{t: t, root: t.TempDir()}
	h.bin = filepath.Join(h.root, "bin")
	h.g = gotooltest.NewRules(t, gotooltest.Response{Exit: 1, Stderr: "go: unexpected command\n"})
	h.env = []string{
		"HOME=" + filepath.Join(h.root, "home"),
		"XDG_CONFIG_HOME=" + filepath.Join(h.root, "config"),
		"XDG_DATA_HOME=" + filepath.Join(h.root, "data"),
		"XDG_STATE_HOME=" + filepath.Join(h.root, "state"),
		"XDG_CACHE_HOME=" + filepath.Join(h.root, "cache"),
		"P3BOT_BIN_DIR=" + h.bin,
		"TMPDIR=" + t.TempDir(),
		"PATH=" + strings.Join([]string{h.bin, h.g.BinDir, "/usr/bin", "/bin"}, string(os.PathListSeparator)),
	}
	content, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	h.record("p3bot", selfModule, selfVersion, selfManifest, content)
	return h
}

func (h *realHarness) record(name, mod, version, cue string, content []byte) {
	h.t.Helper()
	path := filepath.Join(h.bin, name)
	writeFile(h.t, path, content)
	sum, _, err := record.HashFile(path)
	if err != nil {
		h.t.Fatal(err)
	}
	pkg := mod
	if name == "p3bot" {
		pkg += "/cmd/p3bot"
	}
	store := record.Store{Dir: filepath.Join(h.root, "state", "p3bot"), BinDir: h.bin}
	if err := store.Write(record.Record{Tool: name, Module: mod, Path: path, Installed: &record.Build{
		Package: pkg, Version: version, SHA256: sum, GoVersion: "go1.27.3",
		InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: cue,
	}}); err != nil {
		h.t.Fatal(err)
	}
}

func (h *realHarness) publish(mod, version, cue string, files map[string][]byte) {
	h.t.Helper()
	dir := filepath.Join(h.root, "modcache", filepath.Base(mod)+"@"+version)
	writeFile(h.t, filepath.Join(dir, "p3bot.cue"), []byte(cue))
	writeFile(h.t, filepath.Join(dir, "go.mod"), []byte("module "+mod+"\n\ngo 1.27.1\n"))
	out, err := json.Marshal(map[string]string{"Path": mod, "Version": version, "Dir": dir, "GoMod": filepath.Join(dir, "go.mod")})
	if err != nil {
		h.t.Fatal(err)
	}
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "mod", Module: mod, Response: gotooltest.Response{Stdout: string(out)}})
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "list", Module: mod, Response: gotooltest.Response{Stdout: `{"Path":"` + mod + `","Version":"` + version + `"}`}})
	h.g.Answer(h.t, gotooltest.Rule{Cmd: "install", Module: mod, Response: gotooltest.Response{Files: files}})
}

func (h *realHarness) run(args ...string) (stdout, stderr string, exit int) {
	h.t.Helper()
	cmd := exec.Command(filepath.Join(h.bin, "p3bot"), args...)
	cmd.Env = h.env
	cmd.Dir = h.root
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	if x, ok := errors.AsType[*exec.ExitError](err); ok {
		return o.String(), e.String(), x.ExitCode()
	}
	if err != nil {
		h.t.Fatal(err)
	}
	return o.String(), e.String(), 0
}

func kagiExe(t *testing.T, version string) []byte {
	return binfotest.Exe(t, binfo.Info{Package: kagiModule, Module: kagiModule, Version: version, Sum: "h1:x=", GoVersion: "go1.27.3"}, "")
}

// The self-update hand-off, run by real p3bot binaries: the recorded p3bot
// commits the new one, execs it, and the new one updates the rest and
// prints the one envelope.
func TestUpdateExecRealBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds p3bot")
	}
	built := buildSelf(t)
	content, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("self-update", func(t *testing.T) {
		h := newRealHarness(t, built, "v0.1.0")
		h.record("kagi", kagiModule, "v1.0.0", kagiCUE, []byte("kagi"))
		h.publish(selfModule, builtVersion, selfManifest, map[string][]byte{"p3bot": content})
		h.publish(kagiModule, "v1.1.0", kagiCUE, map[string][]byte{"kagi": kagiExe(t, "v1.1.0")})

		stdout, stderr, exit := h.run("update", "kagi", "p3bot", "--json", "--debug")
		env := decodeOne(t, stdout)
		if exit != 0 || env.Status != "ok" {
			t.Fatalf("exit %d\nstdout %s\nstderr %s", exit, stdout, stderr)
		}
		got := tools(t, env)
		if len(got) != 2 || got[0].Tool != "p3bot" || got[0].Status != "updated" || got[0].Version != builtVersion ||
			got[1].Tool != "kagi" || got[1].Status != "updated" || got[1].Version != "v1.1.0" {
			t.Errorf("tools = %+v", got)
		}
		// Two runs, the second after the exec, and kagi's work only in the
		// second, by the p3bot just committed.
		runs := allIndexes(stderr, "msg=run ")
		execAt := strings.Index(stderr, "msg=exec ")
		kagiAt := strings.Index(stderr, "module="+kagiModule)
		if len(runs) != 2 || execAt < 0 || execAt > runs[1] || kagiAt < runs[1] {
			t.Errorf("runs at %v, exec at %d, kagi's work at %d:\n%s", runs, execAt, kagiAt, stderr)
		}
		calls := h.g.Calls(t)
		last := slices.IndexFunc(calls, func(c string) bool { return strings.Contains(c, selfModule) && strings.HasPrefix(c, "install ") })
		first := slices.IndexFunc(calls, func(c string) bool { return strings.Contains(c, kagiModule) })
		if last < 0 || first < last {
			t.Errorf("go calls = %q, want p3bot built before kagi is touched", calls)
		}
	})

	// The new p3bot accepts a payload in the oldest format an earlier p3bot
	// passes, with the arguments that p3bot passed.
	t.Run("oldest payload", func(t *testing.T) {
		h := newRealHarness(t, built, builtVersion)
		h.record("kagi", kagiModule, "v1.1.0", kagiCUE, kagiExe(t, "v1.1.0"))
		h.publish(kagiModule, "v1.1.0", kagiCUE, nil)
		self := filepath.Join(h.bin, "p3bot")
		payload := `{"format":1,"tool":"p3bot","status":"updated","version":"v0.2.0","path":"` + self + `"}`
		stdout, stderr, exit := h.run("update", "--json", "--handoff="+payload)
		env := decodeOne(t, stdout)
		if exit != 0 || env.Status != "ok" {
			t.Fatalf("exit %d\nstdout %s\nstderr %s", exit, stdout, stderr)
		}
		got := tools(t, env)
		if len(got) != 2 || got[0].Tool != "p3bot" || got[0].Status != "updated" || got[0].Path != self ||
			got[1].Tool != "kagi" || got[1].Status != "existing" {
			t.Errorf("tools = %+v", got)
		}
		for _, c := range h.g.Calls(t) {
			if strings.Contains(c, selfModule) {
				t.Errorf("p3bot was updated again: %q", c)
			}
		}
	})
}

func allIndexes(s, sub string) []int {
	var out []int
	for i := 0; ; {
		j := strings.Index(s[i:], sub)
		if j < 0 {
			return out
		}
		out = append(out, i+j)
		i += j + len(sub)
	}
}

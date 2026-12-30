package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
)

const offlineStderr = "go: github.com/p3bot/tk@latest: Get \"https://proxy.golang.org/github.com/p3bot/tk/@v/list\": dial tcp: lookup proxy.golang.org: no such host\n"

// offline makes every go list fail as an unreachable proxy does.
func (h *installHarness) offline(modules ...string) {
	h.t.Helper()
	for _, m := range modules {
		h.g.Answer(h.t, gotooltest.Rule{Cmd: "list", Module: m, Response: gotooltest.Response{Exit: 1, Stderr: offlineStderr}})
	}
}

type listRow struct {
	Tool      string  `json:"tool"`
	Installed *string `json:"installed"`
	Latest    *string `json:"latest"`
	State     string  `json:"state"`
}

func listRows(t *testing.T, env wireEnvelope) map[string]listRow {
	t.Helper()
	var rows []listRow
	if err := json.Unmarshal(env.Data, &rows); err != nil {
		t.Fatalf("data is not a list of rows: %v\n%s", err, env.Data)
	}
	out := map[string]listRow{}
	for _, r := range rows {
		out[r.Tool] = r
	}
	return out
}

func TestListText(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.recordAt("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	h.latest(kagiModule, "v1.1.0")
	r := h.run("list")
	if r.exit != 0 {
		t.Fatalf("exit %d: %s", r.exit, r.stderr)
	}
	lines := strings.Split(strings.TrimSuffix(r.stdout, "\n"), "\n")
	if strings.Join(strings.Fields(lines[0]), " ") != "TOOL INSTALLED LATEST STATE" {
		t.Errorf("header = %q", lines[0])
	}
	if len(lines) != len(index.Tools())+1 {
		t.Errorf("%d lines, want a header and %d rows:\n%s", len(lines), len(index.Tools()), r.stdout)
	}
	if !slices.Contains(lines, "kagi     v1.0.0     v1.1.0  outdated") {
		t.Errorf("no aligned kagi row:\n%s", r.stdout)
	}
	if !hasLine(r.stdout, "tk not-installed") {
		t.Errorf("no tk row:\n%s", r.stdout)
	}
	if r.stderr != selfHint {
		t.Errorf("stderr = %q", r.stderr)
	}
}

func TestListFields(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.recordAt("kagi", "v1.0.0", kagiCUE, []byte("kagi"))
	h.latest(kagiModule, "v1.0.0")
	r := h.run("ls", "--fields", "state,tool")
	if r.exit != 0 || !slices.Contains(strings.Split(r.stdout, "\n"), "current\tkagi") || strings.Contains(r.stdout, "STATE") {
		t.Errorf("exit %d:\n%s%s", r.exit, r.stdout, r.stderr)
	}

	r = h.run("list", "--fields", "tool", "--json")
	env := decodeOne(t, r.stdout)
	var rows []map[string]any
	if err := json.Unmarshal(env.Data, &rows); err != nil || len(rows) != len(index.Tools()) {
		t.Fatalf("rows = %v, %v", rows, err)
	}
	if !reflect.DeepEqual(rows[0], map[string]any{"tool": "start"}) {
		t.Errorf("row = %v, want only the tool", rows[0])
	}

	env = requireErrorEnvelope(t, h.run("list", "--fields", "tool,colour", "--json"), fault.CodeInvalidFields.String())
	if !slices.Equal(env.Error.ValidValues, listFields) {
		t.Errorf("valid values = %v", env.Error.ValidValues)
	}
}

// With the proxy unreachable and one corrupt record, every tool still
// lists, and only the intact recorded tool is unknown.
func TestListOffline(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.offline(tkModule, kagiModule, "github.com/p3bot/start")
	h.recordAt("tk", "v0.4.0", tkManifest, []byte("tk"))
	webctl := h.recordAt("webctl", "v0.1.0", kagiCUE, []byte("webctl"))
	writeFile(t, webctl, []byte("changed"))
	hotseat := h.recordAt("hotseat", "v0.1.0", kagiCUE, []byte("hotseat"))
	if err := os.Remove(hotseat); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(h.env["XDG_STATE_HOME"], "p3bot", "records", "start.json"), []byte("{broken"))
	// A copy p3bot did not install, which PATH finds.
	writeFile(t, filepath.Join(h.bin, "kagi"), []byte("#!/bin/sh\n"))

	r := h.run("list", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("exit %d: %s", r.exit, r.stdout)
	}
	rows := listRows(t, env)
	want := map[string]string{
		"tk": "unknown", "tkv": "not-installed", "kagi": "not-installed", "webctl": "modified",
		"hotseat": "missing", "start": "invalid", "snag": "not-installed", "p3bot": "not-installed",
	}
	for tool, state := range want {
		if rows[tool].State != state {
			t.Errorf("%s = %s, want %s", tool, rows[tool].State, state)
		}
	}
	if r := rows["tk"]; r.Installed == nil || *r.Installed != "v0.4.0" || r.Latest != nil {
		t.Errorf("tk row = %+v, want installed v0.4.0 and latest null", r)
	}
	if r := rows["start"]; r.Installed != nil {
		t.Errorf("invalid start row = %+v, want installed null", r)
	}
	if r := rows["kagi"]; r.Installed == nil || *r.Installed != "" {
		t.Errorf("kagi row = %+v, want installed empty", r)
	}
	var got []string
	for _, w := range env.Warnings {
		got = append(got, w.Code)
	}
	if want := []string{codes.RecordInvalid.String(), fault.CodeUpstreamError.String()}; !slices.Equal(got, want) {
		t.Errorf("warnings = %v, want %v", got, want)
	}
}

func TestListPending(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.recordAt("tk", "v0.4.0", tkManifest, []byte("tk new"))
	store := record.Store{Dir: filepath.Join(h.env["XDG_STATE_HOME"], "p3bot"), BinDir: h.bin}
	tk, _ := index.Lookup("tk")
	rec, err := store.Read(tk)
	if err != nil {
		t.Fatal(err)
	}
	// The file already matches the new hash, not the finished one.
	next := *rec.Installed
	next.Version = "v0.5.0"
	rec.Installed.SHA256 = strings.Repeat("0", 64)
	rec.Pending = &record.Pending{Build: next, Staging: filepath.Join(h.bin, ".staging", "tk"),
		PreviousSHA256: rec.Installed.SHA256, Binaries: []string{"tk"}}
	if err := store.Write(*rec); err != nil {
		t.Fatal(err)
	}

	r := h.run("list")
	if r.exit != 0 || !hasLine(r.stdout, "tk v0.4.0 pending") {
		t.Fatalf("exit %d:\n%s", r.exit, r.stdout)
	}
	if !strings.Contains(r.stderr, "change to v0.5.0") || !strings.Contains(r.stderr, "another p3bot run may still be making it") || !hasLine(r.stderr, "Fix: p3bot install tk") {
		t.Errorf("stderr = %q", r.stderr)
	}
}

// p3bot's unfinished first install is one warning on list and on get.
func TestUnfinishedSelfWarnsOnce(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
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
	for _, args := range [][]string{{"list", "--json"}, {"get", "p3bot", "--json"}} {
		r := h.run(args...)
		env := decodeOne(t, r.stdout)
		if r.exit != 0 || len(env.Warnings) != 1 || env.Warnings[0].Code != fault.CodeConflict.String() ||
			!strings.Contains(env.Warnings[0].Message, "first install") || env.Warnings[0].Fix != "finish it: p3bot install p3bot" {
			t.Errorf("%v: exit %d warnings %+v\n%s", args, r.exit, env.Warnings, r.stderr)
		}
	}
}

// The read-only commands change no binary, record, or config file.
func TestReadOnlyCommandsChangeNothing(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.latest(tkModule, "v0.5.0")
	h.recordAt("tk", "v0.4.0", tkManifest, quietTool)
	h.recordAt("tkv", "v0.4.0", tkManifest, quietTool)
	writeFile(t, filepath.Join(h.env["XDG_STATE_HOME"], "p3bot", "records", "kagi.json"), []byte("{broken"))
	writeConfigFile(t, h.env, "version_cache_ttl: \"2h\"\n")
	dirs := []string{h.bin, filepath.Join(h.env["XDG_STATE_HOME"], "p3bot"), filepath.Join(h.env["XDG_CONFIG_HOME"], "p3bot")}
	before := snapshot(t, dirs)
	for _, args := range [][]string{{"list"}, {"ls", "--json"}, {"get", "tk"}, {"view", "tkv", "--json"}, {"get", "kagi"}, {"get", "snag"}, {"env"}, {"env", "--json"}, {"quickstart"}, {"quickstart", "--json"}, {"skill", "list"}} {
		r := h.run(args...)
		if r.exit != 0 {
			t.Errorf("%v: exit %d: %s%s", args, r.exit, r.stdout, r.stderr)
		}
		if after := snapshot(t, dirs); !reflect.DeepEqual(after, before) {
			t.Fatalf("%v changed files:\nbefore %v\nafter  %v", args, before, after)
		}
	}
}

// snapshot maps each file under dirs to its SHA-256.
func snapshot(t *testing.T, dirs []string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			out[path] = hex.EncodeToString(sum[:])
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// A warning repeated word for word is written once, whether the run
// succeeds or fails.
func TestWarningsWrittenOnce(t *testing.T) {
	t.Parallel()
	w := fault.WarningPayload{Code: codes.ChangePending, Message: "tk has a change in flight", Fix: "p3bot install tk"}
	for _, fail := range []bool{false, true} {
		r := runWith(t, testEnv(t, nil), func(a *app, root *cobra.Command) {
			root.AddCommand(&cobra.Command{Use: "twice", Annotations: map[string]string{access: readOnly}, RunE: func(*cobra.Command, []string) error {
				a.warnings = append(a.warnings, w)
				if fail {
					return fault.WithResult(fault.CodeConflict.New("failed", "retry"), nil, w)
				}
				return a.data(nil, w)
			}})
		}, "twice", "--json")
		env := decodeOne(t, r.stdout)
		if len(env.Warnings) != 1 || !reflect.DeepEqual(env.Warnings[0], w) {
			t.Errorf("fail=%v: warnings = %+v, want %+v once", fail, env.Warnings, w)
		}
	}
}

package inventory_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/inventory"
	"github.com/p3bot/p3bot/internal/record"
)

const (
	tkModule   = "github.com/p3bot/tk"
	kagiModule = "github.com/p3bot/kagi"
	tkCUE      = "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: {\n\ttk: {package: \"./cmd/tk\", skill: true}\n\ttkv: {package: \"./cmd/tkv\", service: {probe: [\"tkv\", \"status\"], stop: [\"tkv\", \"stop\"]}}\n}\ndata: [\"~/.local/state/tk\"]\n"
)

// fixture is a state tier and bin dir, and the latest versions a lookup
// answers, which fail with offline when it is set.
type fixture struct {
	t       *testing.T
	store   record.Store
	mu      sync.Mutex
	latest  map[string]string
	offline error
	looked  []string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	return &fixture{t: t, store: record.Store{Dir: filepath.Join(root, "state"), BinDir: filepath.Join(root, "bin")}, latest: map[string]string{}}
}

func (f *fixture) lookup(_ context.Context, module string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.looked = append(f.looked, module)
	if f.offline != nil {
		return "", f.offline
	}
	v, ok := f.latest[module]
	if !ok {
		return "", fault.CodeNotFound.New("no such module "+module, "check the module path")
	}
	return v, nil
}

func (f *fixture) lister() inventory.Lister {
	return inventory.Lister{Store: f.store, Latest: f.lookup}
}

// place writes body as name in the bin dir.
func (f *fixture) place(name string, body string) string {
	f.t.Helper()
	path := filepath.Join(f.store.BinDir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func (f *fixture) sum(body string) string {
	f.t.Helper()
	path := filepath.Join(f.t.TempDir(), "x")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
	s, _, err := record.HashFile(path)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func build(version, sum string) record.Build {
	return record.Build{Package: "example.com/pkg", Version: version, SHA256: sum, GoVersion: "go1.27.3", GoRequires: "1.27.1",
		InstalledAt: time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC), Manifest: tkCUE}
}

// record places body as name and records it at version.
func (f *fixture) record(name, version, body string) string {
	f.t.Helper()
	tool, _ := index.Lookup(name)
	path := f.place(name, body)
	b := build(version, f.sum(body))
	if err := f.store.Write(record.Record{Tool: name, Module: tool.Module, Path: path, Installed: &b}); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func entry(t *testing.T, entries []inventory.Entry, name string) inventory.Entry {
	t.Helper()
	i := slices.IndexFunc(entries, func(e inventory.Entry) bool { return e.Tool.Name == name })
	if i < 0 {
		t.Fatalf("no entry for %s", name)
	}
	return entries[i]
}

func TestListStates(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.latest[tkModule] = "v0.3.0"
	f.latest["github.com/p3bot/start"] = "v0.0.2"
	f.latest["github.com/p3bot/snag"] = "v1.1.0"
	f.latest["github.com/p3bot/hotseat"] = "v0.2.0"

	f.record("start", "v0.0.1", "start")
	f.record("tk", "v0.3.0", "tk")
	// A pseudo-version ahead of the latest tag stays: update would not
	// downgrade it.
	f.record("snag", "v1.1.1-0.20261201000000-abcdefabcdef", "snag")
	// A copy p3bot did not install is no evidence.
	f.place("kagi", "kagi")
	webctl := f.record("webctl", "v0.1.0", "webctl")
	f.place("webctl", "edited")
	hotseat := f.record("hotseat", "v0.2.0", "hotseat")
	if err := os.Remove(hotseat); err != nil {
		t.Fatal(err)
	}
	// A change in flight whose file already matches the new hash.
	tkv, _ := index.Lookup("tkv")
	tkvPath := f.place("tkv", "tkv new")
	old, next := build("v0.2.0", f.sum("tkv old")), build("v0.3.0", f.sum("tkv new"))
	if err := f.store.Write(record.Record{Tool: "tkv", Module: tkv.Module, Path: tkvPath, Installed: &old,
		Pending: &record.Pending{Build: next, Staging: filepath.Join(f.store.BinDir, ".staging", "tkv"), PreviousSHA256: old.SHA256, Binaries: []string{"tkv"}}}); err != nil {
		t.Fatal(err)
	}
	f.record("p3bot", "v0.1.0", "p3bot")
	if err := os.WriteFile(f.store.File("p3bot"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	entries := f.lister().List(context.Background())
	if got := len(entries); got != len(index.Tools()) {
		t.Fatalf("%d entries, want one per index binary", got)
	}
	tests := []struct {
		tool              string
		state             inventory.State
		installed, latest string
	}{
		{"start", inventory.Outdated, "v0.0.1", "v0.0.2"},
		{"tk", inventory.Current, "v0.3.0", "v0.3.0"},
		{"snag", inventory.Current, "v1.1.1-0.20261201000000-abcdefabcdef", "v1.1.0"},
		{"kagi", inventory.NotInstalled, "", ""},
		{"webctl", inventory.Modified, "v0.1.0", ""},
		{"hotseat", inventory.Missing, "v0.2.0", ""},
		{"tkv", inventory.Pending, "v0.2.0", ""},
		{"p3bot", inventory.Invalid, "", ""},
	}
	for _, tt := range tests {
		e := entry(t, entries, tt.tool)
		if e.State != tt.state || e.Installed != tt.installed || e.Latest != tt.latest {
			t.Errorf("%s = %s %q %q, want %s %q %q", tt.tool, e.State, e.Installed, e.Latest, tt.state, tt.installed, tt.latest)
		}
	}
	if e := entry(t, entries, "webctl"); e.Path != webctl {
		t.Errorf("webctl path = %q, want %q", e.Path, webctl)
	}
	// Only modules with an intact recorded binary are looked up, once each.
	slices.Sort(f.looked)
	if want := []string{"github.com/p3bot/snag", "github.com/p3bot/start", tkModule}; !slices.Equal(f.looked, want) {
		t.Errorf("looked up %v, want %v", f.looked, want)
	}

	ws := inventory.Warnings(entries)
	var codesSeen []string
	for _, w := range ws {
		codesSeen = append(codesSeen, w.Code)
		if w.Message == "" || w.Fix == "" {
			t.Errorf("warning %+v lacks a message or fix", w)
		}
	}
	if want := []string{codes.ChangePending, codes.RecordInvalid.String()}; !slices.Equal(codesSeen, want) {
		t.Errorf("warning codes = %v, want %v", codesSeen, want)
	}
	pending := ws[0]
	if pending.Fix != "p3bot install tkv" || !strings.Contains(pending.Message, "change to v0.3.0") || !strings.Contains(pending.Message, "another p3bot run may still be making it") {
		t.Errorf("pending warning = %+v", pending)
	}
	if e := entry(t, entries, "tkv"); e.Pending != "v0.3.0" {
		t.Errorf("tkv pending = %q", e.Pending)
	}
}

// p3bot with no finished install shares the self check's conflict payload.
// A pending change on top of a finished install stays a change-pending warning.
func TestUnfinishedSelfWarning(t *testing.T) {
	t.Parallel()
	p3bot, _ := index.Lookup("p3bot")
	path := "/usr/local/bin/p3bot"
	e := inventory.Entry{Tool: p3bot, State: inventory.Pending, Path: path, Pending: "v0.2.0"}
	got := inventory.Warnings([]inventory.Entry{e})
	want := fault.Payload(inventory.UnfinishedSelf(path)).Warning()
	if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("warnings = %+v, want %+v", got, want)
	}
	e.Installed = "v0.1.0"
	got = inventory.Warnings([]inventory.Entry{e})
	if len(got) != 1 || got[0].Code != codes.ChangePending || !strings.Contains(got[0].Message, "change to v0.2.0") {
		t.Fatalf("finished pending = %+v", got)
	}
}

// With the proxy unreachable, only intact recorded binaries become unknown,
// and every other state stands.
func TestListOffline(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.offline = fault.CodeUpstreamError.New("go: dial tcp: lookup proxy.golang.org: no such host", "check the network")
	f.record("tk", "v0.3.0", "tk")
	f.record("tkv", "v0.3.0", "tkv")
	f.record("kagi", "v1.0.0", "kagi")
	f.place("kagi", "changed")
	hotseat := f.record("hotseat", "v0.2.0", "hotseat")
	if err := os.Remove(hotseat); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.store.File("p3bot"), []byte(`{"format": 9}`), 0o600); err != nil {
		t.Fatal(err)
	}

	entries := f.lister().List(context.Background())
	want := map[string]inventory.State{
		"tk": inventory.Unknown, "tkv": inventory.Unknown, "kagi": inventory.Modified, "hotseat": inventory.Missing,
		"start": inventory.NotInstalled, "snag": inventory.NotInstalled, "webctl": inventory.NotInstalled, "p3bot": inventory.Invalid,
	}
	for name, st := range want {
		if e := entry(t, entries, name); e.State != st {
			t.Errorf("%s = %s, want %s", name, e.State, st)
		}
	}
	ws := inventory.Warnings(entries)
	if len(ws) != 2 {
		t.Fatalf("warnings = %+v, want one for tk's module and one for p3bot's record", ws)
	}
	if w := ws[0]; w.Code != fault.CodeUpstreamError.String() || !strings.Contains(w.Message, "tk, tkv") || w.Fix == "" {
		t.Errorf("lookup warning = %+v", w)
	}
	if w := ws[1]; w.Code != codes.RecordInvalid.String() || !strings.Contains(w.Fix, "go install") {
		t.Errorf("record warning = %+v", w)
	}
}

func TestListUnreadableFile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	path := f.record("kagi", "v1.0.0", "kagi")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	kagi, _ := index.Lookup("kagi")
	e := f.lister().Entry(context.Background(), kagi)
	if e.State != inventory.Unknown || e.Err == nil {
		t.Fatalf("entry = %+v, want kagi unknown with the read error", e)
	}
	if len(f.looked) != 0 {
		t.Errorf("looked up %v for a file that cannot be read", f.looked)
	}
	ws := inventory.Warnings([]inventory.Entry{e})
	if len(ws) != 1 || !strings.HasPrefix(ws[0].Message, "cannot tell the state of kagi: ") {
		t.Errorf("warnings = %+v", ws)
	}
}

func TestListCancelled(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.record("kagi", "v1.0.0", "kagi")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	l := f.lister()
	l.Latest = func(ctx context.Context, _ string) (string, error) { return "", ctx.Err() }
	e := entry(t, l.List(ctx), "kagi")
	if e.State != inventory.Unknown || !errors.Is(e.LatestErr, context.Canceled) {
		t.Errorf("entry = %+v, want unknown", e)
	}
}

// With no Latest, nothing is looked up: intact binaries are Intact and
// every other state stands, an unreadable file staying Unknown.
func TestListWithoutLookup(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.record("tk", "v0.3.0", "tk")
	f.record("kagi", "v1.0.0", "kagi")
	f.place("kagi", "changed")
	webctl := f.record("webctl", "v0.2.1", "webctl")
	if err := os.Remove(webctl); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(webctl, 0o755); err != nil {
		t.Fatal(err)
	}

	l := inventory.Lister{Store: f.store}
	entries := l.List(context.Background())
	want := map[string]inventory.State{
		"tk": inventory.Intact, "kagi": inventory.Modified, "webctl": inventory.Unknown, "tkv": inventory.NotInstalled,
	}
	for name, st := range want {
		if e := entry(t, entries, name); e.State != st {
			t.Errorf("%s = %s, want %s", name, e.State, st)
		}
	}
	if e := entry(t, entries, "tk"); e.Latest != "" || e.LatestErr != nil || e.Installed != "v0.3.0" {
		t.Errorf("tk = %+v, want v0.3.0 with no latest", e)
	}
	tk, _ := index.Lookup("tk")
	if e := l.Entry(context.Background(), tk); e.State != inventory.Intact {
		t.Errorf("Entry(tk) = %s, want intact", e.State)
	}
	if ws := inventory.Warnings(entries); len(ws) != 1 || !strings.Contains(ws[0].Message, "webctl") {
		t.Errorf("warnings = %+v, want only webctl's unreadable file", ws)
	}
}

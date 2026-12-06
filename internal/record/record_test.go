package record_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
)

var (
	tk    = mustTool("tk")
	p3bot = mustTool("p3bot")
	when  = time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	sumA  = strings.Repeat("a", 64)
	sumB  = strings.Repeat("b", 64)
)

func mustTool(name string) index.Tool {
	t, ok := index.Lookup(name)
	if !ok {
		panic(name)
	}
	return t
}

func store(t *testing.T) record.Store {
	t.Helper()
	root := t.TempDir()
	return record.Store{Dir: filepath.Join(root, "state"), BinDir: filepath.Join(root, "bin")}
}

func build(version, sum string) record.Build {
	return record.Build{
		Package: "github.com/p3bot/tk/cmd/tk", Version: version, SHA256: sum, GoVersion: "go1.27.3",
		GoRequires: "1.27.1", InstalledAt: when, Manifest: "schema: 1\n",
	}
}

func TestWriteReadRoundTrip(t *testing.T) {
	t.Parallel()
	s := store(t)
	b := build("v0.4.0", sumA)
	tests := map[string]record.Record{
		"finished": {Tool: "tk", Module: tk.Module, Path: filepath.Join(s.BinDir, "tk"), Installed: &b},
		"fresh in flight": {Tool: "tk", Module: tk.Module, Path: filepath.Join(s.BinDir, "tk"),
			Pending: &record.Pending{Build: b, Staging: "/x/.p3bot-staging-1/tk", Binaries: []string{"tk", "tkv"}}},
		"update in flight": {Tool: "tk", Module: tk.Module, Path: filepath.Join(s.BinDir, "tk"), Installed: &b,
			Pending: &record.Pending{Build: build("v0.5.0", sumB), Staging: "/x/.p3bot-staging-1/tk", PreviousSHA256: sumA, Binaries: []string{"tk"}}},
	}
	for name, want := range tests {
		if err := s.Write(want); err != nil {
			t.Fatalf("%s: Write: %v", name, err)
		}
		got, err := s.Read(tk)
		if err != nil {
			t.Fatalf("%s: Read: %v", name, err)
		}
		if !reflect.DeepEqual(*got, want) {
			t.Errorf("%s: Read() = %+v, want %+v", name, *got, want)
		}
	}
}

// A fresh install's record holds only format, tool, module, path, and
// pending until it finishes.
func TestFreshRecordFields(t *testing.T) {
	t.Parallel()
	s := store(t)
	b := build("v0.4.0", sumA)
	if err := s.Write(record.Record{Tool: "tk", Module: tk.Module, Path: filepath.Join(s.BinDir, "tk"),
		Pending: &record.Pending{Build: b, Staging: "/x/s/tk", Binaries: []string{"tk"}}}); err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	data, err := os.ReadFile(s.File("tk"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range fields {
		keys = append(keys, k)
	}
	for _, want := range []string{"format", "tool", "module", "path", "pending"} {
		if _, ok := fields[want]; !ok {
			t.Errorf("fresh record lacks %s", want)
		}
	}
	if len(fields) != 5 {
		t.Errorf("fresh record fields = %v, want only format, tool, module, path, pending", keys)
	}
}

func TestReadAbsent(t *testing.T) {
	t.Parallel()
	r, err := store(t).Read(tk)
	if r != nil || err != nil {
		t.Fatalf("Read() = %v, %v; want nil, nil", r, err)
	}
}

func TestWriteRefusesInvalid(t *testing.T) {
	t.Parallel()
	s := store(t)
	b := build("not-a-version", sumA)
	err := s.Write(record.Record{Tool: "tk", Module: tk.Module, Path: filepath.Join(s.BinDir, "tk"), Installed: &b})
	if err == nil {
		t.Fatal("Write() accepted an invalid version")
	}
	if _, statErr := os.Stat(s.File("tk")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("an invalid record reached the disk: %v", statErr)
	}
}

func writeRaw(t *testing.T, s record.Store, tool, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(s.File(tool)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.File(tool), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReadInvalid(t *testing.T) {
	t.Parallel()
	valid := `{"format":1,"tool":"tk","module":"github.com/p3bot/tk","path":"/b/tk","package":"github.com/p3bot/tk/cmd/tk","version":"v0.4.0","sha256":"` + sumA + `","source":"go","go_version":"go1.27.3","go_requires":"1.27.1","installed_at":"2026-12-06T09:00:00Z","manifest":"schema: 1\n"}`
	tests := map[string]string{
		"not json":        "{",
		"unknown field":   strings.Replace(valid, `"format":1`, `"format":1,"extra":true`, 1),
		"format zero":     strings.Replace(valid, `"format":1`, `"format":0`, 1),
		"wrong tool":      strings.Replace(valid, `"tool":"tk"`, `"tool":"tkv"`, 1),
		"wrong module":    strings.Replace(valid, `github.com/p3bot/tk"`, `github.com/p3bot/kagi"`, 1),
		"relative path":   strings.Replace(valid, `"/b/tk"`, `"b/tk"`, 1),
		"bad hash":        strings.Replace(valid, sumA, "abc", 1),
		"bad version":     strings.Replace(valid, `"v0.4.0"`, `"latest"`, 1),
		"source":          strings.Replace(valid, `"source":"go"`, `"source":"brew"`, 1),
		"partly finished": `{"format":1,"tool":"tk","module":"github.com/p3bot/tk","path":"/b/tk","version":"v0.4.0"}`,
		"no state":        `{"format":1,"tool":"tk","module":"github.com/p3bot/tk","path":"/b/tk"}`,
	}
	for name, body := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := store(t)
			writeRaw(t, s, "tk", body)
			_, err := s.Read(tk)
			p := fault.Payload(err)
			if p == nil || p.Code != codes.RecordInvalid.String() {
				t.Fatalf("Read() error = %v, want RECORD_INVALID", err)
			}
			bin := filepath.Join(s.BinDir, "tk")
			for _, want := range []string{s.File("tk"), bin, "p3bot install tk"} {
				if !strings.Contains(p.Fix, want) {
					t.Errorf("fix %q does not name %s", p.Fix, want)
				}
			}
			if !strings.Contains(p.Message, "earlier bin dir may remain") {
				t.Errorf("message %q does not warn about a copy under an earlier bin dir", p.Message)
			}
		})
	}
	s := store(t)
	writeRaw(t, s, "tk", valid)
	if _, err := s.Read(tk); err != nil {
		t.Fatalf("the base record is invalid: %v", err)
	}
}

func TestReadNewerFormat(t *testing.T) {
	t.Parallel()
	s := store(t)
	writeRaw(t, s, "tk", `{"format":2,"tool":"tk","shiny":true}`)
	writeRaw(t, s, "p3bot", `{"format":2}`)
	_, err := s.Read(tk)
	if p := fault.Payload(err); p.Code != codes.RecordInvalid.String() || p.Fix != "p3bot update p3bot" {
		t.Errorf("newer tk record: %+v, want RECORD_INVALID with fix p3bot update p3bot", p)
	}
	_, err = s.Read(p3bot)
	if p := fault.Payload(err); p.Code != codes.RecordInvalid.String() || !strings.Contains(p.Fix, record.SelfInstall) {
		t.Errorf("newer p3bot record: %+v, want a fix using %s", p, record.SelfInstall)
	}
}

func TestMalformedSelfFix(t *testing.T) {
	t.Parallel()
	s := store(t)
	writeRaw(t, s, "p3bot", "{")
	_, err := s.Read(p3bot)
	p := fault.Payload(err)
	if !strings.Contains(p.Fix, record.SelfInstall) || !strings.Contains(p.Fix, "install p3bot") ||
		strings.Contains(p.Fix, "then run p3bot install") {
		t.Errorf("fix %q must reinstall p3bot with go, then run that copy", p.Fix)
	}
}

func TestInspect(t *testing.T) {
	t.Parallel()
	s := store(t)
	if err := os.MkdirAll(s.BinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.BinDir, "tk")
	content := []byte("binary")
	sum, _, err := record.HashFile(writeFile(t, path, content))
	if err != nil {
		t.Fatal(err)
	}

	check := func(name string, want record.State) {
		t.Helper()
		st, err := s.Inspect(tk)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if st.State != want {
			t.Errorf("%s: state = %v, want %v", name, st.State, want)
		}
	}
	check("unrecorded", record.StateUnrecorded)
	b := build("v0.4.0", sum)
	if err := s.Write(record.Record{Tool: "tk", Module: tk.Module, Path: path, Installed: &b}); err != nil {
		t.Fatal(err)
	}
	check("owned", record.StateOwned)
	writeFile(t, path, []byte("changed"))
	check("modified", record.StateModified)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("missing", record.StateMissing)
	if err := s.Remove("tk"); err != nil {
		t.Fatal(err)
	}
	check("absent", record.StateAbsent)
}

func writeFile(t *testing.T, path string, content []byte) string {
	t.Helper()
	if err := os.WriteFile(path, content, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHashFileDirectory(t *testing.T) {
	t.Parallel()
	if _, _, err := record.HashFile(t.TempDir()); fault.Payload(err).Code != fault.CodeConflict.String() {
		t.Errorf("HashFile(dir) = %v, want CONFLICT", err)
	}
}

// A pipe at the bin path must fail at once. Opening one for reading otherwise
// waits until another program connects.
func TestHashFileFIFO(t *testing.T) {
	t.Parallel()
	s := store(t)
	if err := os.MkdirAll(s.BinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.BinDir, tk.Name)
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	type result struct {
		name string
		err  error
	}
	got := make(chan result, 2)
	go func() {
		_, _, err := record.HashFile(path)
		got <- result{"HashFile", err}
		_, err = s.Inspect(tk)
		got <- result{"Inspect", err}
	}()
	for range 2 {
		select {
		case r := <-got:
			p := fault.Payload(r.err)
			if p.Code != fault.CodeConflict.String() || p.Message == "" || p.Fix == "" {
				t.Errorf("%s = %+v, want CONFLICT with a message and a fix", r.name, p)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("reading the pipe did not return")
		}
	}
}

func TestLockCancelled(t *testing.T) {
	t.Parallel()
	s := store(t)
	held, err := s.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := s.Lock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Lock() while held = %v, want the deadline", err)
	}
}

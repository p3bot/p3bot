package pathcheck_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/pathcheck"
	"github.com/p3bot/p3bot/internal/shellquote"
)

func exe(t *testing.T, dir, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func paths(dirs ...string) string { return strings.Join(dirs, string(os.PathListSeparator)) }

func TestCheck(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	bin, other, links, empty := filepath.Join(root, "bin"), filepath.Join(root, "other"), filepath.Join(root, "links"), filepath.Join(root, "empty")
	recorded := exe(t, bin, "tk", "recorded")
	exe(t, other, "tk", "stray")
	if err := os.MkdirAll(links, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(recorded, filepath.Join(links, "tk")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name      string
		path      string
		code      string
		dirOnPath bool
		export    bool
	}{
		{"recorded first", paths(bin, other), "", true, false},
		{"duplicate entries", paths(bin, bin+"/", other), "", true, false},
		{"later copy harmless", paths(empty, bin, other), "", true, false},
		{"symlink from another dir", paths(links, other), "", false, false},
		{"relative entry skipped", paths(".", "", bin), "", true, false},
		{"shadowed, dir on path", paths(other, bin), codes.Shadowed.String(), true, false},
		{"shadowed, dir off path", paths(other), codes.Shadowed.String(), false, true},
		{"not on path", paths(empty), codes.NotOnPath.String(), false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := pathcheck.Check("tk", recorded, tt.path)
			if tt.code == "" {
				if f != nil {
					t.Fatalf("Check() = %+v, want no finding", f)
				}
				return
			}
			if f == nil {
				t.Fatal("Check() found nothing wrong")
			}
			if f.DirOnPath != tt.dirOnPath {
				t.Errorf("DirOnPath = %v, want %v", f.DirOnPath, tt.dirOnPath)
			}
			p := fault.Payload(f.Err())
			if p.Code != tt.code || p.Exit() != fault.ExitConfig {
				t.Fatalf("payload %+v, want %s exit 78", p, tt.code)
			}
			if !strings.Contains(p.Message, "on this environment's PATH") || !strings.Contains(p.Message, recorded) {
				t.Errorf("message %q", p.Message)
			}
			if tt.code == codes.Shadowed.String() && (!strings.Contains(p.Message, filepath.Join(other, "tk")) || !strings.Contains(p.Fix, filepath.Join(other, "tk"))) {
				t.Errorf("SHADOWED must name the other copy in message and fix: %+v", p)
			}
			if got := strings.Contains(p.Fix, shellquote.ExportPath(bin)); got != tt.export {
				t.Errorf("fix %q includes the export line: %v, want %v", p.Fix, got, tt.export)
			}
		})
	}
}

func TestCheckSkipsFileThisUserCannotRun(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can execute a file that has any execute bit")
	}
	t.Parallel()
	root := t.TempDir()
	blocked, bin := filepath.Join(root, "blocked"), filepath.Join(root, "bin")
	if err := os.MkdirAll(blocked, 0o755); err != nil {
		t.Fatal(err)
	}
	// Execute permission for others only. This user owns the file, so a shell skips it.
	if err := os.WriteFile(filepath.Join(blocked, "tk"), []byte("no"), 0o001); err != nil {
		t.Fatal(err)
	}
	recorded := exe(t, bin, "tk", "recorded")
	if f := pathcheck.Check("tk", recorded, paths(blocked, bin)); f != nil {
		t.Fatalf("Check() = %+v, want no finding: the earlier file is not executable by this user", f)
	}
}

func TestFindSkipsNonExecutable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "tk"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if p, ok := pathcheck.Find("tk", dir); ok {
		t.Errorf("Find() = %s for a file without the executable bit", p)
	}
}

// A bin dir not created yet is on PATH when PATH names it.
func TestOnPathMissingDir(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "bin")
	if !pathcheck.OnPath(dir, "/usr/bin:"+dir+"/") {
		t.Errorf("%s not on PATH", dir)
	}
	if pathcheck.OnPath(dir, "/usr/bin") {
		t.Errorf("%s on a PATH without it", dir)
	}
}

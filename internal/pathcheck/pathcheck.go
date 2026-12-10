// Package pathcheck finds which file a command name runs on a PATH and
// compares it with the file p3bot recorded. Locations are compared as files,
// not path strings, so symlinks and repeated PATH entries raise no false
// alarm. A copy later on PATH than the recorded one is harmless and ignored.
package pathcheck

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/shellquote"
)

// Find returns the first executable regular file called name in the
// directories of pathList, as a shell finds a command. Empty and relative
// entries are skipped, so the working directory never counts.
func Find(name, pathList string) (string, bool) {
	for _, dir := range filepath.SplitList(pathList) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if p := filepath.Join(dir, name); Runnable(p) {
			return p, true
		}
	}
	return "", false
}

// Runnable reports whether path is a regular file the current user can
// execute, which is the rule a shell uses when it searches PATH. An execute
// bit that does not apply to this user does not count. For the superuser,
// any execute bit does, as it does for a shell run as root.
func Runnable(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	// X_OK is 1 on Linux and macOS. The syscall package does not name it.
	return syscall.Access(path, 0x1) == nil
}

// SameFile reports whether a and b name one existing file, following
// symlinks.
func SameFile(a, b string) bool {
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}

// OnPath reports whether dir is a directory of pathList, compared as a file,
// or by its cleaned path when it does not exist yet.
func OnPath(dir, pathList string) bool {
	for _, d := range filepath.SplitList(pathList) {
		if filepath.IsAbs(d) && (SameFile(d, dir) || filepath.Clean(d) == filepath.Clean(dir)) {
			return true
		}
	}
	return false
}

// Finding is a recorded binary that PATH does not run.
type Finding struct {
	Tool     string
	Recorded string
	// Found is what PATH runs instead, empty when it finds nothing.
	Found string
	// DirOnPath reports whether the recorded file's directory is on PATH.
	DirOnPath bool
}

// Check compares what pathList runs for tool with the recorded file. It
// returns nil when PATH finds the recorded file, even through a symlink from
// a directory that is not the recorded one.
func Check(tool, recorded, pathList string) *Finding {
	found, ok := Find(tool, pathList)
	if ok && SameFile(found, recorded) {
		return nil
	}
	return &Finding{Tool: tool, Recorded: recorded, Found: found, DirOnPath: OnPath(filepath.Dir(recorded), pathList)}
}

// Err is the finding as a coded error: NOT_ON_PATH when PATH finds nothing,
// otherwise SHADOWED. Both name every path involved.
func (f Finding) Err() error {
	dir := filepath.Dir(f.Recorded)
	details := [][2]string{{"tool", f.Tool}, {"recorded", f.Recorded}}
	if f.Found == "" {
		return codes.NotOnPath.New(
			fmt.Sprintf("%s is installed at %s, but on this environment's PATH no %s is found", f.Tool, f.Recorded, f.Tool),
			"put "+dir+" on PATH in your shell startup file: "+shellquote.ExportPath(dir)).
			WithDetails(details...)
	}
	details = append(details, [2]string{"found", f.Found})
	msg := fmt.Sprintf("on this environment's PATH, %s runs %s, not the recorded %s", f.Tool, f.Found, f.Recorded)
	fix := fmt.Sprintf("remove %s if nothing else needs it, or put %s before %s on PATH", f.Found, dir, filepath.Dir(f.Found))
	if !f.DirOnPath {
		fix = fmt.Sprintf("put %s first on PATH in your shell startup file: %s; or remove %s if nothing else needs it",
			dir, shellquote.ExportPath(dir), f.Found)
	}
	return codes.Shadowed.New(msg, fix).WithDetails(details...)
}

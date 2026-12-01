// Package gotooltest provides a fake go command for tests, so nothing under
// test reaches the real toolchain or the network.
package gotooltest

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Response is what the fake go does when run.
type Response struct {
	Stdout string
	Stderr string
	Exit   int
	// Hang makes go start a child process that holds its output open, as git
	// does under go, and block on it until killed. See Go.Child.
	Hang bool
}

// Go is a fake go command in a directory of its own.
type Go struct {
	// BinDir holds the fake go. Put it on PATH.
	BinDir string
	rec    string
}

// New writes a fake go that records each run and answers with r.
func New(t testing.TB, r Response) *Go {
	t.Helper()
	g := &Go{BinDir: t.TempDir(), rec: t.TempDir()}
	write(t, filepath.Join(g.rec, "stdout"), r.Stdout, 0o644)
	write(t, filepath.Join(g.rec, "stderr"), r.Stderr, 0o644)
	hang := ""
	if r.Hang {
		// The rename means a reader never sees a partly written pid.
		hang = `sleep 600 &
echo $! > "$rec/child.tmp"
mv "$rec/child.tmp" "$rec/child"
wait
`
	}
	script := fmt.Sprintf(`#!/bin/sh
rec='%s'
env > "$rec/env"
printf '%%s\n' "$@" > "$rec/args"
pwd > "$rec/wd"
ls -A > "$rec/wd-entries"
%scat "$rec/stdout"
cat "$rec/stderr" >&2
exit %d
`, g.rec, hang, r.Exit)
	// A child forked while the script is open for writing keeps that
	// descriptor until it execs, and running the script then fails with
	// "text file busy". Holding ForkLock keeps forks out of the window.
	syscall.ForkLock.Lock()
	err := os.WriteFile(filepath.Join(g.BinDir, "go"), []byte(script), 0o755)
	syscall.ForkLock.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// Path is a PATH value with the fake go first, then the system directories
// its script needs.
func (g *Go) Path() string {
	return strings.Join([]string{g.BinDir, "/usr/bin", "/bin"}, string(os.PathListSeparator))
}

// Call is what the last run of the fake go saw.
type Call struct {
	Args []string
	// Env maps each variable to its value. Dup lists variables set twice.
	Env map[string]string
	Dup []string
	// Dir is the working directory, and DirEntries what it held.
	Dir        string
	DirEntries []string
}

// Last returns the most recent run, failing the test if go never ran.
func (g *Go) Last(t testing.TB) Call {
	t.Helper()
	c := Call{Env: map[string]string{}}
	c.Args = lines(t, read(t, filepath.Join(g.rec, "args")))
	c.Dir = strings.TrimSpace(read(t, filepath.Join(g.rec, "wd")))
	c.DirEntries = lines(t, read(t, filepath.Join(g.rec, "wd-entries")))
	for _, kv := range lines(t, read(t, filepath.Join(g.rec, "env"))) {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if _, seen := c.Env[k]; seen {
			c.Dup = append(c.Dup, k)
		}
		c.Env[k] = v
	}
	return c
}

// Child returns the process ID of the child a hanging fake go started, and
// false when it has not started one.
func (g *Go) Child() (int, bool) {
	b, err := os.ReadFile(filepath.Join(g.rec, "child"))
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return pid, err == nil
}

// Ran reports whether the fake go has run.
func (g *Go) Ran() bool {
	_, err := os.Stat(filepath.Join(g.rec, "args"))
	return err == nil
}

func write(t testing.TB, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func read(t testing.TB, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("fake go did not run: %v", err)
	}
	return string(b)
}

func lines(t testing.TB, s string) []string {
	t.Helper()
	var out []string
	sc := bufio.NewScanner(bytes.NewReader([]byte(s)))
	for sc.Scan() {
		out = append(out, sc.Text())
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

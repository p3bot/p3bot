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
	// Files are copied into $GOBIN, by name and executable, when Exit is 0,
	// as go install writes binaries.
	Files map[string][]byte
}

// Rule answers the go commands whose first argument is Cmd and whose
// arguments name Module, as module@query or as a package path inside it.
type Rule struct {
	Cmd    string
	Module string
	Response
}

// Go is a fake go command in a directory of its own.
type Go struct {
	// BinDir holds the fake go. Put it on PATH.
	BinDir string
	rec    string
	rules  []Rule
}

// script records each run, then answers from the first rule that matches,
// or from the default response.
// It records the caller's environment before setting its own PATH, so the
// caller's PATH need hold nothing but the fake go.
const script = `#!/bin/sh
rec='%s'
/usr/bin/env > "$rec/env"
PATH=/usr/bin:/bin
printf '%%s\n' "$@" > "$rec/args"
printf '%%s\n' "$*" >> "$rec/calls"
pwd > "$rec/wd"
ls -A > "$rec/wd-entries"
r="$rec/default"
for d in "$rec"/rules/*; do
	[ -d "$d" ] || continue
	[ "$1" = "$(cat "$d/cmd")" ] || continue
	mod=$(cat "$d/module")
	for a in "$@"; do
		case "$a" in "$mod"@*|"$mod"/*) r=$d; break 2;; esac
	done
done
if [ -f "$r/hang" ]; then
	sleep 600 &
	echo $! > "$rec/child.tmp"
	mv "$rec/child.tmp" "$rec/child"
	wait
fi
cat "$r/stdout"
cat "$r/stderr" >&2
code=$(cat "$r/exit")
if [ "$code" = 0 ]; then
	for f in "$r"/files/*; do
		[ -f "$f" ] || continue
		cp "$f" "$GOBIN/" && chmod 755 "$GOBIN/${f##*/}" || exit 1
	done
fi
exit "$code"
`

// New writes a fake go that records each run and answers every command
// with r.
func New(t testing.TB, r Response) *Go {
	t.Helper()
	return NewRules(t, r)
}

// NewRules writes a fake go that answers from the first matching rule, and
// with fallback when none matches.
func NewRules(t testing.TB, fallback Response, rules ...Rule) *Go {
	t.Helper()
	g := &Go{BinDir: t.TempDir(), rec: t.TempDir()}
	writeResponse(t, filepath.Join(g.rec, "default"), fallback)
	for _, r := range rules {
		g.Answer(t, r)
	}
	// A child forked while the script is open for writing keeps that
	// descriptor until it execs, and running the script then fails with
	// "text file busy". Holding ForkLock keeps forks out of the window.
	syscall.ForkLock.Lock()
	err := os.WriteFile(filepath.Join(g.BinDir, "go"), fmt.Appendf(nil, script, g.rec), 0o755)
	syscall.ForkLock.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// Answer sets the response of the rule for r's Cmd and Module, adding the
// rule after the others when there is none yet.
func (g *Go) Answer(t testing.TB, r Rule) {
	t.Helper()
	i := len(g.rules)
	for j, existing := range g.rules {
		if existing.Cmd == r.Cmd && existing.Module == r.Module {
			i = j
		}
	}
	if i == len(g.rules) {
		g.rules = append(g.rules, r)
	} else {
		g.rules[i] = r
	}
	dir := filepath.Join(g.rec, "rules", fmt.Sprintf("%03d", i))
	write(t, filepath.Join(dir, "cmd"), r.Cmd)
	write(t, filepath.Join(dir, "module"), r.Module)
	writeResponse(t, dir, r.Response)
}

func writeResponse(t testing.TB, dir string, r Response) {
	t.Helper()
	if err := os.RemoveAll(filepath.Join(dir, "files")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "stdout"), r.Stdout)
	write(t, filepath.Join(dir, "stderr"), r.Stderr)
	write(t, filepath.Join(dir, "exit"), strconv.Itoa(r.Exit))
	if r.Hang {
		write(t, filepath.Join(dir, "hang"), "")
	} else if err := os.Remove(filepath.Join(dir, "hang")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for name, content := range r.Files {
		write(t, filepath.Join(dir, "files", name), string(content))
	}
}

// Path is a PATH value with the fake go first, then the system directories.
// The fake needs only its own directory on PATH.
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

// Calls returns the arguments of every run so far, oldest first, each
// joined by spaces.
func (g *Go) Calls(t testing.TB) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(g.rec, "calls"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return lines(t, string(b))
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

func write(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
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

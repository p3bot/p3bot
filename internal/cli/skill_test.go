package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"
	"github.com/spf13/cobra"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/config"
	"github.com/p3bot/p3bot/internal/index"
)

// skillEnv is an isolated run whose PATH holds a claude binary, so
// claude-code is the one installed agent with a skills concept.
func skillEnv(t *testing.T) map[string]string {
	t.Helper()
	env := testEnv(t, nil)
	agents := filepath.Join(t.TempDir(), "agents")
	writeFile(t, filepath.Join(agents, "claude"), []byte("#!/bin/sh\n"))
	env["PATH"] = agents
	env["PWD"] = t.TempDir()
	return env
}

func TestSkillPrints(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"skill"}, {"skills"}} {
		r := runCLI(t, args...)
		if r.err != nil || r.stdout != skillText || r.stderr != "" {
			t.Errorf("%v: err %v stderr %q stdout starts %q", args, r.err, r.stderr, r.stdout[:min(len(r.stdout), 40)])
		}
	}
}

// p3bot skill needs no configuration; its subcommands resolve it.
func TestSkillIgnoresConfig(t *testing.T) {
	t.Parallel()
	env := skillEnv(t)
	env["P3BOT_BIN_DIR"] = "relative"
	env["P3BOT_DEBUG"] = "bogus"
	writeConfigFile(t, env, "bin_dir: 3")
	if r := runWith(t, env, nil, "skill"); r.exit != 0 || r.stdout != skillText {
		t.Errorf("skill with broken config: exit %d stderr %q", r.exit, r.stderr)
	}
	for _, args := range [][]string{{"skill", "install"}, {"skill", "list"}, {"skill", "uninstall"}} {
		if r := runWith(t, env, nil, args...); r.exit != fault.ExitConfig || !strings.Contains(r.stderr, fault.CodeConfigInvalid.String()) {
			t.Errorf("%v with broken config: exit %d stderr %q", args, r.exit, r.stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(env["HOME"], ".claude")); !os.IsNotExist(err) {
		t.Errorf("a skill was written under a broken config: %v", err)
	}
}

func TestSkillJSONRefused(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"skill"}, {"skill", "install"}, {"skill", "list"}, {"skill", "uninstall"}, {"completion", "bash"}} {
		env := skillEnv(t)
		// The usage error outranks a malformed environment variable.
		env["P3BOT_DEBUG"] = "bogus"
		r := runWith(t, env, nil, append(args, "--json")...)
		e := requireErrorEnvelope(t, r, fault.CodeInvalidArgument.String())
		if !strings.Contains(e.Error.Message, "no JSON output") {
			t.Errorf("%v: message %q", args, e.Error.Message)
		}
		if _, err := os.Stat(filepath.Join(env["HOME"], ".claude")); !os.IsNotExist(err) {
			t.Errorf("%v --json wrote a skill: %v", args, err)
		}
	}
}

func TestSkillLifecycle(t *testing.T) {
	t.Parallel()
	env := skillEnv(t)
	dir := filepath.Join(env["HOME"], ".claude", "skills", "p3bot")
	path := filepath.Join(dir, "SKILL.md")

	r := runWith(t, env, nil, "skill", "list")
	if r.exit != 0 || r.stdout != "" || !strings.Contains(r.stderr, "Hint: p3bot's skill is not installed at the global skills roots: p3bot skill install\n") {
		t.Errorf("empty list: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}

	r = runWith(t, env, nil, "skill", "install")
	if r.exit != 0 || r.stdout != path+"\n" {
		t.Fatalf("install: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != skillText {
		t.Errorf("installed copy differs from the embedded skill: %v", err)
	}
	if r = runWith(t, env, nil, "skill", "install"); r.exit != 0 || r.stdout != path+"\n" {
		t.Errorf("reinstall: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}

	r = runWith(t, env, nil, "skill", "list")
	if r.exit != 0 || r.stdout != path+"\tclaude-code\n" {
		t.Errorf("list: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}

	r = runWith(t, env, nil, "skill", "uninstall")
	if r.exit != 0 || r.stdout != "removed\t"+dir+"\n" {
		t.Errorf("uninstall: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
	if r = runWith(t, env, nil, "skill", "uninstall"); r.exit != 0 || r.stdout != "absent\t"+dir+"\n" {
		t.Errorf("uninstall again: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}

	r = runWith(t, env, nil, "skill", "install", "--local")
	if r.exit != 0 || !strings.HasPrefix(r.stdout, env["PWD"]+string(os.PathSeparator)) || strings.Count(r.stdout, "\n") != 1 {
		t.Errorf("install --local: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
	if r = runWith(t, env, nil, "skill", "list"); r.stdout != "" {
		t.Errorf("a local copy is listed globally: %q", r.stdout)
	}
	if r = runWith(t, env, nil, "skill", "list", "--local"); r.stdout == "" {
		t.Errorf("list --local: stdout %q stderr %q", r.stdout, r.stderr)
	}
}

// A copy whose agent is not found here is still listed and removed, and one
// unreadable root hides no other copy.
func TestSkillCopyWithoutInstalledAgent(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	env := skillEnv(t)
	dir := filepath.Join(env["HOME"], ".kiro", "skills", "p3bot")
	path := filepath.Join(dir, "SKILL.md")
	if r := runWith(t, env, nil, "skill", "install", "kiro"); r.exit != 0 || r.stdout != path+"\n" {
		t.Fatalf("install: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
	if r := runWith(t, env, nil, "skill", "list"); r.exit != 0 || r.stdout != path+"\t\n" {
		t.Errorf("list: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}

	blocked := filepath.Join(env["HOME"], ".codex")
	if err := os.Mkdir(blocked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o755) })
	r := runWith(t, env, nil, "skill", "list")
	if r.exit != fault.ExitPermission || r.stdout != path+"\t\n" || !strings.Contains(r.stderr, blocked) || !strings.Contains(r.stderr, "Code: PERMISSION_DENIED") || strings.Contains(r.stderr, "is not installed at") {
		t.Errorf("list past an unreadable root: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
	if err := os.Chmod(blocked, 0o755); err != nil {
		t.Fatal(err)
	}

	want := "absent\t" + filepath.Join(env["HOME"], ".claude", "skills", "p3bot") + "\nremoved\t" + dir + "\n"
	if r := runWith(t, env, nil, "skill", "uninstall"); r.exit != 0 || r.stdout != want {
		t.Errorf("uninstall: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
}

func TestSkillErrors(t *testing.T) {
	t.Parallel()
	env := skillEnv(t)
	r := runWith(t, env, nil, "skill", "install", "nobody")
	if r.exit != fault.ExitUsage || !strings.Contains(r.stderr, "AGENT_UNKNOWN") || !strings.Contains(r.stderr, "claude-code") {
		t.Errorf("unknown agent: exit %d stderr %q", r.exit, r.stderr)
	}

	foreign := filepath.Join(env["HOME"], ".claude", "skills", "p3bot", "SKILL.md")
	writeFile(t, foreign, []byte("---\nname: other\ndescription: x\n---\n"))
	r = runWith(t, env, nil, "skill", "install")
	if r.exit != fault.ExitConflict || !strings.Contains(r.stderr, fault.CodeConflict.String()) || !strings.Contains(r.stderr, foreign) {
		t.Errorf("foreign copy: exit %d stderr %q", r.exit, r.stderr)
	}
	r = runWith(t, env, nil, "skill", "uninstall")
	if r.exit != 0 || !strings.HasPrefix(r.stdout, "kept\t"+filepath.Dir(foreign)+"\t") {
		t.Errorf("uninstall foreign: exit %d stdout %q", r.exit, r.stdout)
	}
	if b, err := os.ReadFile(foreign); err != nil || !strings.Contains(string(b), "name: other") {
		t.Errorf("foreign copy changed: %v", err)
	}

	delete(env, "PWD")
	r = runWith(t, env, nil, "skill", "install", "--local")
	if r.exit != fault.ExitUsage || !strings.Contains(r.stderr, "NO_SKILLS_ROOT") {
		t.Errorf("unknown working directory: exit %d stderr %q", r.exit, r.stderr)
	}
}

// A p3bot other than the recorded one changes no skill copy, and may
// still list them.
func TestSkillStray(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.selfRecord(filepath.Join(h.bin, "p3bot"))
	h.exe = filepath.Join(h.root, "gopath", "bin", "p3bot")
	writeFile(t, h.exe, []byte("stray"))
	agents := filepath.Join(h.root, "agents")
	writeFile(t, filepath.Join(agents, "claude"), []byte("#!/bin/sh\n"))
	h.setPath(h.bin, agents)

	for _, args := range [][]string{{"skill", "install"}, {"skill", "uninstall"}} {
		r := h.run(args...)
		if r.exit != 78 || !strings.Contains(r.stderr, codes.Shadowed.String()) || r.stdout != "" {
			t.Errorf("%v: exit %d stdout %q stderr %q", args, r.exit, r.stdout, r.stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(h.env["HOME"], ".claude")); !os.IsNotExist(err) {
		t.Errorf("the stray copy wrote a skill: %v", err)
	}
	r := h.run("skill", "list")
	if r.exit != 0 || !strings.Contains(r.stderr, "Warning: this p3bot is "+h.exe) {
		t.Errorf("skill list: exit %d stderr %q", r.exit, r.stderr)
	}
}

// Running the recorded p3bot while PATH finds another: the skill work
// finishes, then the run reports SHADOWED.
func TestSkillShadowedAfterWork(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.exe = filepath.Join(h.bin, "p3bot")
	h.selfRecord(h.exe)
	stray := filepath.Join(h.root, "stray")
	writeFile(t, filepath.Join(stray, "p3bot"), []byte("stray"))
	agents := filepath.Join(h.root, "agents")
	writeFile(t, filepath.Join(agents, "claude"), []byte("#!/bin/sh\n"))
	h.setPath(stray, h.bin, agents)
	dir := filepath.Join(h.env["HOME"], ".claude", "skills", "p3bot")

	r := h.run("skill", "install")
	if r.exit != 78 || r.stdout != filepath.Join(dir, "SKILL.md")+"\n" || !strings.Contains(r.stderr, codes.Shadowed.String()) {
		t.Errorf("install: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
	r = h.run("skill", "uninstall")
	if r.exit != 78 || r.stdout != "removed\t"+dir+"\n" || !strings.Contains(r.stderr, codes.Shadowed.String()) {
		t.Errorf("uninstall: exit %d stdout %q stderr %q", r.exit, r.stdout, r.stderr)
	}
}

var (
	catalogueWord = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	catalogueFlag = regexp.MustCompile(`--[a-z][a-z0-9-]*`)
)

// skillCatalogue returns the lines of the Commands block in SKILL.md.
func skillCatalogue(t *testing.T, text string) []string {
	t.Helper()
	_, rest, ok := strings.Cut(text, "\n## Commands\n\n```\n")
	if !ok {
		t.Fatal("SKILL.md has no Commands code block")
	}
	block, _, ok := strings.Cut(rest, "\n```\n")
	if !ok {
		t.Fatal("SKILL.md's Commands block is not closed")
	}
	return strings.Split(block, "\n")
}

// catalogueProblems compares catalogue lines with the command tree. Each
// line names a command by its leading words, which must be canonical
// names, and its flags must exist. Every runnable, visible command but
// completion and help needs a line.
func catalogueProblems(root *cobra.Command, catalogue []string) []string {
	var problems []string
	covered := map[*cobra.Command]bool{}
	for _, line := range catalogue {
		code, _, _ := strings.Cut(line, "#")
		fields := strings.Fields(code)
		if len(fields) == 0 {
			continue
		}
		if fields[0] != root.Name() {
			problems = append(problems, "line does not start with "+root.Name()+": "+line)
			continue
		}
		cmd, i := root, 1
		for ; i < len(fields) && catalogueWord.MatchString(fields[i]) && cmd != nil; i++ {
			word := fields[i]
			next := cmd
			cmd = nil
			for _, sub := range next.Commands() {
				switch {
				case sub.Name() == word:
					cmd = sub
				case sub.HasAlias(word):
					problems = append(problems, "line names the alias "+word+" of "+sub.CommandPath()+": "+line)
				}
			}
			if cmd == nil && !slices.ContainsFunc(next.Commands(), func(c *cobra.Command) bool { return c.HasAlias(word) }) {
				problems = append(problems, "line names a command the tree does not define: "+line)
			}
		}
		if cmd == nil {
			continue
		}
		covered[cmd] = true
		for _, f := range catalogueFlag.FindAllString(strings.Join(fields[i:], " "), -1) {
			name := strings.TrimPrefix(f, "--")
			if cmd.Flags().Lookup(name) == nil && cmd.InheritedFlags().Lookup(name) == nil {
				problems = append(problems, cmd.CommandPath()+" has no flag "+f+": "+line)
			}
		}
	}
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Hidden || c.Name() == "completion" || c.Name() == "help" {
			return
		}
		if c.Runnable() && !covered[c] {
			problems = append(problems, "no line for "+c.CommandPath())
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(root)
	return problems
}

func TestSkillCatalogueMatchesTree(t *testing.T) {
	t.Parallel()
	if _, err := p3botSkill(); err != nil {
		t.Fatalf("SKILL.md is not a valid p3bot skill: %v", err)
	}
	for _, p := range catalogueProblems(newApp(system{}).newRoot(), skillCatalogue(t, skillText)) {
		t.Error(p)
	}
}

// The comparison itself fails on each kind of drift.
func TestCatalogueProblems(t *testing.T) {
	t.Parallel()
	good := skillCatalogue(t, skillText)
	without := func(prefix string) []string {
		return slices.DeleteFunc(slices.Clone(good), func(l string) bool { return strings.HasPrefix(l, prefix) })
	}
	tests := []struct {
		name      string
		catalogue []string
		want      string
	}{
		{"missing command", without("p3bot doctor"), "no line for p3bot doctor"},
		{"missing root", slices.DeleteFunc(slices.Clone(good), func(l string) bool { return strings.TrimSpace(strings.Split(l, "#")[0]) == "p3bot" }), "no line for p3bot"},
		{"alias", append(slices.Clone(good), "p3bot ls"), "alias ls"},
		{"undefined command", append(slices.Clone(good), "p3bot frobnicate <tool>"), "does not define"},
		{"undefined flag", append(slices.Clone(good), "p3bot list [--bogus]"), "has no flag --bogus"},
	}
	root := newApp(system{}).newRoot()
	for _, tt := range tests {
		problems := catalogueProblems(root, tt.catalogue)
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tt.want) }) {
			t.Errorf("%s: problems %q, want one containing %q", tt.name, problems, tt.want)
		}
	}
}

// The skill's description names every managed tool, because an agent
// decides from the description alone whether "install snag" needs it.
func TestSkillDescriptionNamesTools(t *testing.T) {
	t.Parallel()
	_, rest, _ := strings.Cut(skillText, "---\n")
	front, _, ok := strings.Cut(rest, "\n---\n")
	_, desc, found := strings.Cut(front, "\ndescription:")
	if !ok || !found {
		t.Fatal("SKILL.md has no frontmatter description")
	}
	for _, name := range index.Names() {
		if name == config.Name {
			continue
		}
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(desc) {
			t.Errorf("the description does not name %s", name)
		}
	}
}

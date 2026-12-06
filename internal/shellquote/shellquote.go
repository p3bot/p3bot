// Package shellquote renders values for the shell commands p3bot prints in
// fixes, so a path with spaces or quotes can be pasted as shown.
package shellquote

import "strings"

// Word returns s as one POSIX shell word: unchanged when it holds only
// characters the shell never interprets, otherwise single-quoted.
func Word(s string) string {
	if s != "" && strings.IndexFunc(s, unsafe) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Join returns words as one shell command line, each quoted by Word.
func Join(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = Word(w)
	}
	return strings.Join(quoted, " ")
}

// ExportPath returns the line that puts dir first on PATH. dir sits inside
// double quotes so the line keeps $PATH expandable.
func ExportPath(dir string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`")
	return `export PATH="` + r.Replace(dir) + `:$PATH"`
}

func unsafe(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return false
	}
	return !strings.ContainsRune("_@%+=:,./-", r)
}

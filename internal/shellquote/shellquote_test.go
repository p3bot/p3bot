package shellquote_test

import (
	"testing"

	"github.com/p3bot/p3bot/internal/shellquote"
)

func TestWord(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"/home/u/.local/bin":   "/home/u/.local/bin",
		"/home/u/my bin":       "'/home/u/my bin'",
		"/home/u/it's":         `'/home/u/it'\''s'`,
		"":                     "''",
		"GOBIN=/home/u/bin":    "GOBIN=/home/u/bin",
		"/home/u/$HOME/bin":    "'/home/u/$HOME/bin'",
		"/home/u/~user/bin":    "'/home/u/~user/bin'",
		"/home/u/b\"in\\x`y`z": "'/home/u/b\"in\\x`y`z'",
	}
	for in, want := range tests {
		if got := shellquote.Word(in); got != want {
			t.Errorf("Word(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestExportPath(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"/home/u/.local/bin": `export PATH="/home/u/.local/bin:$PATH"`,
		"/home/u/my bin":     `export PATH="/home/u/my bin:$PATH"`,
		`/a"$b` + "`c`\\d":   `export PATH="/a\"\$b` + "\\`c\\`" + `\\d:$PATH"`,
	}
	for in, want := range tests {
		if got := shellquote.ExportPath(in); got != want {
			t.Errorf("ExportPath(%q) = %s, want %s", in, got, want)
		}
	}
}

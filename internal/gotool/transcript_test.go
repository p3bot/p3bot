package gotool

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
)

// wantExcerpt is the excerpt of s built from its whole lines, the oracle for
// the streaming transcript: each end takes lines while they fit, and a raw
// excerptSide bytes only when its first line alone is too long.
func wantExcerpt(s string) string {
	s = strings.Trim(s, " \t\n\v\f\r")
	if len(s) <= 2*excerptSide {
		return s
	}
	lines := strings.Split(s, "\n")
	fit := func(lines []string) int {
		n, size := 0, -1
		for _, l := range lines {
			if size+1+len(l) > excerptSide {
				break
			}
			n, size = n+1, size+1+len(l)
		}
		return n
	}
	head := strings.Join(lines[:fit(lines)], "\n")
	if head == "" {
		head = s[:excerptSide]
	}
	reversed := slices.Clone(lines)
	slices.Reverse(reversed)
	tail := strings.Join(lines[len(lines)-fit(reversed):], "\n")
	if tail == "" {
		tail = s[len(s)-excerptSide:]
	}
	return fmt.Sprintf("%s\n... %d bytes elided ...\n%s", head, len(s)-len(head)-len(tail), tail)
}

// lines is n lines of the given lengths, each made of its own letter, so a
// cut in the wrong place shows.
func lines(lengths ...int) string {
	var b strings.Builder
	for i, n := range lengths {
		b.WriteString(strings.Repeat(string(rune('a'+i%26)), n))
		b.WriteByte('\n')
	}
	return b.String()
}

var excerptCases = map[string]string{
	"empty":                        "",
	"space only":                   " \n\t\n ",
	"short":                        "go: a short failure\n",
	"padded":                       "\n\n  go: padded  \n\t\n",
	"one line under one side":      strings.Repeat("x", excerptSide-1),
	"one line of one side":         strings.Repeat("x", excerptSide),
	"one line between sides":       strings.Repeat("x", excerptSide+3000),
	"one line of both sides":       strings.Repeat("x", 2*excerptSide),
	"both sides and a newline":     strings.Repeat("x", 2*excerptSide) + "\n",
	"both sides and much space":    strings.Repeat("x", 2*excerptSide) + strings.Repeat(" \n", excerptSide),
	"one line over both sides":     "START" + strings.Repeat("x", 2*excerptSide) + "END",
	"many lines":                   lines(100, 3000, 5000, 200, 7000, 1, 4000, 90, 6000),
	"head line longer than a side": lines(excerptSide+10, 50, 9000, 60, 70),
	"tail line longer than a side": lines(40, 9000, 60, excerptSide+10),
	"header then a long line":      "# example.com/bad\nSTART" + strings.Repeat("y", 1<<20) + "END",
	"long space inside":            "start\n" + strings.Repeat(" ", 3*excerptSide) + "\nend",
	"lines ending at the cut":      lines(excerptSide-1, 100, excerptSide-1),
	"ends cut on line breaks":      lines(100, excerptSide-101, 10000, 100, excerptSide-101),
	"ends one byte off the breaks": lines(100, excerptSide-100, 10000, 100, excerptSide-100),
	"first line of exactly a side": lines(excerptSide, 10000, excerptSide),
}

func TestTranscriptExcerpt(t *testing.T) {
	t.Parallel()
	for name, text := range excerptCases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := wantExcerpt(text)
			if got := scanText(text).text.excerpt(); got != want {
				t.Fatalf("excerpt differs from the whole-text excerpt:\n got %.200q\nwant %.200q", got, want)
			}
			rng := rand.New(rand.NewPCG(1, uint64(len(text))))
			var tr transcript
			for rest := text; rest != ""; {
				n := min(len(rest), 1+rng.IntN(3*excerptSide))
				if rng.IntN(4) == 0 {
					n = min(len(rest), 1+rng.IntN(3))
				}
				if w, err := tr.Write([]byte(rest[:n])); w != n || err != nil {
					t.Fatalf("Write() = %d, %v; want %d, nil", w, err, n)
				}
				rest = rest[n:]
			}
			if got := tr.finish().text.excerpt(); got != want {
				t.Fatalf("chunked excerpt differs:\n got %.200q\nwant %.200q", got, want)
			}
		})
	}
}

func TestJoinTextExcerpt(t *testing.T) {
	t.Parallel()
	sides := map[string]string{
		"empty":       "",
		"short":       "go: example.com/new@v1.0.0: short\n",
		"one side":    strings.Repeat("e", excerptSide),
		"long lines":  lines(3000, 6000, 4000, 7000, 2000),
		"long line":   "START" + strings.Repeat("z", 3*excerptSide) + "END",
		"near a side": lines(excerptSide - 200),
	}
	for an, a := range sides {
		for bn, b := range sides {
			t.Run(an+" then "+bn, func(t *testing.T) {
				t.Parallel()
				var parts []string
				for _, s := range []string{a, b} {
					if s = strings.TrimSpace(s); s != "" {
						parts = append(parts, s)
					}
				}
				want := wantExcerpt(strings.Join(parts, "\n"))
				if got := joinText(scanText(a), scanText(b)).text.excerpt(); got != want {
					t.Fatalf("joined excerpt differs:\n got %.300q\nwant %.300q", got, want)
				}
			})
		}
	}
}

func TestTranscriptMemoryIsBounded(t *testing.T) {
	t.Parallel()
	var tr transcript
	for _, chunk := range []string{
		strings.Repeat("a", 2<<20),
		strings.Repeat(" ", 2<<20),
		strings.Repeat("compiler output\n", 1<<16),
	} {
		_, _ = tr.Write([]byte(chunk))
	}
	tr.finish()
	for name, b := range map[string]struct{ held, limit int }{
		"head":  {cap(tr.head), endHeld},
		"tail":  {cap(tr.tail), endHeld},
		"space": {cap(tr.space), endHeld},
		"line":  {cap(tr.line), lineMax},
	} {
		if b.held > b.limit {
			t.Errorf("%s holds %d bytes, over its bound of %d", name, b.held, b.limit)
		}
	}
}

func TestTranscriptLineChecks(t *testing.T) {
	t.Parallel()
	network := "dial tcp: lookup proxy.golang.org: no such host"
	tests := []struct {
		name, stderr string
		code         string
	}{
		{"network phrase early in a long line", network + strings.Repeat(" padding", 2*lineMax) + "\n", fault.CodeUpstreamError.String()},
		{"network phrase past the checked part", strings.Repeat("p", lineMax) + network + "\n# example.com/bad\n", codes.BuildFailed.String()},
		{"build header with no newline", "go: downloading example.com/bad v1.0.0\n# example.com/bad", codes.BuildFailed.String()},
		{"rule after a long line", strings.Repeat("q", 3*lineMax) + "\n" + fixDNS, fault.CodeUpstreamError.String()},
		{"padded build header", "\n\t # example.com/bad\nmain.go:1: bad\n", codes.BuildFailed.String()},
		{"build header with trailing space last", "main.go:1: bad\n# example.com/bad  \n\n", codes.BuildFailed.String()},
		{"build header with trailing space and no newline", "main.go:1: bad\n# example.com/bad \t", codes.BuildFailed.String()},
		{"build header with trailing space before more text", "# example.com/bad  \nmain.go:1: bad\n", fault.CodeUnknown.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := fault.Payload(classifyFixture("example.com/bad@v1.0.0", "", tt.stderr))
			if p.Code != tt.code || p.Message == "" || p.Fix == "" {
				t.Errorf("payload %+v, want %s with a message and fix", p, tt.code)
			}
		})
	}
}

func TestJoinTextEvidence(t *testing.T) {
	t.Parallel()
	pinned := scanText(fixTooOldPinned)
	auto := scanText(fixSwitch404)
	if got := joinText(pinned, auto).ev; len(got.tooOldMatch) != 3 || got.tooOldMatch[2] != "go1.27.1" || got.switchLine == "" {
		t.Errorf("Error field then stderr = %+v, want the Error field's match and stderr's switch line", got)
	}
	if got := joinText(auto, pinned).ev; len(got.tooOldMatch) != 3 || got.tooOldMatch[2] != "" {
		t.Errorf("first match = %q, want the earlier side's", got.tooOldMatch)
	}
	if got := joinText(scanText(""), auto).ev; got.tooOldMatch == nil || got.switchLine != auto.ev.switchLine {
		t.Errorf("empty Error field changed stderr's evidence: %+v", got)
	}
	if got := joinText(scanText(fixProxy429), scanText(fixRefused)).ev; !got.rateLimited || !got.network {
		t.Errorf("seen flags not combined: %+v", got)
	}
}

func TestStdoutBuffer(t *testing.T) {
	t.Parallel()
	var s stdoutBuffer
	chunk := []byte(strings.Repeat("s", 64<<10))
	for range stdoutMax / len(chunk) {
		_, _ = s.Write(chunk)
	}
	if s.over || len(s.b) != stdoutMax {
		t.Fatalf("at the cap: over %v, kept %d", s.over, len(s.b))
	}
	if n, err := s.Write([]byte("x")); n != 1 || err != nil {
		t.Fatalf("Write() past the cap = %d, %v", n, err)
	}
	if !s.over || s.b != nil {
		t.Errorf("past the cap: over %v, kept %d", s.over, len(s.b))
	}
}

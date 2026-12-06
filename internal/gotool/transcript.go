package gotool

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
)

// Bounds on what one go command's output may hold in memory.
const (
	// excerptSide is how much of each end of go's text a message keeps.
	excerptSide = 8 << 10
	// endHeld is what is held of each end: one byte past excerptSide shows
	// whether the cut falls on a line break.
	endHeld = excerptSide + 1
	// lineMax is how much of one line is checked against the rules.
	lineMax = 8 << 10
	// stdoutMax is the most stdout kept for parsing.
	stdoutMax = 1 << 20
)

// transcript is one stream of go's text, read as it is written: each line is
// checked against the rules, and only the two ends of the text are kept. The
// text is trimmed of ASCII space at both ends, as go's messages are.
type transcript struct {
	started bool
	line    []byte
	head    []byte
	tail    []byte
	// space is the end of the latest run of space, held back from tail until
	// text follows it; spaceN counts the whole run.
	space  []byte
	spaceN int
	// n counts the bytes of text up to the end of tail.
	n  int
	ev evidence
}

// Write never fails, so go is never stopped by a broken pipe.
func (t *transcript) Write(p []byte) (int, error) {
	written := len(p)
	if !t.started {
		i := firstNonSpace(p)
		if i < 0 {
			return written, nil
		}
		p, t.started = p[i:], true
	}
	if room := endHeld - len(t.head); room > 0 {
		t.head = append(alloc(t.head, endHeld), p[:min(room, len(p))]...)
	}
	t.scan(p)
	if k := lastNonSpace(p); k >= 0 {
		t.tail = keepLast(t.tail, t.space)
		t.tail = keepLast(t.tail, p[:k+1])
		t.n += t.spaceN + k + 1
		t.space, t.spaceN = t.space[:0], 0
		p = p[k+1:]
	}
	t.space = keepLast(t.space, p)
	t.spaceN += len(p)
	return written, nil
}

// scan checks each complete line, and keeps the first lineMax bytes of the
// line still being written.
func (t *transcript) scan(p []byte) {
	for len(p) > 0 {
		end := bytes.IndexByte(p, '\n')
		part := p
		if end >= 0 {
			part = p[:end]
		}
		if room := lineMax - len(t.line); room > 0 {
			t.line = append(alloc(t.line, lineMax), part[:min(room, len(part))]...)
		}
		if end < 0 {
			return
		}
		t.ev.check(string(t.line))
		t.line = t.line[:0]
		p = p[end+1:]
	}
}

// finish checks a final line that had no newline and returns what the
// stream said.
func (t *transcript) finish() goText {
	if len(t.line) > 0 {
		t.ev.check(string(t.line))
		t.line = t.line[:0]
	}
	// The rules read the trimmed text, whose last line differs from the one
	// already checked only by its trailing space; tail holds it trimmed.
	if i := bytes.LastIndexByte(t.tail, '\n'); i >= 0 || t.n <= len(t.tail) {
		last := t.tail[i+1:]
		t.ev.check(string(last[:min(len(last), lineMax)]))
	}
	return goText{ev: t.ev, text: span{head: t.head[:min(len(t.head), t.n)], tail: t.tail, n: t.n}}
}

// scanText reads s as go's text.
func scanText(s string) goText {
	var t transcript
	_, _ = io.WriteString(&t, s)
	return t.finish()
}

// goText is what one or more streams of go's text said: the evidence the
// rules found, and the ends of the text for a message.
type goText struct {
	ev   evidence
	text span
}

// joinText combines a and then b, as if b had been written after a on a new
// line.
func joinText(a, b goText) goText {
	return goText{ev: a.ev.then(b.ev), text: a.text.join(b.text)}
}

// span is a text known by its length and its two ends.
type span struct {
	// head and tail are the first and the last min(n, endHeld) bytes.
	head, tail []byte
	n          int
}

// join is s, a newline, then b, with either left out when empty.
func (s span) join(b span) span {
	if s.n == 0 {
		return b
	}
	if b.n == 0 {
		return s
	}
	j := span{head: s.head, tail: b.tail, n: s.n + 1 + b.n}
	if s.n < endHeld {
		h := append(append(append(make([]byte, 0, len(s.head)+1+len(b.head)), s.head...), '\n'), b.head...)
		j.head = h[:min(len(h), endHeld)]
	}
	if b.n < endHeld {
		j.tail = keepLast(keepLast(keepLast(nil, s.tail), []byte{'\n'}), b.tail)
	}
	return j
}

// excerpt is the text whole when its two ends cover it. Otherwise it is the
// whole lines of each end, cutting a line only when it alone fills that end,
// with a line between them counting the bytes left out.
func (s span) excerpt() string {
	if s.n <= 2*excerptSide {
		return string(s.head) + string(s.tail[len(s.tail)-(s.n-len(s.head)):])
	}
	head, tail := s.head[:excerptSide], s.tail[1:]
	if i := bytes.LastIndexByte(s.head, '\n'); i > 0 {
		head = s.head[:i]
	}
	if i := bytes.IndexByte(s.tail, '\n'); i >= 0 && i < len(s.tail)-1 {
		tail = s.tail[i+1:]
	}
	return fmt.Sprintf("%s\n... %d bytes elided ...\n%s", head, s.n-len(head)-len(tail), tail)
}

// stdoutBuffer keeps what go writes to stdout, up to stdoutMax bytes. Past
// that it keeps nothing and records the overflow.
type stdoutBuffer struct {
	b    []byte
	over bool
}

func (s *stdoutBuffer) Write(p []byte) (int, error) {
	if !s.over && len(s.b)+len(p) > stdoutMax {
		s.b, s.over = nil, true
	}
	if !s.over {
		s.b = append(s.b, p...)
	}
	return len(p), nil
}

// bestEffort copies to w until a write to w fails, and never fails itself, so
// a broken verbose stream cannot change a go command's outcome.
type bestEffort struct {
	w      io.Writer
	log    *slog.Logger
	failed bool
}

func (b *bestEffort) Write(p []byte) (int, error) {
	if !b.failed {
		if _, err := b.w.Write(p); err != nil {
			b.failed = true
			b.log.Debug("verbose copy of go's stderr stopped", "error", err)
		}
	}
	return len(p), nil
}

// keepLast appends p to buf and keeps only the last endHeld bytes, in a
// buffer that never grows past endHeld.
func keepLast(buf, p []byte) []byte {
	buf = alloc(buf, endHeld)
	if len(p) >= endHeld {
		return append(buf[:0], p[len(p)-endHeld:]...)
	}
	if over := len(buf) + len(p) - endHeld; over > 0 {
		buf = buf[:copy(buf, buf[over:])]
	}
	return append(buf, p...)
}

// alloc returns buf, or an empty buffer of capacity limit when buf has none.
func alloc(buf []byte, limit int) []byte {
	if cap(buf) == 0 {
		return make([]byte, 0, limit)
	}
	return buf
}

func firstNonSpace(p []byte) int {
	for i, b := range p {
		if !isSpace(b) {
			return i
		}
	}
	return -1
}

func lastNonSpace(p []byte) int {
	for i := len(p) - 1; i >= 0; i-- {
		if !isSpace(p[i]) {
			return i
		}
	}
	return -1
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\v' || b == '\f' || b == '\r'
}

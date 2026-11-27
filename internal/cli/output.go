package cli

import (
	"fmt"
	"io"

	"github.com/p3bot/p3bot/internal/config"
)

// helpResult is the help text, as written or under "help" in the envelope.
type helpResult struct {
	Help string `json:"help"`
}

func (h helpResult) RenderText(w io.Writer) error {
	_, err := io.WriteString(w, h.Help)
	return err
}

// versionResult is the --version answer, under "version" in the envelope.
type versionResult struct {
	Version string `json:"version"`
}

func (v versionResult) RenderText(w io.Writer) error {
	_, err := fmt.Fprintf(w, "%s version %s\n", config.Name, v.Version)
	return err
}

// stickyWriter keeps the first write error, because Cobra writes help and
// completion scripts without checking and the run must not exit 0 after lost
// output.
type stickyWriter struct {
	w   io.Writer
	err error
}

func (s *stickyWriter) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.w.Write(p)
	if err != nil {
		s.err = err
	}
	return n, err
}

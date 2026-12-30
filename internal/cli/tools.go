package cli

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/report"
)

// toolsResult is the data of a command that acts on several tools:
// {"tools":[...]} in request order.
type toolsResult struct {
	Tools []toolResult `json:"tools"`
	home  string
}

// toolResult is one tool's outcome as an agent reads it. Error has the
// shape of the envelope's error.
type toolResult struct {
	Tool         string              `json:"tool"`
	Status       report.Status       `json:"status"`
	Version      string              `json:"version,omitempty"`
	Path         string              `json:"path,omitempty"`
	Error        *fault.ErrorPayload `json:"error,omitempty"`
	NextCommands []string            `json:"next_commands,omitempty"`
	// KeptData are data paths an uninstall left in place.
	KeptData []string `json:"kept_data,omitempty"`
}

func newToolsResult(r report.Report, home string) toolsResult {
	res := toolsResult{Tools: make([]toolResult, len(r.Tools)), home: home}
	for i, t := range r.Tools {
		tr := toolResult{Tool: t.Name, Status: t.Status, Version: t.Version, Path: t.Path, Error: fault.Payload(t.Err), KeptData: t.KeptData}
		for _, n := range t.Next {
			tr.NextCommands = append(tr.NextCommands, n.Command)
		}
		res.Tools[i] = tr
	}
	return res
}

// RenderText writes one aligned line per tool: status, tool, then version
// and path, or the error code and message of a tool that failed. Data an
// uninstall kept, and a tool's error and its fix, are indented below its
// line.
func (r toolsResult) RenderText(w io.Writer) error {
	cols := make([][4]string, len(r.Tools))
	var width [3]int
	for i, t := range r.Tools {
		c := [4]string{string(t.Status), t.Tool, t.Version, r.display(t.Path)}
		if t.Status == report.Failed && t.Error != nil {
			c[2], c[3] = t.Error.Code, oneLine(t.Error.Message)
		}
		cols[i] = c
		for j := range width {
			width[j] = max(width[j], len(c[j]))
		}
	}
	var b strings.Builder
	for i, t := range r.Tools {
		c := cols[i]
		line := fmt.Sprintf("%-*s  %-*s  %-*s  %s", width[0], c[0], width[1], c[1], width[2], c[2], c[3])
		b.WriteString(strings.TrimRight(line, " ") + "\n")
		if len(t.KeptData) > 0 {
			kept := make([]string, len(t.KeptData))
			for i, p := range t.KeptData {
				kept[i] = r.display(p)
			}
			fmt.Fprintf(&b, "  Data kept: %s\n", strings.Join(kept, ", "))
		}
		if t.Error == nil {
			continue
		}
		if t.Status != report.Failed {
			fmt.Fprintf(&b, "  %s  %s\n", t.Error.Code, oneLine(t.Error.Message))
		}
		fmt.Fprintf(&b, "  Fix: %s\n", oneLine(t.Error.Fix))
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// display shortens a path under the home directory to ~/.
func (r toolsResult) display(path string) string {
	if r.home == "" || path == "" {
		return path
	}
	if rel, err := filepath.Rel(r.home, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return "~/" + rel
	}
	return path
}

func oneLine(s string) string {
	var parts []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			parts = append(parts, l)
		}
	}
	return strings.Join(parts, "; ")
}

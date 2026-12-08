package update

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"

	"golang.org/x/mod/semver"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/record"
	"github.com/p3bot/p3bot/internal/report"
)

// HandoffFormat is the hand-off payload format this p3bot writes. The
// payload is a contract between p3bot versions: a p3bot reads every format
// up to its own, and formats are only ever added.
const HandoffFormat = 1

// Handoff is what a p3bot that updated itself passes to the new p3bot it
// starts for the rest of the run: p3bot's own result, and the warnings its
// update raised, so the one report the new p3bot prints holds them.
type Handoff struct {
	Self     report.Tool
	Warnings []fault.WarningPayload
}

// handoffV1 is format 1: p3bot's own result in the run that handed off, and
// the warnings updating it raised.
type handoffV1 struct {
	Format   int              `json:"format"`
	Tool     string           `json:"tool"`
	Status   report.Status    `json:"status"`
	Version  string           `json:"version,omitempty"`
	Path     string           `json:"path,omitempty"`
	Error    *handoffError    `json:"error,omitempty"`
	Next     []handoffNext    `json:"next,omitempty"`
	Warnings []handoffWarning `json:"warnings,omitempty"`
}

// handoffWarning carries a warning across the hand-off in p3bot's own
// shape, so the format does not change with clikit's.
type handoffWarning struct {
	Code       string        `json:"code"`
	Message    string        `json:"message"`
	Fix        string        `json:"fix,omitempty"`
	RetryAfter string        `json:"retry_after,omitempty"`
	Details    fault.Details `json:"details,omitzero"`
}

type handoffNext struct {
	Command string `json:"command"`
	Reason  string `json:"reason"`
}

// handoffError carries a coded error across the hand-off. Exit travels with
// it, because a domain code's exit is not in the error's JSON form.
type handoffError struct {
	Code        string        `json:"code"`
	Message     string        `json:"message"`
	Fix         string        `json:"fix"`
	ValidValues []string      `json:"valid_values,omitempty"`
	RetryAfter  string        `json:"retry_after,omitempty"`
	Details     fault.Details `json:"details,omitzero"`
	Exit        int           `json:"exit"`
}

// handedOver is a coded error decoded from a payload, with every field the
// error that was encoded had.
type handedOver struct{ e handoffError }

func (h *handedOver) Error() string         { return h.e.Message }
func (h *handedOver) Code() string          { return h.e.Code }
func (h *handedOver) Fix() string           { return h.e.Fix }
func (h *handedOver) ValidValues() []string { return slices.Clone(h.e.ValidValues) }
func (h *handedOver) RetryAfter() string    { return h.e.RetryAfter }
func (h *handedOver) Details() [][2]string  { return slices.Clone(h.e.Details) }
func (h *handedOver) ExitCode() int         { return h.e.Exit }

// EncodeHandoff is ho as a payload in HandoffFormat.
func EncodeHandoff(ho Handoff) (string, error) {
	t := ho.Self
	h := handoffV1{Format: HandoffFormat, Tool: t.Name, Status: t.Status, Version: t.Version, Path: t.Path}
	if p := fault.Payload(t.Err); p != nil {
		h.Error = &handoffError{Code: p.Code, Message: p.Message, Fix: p.Fix, ValidValues: p.ValidValues,
			RetryAfter: p.RetryAfter, Details: p.Details, Exit: p.Exit()}
	}
	for _, n := range t.Next {
		h.Next = append(h.Next, handoffNext(n))
	}
	for _, w := range ho.Warnings {
		h.Warnings = append(h.Warnings, handoffWarning(w))
	}
	b, err := json.Marshal(h)
	return string(b), err
}

// DecodeHandoff reads a payload a p3bot of this version or earlier wrote. A
// payload that does not decode, or is in a format this p3bot does not know,
// is INVALID_ARGUMENT.
func DecodeHandoff(payload string) (Handoff, error) {
	var head struct {
		Format int `json:"format"`
	}
	if err := json.Unmarshal([]byte(payload), &head); err != nil {
		return Handoff{}, badHandoff(fmt.Sprintf("is not a JSON object: %v", err))
	}
	if head.Format != 1 {
		return Handoff{}, badHandoff(fmt.Sprintf("has format %d, and this p3bot reads formats 1 to %d", head.Format, HandoffFormat))
	}
	var h handoffV1
	dec := json.NewDecoder(bytes.NewReader([]byte(payload)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&h); err != nil {
		return Handoff{}, badHandoff(err.Error())
	}
	if dec.More() {
		return Handoff{}, badHandoff("holds more than one JSON value")
	}
	if tool, ok := index.Lookup(h.Tool); !ok || tool.Module != record.SelfModule {
		return Handoff{}, badHandoff(fmt.Sprintf("names tool %q, not p3bot", h.Tool))
	}
	switch h.Status {
	case report.Updated, report.Existing, report.Failed, report.Unmanaged:
	case report.Installed, report.Removed, report.Kept, report.Absent:
		return Handoff{}, badHandoff(fmt.Sprintf("has status %q, which is not an update result", h.Status))
	default:
		return Handoff{}, badHandoff(fmt.Sprintf("has unknown status %q", h.Status))
	}
	switch e := h.Error; {
	case h.Status == report.Failed && e == nil:
		return Handoff{}, badHandoff("is failed with no error")
	case h.Status == report.Unmanaged && e != nil:
		return Handoff{}, badHandoff("is unmanaged with an error")
	case e != nil && (e.Code == "" || e.Message == "" || e.Fix == ""):
		return Handoff{}, badHandoff("has an error without a code, message, and fix")
	}
	placedAt := h.Status == report.Updated || h.Status == report.Existing
	switch {
	case h.Version != "" && !semver.IsValid(h.Version), placedAt && h.Version == "":
		return Handoff{}, badHandoff(fmt.Sprintf("has version %q, not a semantic version", h.Version))
	case h.Path != "" && (!filepath.IsAbs(h.Path) || filepath.Clean(h.Path) != h.Path), placedAt && h.Path == "":
		return Handoff{}, badHandoff(fmt.Sprintf("has path %q, not a clean absolute path", h.Path))
	case h.Status == report.Unmanaged && (h.Version != "" || h.Path != ""):
		return Handoff{}, badHandoff("is unmanaged with a version or path")
	}
	for _, w := range h.Warnings {
		if w.Code == "" || w.Message == "" {
			return Handoff{}, badHandoff("has a warning without a code and message")
		}
	}
	t := report.Tool{Name: h.Tool, Status: h.Status, Version: h.Version, Path: h.Path}
	if h.Error != nil {
		t.Err = &handedOver{*h.Error}
	}
	for _, n := range h.Next {
		t.Next = append(t.Next, report.Next(n))
	}
	ho := Handoff{Self: t}
	for _, w := range h.Warnings {
		ho.Warnings = append(ho.Warnings, fault.WarningPayload(w))
	}
	return ho, nil
}

func badHandoff(why string) error {
	return fault.CodeInvalidArgument.New("the self-update hand-off payload "+why,
		"the hand-off is internal to p3bot update; run p3bot update without it")
}

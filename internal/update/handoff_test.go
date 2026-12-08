package update_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/report"
	"github.com/p3bot/p3bot/internal/update"
)

// formatOne is a payload as the first p3bot with update writes it. Every
// later p3bot must accept it unchanged.
const formatOne = `{"format":1,"tool":"p3bot","status":"updated","version":"v0.2.0","path":"/home/u/.local/bin/p3bot",` +
	`"error":{"code":"SHADOWED","message":"on this environment's PATH, p3bot runs /usr/bin/p3bot","fix":"remove /usr/bin/p3bot",` +
	`"details":{"tool":"p3bot","found":"/usr/bin/p3bot"},"exit":78},` +
	`"next":[{"command":"p3bot install p3bot","reason":"why"}],` +
	`"warnings":[{"code":"DEPENDENCY_MISSING","message":"git is not installed","fix":"install git","details":{"tool":"p3bot"}}]}`

func TestDecodeFormatOne(t *testing.T) {
	t.Parallel()
	h, err := update.DecodeHandoff(formatOne)
	if err != nil {
		t.Fatal(err)
	}
	got := h.Self
	if got.Name != "p3bot" || got.Status != report.Updated || got.Version != "v0.2.0" || got.Path != "/home/u/.local/bin/p3bot" ||
		!reflect.DeepEqual(got.Next, []report.Next{{Command: "p3bot install p3bot", Reason: "why"}}) {
		t.Errorf("decoded %+v", got)
	}
	p := fault.Payload(got.Err)
	if p.Code != codes.Shadowed.String() || p.Exit() != 78 || p.Fix != "remove /usr/bin/p3bot" ||
		!reflect.DeepEqual(p.Details, fault.Details{{"tool", "p3bot"}, {"found", "/usr/bin/p3bot"}}) {
		t.Errorf("error = %+v", p)
	}
	if want := []fault.WarningPayload{{Code: "DEPENDENCY_MISSING", Message: "git is not installed", Fix: "install git",
		Details: fault.Details{{"tool", "p3bot"}}}}; !reflect.DeepEqual(h.Warnings, want) {
		t.Errorf("warnings = %+v, want %+v", h.Warnings, want)
	}
}

func TestHandoffRoundTrip(t *testing.T) {
	t.Parallel()
	tests := []report.Tool{
		{Name: "p3bot", Status: report.Updated, Version: "v0.2.0", Path: "/b/p3bot"},
		{Name: "p3bot", Status: report.Existing, Version: "v0.2.0", Path: "/b/p3bot",
			Err: codes.NotOnPath.New("not on PATH", "export PATH").WithDetails([2]string{"tool", "p3bot"})},
		{Name: "p3bot", Status: report.Failed, Err: fault.CodeUpstreamError.New("proxy down", "retry").WithRetryAfter("30s")},
		{Name: "p3bot", Status: report.Failed, Err: fault.CodeNotFound.New("no such version", "pin another").WithValidValues("v0.1.0")},
		{Name: "p3bot", Status: report.Unmanaged, Next: []report.Next{{Command: "p3bot install p3bot", Reason: "why"}}},
	}
	warnings := []fault.WarningPayload{
		{Code: codes.ProcessRemains, Message: "p3bot's background process runs the old version", Fix: "restart it",
			Details: fault.Details{{"tool", "p3bot"}}},
		{Code: codes.ManifestInvalid.String(), Message: "p3bot cannot read the manifest", RetryAfter: "1s"},
	}
	for i, want := range tests {
		var wantWarnings []fault.WarningPayload
		if i%2 == 0 {
			wantWarnings = warnings
		}
		payload, err := update.EncodeHandoff(update.Handoff{Self: want, Warnings: wantWarnings})
		if err != nil {
			t.Fatal(err)
		}
		h, err := update.DecodeHandoff(payload)
		if err != nil {
			t.Fatalf("%s: %v", payload, err)
		}
		if !reflect.DeepEqual(h.Warnings, wantWarnings) {
			t.Errorf("warnings = %+v, want %+v", h.Warnings, wantWarnings)
		}
		got := h.Self
		if gp, wp := fault.Payload(got.Err), fault.Payload(want.Err); !reflect.DeepEqual(gp, wp) ||
			(gp != nil && (gp.Exit() != wp.Exit() || gp.Transient() != wp.Transient())) {
			t.Errorf("error = %+v, want %+v", gp, wp)
		}
		got.Err, want.Err = nil, nil
		if !reflect.DeepEqual(got, want) {
			t.Errorf("tool = %+v, want %+v", got, want)
		}
	}
}

func TestDecodeRejects(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"not json":            "p3bot",
		"newer format":        `{"format":2,"tool":"p3bot","status":"updated"}`,
		"no format":           `{"tool":"p3bot","status":"updated"}`,
		"unknown field":       `{"format":1,"tool":"p3bot","status":"updated","extra":1}`,
		"another tool":        `{"format":1,"tool":"tk","status":"updated"}`,
		"unknown status":      `{"format":1,"tool":"p3bot","status":"installed"}`,
		"failed no error":     `{"format":1,"tool":"p3bot","status":"failed"}`,
		"error without fix":   `{"format":1,"tool":"p3bot","status":"failed","error":{"code":"UNKNOWN","message":"m","fix":"","exit":1}}`,
		"unmanaged in error":  `{"format":1,"tool":"p3bot","status":"unmanaged","error":{"code":"UNKNOWN","message":"m","fix":"f","exit":1}}`,
		"trailing value":      `{"format":1,"tool":"p3bot","status":"updated","version":"v0.2.0","path":"/b/p3bot"} {}`,
		"bad version":         `{"format":1,"tool":"p3bot","status":"updated","version":"banana","path":"/b/p3bot"}`,
		"no version":          `{"format":1,"tool":"p3bot","status":"existing","path":"/b/p3bot"}`,
		"relative path":       `{"format":1,"tool":"p3bot","status":"updated","version":"v0.2.0","path":"bin/p3bot"}`,
		"unclean path":        `{"format":1,"tool":"p3bot","status":"updated","version":"v0.2.0","path":"/b/../b/p3bot"}`,
		"no path":             `{"format":1,"tool":"p3bot","status":"updated","version":"v0.2.0"}`,
		"unmanaged versioned": `{"format":1,"tool":"p3bot","status":"unmanaged","version":"v0.2.0"}`,
		"failed bad version":  `{"format":1,"tool":"p3bot","status":"failed","version":"x","error":{"code":"UNKNOWN","message":"m","fix":"f","exit":1}}`,
		"warning no code":     `{"format":1,"tool":"p3bot","status":"updated","version":"v0.2.0","path":"/b/p3bot","warnings":[{"code":"","message":"m"}]}`,
		"warning no message":  `{"format":1,"tool":"p3bot","status":"updated","version":"v0.2.0","path":"/b/p3bot","warnings":[{"code":"C","message":""}]}`,
		"warning extra field": `{"format":1,"tool":"p3bot","status":"updated","version":"v0.2.0","path":"/b/p3bot","warnings":[{"code":"C","message":"m","x":1}]}`,
	}
	for name, payload := range tests {
		_, err := update.DecodeHandoff(payload)
		p := fault.Payload(err)
		if p == nil || p.Code != fault.CodeInvalidArgument.String() || p.Exit() != 2 || p.Fix == "" || !strings.Contains(p.Message, "hand-off") {
			t.Errorf("%s: error = %+v, want INVALID_ARGUMENT", name, p)
		}
	}
}

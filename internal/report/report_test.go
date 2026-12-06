package report_test

import (
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/report"
)

func retry(tools []string) string { return "p3bot install " + strings.Join(tools, " ") }

func TestErr(t *testing.T) {
	t.Parallel()
	upstream := fault.CodeUpstreamError.New("proxy down", "retry")
	rate := fault.CodeRateLimited.New("slow down", "wait")
	build := codes.BuildFailed.New("compile error", "report it")
	shadow := codes.Shadowed.New("shadowed", "fix PATH")
	notOn := codes.NotOnPath.New("not on PATH", "export")
	goMissing := codes.GoMissing.New("no go", "install go")
	ok := report.Tool{Name: "ok", Status: report.Installed}

	tests := []struct {
		name     string
		tools    []report.Tool
		deferred error
		code     string
		exit     int
		fix      string
	}{
		{"one requested keeps its error", []report.Tool{{Name: "tk", Err: build}}, nil, codes.BuildFailed.String(), 1, "report it"},
		{"one transient of two", []report.Tool{ok, {Name: "snag", Err: upstream}}, nil, fault.CodeUpstreamError.String(), 75, "p3bot install snag"},
		{"one compile failure of two", []report.Tool{ok, {Name: "snag", Err: build}}, nil, fault.CodePartialFailure.String(), 1, "for snag: report it"},
		{"mixed transient", []report.Tool{{Name: "a", Err: upstream}, {Name: "b", Err: rate}}, nil, fault.CodeUpstreamError.String(), 75, "p3bot install a b"},
		{"same transient code", []report.Tool{{Name: "a", Err: rate}, {Name: "b", Err: rate}}, nil, fault.CodeRateLimited.String(), 75, "p3bot install a b"},
		{"same config code", []report.Tool{{Name: "a", Err: goMissing}, {Name: "b", Err: goMissing}}, nil, codes.GoMissing.String(), 78, "for a, b: install go"},
		{"all not on path", []report.Tool{{Name: "a", Err: notOn}, {Name: "b", Err: notOn}}, nil, codes.NotOnPath.String(), 78, "for a, b: export"},
		{"mixed path", []report.Tool{{Name: "a", Err: notOn}, {Name: "b", Err: shadow}}, nil, codes.Shadowed.String(), 78, "follow the fix shown for each of: a, b"},
		{"mixed", []report.Tool{{Name: "a", Err: upstream}, {Name: "b", Err: build}}, nil, fault.CodePartialFailure.String(), 1, "follow the fix shown for each of: a, b"},
		{"deferred alone", []report.Tool{ok, ok}, shadow, codes.Shadowed.String(), 78, "fix PATH"},
		{"deferred after one failure", []report.Tool{{Name: "tk", Err: build}}, shadow, codes.BuildFailed.String(), 1, "report it"},
		{"deferred after a transient failure", []report.Tool{ok, {Name: "snag", Err: upstream}}, shadow, fault.CodeUpstreamError.String(), 75, "p3bot install snag"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := report.Report{Tools: tt.tools}.Err(retry, tt.deferred)
			p := fault.Payload(err)
			if p.Code != tt.code || p.Exit() != tt.exit || fault.ExitCode(err) != tt.exit {
				t.Errorf("payload %s exit %d (ExitCode %d), want %s exit %d", p.Code, p.Exit(), fault.ExitCode(err), tt.code, tt.exit)
			}
			if p.Fix != tt.fix || p.Message == "" {
				t.Errorf("message %q fix %q, want fix %q", p.Message, p.Fix, tt.fix)
			}
		})
	}
	if err := (report.Report{Tools: []report.Tool{ok}}).Err(retry, nil); err != nil {
		t.Errorf("Err() with no failure = %v", err)
	}
}

func TestErrCountsFailures(t *testing.T) {
	t.Parallel()
	err := report.Report{Tools: []report.Tool{
		{Name: "tk", Status: report.Installed},
		{Name: "snag", Err: codes.BuildFailed.New("x", "y")},
		{Name: "kagi", Err: fault.CodeUpstreamError.New("x", "z")},
	}}.Err(retry, nil)
	if msg := err.Error(); !strings.HasPrefix(msg, "2 of 3 tools failed: snag (BUILD_FAILED), kagi (UPSTREAM_ERROR)") {
		t.Errorf("message = %q", msg)
	}
}

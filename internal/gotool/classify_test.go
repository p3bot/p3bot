package gotool

import (
	"reflect"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
)

// The fixtures are real output from go1.27.1 linux/amd64, the go line in
// go.mod, captured on 2026-12-01 by running
//
//	GOTOOLCHAIN=go1.27.1 GOWORK=off GO111MODULE=on GOMODCACHE=<empty dir> \
//		go mod download -json <module>@<version>
//
// (or go list -m -json <module>@latest, or go install for the build failure)
// from an empty directory outside any module. The runner's scratch directory
// is not that directory: it holds a throwaway go.mod so a parent project is
// not the main module. GOPROXY was pointed at: a closed port; a local
// fake proxy answering 500, 502, 503, 504, or 429, or serving example.com/new (go 1.99.0)
// and example.com/bad (a compile error) with a 502 for golang.org/toolchain;
// an unresolvable host; GOTOOLCHAIN set to local, go1.27.1, path, or auto
// with the toolchain answering 404 or 502; a listener that never completes TLS; one that resets
// the connection; and an unroutable address. The git cases used
// GOPROXY=direct, once with HTTPS_PROXY on a closed port and once for a
// repository that does not exist, with GIT_TERMINAL_PROMPT=0. The git DNS and
// refused lines are from git 2.56.1 (curl 8.23.0) ls-remote against an
// unresolvable host and a closed port. The unreachable network and no route
// cases ran in a fresh network namespace (unshare -rn), the latter with an
// unreachable route to the proxy's address. The misbehaving DNS case added a
// local resolver answering SERVFAIL. Captured temporary paths are shortened.
//
// Fixtures in the second block below are constructed, not captured.
const (
	fixRefused       = `example.com/new@v1.0.0: Get "http://127.0.0.1:1/example.com/new/@v/v1.0.0.info": dial tcp 127.0.0.1:1: connect: connection refused`
	fixProxy500      = "example.com/new@v1.0.0: reading http://127.0.0.1:38411/s500/example.com/new/@v/v1.0.0.info: 500 Internal Server Error\n\tserver response: boom"
	fixProxy502      = "example.com/new@v1.0.0: reading http://127.0.0.1:38411/s502/example.com/new/@v/v1.0.0.info: 502 Bad Gateway\n\tserver response: bad gw"
	fixProxy503      = "example.com/new@v1.0.0: reading http://127.0.0.1:38411/s503/example.com/new/@v/v1.0.0.info: 503 Service Unavailable\n\tserver response: unavailable"
	fixProxy504      = "example.com/new@v1.0.0: reading http://127.0.0.1:38411/s504/example.com/new/@v/v1.0.0.info: 504 Gateway Timeout\n\tserver response: gw timeout"
	fixGitRefused    = "fatal: unable to access 'https://127.0.0.1:1/x/': Failed to connect to 127.0.0.1:1 after 0 ms: Could not connect to server"
	fixProxy429      = "example.com/new@v1.0.0: reading http://127.0.0.1:38411/s429/example.com/new/@v/v1.0.0.info: 429 Too Many Requests\n\tserver response: slow down"
	fixProxy404      = "go: example.com/bad@v1.0.0: loading deprecation for example.com/bad: module example.com/bad: reading http://127.0.0.1:38411/ok/example.com/bad/@v/list: 404 Not Found\n\tserver response: 404 page not found"
	fixDNS           = `example.com/new@v1.0.0: Get "http://nonexistent.invalid./example.com/new/@v/v1.0.0.info": dial tcp: lookup nonexistent.invalid. on 172.30.1.1:53: no such host`
	fixDNSServfail   = `example.com/new@v1.0.0: Get "http://nonexistent.invalid./example.com/new/@v/v1.0.0.info": dial tcp: lookup nonexistent.invalid. on 127.0.0.1:53: server misbehaving`
	fixUnreachable   = `example.com/new@v1.0.0: Get "http://203.0.113.1/example.com/new/@v/v1.0.0.info": dial tcp 203.0.113.1:80: connect: network is unreachable`
	fixNoRoute       = `example.com/new@v1.0.0: Get "http://198.51.100.1/example.com/new/@v/v1.0.0.info": dial tcp 198.51.100.1:80: connect: no route to host`
	fixDialTimeout   = `example.com/new@v1.0.0: Get "http://10.255.255.1/example.com/new/@v/v1.0.0.info": dial tcp 10.255.255.1:80: i/o timeout`
	fixTLSTimeout    = `example.com/new@v1.0.0: Get "https://127.0.0.1:38412/example.com/new/@v/v1.0.0.info": net/http: TLS handshake timeout`
	fixReset         = `example.com/new@v1.0.0: Get "http://127.0.0.1:38413/example.com/new/@v/v1.0.0.info": read tcp 127.0.0.1:39802->127.0.0.1:38413: read: connection reset by peer`
	fixX509          = `example.com/new@v1.0.0: Get "https://nonexistent.invalid/example.com/new/@v/v1.0.0.info": tls: failed to verify certificate: x509: certificate has expired or is not yet valid: current time 2026-12-01T19:21:51+10:00 is after 2026-08-13T06:32:34Z`
	fixUnknownRev    = "github.com/p3bot/tk@v9.9.9: invalid version: unknown revision v9.9.9"
	fixNoMatch       = `module github.com/spf13/cobra: no matching versions for query "v1.99"`
	fixGitNoNetwork  = "github.com/p3bot/hotseat@v0.0.1: invalid version: git ls-remote -q --end-of-options https://github.com/p3bot/hotseat in /mc/cache/vcs/336f: exit status 128:\n\tfatal: unable to access 'https://github.com/p3bot/hotseat/': Failed to connect to github.com:443 over proxy 127.0.0.1 after 0 ms: Could not connect to server"
	fixGitAuth       = "github.com/p3bot/doesnotexist-zz@v1.0.0: invalid version: git ls-remote -q --end-of-options https://github.com/p3bot/doesnotexist-zz in /mc/cache/vcs/663b: exit status 128:\n\tremote: Invalid username or token. Password authentication is not supported for Git operations.\n\tfatal: Authentication failed for 'https://github.com/p3bot/doesnotexist-zz/'"
	fixGitDNS        = "fatal: unable to access 'https://nonexistent.invalid./x/': Could not resolve host: nonexistent.invalid."
	fixTooOldLocal   = "example.com/new@v1.0.0 requires go >= 1.99.0 (running go 1.27.1; GOTOOLCHAIN=local)"
	fixTooOldPinned  = "example.com/new@v1.0.0 requires go >= 1.99.0 (running go 1.27.1; GOTOOLCHAIN=go1.27.1)"
	fixTooOldPath    = "example.com/new@v1.0.0 requires go >= 1.99.0 (running go 1.27.1; GOTOOLCHAIN=path)"
	fixSwitch404     = "go: example.com/new@v1.0.0 requires go >= 1.99.0 (running go 1.27.1)\ngo: switching to go >= 1.99.0: module golang.org/toolchain: reading http://127.0.0.1:38411/ok/golang.org/toolchain/@v/list: 404 Not Found\n\tserver response: 404 page not found\n"
	fixTooOldAuto    = "example.com/new@v1.0.0 requires go >= 1.99.0 (running go 1.27.1)"
	fixSwitchStderr  = "go: example.com/new@v1.0.0 requires go >= 1.99.0 (running go 1.27.1)\ngo: switching to go >= 1.99.0: module golang.org/toolchain: reading http://127.0.0.1:38411/ok/golang.org/toolchain/@v/list: 502 Bad Gateway\n\tserver response: bad gw\n"
	fixListRefused   = "go: module example.com/other: Get \"http://127.0.0.1:1/example.com/other/@v/list\": dial tcp 127.0.0.1:1: connect: connection refused\n"
	fixList429       = "go: module example.com/other: reading http://127.0.0.1:38411/s429/example.com/other/@v/list: 429 Too Many Requests\n\tserver response: slow down\n"
	fixBuildFailed   = "# example.com/bad\n../mc2/example.com/bad@v1.0.0/main.go:4:2: undefined: undefinedThing\n"
	fixMalformedPath = `nonexistent.invalid./x/y@v1.0.0: malformed module path "nonexistent.invalid./x/y": trailing dot in path element`
)

// Constructed from git and libcurl wording that the capture machine's newer
// libcurl does not produce. Each matches only the phrase it pins.
const (
	fixGitConnTimeout = "fatal: unable to access 'https://github.com/p3bot/tk/': Failed to connect to github.com port 443 after 130000 ms: Connection timed out"
	fixGitOldCurl     = "fatal: unable to access 'https://github.com/p3bot/tk/': Couldn't connect to server"
)

// classifyFixture classifies goErr, as go mod download's Error field, and
// stderr the way Download does.
func classifyFixture(target, goErr, stderr string) error {
	return classify(target, joinText(scanText(goErr), scanText(stderr)))
}

// fixtureMessage is the message classify built before go's text was bounded:
// both texts, trimmed and joined, with go's prefix.
func fixtureMessage(goErr, stderr string) string {
	var parts []string
	for _, s := range []string{goErr, stderr} {
		if s = strings.TrimSpace(s); s != "" {
			parts = append(parts, s)
		}
	}
	text := strings.Join(parts, "\n")
	if text == "" {
		text = "go failed with no message"
	}
	if !strings.HasPrefix(text, "go: ") {
		text = "go: " + text
	}
	return text
}

func TestClassify(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		target  string
		goErr   string
		stderr  string
		code    string
		details fault.Details
	}{
		{name: "connection refused", goErr: fixRefused, code: fault.CodeUpstreamError.String()},
		{name: "proxy 500", goErr: fixProxy500, code: fault.CodeUpstreamError.String()},
		{name: "proxy 502", goErr: fixProxy502, code: fault.CodeUpstreamError.String()},
		{name: "proxy 503", goErr: fixProxy503, code: fault.CodeUpstreamError.String()},
		{name: "proxy 504", goErr: fixProxy504, code: fault.CodeUpstreamError.String()},
		{name: "git connection refused", stderr: fixGitRefused, code: fault.CodeUpstreamError.String()},
		{name: "proxy rate limit", goErr: fixProxy429, code: fault.CodeRateLimited.String()},
		{name: "dns", goErr: fixDNS, code: fault.CodeUpstreamError.String()},
		{name: "dns server misbehaving", goErr: fixDNSServfail, code: fault.CodeUpstreamError.String()},
		{name: "network unreachable", goErr: fixUnreachable, code: fault.CodeUpstreamError.String()},
		{name: "no route to host", goErr: fixNoRoute, code: fault.CodeUpstreamError.String()},
		{name: "git connection timed out", stderr: fixGitConnTimeout, code: fault.CodeUpstreamError.String()},
		{name: "git cannot connect, older libcurl", stderr: fixGitOldCurl, code: fault.CodeUpstreamError.String()},
		{name: "dial timeout", goErr: fixDialTimeout, code: fault.CodeUpstreamError.String()},
		{name: "tls handshake timeout", goErr: fixTLSTimeout, code: fault.CodeUpstreamError.String()},
		{name: "connection reset", goErr: fixReset, code: fault.CodeUpstreamError.String()},
		{name: "git cannot connect", goErr: fixGitNoNetwork, code: fault.CodeUpstreamError.String()},
		{name: "git cannot resolve host", stderr: fixGitDNS, code: fault.CodeUpstreamError.String()},
		{name: "list connection refused", stderr: fixListRefused, code: fault.CodeUpstreamError.String()},
		{name: "list rate limit", stderr: fixList429, code: fault.CodeRateLimited.String()},
		{name: "unknown revision", target: "github.com/p3bot/tk@v9.9.9", goErr: fixUnknownRev, code: fault.CodeNotFound.String()},
		{name: "no matching versions", target: "github.com/spf13/cobra@v1.99", goErr: fixNoMatch, code: fault.CodeNotFound.String()},
		{
			name: "too old under GOTOOLCHAIN=local", goErr: fixTooOldLocal, code: codes.GoTooOld.String(),
			details: fault.Details{{"go_required", "1.99.0"}, {"go_running", "1.27.1"}, {"gotoolchain", "local"}},
		},
		{
			name: "too old, switch failed off the network", goErr: fixTooOldAuto, stderr: fixSwitch404, code: codes.GoTooOld.String(),
			details: fault.Details{{"go_required", "1.99.0"}, {"go_running", "1.27.1"}},
		},
		{name: "too old, switch failed on the network", goErr: fixTooOldAuto, stderr: fixSwitchStderr, code: fault.CodeUpstreamError.String()},
		{name: "compile error", target: "example.com/bad@v1.0.0", stderr: fixBuildFailed, code: codes.BuildFailed.String()},
		// Permanent failures that must not read as missing or as retryable.
		{name: "missing module is an auth failure", goErr: fixGitAuth, code: fault.CodeUnknown.String()},
		{name: "certificate failure", goErr: fixX509, code: fault.CodeUnknown.String()},
		{name: "proxy 404", stderr: fixProxy404, code: fault.CodeUnknown.String()},
		{name: "malformed path", goErr: fixMalformedPath, code: fault.CodeUnknown.String()},
		{name: "bare invalid version", goErr: "example.com/x@v1: invalid version: something new", code: fault.CodeUnknown.String()},
		{name: "unrecognised", goErr: "go: a message from a future go", code: fault.CodeUnknown.String()},
		{name: "no text", code: fault.CodeUnknown.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			target := tt.target
			if target == "" {
				target = "example.com/new@v1.0.0"
			}
			p := fault.Payload(classifyFixture(target, tt.goErr, tt.stderr))
			if p.Code != tt.code {
				t.Fatalf("code = %s, want %s (message %q)", p.Code, tt.code, p.Message)
			}
			if p.Message == "" || p.Fix == "" {
				t.Errorf("payload %+v lacks a message or fix", p)
			}
			// GO_TOO_OLD restates go's text as the two versions instead.
			for _, text := range []string{tt.goErr, tt.stderr} {
				if tt.code == codes.GoTooOld.String() {
					break
				}
				if first, _, _ := strings.Cut(strings.TrimPrefix(text, "go: "), "\n"); !strings.Contains(p.Message, first) {
					t.Errorf("message %q does not carry go's text %q", p.Message, first)
				}
			}
			if tt.code != codes.GoTooOld.String() && !strings.HasSuffix(p.Message, fixtureMessage(tt.goErr, tt.stderr)) {
				t.Errorf("message %q does not end with go's whole text %q", p.Message, fixtureMessage(tt.goErr, tt.stderr))
			}
			if !reflect.DeepEqual(p.Details, tt.details) {
				t.Errorf("details = %v, want %v", p.Details, tt.details)
			}
		})
	}
}

func TestClassifyExits(t *testing.T) {
	t.Parallel()
	tests := []struct {
		goErr string
		exit  int
	}{
		{fixRefused, fault.ExitTransient},
		{fixProxy429, fault.ExitTransient},
		{fixUnknownRev, fault.ExitNotFound},
		{fixTooOldLocal, fault.ExitConfig},
		{fixGitAuth, fault.ExitFailure},
	}
	for _, tt := range tests {
		if got := fault.ExitCode(classifyFixture("github.com/p3bot/tk@v9.9.9", tt.goErr, "")); got != tt.exit {
			t.Errorf("exit for %q = %d, want %d", tt.goErr, got, tt.exit)
		}
	}
}

func TestClassifyTooOldAdvice(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		goErr        string
		stderr       string
		message, fix []string
		notFix       string
	}{
		{
			name: "local forbids switching", goErr: fixTooOldLocal,
			message: []string{"example.com/new@v1.0.0", "1.99.0", "1.27.1", "GOTOOLCHAIN=local does not allow switching"},
			fix:     []string{"1.99.0", "GOTOOLCHAIN=auto"},
		},
		{
			name: "a pinned toolchain forbids switching", goErr: fixTooOldPinned,
			message: []string{"GOTOOLCHAIN=go1.27.1 does not allow switching"},
			fix:     []string{"GOTOOLCHAIN=auto"},
		},
		{
			name: "path forbids switching", goErr: fixTooOldPath,
			message: []string{"GOTOOLCHAIN=path does not allow switching"},
			fix:     []string{"GOTOOLCHAIN=auto"},
		},
		{
			name: "auto tried and failed", goErr: fixTooOldAuto, stderr: fixSwitch404,
			message: []string{"could not download a newer toolchain", "404 Not Found"},
			fix:     []string{"upgrade Go to 1.99.0 or later"},
			notFix:  "GOTOOLCHAIN",
		},
		{
			name: "auto with no explanation", goErr: fixTooOldAuto,
			message: []string{"could not download a newer toolchain"},
			fix:     []string{"upgrade Go to 1.99.0 or later"},
			notFix:  "GOTOOLCHAIN",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := fault.Payload(classifyFixture("example.com/new@v1.0.0", tt.goErr, tt.stderr))
			if p.Code != codes.GoTooOld.String() {
				t.Fatalf("code = %s, want GO_TOO_OLD", p.Code)
			}
			for _, want := range tt.message {
				if !strings.Contains(p.Message, want) {
					t.Errorf("message %q does not contain %q", p.Message, want)
				}
			}
			for _, want := range tt.fix {
				if !strings.Contains(p.Fix, want) {
					t.Errorf("fix %q does not contain %q", p.Fix, want)
				}
			}
			if tt.notFix != "" && strings.Contains(p.Fix, tt.notFix) {
				t.Errorf("fix %q mentions %s, which is already set", p.Fix, tt.notFix)
			}
		})
	}
}

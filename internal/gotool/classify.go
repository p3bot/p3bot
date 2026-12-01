package gotool

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
)

// Go's failure text is matched narrowly. Wording Go changes falls through to
// UNKNOWN, never to a false "missing" and never to a retry promise for a
// failure that may be permanent. Every string here is pinned in the tests,
// against real output unless the fixture is marked as constructed.
var (
	// networkText is network or proxy failure wording from Go's HTTP client
	// and from git, which go runs for direct fetches.
	networkText = []string{
		"connect: connection refused",
		"connect: network is unreachable",
		"connect: no route to host",
		"connection reset by peer",
		"i/o timeout",
		// Any failed name lookup in Go's dialler, whatever the resolver said.
		"dial tcp: lookup ",
		"no such host",
		"TLS handshake timeout",
		"Failed to connect to",
		"Could not connect to server",
		// Older libcurl spelling of the line above.
		"Couldn't connect to server",
		"Could not resolve host",
	}
	// proxyStatus is a module proxy's HTTP status, as go reports it.
	proxyStatus = regexp.MustCompile(`reading \S+: (\d{3}) `)
	// goTooOld ends with "; GOTOOLCHAIN=<value>" when that setting forbade
	// switching; without it, go tried to switch and failed.
	goTooOld     = regexp.MustCompile(`requires go >= (\S+) \(running go ([^;)\s]+)(?:; GOTOOLCHAIN=([^)]+))?\)`)
	switchFailed = regexp.MustCompile(`(?m)^go: switching to go >= .*$`)
	// buildHeader is the "# package" line go prints before compiler or
	// linker output.
	buildHeader = regexp.MustCompile(`(?m)^# \S+$`)
)

const unknownFix = "rerun with --debug for details"

// classify turns a failed go command for target (module@query) into a coded
// error. goErr is the Error field go reported, when it reported one, and
// stderr is what go wrote there. Network and rate-limit text wins wherever it
// appears, so a failed toolchain switch explained on stderr is transient.
func classify(target, goErr, stderr string) error {
	text := strings.TrimSpace(strings.Join(nonEmpty(goErr, stderr), "\n"))
	if text == "" {
		text = "go failed with no message"
	}
	message := text
	if !strings.HasPrefix(message, "go: ") {
		message = "go: " + message
	}

	statuses := proxyStatus.FindAllStringSubmatch(text, -1)
	for _, m := range statuses {
		if m[1] == "429" {
			return fault.New(fault.CodeRateLimited, message, "wait a few minutes, then retry")
		}
	}
	for _, m := range statuses {
		if m[1][0] == '5' {
			return upstream(message)
		}
	}
	for _, s := range networkText {
		if strings.Contains(text, s) {
			return upstream(message)
		}
	}

	if m := goTooOld.FindStringSubmatch(text); m != nil {
		return tooOld(target, m[1], m[2], m[3], switchFailed.FindString(text))
	}
	// go says a version does not exist in one of two ways: "unknown
	// revision" for an exact version or a name with no tag, and "no matching
	// versions for query" for a prefix or range such as v1.99 that matches no
	// tag. A bare "invalid version" is not enough: go puts it in front of
	// network and authentication failures too.
	if strings.Contains(text, "unknown revision") || strings.Contains(text, "no matching versions for query") {
		path, query, _ := strings.Cut(target, "@")
		return fault.New(fault.CodeNotFound, fmt.Sprintf("%s has no version %s: %s", path, query, message),
			"list the available versions with: go list -m -versions "+path)
	}
	if buildHeader.MatchString(text) {
		return codes.BuildFailed.New("building "+target+" failed: "+message,
			"rerun with --verbose for go's build log, and report the failure to the tool's maintainers")
	}
	return fault.New(fault.CodeUnknown, message, unknownFix)
}

// tooOld reports a module needing go >= need under go running. setting is
// the GOTOOLCHAIN value that forbade switching, or empty when go tried to
// switch and failed, as explained by switchLine.
func tooOld(target, need, running, setting, switchLine string) error {
	details := [][2]string{{"go_required", need}, {"go_running", running}}
	if setting != "" {
		return codes.GoTooOld.New(
			fmt.Sprintf("%s requires go >= %s, but the go command is %s and GOTOOLCHAIN=%s does not allow switching", target, need, running, setting),
			fmt.Sprintf("upgrade Go to %s or later, or set GOTOOLCHAIN=auto so go can download it", need)).
			WithDetails(append(details, [2]string{"gotoolchain", setting})...)
	}
	message := fmt.Sprintf("%s requires go >= %s, but the go command is %s and could not download a newer toolchain", target, need, running)
	if switchLine != "" {
		message += ": " + switchLine
	}
	return codes.GoTooOld.New(message, fmt.Sprintf("upgrade Go to %s or later", need)).WithDetails(details...)
}

func upstream(message string) error {
	return fault.New(fault.CodeUpstreamError, message,
		"check the network and any proxy settings (GOPROXY, HTTPS_PROXY), then retry")
}

func unknown(target, message string) error {
	return fault.New(fault.CodeUnknown, target+": "+message, unknownFix)
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

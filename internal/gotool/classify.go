package gotool

import (
	"fmt"
	"regexp"
	"slices"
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
	switchFailed = regexp.MustCompile(`^go: switching to go >= .*$`)
	// buildHeader is the "# package" line go prints before compiler or
	// linker output.
	buildHeader = regexp.MustCompile(`^# \S+$`)
)

const unknownFix = "rerun with --debug for details"

// evidence is what the rules found in go's text. Every rule matches within one
// line, so each line is checked as go writes it and the text need not be kept.
type evidence struct {
	rateLimited, serverError, network, notFound, build bool
	// tooOldMatch is need, running, and setting from the first goTooOld line.
	tooOldMatch []string
	switchLine  string
}

// check records what the rules find in one line.
func (e *evidence) check(line string) {
	for _, m := range proxyStatus.FindAllStringSubmatch(line, -1) {
		e.rateLimited = e.rateLimited || m[1] == "429"
		e.serverError = e.serverError || m[1][0] == '5'
	}
	e.network = e.network || slices.ContainsFunc(networkText, func(s string) bool { return strings.Contains(line, s) })
	if e.tooOldMatch == nil {
		if m := goTooOld.FindStringSubmatch(line); m != nil {
			e.tooOldMatch = m[1:]
		}
	}
	if e.switchLine == "" {
		e.switchLine = switchFailed.FindString(line)
	}
	// go says a version does not exist in one of two ways: "unknown
	// revision" for an exact version or a name with no tag, and "no matching
	// versions for query" for a prefix or range such as v1.99 that matches no
	// tag. A bare "invalid version" is not enough: go puts it in front of
	// network and authentication failures too.
	e.notFound = e.notFound || strings.Contains(line, "unknown revision") || strings.Contains(line, "no matching versions for query")
	e.build = e.build || buildHeader.MatchString(line)
}

// then is e followed by later: a first match comes from e when e has one.
func (e evidence) then(later evidence) evidence {
	if e.tooOldMatch == nil {
		e.tooOldMatch = later.tooOldMatch
	}
	if e.switchLine == "" {
		e.switchLine = later.switchLine
	}
	e.rateLimited = e.rateLimited || later.rateLimited
	e.serverError = e.serverError || later.serverError
	e.network = e.network || later.network
	e.notFound = e.notFound || later.notFound
	e.build = e.build || later.build
	return e
}

// classify turns a failed go command for target (module@query) into a coded
// error from what go said. Network and rate-limit text wins wherever it
// appears, so a failed toolchain switch explained on stderr is transient.
func classify(target string, said goText) error {
	message := said.text.excerpt()
	if message == "" {
		message = "go failed with no message"
	}
	if !strings.HasPrefix(message, "go: ") {
		message = "go: " + message
	}

	e := said.ev
	switch {
	case e.rateLimited:
		return fault.CodeRateLimited.New(message, "wait a few minutes, then retry")
	case e.serverError, e.network:
		return upstream(message)
	case e.tooOldMatch != nil:
		return tooOld(target, e.tooOldMatch[0], e.tooOldMatch[1], e.tooOldMatch[2], e.switchLine)
	case e.notFound:
		path, query, _ := strings.Cut(target, "@")
		return fault.CodeNotFound.New(fmt.Sprintf("%s has no version %s: %s", path, query, message),
			"list the available versions with: go list -m -versions "+path)
	case e.build:
		return codes.BuildFailed.New("building "+target+" failed: "+message,
			"rerun with --verbose for go's build log, and report the failure to the tool's maintainers")
	}
	return fault.CodeUnknown.New(message, unknownFix)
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
	return fault.CodeUpstreamError.New(message,
		"check the network and any proxy settings (GOPROXY, HTTPS_PROXY), then retry")
}

func unknown(target, message string) error {
	return fault.CodeUnknown.New(target+": "+message, unknownFix)
}

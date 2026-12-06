package gotool

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
)

// messageBound is the longest message a classified failure may carry: the
// excerpt, its marker line, and the text classify puts before it.
const messageBound = 2*excerptSide + 200

// filler is more than a megabyte of compiler-like output.
var filler = strings.Repeat("../mc/example.com/bad@v1.0.0/main.go:4:2: something is wrong here\n", (1<<20)/60)

func boundsRunner(t *testing.T, g *gotooltest.Go) Runner {
	t.Helper()
	return Runner{Env: []string{"PATH=" + g.Path(), "TMPDIR=" + t.TempDir()}}
}

func boundsBuild(t *testing.T) Build {
	t.Helper()
	return Build{
		Module: "example.com/bad", Version: "v1.0.0", Packages: []string{"example.com/bad"},
		GOBIN: t.TempDir(), GOOS: "linux", GOARCH: "amd64",
	}
}

func checkBounded(t *testing.T, err error, code string, contains, excludes []string) {
	t.Helper()
	p := fault.Payload(err)
	if p.Code != code || p.Fix == "" {
		t.Fatalf("payload code %s fix %q, want %s with a fix (message %.300q)", p.Code, p.Fix, code, p.Message)
	}
	if len(p.Message) > messageBound {
		t.Errorf("message is %d bytes, over %d", len(p.Message), messageBound)
	}
	for _, s := range contains {
		if !strings.Contains(p.Message, s) {
			t.Errorf("message does not contain %.80q", s)
		}
	}
	for _, s := range excludes {
		if strings.Contains(p.Message, s) {
			t.Errorf("message contains %.80q", s)
		}
	}
}

func TestInstallLongBuildLog(t *testing.T) {
	t.Parallel()
	stderr := "# example.com/bad\n" + filler + "too many errors\n"
	g := gotooltest.New(t, gotooltest.Response{Exit: 1, Stderr: stderr})
	err := boundsRunner(t, g).Install(context.Background(), boundsBuild(t))
	checkBounded(t, err, codes.BuildFailed.String(), []string{"# example.com/bad", "too many errors", "bytes elided"}, nil)
}

func TestInstallLongLine(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, stderr       string
		code               string
		contains, excludes []string
	}{
		{
			name:     "header then a line of 2 MiB",
			stderr:   "# example.com/bad\nSTART" + strings.Repeat("y", 2<<20) + "END",
			code:     codes.BuildFailed.String(),
			contains: []string{"# example.com/bad", "yyyEND"},
			excludes: []string{"START"},
		},
		{
			name:     "one line over both sides",
			stderr:   "START" + strings.Repeat("y", 2*excerptSide+100) + "END",
			code:     fault.CodeUnknown.String(),
			contains: []string{"START", "END", "bytes elided"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := gotooltest.New(t, gotooltest.Response{Exit: 1, Stderr: tt.stderr})
			err := boundsRunner(t, g).Install(context.Background(), boundsBuild(t))
			checkBounded(t, err, tt.code, tt.contains, tt.excludes)
		})
	}
}

func TestLongStderrKeepsEvidence(t *testing.T) {
	t.Parallel()
	half := filler[:len(filler)/2]
	tests := []struct {
		name, line string
		code       string
	}{
		{"network", fixRefused, fault.CodeUpstreamError.String()},
		{"rate limit", fixProxy429, fault.CodeRateLimited.String()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := gotooltest.New(t, gotooltest.Response{Exit: 1, Stderr: half + tt.line + "\n" + half})
			_, err := boundsRunner(t, g).Download(context.Background(), "example.com/new", "v1.0.0")
			first, _, _ := strings.Cut(tt.line, "\n")
			checkBounded(t, err, tt.code, nil, []string{first})
		})
	}
}

func TestTooOldAfterLongStderr(t *testing.T) {
	t.Parallel()
	g := gotooltest.New(t, gotooltest.Response{Exit: 1, Stderr: filler + "go: " + fixTooOldLocal + "\n"})
	_, err := boundsRunner(t, g).Latest(context.Background(), "example.com/new")
	got, want := fault.Payload(err), fault.Payload(classifyFixture("example.com/new@latest", fixTooOldLocal, ""))
	if got.Code != codes.GoTooOld.String() || !reflect.DeepEqual(got.Details, want.Details) {
		t.Errorf("code %s details %v, want GO_TOO_OLD with %v", got.Code, got.Details, want.Details)
	}
}

func TestVerboseGetsEveryByte(t *testing.T) {
	t.Parallel()
	stderr := "# example.com/bad\n" + filler + "START" + strings.Repeat("v", 3*excerptSide) + "END"
	g := gotooltest.New(t, gotooltest.Response{Exit: 1, Stderr: stderr})
	var log bytes.Buffer
	r := boundsRunner(t, g)
	r.Verbose = &log
	_ = r.Install(context.Background(), boundsBuild(t))
	if log.String() != stderr {
		t.Errorf("verbose copy is %d bytes and differs from go's %d bytes of stderr", log.Len(), len(stderr))
	}
}

// failingWriter fails every write and counts them.
type failingWriter struct{ writes int }

func (f *failingWriter) Write([]byte) (int, error) {
	f.writes++
	return 0, errors.New("verbose stream closed")
}

func TestVerboseFailureChangesNothing(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		resp gotooltest.Response
	}{
		{"success", gotooltest.Response{Stderr: "go: downloading example.com/bad v1.0.0\n" + filler}},
		{"build failure", gotooltest.Response{Exit: 1, Stderr: "# example.com/bad\n" + filler}},
		{"network failure", gotooltest.Response{Exit: 1, Stderr: filler + fixRefused + "\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := gotooltest.New(t, tt.resp)
			r := boundsRunner(t, g)
			want := r.Install(context.Background(), boundsBuild(t))
			verbose := &failingWriter{}
			r.Verbose = verbose
			got := r.Install(context.Background(), boundsBuild(t))
			if (got == nil) != (want == nil) || (got != nil && fault.Payload(got).Code != fault.Payload(want).Code) {
				t.Errorf("with a failing Verbose: %v; without: %v", got, want)
			}
			if verbose.writes != 1 {
				t.Errorf("Verbose written %d times after failing, want 1", verbose.writes)
			}
		})
	}
}

func TestStdoutOverLimit(t *testing.T) {
	t.Parallel()
	big := `{"Path": "example.com/new", "Version": "v1.0.0", "Pad": "` + strings.Repeat("p", stdoutMax) + `"}`
	calls := map[string]func(Runner) error{
		"mod download": func(r Runner) error {
			_, err := r.Download(context.Background(), "example.com/new", "v1.0.0")
			return err
		},
		"list": func(r Runner) error {
			_, err := r.Latest(context.Background(), "example.com/new")
			return err
		},
	}
	for name, call := range calls {
		t.Run(name+" exit 0", func(t *testing.T) {
			t.Parallel()
			g := gotooltest.New(t, gotooltest.Response{Stdout: big})
			p := fault.Payload(call(boundsRunner(t, g)))
			if p.Code != fault.CodeUnknown.String() || p.Fix == "" || !strings.Contains(p.Message, strconv.Itoa(stdoutMax)) || !strings.Contains(p.Message, "go "+name) {
				t.Errorf("payload %+v, want UNKNOWN naming the command and the cap, with a fix", p)
			}
		})
		// A failed go is classified from stderr: stdout it does not read
		// cannot hide a transient failure.
		t.Run(name+" exit 1", func(t *testing.T) {
			t.Parallel()
			g := gotooltest.New(t, gotooltest.Response{Stdout: big, Exit: 1, Stderr: fixRefused})
			if p := fault.Payload(call(boundsRunner(t, g))); p.Code != fault.CodeUpstreamError.String() {
				t.Errorf("payload %+v, want UPSTREAM_ERROR from stderr", p)
			}
		})
	}
}

// go install's stdout is never read, so its size cannot fail an install.
func TestInstallIgnoresStdout(t *testing.T) {
	t.Parallel()
	g := gotooltest.New(t, gotooltest.Response{Stdout: strings.Repeat("p", stdoutMax+1)})
	if err := boundsRunner(t, g).Install(context.Background(), boundsBuild(t)); err != nil {
		t.Errorf("Install = %v, want nil", err)
	}
}

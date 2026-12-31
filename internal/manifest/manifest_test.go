package manifest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/parser"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/codes"
)

const minimal = `schema: 1
platforms: ["linux/amd64"]
binaries: snag: package: "."
`

func TestParseValid(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		src  string
		want Manifest
	}{
		{
			name: "minimal",
			src:  minimal,
			want: Manifest{Schema: 1, Platforms: []string{"linux/amd64"}, Binaries: map[string]Binary{"snag": {Package: "."}}},
		},
		{
			name: "unknown fields at every level",
			src: minimal + `
future: {anything: 1}
binaries: snag: {later: true}
dependencies: chrome: {description: "d", any_of: ["chrome"], obtain: {linux: "l", darwin: "d", windows: "w"}, extra: 1}
`,
			want: Manifest{
				Schema: 1, Platforms: []string{"linux/amd64"},
				Binaries: map[string]Binary{"snag": {Package: "."}},
				Dependencies: map[string]Dependency{"chrome": {
					Description: "d", AnyOf: []string{"chrome"}, Obtain: &Obtain{Linux: "l", Darwin: "d"},
				}},
			},
		},
		{
			name: "tool dependency absent from the index",
			src:  minimal + `dependencies: later: {description: "a tool added later", tool: "not-yet-indexed"}`,
			want: Manifest{
				Schema: 1, Platforms: []string{"linux/amd64"},
				Binaries:     map[string]Binary{"snag": {Package: "."}},
				Dependencies: map[string]Dependency{"later": {Description: "a tool added later", Tool: "not-yet-indexed"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := mustParse(t, []byte(tt.src))
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Parse() = %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestParseFullExample(t *testing.T) {
	t.Parallel()
	src, err := os.ReadFile(filepath.Join("testdata", "valid.cue"))
	if err != nil {
		t.Fatal(err)
	}
	got := mustParse(t, src)
	want := Manifest{
		Schema:    1,
		Platforms: []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"},
		Binaries: map[string]Binary{
			"tk":  {Package: "./cmd/tk", Skill: true},
			"tkv": {Package: "./cmd/tkv", Service: &Service{Probe: []string{"tkv", "status", "--json"}, Stop: []string{"tkv", "stop"}}},
		},
		Data: Data{XDG: map[string][]Tier{"tk": {ConfigTier, StateTier}}, Paths: []string{"~/.tk"}},
		Dependencies: map[string]Dependency{
			"browser": {
				Description: "A Chromium-family browser",
				AnyOf:       []string{"google-chrome", "chromium"},
				Paths:       map[string][]string{"darwin": {"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"}},
				Obtain:      &Obtain{Linux: "Install chromium with your package manager", Darwin: "Install Google Chrome from google.com/chrome"},
			},
			"webctl": {Description: "Drives the browser", Tool: "webctl"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Parse() = %+v\nwant %+v", got, want)
	}
	if got.Dependencies["browser"].IsTool() || !got.Dependencies["webctl"].IsTool() {
		t.Error("IsTool() does not tell the two dependency forms apart")
	}
}

// A stored source must read back to the same manifest, unknown fields kept.
func TestSourceRoundTrip(t *testing.T) {
	t.Parallel()
	src := []byte(minimal + "binaries: snag: completions: true\n")
	m, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	stored := m.Source()
	if !bytes.Equal(stored, src) {
		t.Fatalf("Source() = %q, want %q", stored, src)
	}
	stored[0] = 'x'
	if !bytes.Equal(m.Source(), src) {
		t.Error("Source() shares memory with the manifest")
	}
	again, err := Parse(m.Source())
	if err != nil || !reflect.DeepEqual(again, m) {
		t.Errorf("Parse(Source()) = %+v, %v; want %+v", again, err, m)
	}
	if out, err := json.Marshal(m); err != nil || bytes.Contains(out, []byte("source")) {
		t.Errorf("JSON %s, %v; want the decoded fields only", out, err)
	}
}

// mustParse parses src and checks Source holds it, then clears Source so the
// result compares with a literal Manifest.
func mustParse(t *testing.T, src []byte) Manifest {
	t.Helper()
	m, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if !bytes.Equal(m.Source(), src) {
		t.Errorf("Source() = %q, want the parsed text", m.Source())
	}
	m.source = nil
	return m
}

// Unusual paths that go accepts as import paths stay valid.
func TestParsePackagePaths(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"./snag", "./cmd/foo..bar", "./cmd/compile++", "./cmd/foo~bar", "./x.y/z_1-2"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			m, err := Parse([]byte(strings.Replace(minimal, `"."`, `"`+path+`"`, 1)))
			if err != nil || m.Binaries["snag"].Package != path {
				t.Fatalf("Parse() = %+v, %v; want package %q", m, err, path)
			}
		})
	}
}

func TestParseInvalid(t *testing.T) {
	t.Parallel()
	program := `{description: "d", any_of: ["chrome"], obtain: {linux: "l", darwin: "d"}}`
	tests := []struct {
		name string
		src  string
		// mention is text the message must contain, naming what is wrong.
		mention string
	}{
		{"syntax error", "schema: 1\nplatforms: [", "p3bot.cue:"},
		{"package clause", "package tk\n" + minimal, "package tk"},
		{"import", "import \"strings\"\n" + minimal, `"strings"`},
		{"schema missing", `platforms: ["linux/amd64"]` + "\n" + `binaries: snag: package: "."`, "schema"},
		{"schema zero", strings.Replace(minimal, "schema: 1", "schema: 0", 1), "schema"},
		{"schema not an integer", strings.Replace(minimal, "schema: 1", `schema: "1"`, 1), "schema"},
		{"platforms missing", "schema: 1\nbinaries: snag: package: \".\"", "platforms"},
		{"platforms empty", strings.Replace(minimal, `["linux/amd64"]`, "[]", 1), "platforms"},
		{"platform without arch", strings.Replace(minimal, `"linux/amd64"`, `"linux"`, 1), "platforms.0"},
		{"platform uppercase", strings.Replace(minimal, `"linux/amd64"`, `"Linux/amd64"`, 1), "platforms.0"},
		{"binaries missing", "schema: 1\nplatforms: [\"linux/amd64\"]", "binaries"},
		{"binaries empty", "schema: 1\nplatforms: [\"linux/amd64\"]\nbinaries: {}", "binaries"},
		{"package missing", strings.Replace(minimal, `package: "."`, `skill: true`, 1), "binaries.snag.package"},
		{"package absolute", strings.Replace(minimal, `"."`, `"/cmd/snag"`, 1), "binaries.snag.package"},
		{"package without dot slash", strings.Replace(minimal, `"."`, `"cmd/snag"`, 1), "binaries.snag.package"},
		{"package parent", strings.Replace(minimal, `"."`, `"../snag"`, 1), "binaries.snag.package"},
		{"package parent inside", strings.Replace(minimal, `"."`, `"./cmd/../../snag"`, 1), "binaries.snag.package"},
		{"package bare dot slash", strings.Replace(minimal, `"."`, `"./"`, 1), "binaries.snag.package"},
		{"package wildcard", strings.Replace(minimal, `"."`, `"./..."`, 1), "binaries.snag.package"},
		{"package wildcard below", strings.Replace(minimal, `"."`, `"./cmd/..."`, 1), "binaries.snag.package"},
		{"package wildcard inside a name", strings.Replace(minimal, `"."`, `"./cmd/foo...bar"`, 1), "binaries.snag.package"},
		{"package with a space", strings.Replace(minimal, `"."`, `"./a b"`, 1), "binaries.snag.package"},
		{"package with a version", strings.Replace(minimal, `"."`, `"./cmd/snag@v2"`, 1), "binaries.snag.package"},
		{"package dot element", strings.Replace(minimal, `"."`, `"./cmd/./snag"`, 1), "binaries.snag.package"},
		{"package trailing slash", strings.Replace(minimal, `"."`, `"./cmd/"`, 1), "binaries.snag.package"},
		{"package trailing dot", strings.Replace(minimal, `"."`, `"./cmd/snag."`, 1), "binaries.snag.package"},
		{"package short name", strings.Replace(minimal, `"."`, `"./cmd/foo~1"`, 1), "binaries.snag.package"},
		{"skill not bool", minimal + `binaries: snag: skill: "yes"`, "binaries.snag.skill"},
		{"service probe names another binary", minimal + `binaries: snag: service: {probe: ["tk", "status"], stop: ["snag", "stop"]}`, "binaries.snag.service.probe.0"},
		{"service stop empty", minimal + `binaries: snag: service: {probe: ["snag"], stop: []}`, "binaries.snag.service.stop"},
		{"service stop missing", minimal + `binaries: snag: service: probe: ["snag"]`, "binaries.snag.service.stop"},
		{"data as a list", minimal + `data: ["~/.config/snag"]`, "data"},
		{"data path relative", minimal + `data: paths: [".config/snag"]`, "data.paths.0"},
		{"data path tilde user", minimal + `data: paths: ["~grant/snag"]`, "data.paths.0"},
		{"data unknown tier", minimal + `data: xdg: snag: ["runtime"]`, "data.xdg.snag.0"},
		{"data no tiers", minimal + `data: xdg: snag: []`, "data.xdg.snag"},
		{"data name is a path", minimal + `data: xdg: "../snag": ["config"]`, "data.xdg"},
		{"program and tool", minimal + `dependencies: b: {description: "d", tool: "webctl", any_of: ["chrome"]}`, "dependencies.b"},
		{"tool with obtain", minimal + `dependencies: b: {description: "d", tool: "webctl", obtain: {linux: "l", darwin: "d"}}`, "dependencies.b"},
		{"tool with paths", minimal + `dependencies: b: {description: "d", tool: "webctl", paths: linux: ["/usr/bin/x"]}`, "dependencies.b"},
		{"tool empty", minimal + `dependencies: b: {description: "d", tool: ""}`, "dependencies.b"},
		{"program without obtain", minimal + `dependencies: b: {description: "d", any_of: ["chrome"]}`, "dependencies.b"},
		{"program obtain without darwin", minimal + `dependencies: b: {description: "d", any_of: ["chrome"], obtain: linux: "l"}`, "dependencies.b"},
		{"program any_of empty", minimal + `dependencies: b: {description: "d", any_of: [], obtain: {linux: "l", darwin: "d"}}`, "dependencies.b"},
		{"program relative path", minimal + `dependencies: b: ` + program + "\n" + `dependencies: b: paths: linux: ["bin/chrome"]`, "dependencies.b"},
		{"dependency without description", minimal + `dependencies: b: {tool: "webctl"}`, "dependencies.b"},
		{"non-concrete value", minimal + `data: paths: [string]`, "data.paths.0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := Parse([]byte(tt.src))
			p := requireCode(t, err, codes.ManifestInvalid)
			if p.Fix != invalidFix {
				t.Errorf("fix = %q, want %q", p.Fix, invalidFix)
			}
			if !strings.Contains(p.Message, tt.mention) {
				t.Errorf("message %q does not mention %q", p.Message, tt.mention)
			}
		})
	}
}

func TestParseNewerSchema(t *testing.T) {
	t.Parallel()
	// A newer major may change anything, so the rest of the file is not checked.
	src := "schema: 2\nplatforms: \"every\"\nbinaries: snag: {}"
	_, err := Parse([]byte(src))
	p := requireCode(t, err, codes.ManifestInvalid)
	if p.Fix != "p3bot update p3bot" {
		t.Errorf("fix = %q, want %q", p.Fix, "p3bot update p3bot")
	}
	if !strings.Contains(p.Message, "schema 2") {
		t.Errorf("message %q does not name schema 2", p.Message)
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	t.Run("present", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(minimal), 0o644); err != nil {
			t.Fatal(err)
		}
		m, err := Load(dir)
		if err != nil || m.Binaries["snag"].Package != "." {
			t.Fatalf("Load() = %+v, %v", m, err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		t.Parallel()
		_, err := Load(t.TempDir())
		requireCode(t, err, codes.ManifestMissing)
	})
	t.Run("a directory in its place", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, FileName), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := Load(dir)
		requireCode(t, err, codes.ManifestInvalid)
	})
	t.Run("too large", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		big := minimal + "// " + strings.Repeat("x", maxSize) + "\n"
		if err := os.WriteFile(filepath.Join(dir, FileName), []byte(big), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := Load(dir)
		requireCode(t, err, codes.ManifestInvalid)
	})
}

func TestOwnManifest(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	m, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"}; !reflect.DeepEqual(m.Platforms, want) {
		t.Errorf("platforms = %v, want %v", m.Platforms, want)
	}
	if want := map[string]Binary{"p3bot": {Package: "./cmd/p3bot", Skill: true}}; !reflect.DeepEqual(m.Binaries, want) {
		t.Errorf("binaries = %+v, want %+v", m.Binaries, want)
	}
	if _, err := os.Stat(filepath.Join(root, m.Binaries["p3bot"].Package, "main.go")); err != nil {
		t.Error(err)
	}
}

// TestSchemaAppliesStandalone evaluates the schema and a sample as
// "cue vet schema.cue p3bot.cue" does: two package-less files merged into one
// instance. A constraint held only in a definition would let the
// invalid sample through.
func TestSchemaAppliesStandalone(t *testing.T) {
	t.Parallel()
	tests := []struct {
		sample string
		valid  bool
	}{
		{"valid.cue", true},
		{"invalid.cue", false},
	}
	for _, tt := range tests {
		t.Run(tt.sample, func(t *testing.T) {
			t.Parallel()
			src, err := os.ReadFile(filepath.Join("testdata", tt.sample))
			if err != nil {
				t.Fatal(err)
			}
			instance, err := parser.ParseFile("schema.cue", schemaSrc)
			if err != nil {
				t.Fatal(err)
			}
			sample, err := parser.ParseFile(tt.sample, src)
			if err != nil {
				t.Fatal(err)
			}
			instance.Decls = append(instance.Decls, sample.Decls...)
			v := cuecontext.New().BuildFile(instance)
			err = v.Err()
			if err == nil {
				err = v.Validate(cue.Concrete(true))
			}
			if (err == nil) != tt.valid {
				t.Errorf("valid = %v, want %v (err %v)", err == nil, tt.valid, err)
			}
			if _, perr := Parse(src); (perr == nil) != tt.valid {
				t.Errorf("Parse() disagrees with the standalone schema: %v", perr)
			}
		})
	}
}

func requireCode(t *testing.T, err error, want interface {
	String() string
	Exit() int
}) *fault.ErrorPayload {
	t.Helper()
	if err == nil {
		t.Fatalf("error = nil, want %s", want)
	}
	p := fault.Payload(err)
	if p.Code != want.String() || p.Exit() != want.Exit() {
		t.Fatalf("code %s exit %d, want %s exit %d (%v)", p.Code, p.Exit(), want, want.Exit(), err)
	}
	if p.Message == "" || p.Fix == "" {
		t.Fatalf("payload %+v lacks a message or fix", p)
	}
	return p
}

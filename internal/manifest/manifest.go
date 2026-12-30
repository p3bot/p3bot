// Package manifest reads and validates p3bot.cue, the manifest at the root of
// a p3bot tool's module that says what each version builds and needs.
//
// A manifest is evaluated as data against the embedded schema: it may not
// import packages or declare a package, so evaluating one never reaches the
// network or the filesystem.
package manifest

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/parser"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/cueerr"
)

// FileName is the manifest's name at the module root.
const FileName = "p3bot.cue"

// SchemaMajor is the manifest schema major this p3bot reads.
const SchemaMajor = 1

// maxSize bounds what is read from a downloaded module. Real manifests are a
// few hundred bytes.
const maxSize = 1 << 20

//go:embed schema.cue
var schemaSrc []byte

// Manifest is one version's p3bot.cue. The fields hold what this p3bot
// reads; Source keeps the whole file, including fields from a later schema 1
// revision, so a stored manifest stays complete for a newer p3bot.
type Manifest struct {
	Schema       int                   `json:"schema"`
	Platforms    []string              `json:"platforms"`
	Binaries     map[string]Binary     `json:"binaries"`
	Data         Data                  `json:"data,omitzero"`
	Dependencies map[string]Dependency `json:"dependencies,omitempty"`

	source []byte
}

// Source returns the validated p3bot.cue text. Parse it again to read it.
func (m Manifest) Source() []byte { return bytes.Clone(m.source) }

// Binary is one binary the module builds.
type Binary struct {
	// Package is "." or a "./" path relative to the module root.
	Package string   `json:"package"`
	Skill   bool     `json:"skill,omitempty"`
	Service *Service `json:"service,omitempty"`
}

// Service is how to probe and stop a binary's background process. Each argv
// starts with the binary's name. The probe exits 0 and prints
// {"running":bool,"version":"..."}; anything else means the check failed.
type Service struct {
	Probe []string `json:"probe"`
	Stop  []string `json:"stop"`
}

// Data is where the module's binaries keep what an uninstall leaves behind.
type Data struct {
	// XDG lists tiers of the clikit/xdg directories, keyed by the CLI name
	// they are resolved for.
	XDG map[string][]Tier `json:"xdg,omitempty"`
	// Paths are the locations outside those tiers, absolute or under ~/.
	Paths []string `json:"paths,omitempty"`
}

// Tier is one of the directories clikit/xdg resolves for a CLI.
type Tier string

// The tiers the schema accepts.
const (
	ConfigTier Tier = "config"
	DataTier   Tier = "data"
	StateTier  Tier = "state"
	CacheTier  Tier = "cache"
)

// Dependency is a program or another p3bot tool a binary needs. The schema
// guarantees exactly one form: a tool dependency sets only Tool, and a
// program dependency sets AnyOf and Obtain and may set Paths.
type Dependency struct {
	Description string `json:"description"`
	// Tool names another p3bot tool. It may be absent from this p3bot's index.
	Tool string `json:"tool,omitempty"`
	// AnyOf lists command names looked up on PATH.
	AnyOf []string `json:"any_of,omitempty"`
	// Paths lists extra places to look, keyed by GOOS.
	Paths  map[string][]string `json:"paths,omitempty"`
	Obtain *Obtain             `json:"obtain,omitempty"`
}

// IsTool reports whether d names another p3bot tool rather than a program.
func (d Dependency) IsTool() bool { return d.Tool != "" }

// Obtain says how to get a missing program on each platform.
type Obtain struct {
	Linux  string `json:"linux"`
	Darwin string `json:"darwin"`
}

// Load reads FileName from the module directory dir. A missing file is
// MANIFEST_MISSING; anything else that is not a valid schema 1 manifest is
// MANIFEST_INVALID.
func Load(dir string) (Manifest, error) {
	src, err := readFile(filepath.Join(dir, FileName))
	if errors.Is(err, fs.ErrNotExist) {
		return Manifest{}, codes.ManifestMissing.New(
			"no "+FileName+" at the module root, so this version cannot be installed by p3bot",
			"install a newer version of the tool that ships "+FileName)
	}
	if err != nil {
		return Manifest{}, codes.ManifestInvalid.New("reading "+FileName+": "+err.Error(), invalidFix).WithCause(err)
	}
	return Parse(src)
}

const invalidFix = "install another version of the tool, and report the manifest problem to its maintainers"

// Parse validates src, the contents of a p3bot.cue, against the schema.
func Parse(src []byte) (Manifest, error) {
	file, err := parser.ParseFile(FileName, src)
	if err != nil {
		return Manifest{}, invalid(cueerr.Describe(FileName, err), err)
	}
	if file.PackageName() != "" {
		return Manifest{}, invalid(FileName+" declares package "+file.PackageName()+"; a manifest has no package clause", nil)
	}
	var imports []string
	for spec := range file.ImportSpecs() {
		imports = append(imports, spec.Path.Value)
	}
	if len(imports) > 0 {
		return Manifest{}, invalid(fmt.Sprintf("%s imports %s; a manifest is data and imports nothing", FileName, strings.Join(imports, ", ")), nil)
	}

	ctx := cuecontext.New()
	data := ctx.BuildFile(file)
	if err := data.Err(); err != nil {
		return Manifest{}, invalid(cueerr.Describe(FileName, err), err)
	}
	// A newer major is checked before the schema, whose own error would only
	// say 2 conflicts with 1.
	if major, err := data.LookupPath(cue.ParsePath("schema")).Int64(); err == nil && major > SchemaMajor {
		return Manifest{}, codes.ManifestInvalid.New(
			fmt.Sprintf("%s uses schema %d; this p3bot reads schema %d", FileName, major, SchemaMajor),
			"p3bot update p3bot")
	}

	v := ctx.CompileBytes(schemaSrc, cue.Filename("schema.cue")).Unify(data)
	if err := v.Validate(cue.Concrete(true)); err != nil {
		return Manifest{}, invalid(cueerr.Describe(FileName, err), err)
	}
	var m Manifest
	if err := v.Decode(&m); err != nil {
		return Manifest{}, invalid(cueerr.Describe(FileName, err), err)
	}
	m.source = bytes.Clone(src)
	return m, nil
}

func invalid(message string, cause error) error {
	err := codes.ManifestInvalid.New("invalid manifest: "+message, invalidFix)
	if cause != nil {
		err = err.WithCause(cause)
	}
	return err
}

func readFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	// Read only, so a close error cannot lose data.
	defer func() { _ = f.Close() }()
	src, err := io.ReadAll(io.LimitReader(f, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(src) > maxSize {
		return nil, fmt.Errorf("larger than %d bytes", maxSize)
	}
	return src, nil
}

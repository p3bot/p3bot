// Package record keeps p3bot's evidence of ownership: one JSON record per
// installed binary in the state tier, and the state lock that serialises
// every change to records and installed files.
//
// A file is owned only when a record names its path and the file's SHA-256
// matches the record. A name on PATH is never evidence.
package record

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/p3bot/x/clikit/atomicfile"
	"github.com/p3bot/x/clikit/fault"
	"github.com/p3bot/x/clikit/xdg"

	"github.com/p3bot/p3bot/internal/codes"
	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/shellquote"
)

// Format is the record format this p3bot writes and reads.
const Format = 1

// Source is how every recorded binary was built.
const Source = "go"

// SelfModule is p3bot's own module, whose record gets repair fixes that do
// not depend on the p3bot binary being usable.
const SelfModule = "github.com/p3bot/p3bot"

// SelfInstall is the go command that installs a fresh p3bot outside p3bot.
const SelfInstall = "go install " + SelfModule + "/cmd/p3bot@latest"

// Build is what an installed binary is: the fields of a finished install.
type Build struct {
	// Package is the main package's import path.
	Package    string
	Version    string
	SHA256     string
	GoVersion  string
	GoRequires string
	// InstalledAt is when the binary was placed or claimed.
	InstalledAt time.Time
	// Manifest is the p3bot.cue text of Version, so offline commands can
	// describe the installed version.
	Manifest string
}

// Pending is a change in flight: the binary's intended Build, where its new
// file is staged, the hash of the file it replaces, and every binary in the
// same change.
type Pending struct {
	Build
	// Staging is the staged new binary.
	Staging string
	// PreviousSHA256 is the hash of the file the change replaces, empty when
	// there was none.
	PreviousSHA256 string
	// Binaries names every binary in the change, this one included.
	Binaries []string
}

// Record is one binary's ownership record. Installed is the last finished
// state, nil until a first install finishes. A record with neither Installed
// nor Pending is never written.
type Record struct {
	Tool   string
	Module string
	Path   string
	// Installed is nil while a fresh install is in flight.
	Installed *Build
	Pending   *Pending
}

type wireBuild struct {
	Package     string    `json:"package"`
	Version     string    `json:"version"`
	SHA256      string    `json:"sha256"`
	Source      string    `json:"source"`
	GoVersion   string    `json:"go_version"`
	GoRequires  string    `json:"go_requires"`
	InstalledAt time.Time `json:"installed_at"`
	Manifest    string    `json:"manifest"`
}

type wirePending struct {
	wireBuild
	Staging        string   `json:"staging"`
	PreviousSHA256 string   `json:"previous_sha256"`
	Binaries       []string `json:"binaries"`
}

// wireRecord is a record as stored. The finished fields sit at the top level
// and are absent while a fresh install is in flight.
type wireRecord struct {
	Format      int          `json:"format"`
	Tool        string       `json:"tool"`
	Module      string       `json:"module"`
	Path        string       `json:"path"`
	Package     string       `json:"package,omitempty"`
	Version     string       `json:"version,omitempty"`
	SHA256      string       `json:"sha256,omitempty"`
	Source      string       `json:"source,omitempty"`
	GoVersion   string       `json:"go_version,omitempty"`
	GoRequires  string       `json:"go_requires,omitempty"`
	InstalledAt *time.Time   `json:"installed_at,omitempty"`
	Manifest    string       `json:"manifest,omitempty"`
	Pending     *wirePending `json:"pending,omitempty"`
}

func toWire(b Build) wireBuild {
	return wireBuild{
		Package: b.Package, Version: b.Version, SHA256: b.SHA256, Source: Source,
		GoVersion: b.GoVersion, GoRequires: b.GoRequires, InstalledAt: b.InstalledAt.UTC(), Manifest: b.Manifest,
	}
}

func (w wireBuild) build() Build {
	return Build{
		Package: w.Package, Version: w.Version, SHA256: w.SHA256, GoVersion: w.GoVersion,
		GoRequires: w.GoRequires, InstalledAt: w.InstalledAt, Manifest: w.Manifest,
	}
}

func (r Record) marshal() ([]byte, error) {
	w := wireRecord{Format: Format, Tool: r.Tool, Module: r.Module, Path: r.Path}
	if r.Installed != nil {
		b := toWire(*r.Installed)
		w.Package, w.Version, w.SHA256, w.Source = b.Package, b.Version, b.SHA256, b.Source
		w.GoVersion, w.GoRequires, w.InstalledAt, w.Manifest = b.GoVersion, b.GoRequires, &b.InstalledAt, b.Manifest
	}
	if r.Pending != nil {
		w.Pending = &wirePending{
			wireBuild: toWire(r.Pending.Build), Staging: r.Pending.Staging,
			PreviousSHA256: r.Pending.PreviousSHA256, Binaries: r.Pending.Binaries,
		}
	}
	data, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// validate checks r as a record of tool before it is written or after it is
// read, so an illegal record never reaches a caller or the disk.
func (r Record) validate(tool index.Tool) error {
	switch {
	case r.Tool != tool.Name:
		return fmt.Errorf("names tool %q", r.Tool)
	case r.Module != tool.Module:
		return fmt.Errorf("names module %q, but %s is built from %s", r.Module, tool.Name, tool.Module)
	case !filepath.IsAbs(r.Path) || filepath.Clean(r.Path) != r.Path:
		return fmt.Errorf("path %q is not a clean absolute path", r.Path)
	case filepath.Base(r.Path) != tool.Name:
		return fmt.Errorf("path %q does not end in %s", r.Path, tool.Name)
	case r.Installed == nil && r.Pending == nil:
		return errors.New("has neither a finished install nor a pending change")
	}
	if r.Installed != nil {
		if err := r.Installed.validate(); err != nil {
			return err
		}
	}
	if p := r.Pending; p != nil {
		if err := p.validate(); err != nil {
			return fmt.Errorf("pending: %w", err)
		}
		switch {
		case !filepath.IsAbs(p.Staging) || filepath.Base(p.Staging) != tool.Name:
			return fmt.Errorf("pending: staging %q is not an absolute path ending in %s", p.Staging, tool.Name)
		case p.PreviousSHA256 != "" && !isSHA256(p.PreviousSHA256):
			return fmt.Errorf("pending: previous_sha256 %q is not a SHA-256", p.PreviousSHA256)
		case !slices.Contains(p.Binaries, tool.Name):
			return fmt.Errorf("pending: binaries %v do not include %s", p.Binaries, tool.Name)
		}
		for _, b := range p.Binaries {
			if t, ok := index.Lookup(b); !ok || t.Module != tool.Module {
				return fmt.Errorf("pending: binary %q is not built from %s", b, tool.Module)
			}
		}
	}
	return nil
}

func (b Build) validate() error {
	switch {
	case b.Package == "":
		return errors.New("package is empty")
	case !semver.IsValid(b.Version):
		return fmt.Errorf("version %q is not a semantic version", b.Version)
	case !isSHA256(b.SHA256):
		return fmt.Errorf("sha256 %q is not a SHA-256", b.SHA256)
	case b.GoVersion == "":
		return errors.New("go_version is empty")
	case b.InstalledAt.IsZero():
		return errors.New("installed_at is unset")
	case b.Manifest == "":
		return errors.New("manifest is empty")
	}
	return nil
}

func isSHA256(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && strings.ToLower(s) == s
}

// Store reads and writes the records in a state tier.
type Store struct {
	// Dir is the state tier directory.
	Dir string
	// BinDir is the current bin dir, named in the fix for a malformed record
	// because such a record cannot be trusted for its own path.
	BinDir string
}

// File returns the path of tool's record. It is named for the tool, so even
// an unreadable record says whose it is.
func (s Store) File(tool string) string {
	return filepath.Join(s.Dir, "records", tool+".json")
}

// Read returns tool's record, or nil when it has none. A record that cannot
// be read or trusted is RECORD_INVALID with a fix naming this tool's files.
func (s Store) Read(tool index.Tool) (*Record, error) {
	file := s.File(tool.Name)
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, s.malformed(tool, err.Error())
	}
	var w wireRecord
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		// A newer format may add fields, so its format number is read alone.
		var f struct {
			Format int `json:"format"`
		}
		if json.Unmarshal(data, &f) == nil && f.Format > Format {
			return nil, s.newer(tool, f.Format)
		}
		return nil, s.malformed(tool, err.Error())
	}
	if w.Format > Format {
		return nil, s.newer(tool, w.Format)
	}
	if w.Format != Format {
		return nil, s.malformed(tool, fmt.Sprintf("format %d is unknown", w.Format))
	}
	r := Record{Tool: w.Tool, Module: w.Module, Path: w.Path}
	if w.InstalledAt != nil || w.Version != "" || w.SHA256 != "" || w.Package != "" || w.Source != "" ||
		w.GoVersion != "" || w.GoRequires != "" || w.Manifest != "" {
		if w.Source != Source {
			return nil, s.malformed(tool, fmt.Sprintf("source %q is not %q", w.Source, Source))
		}
		b := wireBuild{Package: w.Package, Version: w.Version, SHA256: w.SHA256, GoVersion: w.GoVersion,
			GoRequires: w.GoRequires, Manifest: w.Manifest}
		if w.InstalledAt != nil {
			b.InstalledAt = *w.InstalledAt
		}
		installed := b.build()
		r.Installed = &installed
	}
	if p := w.Pending; p != nil {
		if p.Source != Source {
			return nil, s.malformed(tool, fmt.Sprintf("pending source %q is not %q", p.Source, Source))
		}
		r.Pending = &Pending{Build: p.build(), Staging: p.Staging, PreviousSHA256: p.PreviousSHA256, Binaries: p.Binaries}
	}
	if err := r.validate(tool); err != nil {
		return nil, s.malformed(tool, err.Error())
	}
	return &r, nil
}

// Write stores r atomically. A record that fails validation is a p3bot bug
// and is refused before anything is written.
func (s Store) Write(r Record) error {
	tool, ok := index.Lookup(r.Tool)
	if !ok {
		return fmt.Errorf("writing a record for unmanaged tool %q", r.Tool)
	}
	if err := r.validate(tool); err != nil {
		return fmt.Errorf("refusing to write an invalid record for %s: %w", r.Tool, err)
	}
	data, err := r.marshal()
	if err != nil {
		return err
	}
	file := s.File(r.Tool)
	if err := xdg.Ensure(filepath.Dir(file)); err != nil {
		return writeErr(file, err)
	}
	if err := atomicfile.Write(file, data, 0o600); err != nil {
		return writeErr(file, err)
	}
	return nil
}

// Remove deletes tool's record. A missing record is not an error.
func (s Store) Remove(tool string) error {
	err := os.Remove(s.File(tool))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return writeErr(s.File(tool), err)
	}
	return nil
}

func writeErr(file string, err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return fault.CodePermissionDenied.New("cannot write the install record "+file+": "+err.Error(),
			"make "+filepath.Dir(file)+" writable by your user").WithCause(err)
	}
	return fault.CodeUnknown.New("writing the install record "+file+": "+err.Error(),
		"check the state directory "+filepath.Dir(file)+" and free disk space, then retry").WithCause(err)
}

func (s Store) newer(tool index.Tool, format int) error {
	msg := fmt.Sprintf("the install record %s has format %d, and this p3bot reads format %d", s.File(tool.Name), format, Format)
	fix := "p3bot update p3bot"
	if tool.Module == SelfModule {
		fix = "run " + SelfInstall + ", then use that copy of p3bot"
	}
	return codes.RecordInvalid.New(msg, fix).WithDetails([2]string{"tool", tool.Name}, [2]string{"record", s.File(tool.Name)})
}

func (s Store) malformed(tool index.Tool, reason string) error {
	file := s.File(tool.Name)
	bin := filepath.Join(s.BinDir, tool.Name)
	msg := fmt.Sprintf("the install record %s for %s is malformed (%s), so the file it names cannot be trusted; a copy installed under an earlier bin dir may remain",
		file, tool.Name, reason)
	remove := fmt.Sprintf("check %s, then remove both it and the record: rm %s %s",
		bin, shellquote.Word(bin), shellquote.Word(file))
	fix := remove + ", then run p3bot install " + tool.Name
	if tool.Module == SelfModule {
		fix = remove + ", then run " + SelfInstall + " and run that copy with: install p3bot"
	}
	return codes.RecordInvalid.New(msg, fix).WithDetails([2]string{"tool", tool.Name}, [2]string{"record", file})
}

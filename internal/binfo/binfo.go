// Package binfo reads the build information Go embeds in a binary: the package
// and module it was built from, the module version and checksum, and the
// toolchain. It is the only evidence p3bot takes of what a binary is, because
// several tools print "dev" for --version under go install.
package binfo

import (
	"debug/buildinfo"
	"fmt"
	"strings"

	"golang.org/x/mod/semver"
)

// Info is the build information of one binary.
type Info struct {
	// Package is the main package's import path.
	Package string
	// Module is the main module's path.
	Module string
	// Version is the main module's version: "(devel)" or empty for a local
	// build, a semantic version for go install of a published one.
	Version string
	// Sum is the main module's checksum, set only when go install fetched a
	// published version.
	Sum string
	// GoVersion is the toolchain that built the binary, such as go1.27.1.
	GoVersion string
}

// Read returns the build information of the binary at path.
func Read(path string) (Info, error) {
	bi, err := buildinfo.ReadFile(path)
	if err != nil {
		return Info{}, err
	}
	return Info{
		Package:   bi.Path,
		Module:    bi.Main.Path,
		Version:   bi.Main.Version,
		Sum:       bi.Main.Sum,
		GoVersion: bi.GoVersion,
	}, nil
}

// Published reports whether the binary was built by go install from a
// published module version: the version is semantic and the checksum is set.
func (i Info) Published() bool {
	return semver.IsValid(i.Version) && i.Sum != ""
}

// String describes the binary for a message, such as
// "github.com/p3bot/tk/cmd/tk from github.com/p3bot/tk@v0.4.0, built by go1.27.1".
func (i Info) String() string {
	var b strings.Builder
	b.WriteString(orUnknown(i.Package, "unknown package"))
	fmt.Fprintf(&b, " from %s@%s", orUnknown(i.Module, "unknown module"), orUnknown(i.Version, "unknown version"))
	if i.Sum == "" {
		b.WriteString(" (no module checksum)")
	}
	if i.GoVersion != "" {
		b.WriteString(", built by " + i.GoVersion)
	}
	return b.String()
}

func orUnknown(s, unknown string) string {
	if s == "" {
		return unknown
	}
	return s
}

// Describe describes the file at path for a message: its build information,
// or that it has none p3bot can read.
func Describe(path string) string {
	info, err := Read(path)
	if err != nil {
		return "a file p3bot cannot read build information from"
	}
	return info.String()
}

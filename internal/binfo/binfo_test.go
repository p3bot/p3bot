package binfo_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/p3bot/p3bot/internal/binfo"
	"github.com/p3bot/p3bot/internal/binfo/binfotest"
)

func TestReadRoundTrip(t *testing.T) {
	t.Parallel()
	want := binfo.Info{
		Package:   "github.com/p3bot/tk/cmd/tk",
		Module:    "github.com/p3bot/tk",
		Version:   "v0.4.0",
		Sum:       "h1:abc=",
		GoVersion: "go1.27.1",
	}
	path := filepath.Join(t.TempDir(), "tk")
	if err := os.WriteFile(path, binfotest.Exe(t, want, ""), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := binfo.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("Read() = %+v, want %+v", got, want)
	}
	if !got.Published() {
		t.Error("Published() = false for a semantic version with a checksum")
	}
}

func TestReadNotGo(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := binfo.Read(path); err == nil {
		t.Error("Read() of a shell script succeeded")
	}
}

func TestPublished(t *testing.T) {
	t.Parallel()
	tests := []struct {
		info binfo.Info
		want bool
	}{
		{binfo.Info{Version: "v1.0.0", Sum: "h1:x="}, true},
		{binfo.Info{Version: "(devel)", Sum: ""}, false},
		{binfo.Info{Version: "v1.0.0"}, false},
		{binfo.Info{Sum: "h1:x="}, false},
	}
	for _, tt := range tests {
		if got := tt.info.Published(); got != tt.want {
			t.Errorf("%+v.Published() = %v, want %v", tt.info, got, tt.want)
		}
	}
}

func TestString(t *testing.T) {
	t.Parallel()
	s := binfo.Info{Package: "github.com/p3bot/p3bot/cmd/p3bot", Module: "github.com/p3bot/p3bot", Version: "(devel)", GoVersion: "go1.27.1"}.String()
	for _, want := range []string{"github.com/p3bot/p3bot/cmd/p3bot", "github.com/p3bot/p3bot@(devel)", "no module checksum", "go1.27.1"} {
		if !strings.Contains(s, want) {
			t.Errorf("String() = %q, want it to contain %q", s, want)
		}
	}
}

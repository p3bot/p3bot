package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/p3bot/p3bot/internal/codes"
)

// quickstart runs no go, so it works with the network blocked, and its
// JSON data holds the prompt alone.
func TestQuickstartJSON(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	h.recordAt("tk", "v0.4.0", tkManifest, quietTool)
	h.recordAt("tkv", "v0.4.0", tkManifest, quietTool)
	agents := filepath.Join(h.root, "agents")
	writeFile(t, filepath.Join(agents, "claude"), []byte("#!/bin/sh\n"))
	writeFile(t, filepath.Join(agents, "codex"), []byte("#!/bin/sh\n"))
	h.setPath(h.bin, agents)

	r := h.run("quickstart", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("exit %d %s %s", r.exit, r.stdout, r.stderr)
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(env.Data, &data); err != nil || len(data) != 1 {
		t.Fatalf("data = %s, want only prompt", env.Data)
	}
	var prompt string
	if err := json.Unmarshal(data["prompt"], &prompt); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Agents on PATH: claude-code, codex\n", "tk skill install", "p3bot get kagi", "p3bot install start kagi snag webctl hotseat kb p3bot"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("prompt lacks %q:\n%s", want, prompt)
		}
	}
	if calls := h.g.Calls(t); len(calls) != 0 {
		t.Errorf("go ran: %v", calls)
	}

	r = h.run("quickstart")
	if r.exit != 0 || r.stdout != prompt {
		t.Errorf("text: exit %d, stdout differs from the JSON prompt:\n%s", r.exit, r.stdout)
	}
}

// With the home directory unreadable but every directory set absolutely,
// configuration resolves, agents on PATH are named, and the run warns.
func TestQuickstartHomeUnknown(t *testing.T) {
	t.Parallel()
	h := newInstallHarness(t)
	agents := filepath.Join(h.root, "agents")
	writeFile(t, filepath.Join(agents, "claude"), []byte("#!/bin/sh\n"))
	h.setPath(h.bin, agents)
	delete(h.env, "HOME")

	r := h.run("quickstart", "--json")
	env := decodeOne(t, r.stdout)
	if r.exit != 0 || env.Status != "ok" {
		t.Fatalf("exit %d %s %s", r.exit, r.stdout, r.stderr)
	}
	var data struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(data.Prompt, "Agents on PATH: claude-code\n") || !strings.Contains(data.Prompt, "p3bot env") {
		t.Errorf("prompt:\n%s", data.Prompt)
	}
	found := false
	for _, w := range env.Warnings {
		found = found || w.Code == codes.HomeUnknown.String()
	}
	if !found {
		t.Errorf("warnings = %+v, want HOME_UNKNOWN", env.Warnings)
	}
	if _, err := os.Stat(h.bin); !os.IsNotExist(err) {
		t.Errorf("quickstart created the bin dir: %v", err)
	}
	if calls := h.g.Calls(t); len(calls) != 0 {
		t.Errorf("go ran: %v", calls)
	}
}

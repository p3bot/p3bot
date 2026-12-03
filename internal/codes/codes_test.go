package codes

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/p3bot/x/clikit/fault"
)

// TestDeclarations holds p3bot's own rule on top of fault.MustDomain's checks:
// a usage failure takes a canonical code, so no domain code exits 2.
func TestDeclarations(t *testing.T) {
	t.Parallel()
	if len(declared) == 0 {
		t.Fatal("no domain codes declared")
	}
	for _, c := range declared {
		if c.Exit() == fault.ExitUsage {
			t.Errorf("%s exits %d; use a canonical usage code", c, c.Exit())
		}
	}
}

// fault.MustDomain does not detect a name declared twice.
func TestDeclaredNamesAreUnique(t *testing.T) {
	t.Parallel()
	seen := make(map[string]bool)
	for _, c := range declared {
		if seen[c.String()] {
			t.Errorf("%s is declared more than once", c)
		}
		seen[c.String()] = true
	}
}

func TestNewCarriesExitCode(t *testing.T) {
	t.Parallel()
	for _, c := range declared {
		err := fmt.Errorf("installing snag: %w", c.New("m", "f"))
		p := fault.Payload(err)
		if p.Code != c.String() || p.Exit() != c.Exit() || fault.ExitCode(err) != c.Exit() {
			t.Errorf("%s: payload %+v exit %d, want exit %d", c, p, fault.ExitCode(err), c.Exit())
		}
	}
}

// Later commands report a per-tool error inside data; its shape is part of the API.
func TestErrorPayloadInsideData(t *testing.T) {
	t.Parallel()
	data := []struct {
		Tool  string              `json:"tool"`
		Error *fault.ErrorPayload `json:"error"`
	}{
		{"snag", fault.Payload(fault.CodeRateLimited.New("429", "retry"))},
		{"tk", fault.Payload(Timeout.New("timed out", "p3bot install tk --timeout 5m"))},
		{"kagi", fault.Payload(BuildFailed.New("go build failed", "p3bot doctor").WithValidValues("a"))},
	}
	got, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"tool":"snag","error":{"code":"RATE_LIMITED","message":"429","fix":"retry","transient":true}},` +
		`{"tool":"tk","error":{"code":"TIMEOUT","message":"timed out","fix":"p3bot install tk --timeout 5m","transient":true}},` +
		`{"tool":"kagi","error":{"code":"BUILD_FAILED","message":"go build failed","fix":"p3bot doctor","valid_values":["a"],"transient":false}}]`
	if string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

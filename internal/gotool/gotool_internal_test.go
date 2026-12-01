package gotool

import (
	"context"
	"reflect"
	"testing"

	"github.com/p3bot/p3bot/internal/gotool/gotooltest"
)

func TestRunOverrides(t *testing.T) {
	t.Parallel()
	g := gotooltest.New(t, gotooltest.Response{})
	r := Runner{Env: []string{"PATH=" + g.Path(), "GOBIN=/home/u/go/bin", "CGO_ENABLED=1", "TMPDIR=" + t.TempDir()}}
	extra := []string{"GOBIN=/staging", "CGO_ENABLED=0", "GOWORK=/override.work", "GO111MODULE=auto"}
	if _, err := r.run(context.Background(), extra, "version"); err != nil {
		t.Fatal(err)
	}
	c := g.Last(t)
	want := map[string]string{"GOBIN": "/staging", "CGO_ENABLED": "0", "GOWORK": "off", "GO111MODULE": "on"}
	for k, v := range want {
		if c.Env[k] != v {
			t.Errorf("%s = %q, want %q", k, c.Env[k], v)
		}
	}
}

func TestTempParent(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"/var/tmp/u": "/var/tmp/u", "": "/tmp", "tmp": "/tmp", "./x": "/tmp"} {
		if got := tempParent(in); got != want {
			t.Errorf("tempParent(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMergeEnv(t *testing.T) {
	t.Parallel()
	got := mergeEnv([]string{"A=1", "B=2", "A=3", "NOEQ"}, []string{"B=4", "C=5"}, []string{"A=6"})
	if want := []string{"A=6", "B=4", "NOEQ", "C=5"}; !reflect.DeepEqual(got, want) {
		t.Errorf("mergeEnv() = %q, want %q", got, want)
	}
}

package request_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/p3bot/x/clikit/fault"

	"github.com/p3bot/p3bot/internal/index"
	"github.com/p3bot/p3bot/internal/request"
)

func TestParse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		args []string
		code string
		fix  string
	}{
		{[]string{"tk", "nope"}, fault.CodeNotFound.String(), "name tools from the valid values"},
		{[]string{"tk@"}, fault.CodeInvalidArgument.String(), "p3bot update tk@<version>"},
		{[]string{"tk@v 1"}, fault.CodeInvalidArgument.String(), "p3bot update tk@<version>"},
		{[]string{"tk@v1", "tk@v2"}, fault.CodeInvalidArgument.String(), "name tk once"},
		{[]string{"tk@v1", "tkv@v2"}, fault.CodeInvalidArgument.String(), "p3bot update tk@v1 tkv@v1"},
	}
	for _, tt := range tests {
		_, err := request.Parse("update", tt.args)
		p := fault.Payload(err)
		if p == nil || p.Code != tt.code || !strings.Contains(p.Fix, tt.fix) || p.Message == "" {
			t.Errorf("%q: error %+v, want %s with fix containing %q", tt.args, p, tt.code, tt.fix)
		}
	}
	specs, err := request.Parse("install", []string{"tkv", "kagi@v1.0.0", "tkv", "tk@v1"})
	if err != nil || !reflect.DeepEqual(request.Names(specs), []string{"tkv", "kagi", "tk"}) {
		t.Errorf("Parse = %v, %v", request.Names(specs), err)
	}
}

func TestArgs(t *testing.T) {
	t.Parallel()
	specs, err := request.Parse("update", []string{"tkv", "tk@v1.2.3", "kagi@<v0.4"})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := request.Args(specs), []string{"tkv", "tk@v1.2.3", "kagi@<v0.4"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Args = %q, want %q", got, want)
	}
}

func TestModules(t *testing.T) {
	t.Parallel()
	specs, err := request.Parse("update", []string{"tkv", "kagi", "tk@v1"})
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := index.Lookup("tk")
	tkv, _ := index.Lookup("tkv")
	kagi, _ := index.Lookup("kagi")
	want := []request.Module{
		{Path: tk.Module, Specs: []request.Spec{{Tool: tkv}, {Tool: tk, Query: "v1"}}, Pin: "v1"},
		{Path: kagi.Module, Specs: []request.Spec{{Tool: kagi}}},
	}
	if got := request.Modules(specs); !reflect.DeepEqual(got, want) {
		t.Errorf("Modules = %+v\nwant %+v", got, want)
	}
}

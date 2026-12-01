package cueerr

import (
	"strings"
	"testing"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
)

func TestDescribe(t *testing.T) {
	t.Parallel()
	ctx := cuecontext.New()
	schema := ctx.CompileString("#Config: {port: int, name: string}", cue.Filename("schema.cue")).
		LookupPath(cue.ParsePath("#Config"))
	user := ctx.CompileString("port: \"80\"\nname: 1\n", cue.Filename("user.cue"))
	err := schema.Unify(user).Validate(cue.Concrete(true))
	if err == nil {
		t.Fatal("Validate() = nil, want errors")
	}
	got := Describe("user.cue", err)
	for _, want := range []string{"user.cue:1:7: port: ", "user.cue:2:7: name: "} {
		if !strings.Contains(got, want) {
			t.Errorf("Describe() = %q, want it to contain %q", got, want)
		}
	}
	if strings.Contains(got, "#Config") || strings.Contains(got, "schema.cue") || strings.Contains(got, "\n") {
		t.Errorf("Describe() = %q, want one line naming only the user's file and fields", got)
	}
}

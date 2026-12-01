// Package cueerr renders CUE evaluation errors as one line of text.
package cueerr

import (
	"fmt"
	"slices"
	"strings"

	cueerrors "cuelang.org/go/cue/errors"
)

// Describe renders err as "file:line:col: field: message" entries joined by
// "; ", locating each in file rather than in an embedded schema. Definition
// path elements such as #Config are left out, because the user never wrote
// them.
func Describe(file string, err error) string {
	var parts []string
	for _, e := range cueerrors.Errors(err) {
		loc := file
		for _, pos := range cueerrors.Positions(e) {
			if pos.Filename() == file {
				loc = fmt.Sprintf("%s:%d:%d", file, pos.Line(), pos.Column())
				break
			}
		}
		format, args := e.Msg()
		msg := fmt.Sprintf(format, args...)
		path := slices.DeleteFunc(e.Path(), func(s string) bool { return strings.HasPrefix(s, "#") })
		if field := strings.Join(path, "."); field != "" {
			msg = field + ": " + msg
		}
		parts = append(parts, loc+": "+strings.Join(strings.Fields(msg), " "))
	}
	return strings.Join(parts, "; ")
}

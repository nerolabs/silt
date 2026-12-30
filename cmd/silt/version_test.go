package main

import (
	"runtime/debug"
	"strings"
	"testing"
)

// THE VERSION NAMES THE COMMIT, says when the code differs from it, and never invents one.
func TestVersionNamesTheCommit(t *testing.T) {
	rev := debug.BuildSetting{Key: "vcs.revision", Value: "abc123"}
	for _, c := range []struct {
		in   []debug.BuildSetting
		want string
	}{
		{[]debug.BuildSetting{rev, {Key: "vcs.modified", Value: "false"}}, "commit abc123, "},
		{[]debug.BuildSetting{rev, {Key: "vcs.modified", Value: "true"}}, "commit abc123 with local changes, "},
		{nil, "commit not recorded in this build, "},
	} {
		if got := versionLine(c.in); !strings.Contains(got, c.want) {
			t.Errorf("%q does not contain %q", got, c.want)
		}
	}
}

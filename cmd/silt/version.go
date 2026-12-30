package main

import (
	"fmt"
	"runtime"
	"runtime/debug"

	"github.com/nerolabs/silt/core/release"
)

// versionLine says which build this is: its release number, the commit it was built from, and the
// Go version and system it was built for. Go records the commit when it builds inside a clone.
func versionLine(settings []debug.BuildSetting) string {
	commit, changed := "", false
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			commit = s.Value
		case "vcs.modified":
			changed = s.Value == "true"
		}
	}
	switch {
	case commit == "":
		commit = "not recorded in this build"
	case changed:
		commit += " with local changes"
	}
	return fmt.Sprintf("silt release %d (experimental), commit %s, %s %s/%s",
		release.Number, commit, runtime.Version(), runtime.GOOS, runtime.GOARCH)
}

func cmdVersion() {
	var settings []debug.BuildSetting
	if bi, ok := debug.ReadBuildInfo(); ok {
		settings = bi.Settings
	}
	fmt.Println(versionLine(settings))
}

package logfile

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// The log's disk use is bounded, the newest lines survive, and no line is split across files.
func TestLogRotatesAndKeepsTheNewest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "debug.log")
	s, err := Open(path, ports.LogInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.max = 1000
	for i := 0; i < 200; i++ {
		s.Log(ports.LogInfo, "event", "i", i)
	}
	names, _ := filepath.Glob(path + "*")
	if len(names) != 1+KeptFiles {
		t.Fatalf("files %v, want the live one and %d older", names, KeptFiles)
	}
	for _, name := range names {
		b, _ := os.ReadFile(name)
		if len(b) > 1000 || !strings.HasSuffix(string(b), "\n") {
			t.Errorf("%s: %d bytes, ends %q", name, len(b), b[max(0, len(b)-10):])
		}
	}
	live, _ := os.ReadFile(path)
	if !strings.Contains(string(live), "i=199\n") {
		t.Error("the newest line is not in the live file")
	}
}

// A log from an older build was readable by every account on the machine.
func TestOpenMakesTheLogPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mode bits")
	}
	path := filepath.Join(t.TempDir(), "debug.log")
	if err := os.WriteFile(path, []byte("old line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path, ports.LogInfo)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, _ := os.Stat(path)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", st.Mode().Perm())
	}
	if b, _ := os.ReadFile(path); string(b) != "old line\n" {
		t.Errorf("the old lines are gone: %q", b)
	}
}

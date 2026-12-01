package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// TestOpenScratchClearsOnlyDeadProcessesDirectories: a fetch's working set lives in
// <store>/working/<pid>. At start a process clears its own directory and those of processes that
// are gone, and leaves a live process's directory alone (two client commands can share ~/.silt).
func TestOpenScratchClearsOnlyDeadProcessesDirectories(t *testing.T) {
	store := t.TempDir()
	base := filepath.Join(store, "working")
	dead := filepath.Join(base, "999999999") // no such pid
	live := filepath.Join(base, strconv.Itoa(os.Getppid()))
	stray := filepath.Join(base, "not-a-pid")
	for _, d := range []string{dead, live, stray} {
		if err := os.MkdirAll(filepath.Join(d, "objects"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "objects", "piece"), []byte("read, not hosted"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := openScratch(store); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dead); !os.IsNotExist(err) {
		t.Fatal("a dead process's scratch directory survived")
	}
	if _, err := os.Stat(stray); !os.IsNotExist(err) {
		t.Fatal("a stray entry in the scratch directory survived")
	}
	if _, err := os.Stat(filepath.Join(live, "objects", "piece")); err != nil {
		t.Fatal("a live process's scratch directory was cleared")
	}
	if _, err := os.Stat(filepath.Join(base, strconv.Itoa(os.Getpid()))); err != nil {
		t.Fatal("this process's scratch directory was not created")
	}
}

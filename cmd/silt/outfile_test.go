package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestAFailedFetchKeepsTheFileThatWasThere: writeOut changes path only when the write succeeds, and
// leaves nothing else behind either way.
func TestAFailedFetchKeepsTheFileThatWasThere(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mine")
	if err := os.WriteFile(path, []byte("precious"), 0o640); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("authentication failed")
	err := writeOut(path, func(f *os.File) error {
		f.WriteString("half a fi")
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("got error %v, want %v", err, boom)
	}
	check := func(want string, perm os.FileMode) {
		t.Helper()
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("file holds %q (%v), want %q", got, err, want)
		}
		if st, _ := os.Stat(path); st.Mode().Perm() != perm {
			t.Fatalf("file mode %v, want %v", st.Mode().Perm(), perm)
		}
		if es, _ := os.ReadDir(dir); len(es) != 1 {
			t.Fatalf("left behind: %v", es)
		}
	}
	check("precious", 0o640)

	if err := writeOut(path, func(f *os.File) error { _, err := f.WriteString("fetched"); return err }); err != nil {
		t.Fatal(err)
	}
	check("fetched", 0o640)

	// A failed fetch to a new path leaves no file at all.
	fresh := filepath.Join(dir, "new")
	if err := writeOut(fresh, func(*os.File) error { return boom }); !errors.Is(err, boom) {
		t.Fatalf("got error %v, want %v", err, boom)
	}
	check("fetched", 0o640)
}

// TestAFetchWritesThroughASymbolicLink: the link stays, and its target gets the bytes.
func TestAFetchWritesThroughASymbolicLink(t *testing.T) {
	dir := t.TempDir()
	target, ln := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := os.WriteFile(target, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, ln); err != nil {
		t.Skip(err)
	}
	if err := writeOut(ln, func(f *os.File) error { _, err := f.WriteString("new"); return err }); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(ln); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the link was replaced: %v %v", st, err)
	}
	if got, _ := os.ReadFile(target); string(got) != "new" {
		t.Fatalf("target holds %q", got)
	}
}

// TestAnEmptyFileIsRefusedBeforeAnythingIsStored: `silt add` names the reason and creates no store.
func TestAnEmptyFileIsRefusedBeforeAnythingIsStored(t *testing.T) {
	dir := t.TempDir()
	empty, store := filepath.Join(dir, "empty"), filepath.Join(dir, "store")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cmdAdd([]string{empty, "-store", store}); !errors.Is(err, errEmptyFile) {
		t.Fatalf("got %v, want %v", err, errEmptyFile)
	}
	if _, err := os.Stat(store); !os.IsNotExist(err) {
		t.Fatalf("a refused publish touched the store: %v", err)
	}
}

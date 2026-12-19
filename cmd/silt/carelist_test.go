package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/ports"
)

func careFor(b byte) link.CareHandle {
	var root, key ports.Hash
	root[0], key[0] = b, b+1
	return link.CareHandle{Root: root, LayoutKey: key}
}

// TestCareListSurvivesReopen: a UI publish's care link is saved, a second open of the same store
// (a restart) loads it, a root is listed once, and a corrupt line refuses the load.
func TestCareListSurvivesReopen(t *testing.T) {
	dir := t.TempDir()
	a, b := careFor(1), careFor(2)
	l := newCareList(dir)
	for _, ch := range []link.CareHandle{a, b, a} {
		if err := l.Add(ch); err != nil {
			t.Fatal(err)
		}
	}
	got, err := newCareList(dir).Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != a || got[1] != b {
		t.Fatalf("reloaded %v, want [%v %v]", got, a, b)
	}
	if fi, err := os.Stat(filepath.Join(dir, careListFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("care list mode: %v %v, want 0600", fi.Mode().Perm(), err)
	}
	if err := os.WriteFile(filepath.Join(dir, careListFile), []byte(a.String()+"\nnot-a-care-link\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newCareList(dir).Load(); err == nil {
		t.Fatal("a corrupt line loaded instead of refusing")
	}
}

// TestCareListOffWithoutCarePublished: without -care-published the UI keeps no list.
func TestCareListOffWithoutCarePublished(t *testing.T) {
	if careListIf(false, t.TempDir()) != nil {
		t.Fatal("a care list was created with -care-published off")
	}
	if careListIf(true, t.TempDir()) == nil {
		t.Fatal("no care list with -care-published on")
	}
}

// TestCareListSaveFailureIsReported: a care link that cannot be saved returns an error, which
// the publish response reports as careSaved=false, so the page never implies care that a
// restart will drop.
func TestCareListSaveFailureIsReported(t *testing.T) {
	l := newCareList(filepath.Join(t.TempDir(), "no-such-store"))
	if err := l.Add(careFor(3)); err == nil {
		t.Fatal("saving into a missing store directory reported success")
	}
}

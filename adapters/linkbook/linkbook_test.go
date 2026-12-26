package linkbook_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nerolabs/silt/adapters/linkbook"
	"github.com/nerolabs/silt/core/link"
	"github.com/nerolabs/silt/ports"
)

func aLink(seed byte) string {
	h := link.Handle{Root: ports.HashBytes([]byte{seed}), Key: ports.HashBytes([]byte{seed, seed})}
	return h.String()
}

func TestAddDedupeRemovePersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.json")
	b, err := linkbook.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(aLink(1), "movie"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Add(aLink(2), "doc"); err != nil {
		t.Fatal(err)
	}
	// Re-adding the same root updates the label, doesn't duplicate.
	if _, err := b.Add(aLink(1), "renamed"); err != nil {
		t.Fatal(err)
	}
	items := b.Items()
	if len(items) != 2 {
		t.Fatalf("want 2 items, got %d", len(items))
	}

	// Reopen: persistence survives.
	b2, err := linkbook.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got := b2.Items()
	if len(got) != 2 {
		t.Fatalf("after reopen want 2, got %d", len(got))
	}
	found := false
	for _, it := range got {
		if it.Label == "renamed" {
			found = true
		}
	}
	if !found {
		t.Fatal("label update did not persist")
	}

	// Remove by root.
	root1 := ports.HashBytes([]byte{1}).String()
	if err := b2.Remove(root1); err != nil {
		t.Fatal(err)
	}
	if len(b2.Items()) != 1 {
		t.Fatal("remove failed")
	}
}

func TestAddRejectsJunk(t *testing.T) {
	b, _ := linkbook.Open(filepath.Join(t.TempDir(), "l.json"))
	if _, err := b.Add("not-a-link", ""); err == nil {
		t.Fatal("junk link must be rejected")
	}
	if _, err := b.Add(aLink(1)[:20], ""); err == nil {
		t.Fatal("truncated link must be rejected")
	}
}

// A link that names a saved file with another key must not replace the saved one: only one of the
// two keys opens the file, and the book may hold the only copy of it.
func TestAddKeepsTheSavedKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "links.json")
	b, _ := linkbook.Open(path)
	saved := aLink(1)
	if _, err := b.Add(saved, "film"); err != nil {
		t.Fatal(err)
	}
	other := link.Handle{Root: ports.HashBytes([]byte{1}), Key: ports.HashBytes([]byte("another key"))}
	if _, err := b.Add(other.String(), "same file"); !errors.Is(err, linkbook.ErrDifferentKey) {
		t.Fatalf("a link with another key was accepted: %v", err)
	}
	// The same key with its network named is the same link, and an empty label keeps the old one.
	tagged, _ := link.Parse(saved)
	tagged.Network = "0123456789abcdef"[:len(link.NetworkTag(ports.Hash{}))]
	if _, err := b.Add(tagged.String(), ""); err != nil {
		t.Fatal(err)
	}
	b, err := linkbook.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Items(); len(got) != 1 || got[0].Link != tagged.String() || got[0].Label != "film" {
		t.Fatalf("after reopening: %+v", got)
	}
}

// A change that could not be saved is not shown as made, and a later save does not carry it along.
func TestAFailedSaveChangesNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "store")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	b, _ := linkbook.Open(filepath.Join(dir, "links.json"))
	if _, err := b.Add(aLink(1), "keep"); err != nil {
		t.Fatal(err)
	}
	moved := dir + "-away"
	if err := os.Rename(dir, moved); err != nil { // the directory is gone, so no save can land
		t.Fatal(err)
	}
	if _, err := b.Add(aLink(2), "lost"); err == nil {
		t.Fatal("an add that could not be saved reported success")
	}
	if err := b.Remove(ports.HashBytes([]byte{1}).String()); err == nil {
		t.Fatal("a removal that could not be saved reported success")
	}
	if got := b.Items(); len(got) != 1 || got[0].Label != "keep" {
		t.Fatalf("unsaved changes show in the library: %+v", got)
	}
}

package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// A second node on a store that is in use must be refused, and the store must be free again once
// the first one lets go.
func TestSecondNodeOnOneStoreRefused(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "node")
	first, err := lockStore(dir)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	if second, err := lockStore(dir); err == nil {
		second.Close()
		t.Fatal("a second process took a store that was in use")
	} else if !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "-store") {
		t.Fatalf("the refusal must name the store and the way out, got: %v", err)
	}
	first.Close()
	again, err := lockStore(dir)
	if err != nil {
		t.Fatalf("lock after the first let go: %v", err)
	}
	again.Close()
}

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// errStoreInUse means another running process holds the store.
var errStoreInUse = errors.New("store in use")

// lockStore takes the store directory for this process, creating the directory if needed. Two nodes
// on one store share one identity: they overwrite each other's chain and peer list, and two
// validators can sign different blocks for one height, which costs the bond. The operating system
// drops the lock when the process ends, however it ends, so a crash never leaves the store locked.
//
// Keep the returned file open for as long as the store is in use.
func lockStore(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := openLocked(filepath.Join(dir, "silt.lock"))
	if errors.Is(err, errStoreInUse) {
		return nil, fmt.Errorf("another silt process is already using the store %s: stop it first, or give this one its own -store", dir)
	}
	if err != nil {
		return nil, fmt.Errorf("lock the store %s: %w", dir, err)
	}
	return f, nil
}

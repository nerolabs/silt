//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// openLocked opens path and takes an exclusive advisory lock on it without waiting. A filesystem
// with no locks (some network mounts) gets a warning, not a refusal: the node ran there before.
func openLocked(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	switch err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); {
	case err == nil:
		return f, nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		f.Close()
		return nil, errStoreInUse
	default:
		fmt.Fprintf(os.Stderr, "store: this filesystem can't lock %s (%v); make sure no other silt process uses this store\n", path, err)
		return f, nil
	}
}

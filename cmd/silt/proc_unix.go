//go:build !windows

package main

import (
	"errors"
	"os"
	"syscall"
)

// processAlive reports whether a process with this pid exists (signal 0 probes without sending).
func processAlive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// heapDumpSignals are the signals that make a -debug-addr daemon write a heap profile
// (kill -USR1 on a cloud node with no reachable debug port).
func heapDumpSignals() []os.Signal { return []os.Signal{syscall.SIGUSR1} }

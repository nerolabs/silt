//go:build windows

package main

import "os"

// processAlive is conservative on Windows: it reports every process alive, so openScratch never
// removes another process's scratch directory there. A dead process's directory stays on disk
// until removed by hand; nothing reads it to answer a peer.
func processAlive(int) bool { return true }

// heapDumpSignals: Windows has no SIGUSR1; use -debug-addr's pprof endpoint instead.
func heapDumpSignals() []os.Signal { return nil }

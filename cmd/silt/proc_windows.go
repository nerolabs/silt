//go:build windows

package main

// processAlive is conservative on Windows: it reports every process alive, so openScratch never
// removes another process's scratch directory there. A dead process's directory stays on disk
// until removed by hand; nothing reads it to answer a peer.
func processAlive(int) bool { return true }

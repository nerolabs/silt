package main

import (
	"os"
	"strings"
	"testing"
)

// TestEveryCatchUpIsSaved is a source gate on daemon.go's text: both chain-sync callbacks (a
// follower's and a validator's) call saveChain("catch-up") on every report, not only when blocks
// were added, so an equal-height reorg, which adds none but moves the head, is saved. It sees only
// text and a count.
// RUNTIME GATE: TestAnEqualHeightReorgReportsTheCatchUp (core/node), that such a reorg is reported.
func TestEveryCatchUpIsSaved(t *testing.T) {
	src, err := os.ReadFile("daemon.go")
	if err != nil {
		t.Fatal(err)
	}
	const save = "\t\t\t\t\t}\n\t\t\t\t\tsaveChain(\"catch-up\")"
	if n := strings.Count(string(src), save); n != 2 {
		t.Fatalf("SOURCE GATE: daemon.go must call saveChain(\"catch-up\") after, not inside, the added > 0 branch in both chain-sync callbacks; the text appears %d time(s), want 2", n)
	}
}

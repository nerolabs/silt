package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// TestReputationModeIsRefused: -objective=false with -min-rep > 0 is refused; the default objective
// mode, and a trusted self-commit deployment (-min-rep 0, with or without -objective=false), start.
func TestReputationModeIsRefused(t *testing.T) {
	if err := reputationModeRemoved(false, 100); !errors.Is(err, errReputationModeRemoved) {
		t.Fatalf("reputation mode must be refused, got %v", err)
	}
	msg := errReputationModeRemoved.Error()
	for _, want := range []string{"reputation mode", "removed", "-min-rep 0", "-anchors"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the refusal must name the mode, say it is removed and give the remedy (missing %q): %s", want, msg)
		}
	}
	for _, c := range []struct {
		objective bool
		minRep    int64
	}{{true, 100}, {true, 0}, {false, 0}} {
		if err := reputationModeRemoved(c.objective, c.minRep); err != nil {
			t.Fatalf("CONTROL: -objective=%v -min-rep %d must start: %v", c.objective, c.minRep, err)
		}
	}
}

// TestEveryChainRoleStartIsHeldToTheRefusal is a source gate: the refusal comes before -join reads
// the network's genesis and before the chain is built, so it covers a mint, a -join and a restart
// on an existing store alike. It sees only text and order.
// RUNTIME GATE: TestReputationModeIsRefusedAtMintJoinAndRestart (e2e) drives the three starts.
func TestEveryChainRoleStartIsHeldToTheRefusal(t *testing.T) {
	src, err := os.ReadFile("daemon.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	guard := strings.Index(s, "if err := reputationModeRemoved(*objective, *minRep); err != nil {")
	join := strings.Index(s, "joinNetwork(fs, *storeDir, *bootstrap, *expectNetwork)")
	build := strings.Index(s, "ch = chain.New(chain.Config{")
	if guard < 0 || join < 0 || build < 0 || !(guard < join && guard < build) {
		t.Fatalf("SOURCE GATE: in daemon.go's text, the reputation-mode refusal call must precede -join's genesis read and chain.New (offsets: guard %d, join %d, build %d); RUNTIME GATE: TestReputationModeIsRefusedAtMintJoinAndRestart", guard, join, build)
	}
}

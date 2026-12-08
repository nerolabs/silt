package main

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// TestTrustedValidatorTakesNoQuorumOrAttesters: a trusted validator (-min-rep 0, or -objective=false)
// is refused with a quorum above 0 or any attesters, and the refusal names the rule and both
// remedies. Controls: a trusted validator with -quorum 0 and no attesters starts, and an objective
// validator keeps its quorum and attesters.
func TestTrustedValidatorTakesNoQuorumOrAttesters(t *testing.T) {
	for _, c := range []struct {
		objective bool
		quorum    int
		attesters string
	}{{true, 1, ""}, {true, 3, ""}, {false, 1, ""}, {true, 0, "ab12"}, {false, 0, " ab12 "}} {
		if err := trustedRunsOneValidator(c.objective, 0, c.quorum, c.attesters); !errors.Is(err, errTrustedHasPeers) {
			t.Fatalf("trusted -objective=%v -quorum %d -attesters %q must be refused, got %v", c.objective, c.quorum, c.attesters, err)
		}
	}
	msg := errTrustedHasPeers.Error()
	for _, want := range []string{"exactly one validator", "-quorum 0", "-attesters", "-anchors"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the refusal must name the rule and the remedies (missing %q): %s", want, msg)
		}
	}
	if err := trustedRunsOneValidator(true, 0, 0, ""); err != nil {
		t.Fatalf("CONTROL: a trusted validator with -quorum 0 and no attesters must start: %v", err)
	}
	if err := trustedRunsOneValidator(true, 100, 3, "ab12,cd34"); err != nil {
		t.Fatalf("CONTROL: an objective validator keeps its quorum and attesters: %v", err)
	}
}

// TestTrustedOneValidatorGatesAreInPlace is a source gate on daemon.go's text and order: the
// one-validator refusal runs before -join's genesis read (on -attesters) and again in the chain-role
// gate after it and before chain.New (on the final -quorum), and a trusted validator's replica is
// set to refuse other proposers right after chain.New. It sees only text and order.
// RUNTIME GATE: TestTrustedValidatorRefusesAQuorumOrAttesters and TestTwoTrustedValidatorsKeepTheirOwnChains (e2e).
func TestTrustedOneValidatorGatesAreInPlace(t *testing.T) {
	src, err := os.ReadFile("daemon.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	early := strings.Index(s, "if err := trustedRunsOneValidator(*objective, *minRep, q, *attesters); err != nil {")
	join := strings.Index(s, "joinNetwork(fs, *storeDir, *bootstrap, *expectNetwork)")
	gate := strings.Index(s, "if err := trustedRunsOneValidator(*objective, *minRep, *quorum, *attesters); err != nil {")
	build := strings.Index(s, "ch = chain.New(chain.Config{")
	sole := strings.Index(s, "if *validator && !useObjective {\n\t\t\tch.SetSoleProposer(id)")
	if early < 0 || join < 0 || gate < 0 || build < 0 || sole < 0 || !(early < join && join < gate && gate < build && build < sole) {
		t.Fatalf("SOURCE GATE: daemon.go must run the one-validator refusal before -join, again before chain.New, and set the sole proposer after it (offsets: early %d, join %d, gate %d, build %d, sole %d); RUNTIME GATE: TestTrustedValidatorRefusesAQuorumOrAttesters", early, join, gate, build, sole)
	}
}

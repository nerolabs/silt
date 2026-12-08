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
// gate after it and before chain.New (on the final -quorum); the network's sole proposer is resolved
// before chain.New and passed into its config, for every role; and a restart checks that a trusted
// genesis names its validator before it compares the committed params. It sees only text and order.
// RUNTIME GATE: TestTrustedValidatorRefusesAQuorumOrAttesters and TestASecondTrustedValidatorIsRefused
// (e2e), with TestTrustedSoleProposerResolution and TestARestartRefusesAnOldTrustedGenesis.
func TestTrustedOneValidatorGatesAreInPlace(t *testing.T) {
	src, err := os.ReadFile("daemon.go")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	early := strings.Index(s, "if err := trustedRunsOneValidator(*objective, *minRep, q, *attesters); err != nil {")
	join := strings.Index(s, "joinNetwork(fs, *storeDir, *bootstrap, *expectNetwork)")
	gate := strings.Index(s, "if err := trustedRunsOneValidator(*objective, *minRep, *quorum, *attesters); err != nil {")
	resolve := strings.Index(s, "soleID, spErr := trustedSoleProposer(!useObjective, namesItself, id, *soleProposer)")
	build := strings.Index(s, "ch = chain.New(chain.Config{")
	field := strings.Index(s, "SoleProposer: soleID,")
	restart := strings.Index(s, "if err := trustedGenesisCheck(ch, useObjective); err != nil {")
	params := strings.Index(s, "if err := ch.CheckConsensusParams(cfg.BondLabelSamples); err != nil {")
	if early < 0 || join < 0 || gate < 0 || resolve < 0 || build < 0 || field < 0 || restart < 0 || params < 0 ||
		!(early < join && join < gate && gate < resolve && resolve < build && build < field && field < restart && restart < params) {
		t.Fatalf("SOURCE GATE: daemon.go must run the one-validator refusal before -join and again before chain.New, resolve the sole proposer before chain.New and commit it in its config, "+
			"and check a trusted genesis names its validator before comparing params (offsets: early %d, join %d, gate %d, resolve %d, build %d, field %d, restart %d, params %d)",
			early, join, gate, resolve, build, field, restart, params)
	}
	if !strings.Contains(s, `namesItself := *validator && *forgeBlock == ""`) {
		t.Fatal("SOURCE GATE: daemon.go must name the validator itself for every validator but the -forge-block adversary (the string namesItself := *validator && *forgeBlock == \"\")")
	}
	if strings.Contains(s, "SetSoleProposer") {
		t.Fatal("SOURCE GATE: daemon.go contains the string SetSoleProposer; the sole proposer comes from the genesis, and no role sets it on its own replica")
	}
}

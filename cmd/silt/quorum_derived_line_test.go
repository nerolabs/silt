package main

import (
	"strings"
	"testing"
)

// TestTheDerivedQuorumLineStatesTheLaunchsRealFaultTolerance: below four anchors a launch
// tolerates no fault, since every anchor must sign a commit, and the start-up line says so instead
// of implying a tolerance the launch lacks. At four anchors and more it names f.
func TestTheDerivedQuorumLineStatesTheLaunchsRealFaultTolerance(t *testing.T) {
	for _, n := range []int{2, 3} {
		q, _ := effectiveQuorum(false, 3, true, true, n)
		line := derivedQuorumLine(q, n, 3)
		if !strings.Contains(line, "tolerates NO faulty or offline anchor") || !strings.Contains(line, "every anchor (f = 0)") {
			t.Fatalf("%d anchors: the line must say the launch tolerates no fault: %s", n, line)
		}
		if strings.Contains(line, "f=1") || strings.Contains(line, "f = 1") {
			t.Fatalf("%d anchors: the line must not state a fault tolerance of one: %s", n, line)
		}
	}
	for _, c := range []struct{ n, f int }{{4, 1}, {7, 2}} {
		q, _ := effectiveQuorum(false, 3, true, true, c.n)
		line := derivedQuorumLine(q, c.n, 3)
		want := "tolerates f = " + string(rune('0'+c.f)) + " faulty or offline anchor"
		if !strings.Contains(line, want) || strings.Contains(line, "tolerates NO") {
			t.Fatalf("%d anchors: want %q in: %s", c.n, want, line)
		}
	}
	if q, _ := effectiveQuorum(false, 3, true, true, 3); !strings.HasPrefix(derivedQuorumLine(q, 3, 3), "consensus: gather target derived to 2 ") {
		t.Fatal("the line keeps its prefix, which the quorum wiring gate's note names")
	}
}

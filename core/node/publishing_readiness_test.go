package node

import (
	"crypto/rand"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// TestPublishingOpensWhenTheNetworkNamesAsManyIssuersAsATokenNeeds: a network whose tokens need
// one issuer signature names no issuer until a validator's publish key is committed, and reads
// not open until then; once b's key commits it names one issuer and reads open. The count is the
// list a publisher is served (CONTROL: it matches the canonical issuer answer, before and after).
func TestPublishingOpensWhenTheNetworkNamesAsManyIssuersAsATokenNeeds(t *testing.T) {
	s := newPKSwarm(t)
	served := func() int { return len(s.a.answerCanonicalIssuers().Data) / len(ports.Hash{}) }

	r, ok := s.a.PublishingReadiness()
	if !ok || r.Needed != 1 || r.Issuers != 0 || r.Open {
		t.Fatalf("before any key commits: want needed 1, issuers 0, not open; got %+v (ok %v)", r, ok)
	}
	if served() != r.Issuers {
		t.Fatalf("CONTROL FAILED: readiness counts %d issuers, the canonical answer serves %d", r.Issuers, served())
	}

	s.b.EnableTokenIssuer(rand.Reader, pkRSA(t))
	s.b.submitOwnPublishKey([]ports.NodeID{s.a.id})
	drainHeld(t, s.net, fifo)
	if err := s.proposeKeysOnly(t); err != nil {
		t.Fatalf("setup: b's registration must commit: %v", err)
	}
	r, _ = s.a.PublishingReadiness()
	if r.Needed != 1 || r.Issuers != 1 || !r.Open {
		t.Fatalf("after b's key commits: want needed 1, issuers 1, open; got %+v", r)
	}
	if served() != r.Issuers {
		t.Fatalf("CONTROL FAILED: readiness counts %d issuers, the canonical answer serves %d", r.Issuers, served())
	}
	if _, ok := New(ports.NodeID{1}, DefaultConfig(), s.sched, s.net.Endpoint(ports.NodeID{1}), nil).PublishingReadiness(); ok {
		t.Fatal("a node with no chain has no readiness to report")
	}
}

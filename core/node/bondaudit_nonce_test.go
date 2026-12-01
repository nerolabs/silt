package node

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
)

// TestBondAuditNonceIsNotTheRequestCounter: the audit nonce must be unpredictable to the peer
// being audited. Every request carries the node's counter as its RID, so a nonce equal to the
// counter was known in advance (third red team, observation on bondaudit.go).
func TestBondAuditNonceIsNotTheRequestCounter(t *testing.T) {
	nd := newRelayTestNode(9301)
	nd.SetSigner(identity.FromSeed(9301).Signer())
	a, b := nd.auditNonce(41), nd.auditNonce(42)
	if a == 41 || b == 42 || a == b-1 {
		t.Fatalf("audit nonces %d, %d track the request counter", a, b)
	}
	if nd.auditNonce(42) != b {
		t.Fatal("the audit nonce is not deterministic for a given counter (sims must replay)")
	}
	other := newRelayTestNode(9302)
	other.SetSigner(identity.FromSeed(9302).Signer())
	if other.auditNonce(42) == b {
		t.Fatal("two nodes derive the same nonce from the same counter: it is not keyed")
	}
}

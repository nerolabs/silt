package node

import (
	"testing"

	"github.com/nerolabs/silt/core/hybridsig"
)

// THE AUDIT NONCE IS THE CHALLENGER'S PRIVATE RANDOMNESS: a function of its secret seed and the
// public request counter, unpredictable to anyone holding only public inputs. Two identities that
// differ only in their seed get different nonces for the same counter, the same seed always gets the
// same nonce (sims replay), and a node with a signer never falls back to the counter itself.
func TestAuditNonceIsUnpredictableWithoutTheSeed(t *testing.T) {
	var seedA, seedB [hybridsig.SeedSize]byte
	seedA[0], seedB[0] = 1, 2
	for _, rid := range []uint64{0, 1, 7, 1 << 40} {
		a, b := auditNonceFor(seedA, rid), auditNonceFor(seedB, rid)
		if a == b {
			t.Fatalf("rid %d: two seeds gave the same nonce %d — the nonce does not depend on the secret", rid, a)
		}
		if again := auditNonceFor(seedA, rid); again != a {
			t.Fatalf("rid %d: the same seed gave %d then %d — not deterministic", rid, a, again)
		}
		if a == rid {
			t.Fatalf("rid %d: the nonce IS the counter, which every request carries", rid)
		}
	}
	n := &Node{signer: hybridsig.MustPrivateKey(seedA)}
	if got := n.auditNonce(5); got != auditNonceFor(seedA, 5) || got == 5 {
		t.Fatalf("a node with a signer derived nonce %d, want the keyed HMAC %d", got, auditNonceFor(seedA, 5))
	}
	if got := (&Node{}).auditNonce(5); got != 5 {
		t.Fatalf("a node with no signer (a sim) derived %d, want the counter 5", got)
	}
}

package node

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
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

// TestAChallengedProverCannotPredictItsNonce is the adversary-shape fixture for auditNonce's claim
// that the challenged prover cannot predict its next challenge.
//
// ADVERSARY-HOLDS: KnowsChallengeRIDs
// The prover holds everything a challenged peer legitimately sees: every request's RID (each
// request carries it), the RID of the challenge to come (RIDs count up), the challenger's public
// key and NodeID, and every nonce of its earlier challenges. It predicts the next nonce from those
// with every derivation those inputs allow, and none matches the keyed HMAC.
//
// CAPABILITY-CONTROL: KnowsChallengeRIDs
// The capability is load-bearing, shown on the counter-shaped nonce the HMAC replaced (a node with
// no signer still uses it): the same prediction, made with the RID, hits the counter nonce exactly;
// made WITHOUT the RID, from the public key and earlier nonces alone, it misses.
func TestAChallengedProverCannotPredictItsNonce(t *testing.T) {
	var seed [hybridsig.SeedSize]byte
	seed[0] = 0x5C
	challenger := hybridsig.MustPrivateKey(seed)
	pub, id := challenger.Public(), challenger.NodeID()
	const next = uint64(41)
	var seen []uint64
	for rid := uint64(1); rid < next; rid++ {
		seen = append(seen, auditNonceFor(seed, rid))
	}
	predict := func(rid uint64, knowsRID bool) []uint64 {
		var guesses []uint64
		if knowsRID {
			guesses = append(guesses, rid, rid+1)
			var r [8]byte
			binary.BigEndian.PutUint64(r[:], rid)
			for _, k := range [][]byte{pub, id[:]} {
				h := sha256.Sum256(append(append([]byte(nil), k...), r[:]...))
				guesses = append(guesses, binary.BigEndian.Uint64(h[:8]))
				m := hmac.New(sha256.New, k)
				m.Write([]byte(auditNonceDomain))
				m.Write(r[:])
				guesses = append(guesses, binary.BigEndian.Uint64(m.Sum(nil)[:8]))
			}
		}
		for _, s := range seen { // every earlier nonce, and its successor
			guesses = append(guesses, s, s+1)
		}
		return guesses
	}
	hits := func(guesses []uint64, nonce uint64) bool {
		for _, g := range guesses {
			if g == nonce {
				return true
			}
		}
		return false
	}
	n := &Node{signer: challenger}
	if hits(predict(next, true), n.auditNonce(next)) {
		t.Fatal("a prover holding the RIDs, the public key and its earlier nonces predicted the keyed nonce")
	}
	// The control, on the counter-shaped nonce a signer-less node still derives.
	counter := (&Node{}).auditNonce(next)
	if !hits(predict(next, true), counter) {
		t.Fatal("CONTROL: with the RID the prediction must hit the counter nonce, or the attack is not real")
	}
	if hits(predict(next, false), counter) {
		t.Fatal("CONTROL: without the RID the prediction must miss the counter nonce, or the RID is not the lever")
	}
}

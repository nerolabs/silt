package chain

import (
	"errors"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// The council's Must 1 (2026-12-05 consult): a block's hash must commit its full content even
// once it is pruned, so that a pruned or shed block keeps its IDs and digests and hashes exactly as
// it did whole, and no body can be rewritten under a valid linkage. On v5 the heavy payloads were
// already committed by digest (AnswerDigest, SlashesDigest, BondInit's ProofHash); these tests hold
// the last one, the LastCommit carrier, which the preimage now folds as its entries without
// signatures plus one digest over the signatures (carrierPreimage).

// shedCarrierBlock commits heights 1 and 2 on a four-anchor era-4 chain and returns the chain after
// height 1 (before), the chain after height 2 (after), and height 2 whole: a v5 block whose carrier
// holds height 1's precommits.
func shedCarrierBlock(t *testing.T) (before, after *Chain, whole Block) {
	t.Helper()
	before, keys := era4AnchorChain(t, 1, 1)
	after, _ = era4AnchorChain(t, 1, 1)
	h1 := mintNext4Carrier(t, before, keys)
	mustAppend(t, before, h1)
	mustAppend(t, after, h1)
	h2 := mintNext4Carrier(t, after, keys)
	if len(h2.LastCommit) == 0 {
		t.Fatal("rig: height 2 carries no carrier")
	}
	mustAppend(t, after, h2)
	return before, after, *h2
}

func TestAShedBlockHashesExactlyAsItDidWhole(t *testing.T) {
	_, _, whole := shedCarrierBlock(t)
	want := whole.bodyHash()

	shed := whole.Prune().ShedCarrierSignatures()
	for i, a := range shed.LastCommit {
		if len(a.Sig) != 0 {
			t.Fatalf("rig: shed carrier entry %d still carries its signature", i)
		}
	}
	if shed.LastCommitSigsDigest == nil {
		t.Fatal("rig: the shed form stores no digest")
	}
	if shed.IsPruned() {
		t.Fatal("a v5 prune set the Pruned token; the v5 body is self-covering and must not need it")
	}
	if got := shed.bodyHash(); got != want {
		t.Fatalf("the shed block recomputes %x, the whole block hashed %x — shedding the carrier's signatures changed the hash", got[:8], want[:8])
	}
	if got, err := shed.VerifiedHash(); err != nil || got != want {
		t.Fatalf("VerifiedHash of the shed block = %x, %v; want %x — a shed v5 block must PROVE its hash, not declare it", got[:8], err, want[:8])
	}
	// Round trip through the wire encoding: the stored form is what an archive serves.
	dec, err := Decode(Encode(&shed))
	if err != nil {
		t.Fatal(err)
	}
	if got := dec.bodyHash(); got != want {
		t.Fatalf("the decoded shed block hashes %x, want %x", got[:8], want[:8])
	}
}

// Every part of a shed block's body is still covered: changing any of it moves the hash (or, for
// the slash proofs committed by digest, makes the block invalid), so a server cannot rewrite a
// shed body under a valid linkage — the weakness the Pruned token had.
func TestAShedBlocksAlteredBodyFailsItsHash(t *testing.T) {
	_, _, whole := shedCarrierBlock(t)
	want := whole.bodyHash()
	fresh := func() Block {
		b := whole.Prune().ShedCarrierSignatures()
		b.LastCommit = append([]Attestation(nil), b.LastCommit...)
		return b
	}
	cases := map[string]func(b *Block){
		"an entry replaced":       func(b *Block) { b.Entries = []ports.Entry{entry(0xEE)} },
		"a revocation added":      func(b *Block) { b.Revocations = append(b.Revocations, entry(1).Root) },
		"a carrier entry dropped": func(b *Block) { b.LastCommit = b.LastCommit[1:] },
		"a carrier entry added":   func(b *Block) { b.LastCommit = append(b.LastCommit, b.LastCommit[0]) },
		"a carrier round changed": func(b *Block) { b.LastCommit[0].Round++ },
		"a carrier signer swapped": func(b *Block) {
			b.LastCommit[0].PubKey = append([]byte(nil), b.LastCommit[1].PubKey...)
		},
		"the signature digest changed": func(b *Block) {
			d := *b.LastCommitSigsDigest
			d[0] ^= 1
			b.LastCommitSigsDigest = &d
		},
		"the state root changed": func(b *Block) { b.StateRoot[0] ^= 1 },
	}
	for name, mutate := range cases {
		b := fresh()
		mutate(&b)
		if got := b.bodyHash(); got == want {
			t.Fatalf("%s: the shed block still hashes %x — the change rides a valid linkage", name, got[:8])
		}
	}
	// Slash proofs are committed by SlashesDigest, so adding them does not move the hash; it makes
	// the block invalid, which is the same protection by the other route.
	b := fresh()
	b.Slashes = []Equivocation{{Culprit: whole.Proposer}}
	if err := validateBlockDigests(&b); err == nil {
		t.Fatal("a shed block given slash proofs it never committed passed the digest rule")
	}
}

// The shed form is storage only: a live block carrying it is refused before any signature or
// state is read, and a whole block whose signatures were stripped without storing the digest has
// no canonical preimage and does not hash as the whole block.
func TestTheShedCarrierIsNeverLive(t *testing.T) {
	before, _, whole := shedCarrierBlock(t)
	shed := whole.ShedCarrierSignatures()
	if err := before.Append(shed); !errors.Is(err, ErrCarrierShedForm) {
		t.Fatalf("appending a block whose carrier is in the shed form: err=%v, want ErrCarrierShedForm", err)
	}
	stripped := whole
	stripped.LastCommit = append([]Attestation(nil), whole.LastCommit...)
	stripped.LastCommit[0].Sig = nil
	stripped.hashMemoSet = false
	if stripped.bodyHash() == whole.bodyHash() {
		t.Fatal("a carrier with one signature stripped and no stored digest hashes as the whole block")
	}
}

// apply's validatorsSeen reads only who attested, which the shed form keeps: the carrier seats
// exactly the same identities whole or shed.
func TestAShedCarrierSeatsTheSameValidators(t *testing.T) {
	before, after, whole := shedCarrierBlock(t)
	parent, ok := before.headProposerID()
	if !ok {
		t.Fatal("rig: no head proposer")
	}
	before.applyCarrier(whole.ShedCarrierSignatures(), parent)
	if len(before.validatorsSeen) == 0 {
		t.Fatal("rig: the shed carrier seated nobody")
	}
	if len(before.validatorsSeen) != len(after.validatorsSeen) {
		t.Fatalf("shed carrier seated %d, the whole block's apply seated %d", len(before.validatorsSeen), len(after.validatorsSeen))
	}
	for id := range after.validatorsSeen {
		if !before.validatorsSeen[id] {
			t.Fatalf("the whole block seated %s, the shed carrier did not", id)
		}
	}
}

// The Pruned token is retired for v5: Hash ignores it and the digest rule refuses it, so it can no
// longer stand in for a body that was rewritten under it.
func TestAV5BlockCannotHideARewriteBehindThePrunedToken(t *testing.T) {
	_, _, whole := shedCarrierBlock(t)
	want := whole.bodyHash()
	forged := whole.Prune()
	forged.Entries = []ports.Entry{entry(0xEE)}
	forged.Pruned = want // the declared hash of the real body
	forged.hashMemoSet = false
	if got := forged.Hash(); got == want {
		t.Fatal("a v5 block with a rewritten body hashed as the original because it declared the original's hash")
	}
	if err := validateBlockDigests(&forged); !errors.Is(err, ErrPrunedTokenV5) {
		t.Fatalf("a v5 block carrying the Pruned token: err=%v, want ErrPrunedTokenV5", err)
	}
}

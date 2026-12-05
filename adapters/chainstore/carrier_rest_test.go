package chainstore

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// restChain is three blocks: a genesis, a v5 block with a four-signer commit certificate, and a v5
// child whose LastCommit carrier republishes that certificate (as HeadCarrier builds it).
func restChain(t *testing.T) []chain.Block {
	t.Helper()
	keys := make([]*hybridsig.PrivateKey, 4)
	for i := range keys {
		var seed [hybridsig.SeedSize]byte
		seed[0] = byte(40 + i)
		keys[i] = hybridsig.MustPrivateKey(seed)
	}
	cid := ports.HashBytes([]byte("rest-chain"))
	g := chain.Block{Version: chain.BlockVersionRounds, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g"))}}}
	chain.Sign(&g, keys[0])
	b1 := chain.Block{Version: chain.BlockVersionWitnessable, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{{Root: ports.HashBytes([]byte("1"))}}}
	chain.Sign(&b1, keys[0])
	for _, k := range keys {
		b1.Atts = append(b1.Atts, chain.AttestAt(&b1, k, 0, chain.PhasePrecommitV5, cid))
	}
	b2 := chain.Block{Version: chain.BlockVersionWitnessable, Height: 2, Prev: b1.Hash(), Entries: []ports.Entry{{Root: ports.HashBytes([]byte("2"))}},
		LastCommit: append([]chain.Attestation(nil), b1.Atts...)}
	chain.Sign(&b2, keys[1])
	return []chain.Block{g, b1, b2}
}

func TestACarrierIsStoredOnceAndReadBackWhole(t *testing.T) {
	blocks := restChain(t)
	path := filepath.Join(t.TempDir(), "chain")
	if err := Save(path, blocks); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	whole := int64(len(appendFrames(append([]byte(nil), logMagic...), nil, nil)))
	for i := range blocks {
		whole += int64(len(chain.Encode(&blocks[i]))) + 8
	}
	// The shed form drops every carrier signature and stores one 32-byte digest in their place.
	saved := whole - st.Size()
	if want := int64(len(blocks[2].LastCommit)*hybridsig.SignatureSize) - 64; saved < want {
		t.Fatalf("the file saves %d B over storing every block whole, want at least the carrier's signatures less the digest (%d B)", saved, want)
	}
	t.Logf("carrier stored once: %d B saved on a %d-signer carrier", saved, len(blocks[2].LastCommit))
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(blocks) {
		t.Fatalf("loaded %d blocks, wrote %d", len(got), len(blocks))
	}
	for i := range blocks {
		if !bytes.Equal(chain.Encode(&got[i]), chain.Encode(&blocks[i])) {
			t.Fatalf("block %d came back different from the one stored", i)
		}
		if got[i].Hash() != blocks[i].Hash() {
			t.Fatalf("block %d hashes differently after the round trip", i)
		}
	}
}

func TestACarrierItsParentCannotSupplyIsStoredWhole(t *testing.T) {
	blocks := restChain(t)
	blocks[2].LastCommit[0].Round = 7 // an entry the parent's certificate does not hold
	path := filepath.Join(t.TempDir(), "chain")
	if err := Save(path, blocks); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got[2].LastCommitSigsDigest != nil || !bytes.Equal(chain.Encode(&got[2]), chain.Encode(&blocks[2])) {
		t.Fatal("a carrier its parent cannot supply did not round-trip whole")
	}
}

func TestAShedCarrierWithTheWrongParentIsRefused(t *testing.T) {
	blocks := restChain(t)
	shed := blocks[2].ShedCarrierSignatures()
	parent := blocks[1]
	parent.Atts = append([]chain.Attestation(nil), parent.Atts...)
	parent.Atts[0].Sig = append([]byte(nil), parent.Atts[1].Sig...) // a different signature under the same signer
	if _, err := fromRest(shed, &parent); err == nil {
		t.Fatal("a shed carrier restored from a parent with a different signature was accepted")
	}
	if _, err := fromRest(shed, nil); err == nil {
		t.Fatal("a shed carrier with no parent was accepted")
	}
}

package chainstore

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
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

// TestAValidatorRestartsAcrossShedCarriersAndKeepsCommitting: a node whose every block from height 2
// carries its parent's certificate stores those carriers shed. It must restart from its own store —
// through Recover, the daemon's boot path, past the release points so released blocks read back from
// the file too — reach the same chain, and keep committing; and a second restart after those new
// commits must do the same. Before the fix the replay handed the shed carrier straight to
// validation, which refuses the storage form, and the node refused to start.
func TestAValidatorRestartsAcrossShedCarriersAndKeepsCommitting(t *testing.T) {
	w := newObjectiveWorld()
	w.carrier = true
	path := filepath.Join(t.TempDir(), "chain.cbor")
	c, wr, hashes := w.grow(t, path, 2*releaseEvery+40)
	wr.Close()
	if c.ReleasedBlocks() == 0 {
		t.Fatal("rig: the chain must have released blocks to the file, so a restart reads shed carriers back from it")
	}
	shed := 0
	for _, b := range func() []chain.Block { bs, _ := rawFrames(t, path); return bs }() {
		if b.LastCommitSigsDigest != nil {
			shed++
		}
	}
	if shed < len(hashes)-3 {
		t.Fatalf("rig: only %d of %d stored blocks hold a shed carrier", shed, len(hashes))
	}

	for restart := 0; restart < 2; restart++ {
		again := w.fresh()
		wr2 := NewWriter(path)
		n, loss, refused := wr2.Recover(again, false)
		if refused != nil || loss != nil || n != len(hashes) {
			t.Fatalf("restart %d: recovered %d of %d blocks, loss %v, refused %v", restart, n, len(hashes), loss, refused)
		}
		sameBlocks(t, fmt.Sprintf("restart %d", restart), again, hashes)
		for i := 0; i < 5; i++ {
			w.commit(t, again, wr2, len(hashes)+i)
			hashes = append(hashes, hashAt(again, again.Len()-1))
		}
		if again.BlockAt(uint64(again.Len()-1)).LastCommit == nil {
			t.Fatal("rig: the new commits must carry their parent's certificate")
		}
		wr2.Close()
	}
}

// TestAShedCarrierWithNoParentIsRefusedOnReplay: a file whose first frame holds a shed carrier has
// no parent to restore it from. Replay refuses it as a corrupt frame; it never reaches validation.
func TestAShedCarrierWithNoParentIsRefusedOnReplay(t *testing.T) {
	blocks := restChain(t)
	path := filepath.Join(t.TempDir(), "chain")
	shed := blocks[2].ShedCarrierSignatures()
	data := appendFrames(append([]byte(nil), logMagic...), nil, []chain.Block{shed})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	c := chain.New(chain.Config{Quorum: 1}, func(ports.NodeID) int64 { return 0 })
	if _, err := Replay(path, c); !errors.Is(err, ErrCorruptFrame) {
		t.Fatalf("a shed carrier with no parent must be refused as a corrupt frame, got %v", err)
	}
}

// rawFrames decodes a log file's frames as stored, without restoring any carrier.
func rawFrames(t *testing.T, path string) ([]chain.Block, error) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []chain.Block
	off := len(logMagic)
	for off+4 <= len(raw) {
		n := int(binary.BigEndian.Uint32(raw[off:]))
		if off+4+n+4 > len(raw) {
			break
		}
		b, err := chain.Decode(raw[off+4 : off+4+n])
		if err != nil {
			return out, err
		}
		out = append(out, *b)
		off += 4 + n + 4
	}
	return out, nil
}

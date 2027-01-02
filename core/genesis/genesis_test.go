package genesis_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"testing"

	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/genesis"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/ports"
)

// The load-bearing property: every node, building genesis independently
// from the embedded manifesto, gets the byte-identical block and link.
// That is what lets genesis be "declared, not agreed".
func TestGenesisIsDeterministic(t *testing.T) {
	b1, h1, _, err := genesis.Build(memstore.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	b2, h2, _, err := genesis.Build(memstore.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if b1.Hash() != b2.Hash() {
		t.Fatal("genesis block hash differs between builds — not deterministic")
	}
	if h1 != h2 {
		t.Fatal("genesis link differs between builds")
	}
	if b1.Height != 0 {
		t.Fatalf("genesis height %d, want 0", b1.Height)
	}
}

// TestGenesisBlockHashIsPinned holds height-0 IDENTITY across binaries, which
// TestGenesisIsDeterministic cannot see (it compares two builds in one process). The
// literals are the values the current pipeline produces, the SECOND accepted genesis move
// in this window and on the same ground as the first: no live network exists and every
// development chain is wiped on upgrade.
//
//	pre-4′ (padded manifest frame) hash 7becf754…32ce · manifest chunk 8063c7a3…4610
//	4′ (true-length manifest) hash f428d0a8…0951 · manifest chunk 5478750c…d107 · root fce9eeeb…20d6
//	 (true-length DATA frame) hash e44344ea…72c0 · manifest chunk f761f80b…fcf6 · root 31768fb4…7dd1
//	(padded secrets box) hash fdfb676c…eb58 · manifest chunk b12a4f0a…e06d · root 31768fb4…7dd1
//	now (spot-check commitment) hash eddda80f…91ff · manifest chunk 6c711481…7ab5 · root 31768fb4…7dd1
//
// Three literals, not one, because WHICH of them moves is the diagnosis. The sub-frame
// change re-framed the manifesto's own 2,042 bytes — a single-frame object — so its data and parity
// chunk IDs moved and the root, which is built out of exactly those, moved with them. The
// other three moves are all inside the MANIFEST, which the root does not cover, so the root
// stands and only the manifest chunk ID and the block hash move. The 2026-09-11 move is
// manifest.secretsPlainLen padding the inner secrets box to close, the keyless
// encryption-mode oracle F8: the sealed blob grew by a mode-independent amount, so the frame
// that carries it did too. The 2026-09-19 move is the retrievability scheme: Layout gained
// ShardRoots, one 32-byte commitment per shard in the OUTER layer where a caretaker reads it,
// plus the leaf width they were built at. It is the same shape as the padding move — inside
// the MANIFEST, which the root does not cover — so the root stands again and only the
// manifest chunk ID and the block hash move, which is how a reader can tell a manifest change
// from a geometry change without reading the diff. The 2026-11-24 move IS a geometry change,
// so the root moves too: the manifesto's single frame is padded to its Padmé length
// (2,050 → 2,176 B, pipeline.DataFrameSize) and the entry publishes that frame's payload
// room (2,168 B) instead of the exact 2,042. The 2026-12-05 move is the hybrid signatures: the
// fixed public genesis key became an Ed25519 + ML-DSA-44 key, so the block's Proposer and
// ProposerSig grew; the root and the manifest chunk ID stand, and only the block hash moves.
// The 2027-01-02 move is the charter's text: the manifesto was rewritten (2,042 to 1,596 bytes), so all
// three literals move. Networks minted before it keep the old text and its hashes.
// From here the genesis hash moves ONLY by an
// explicit, recorded decision; any drift turns this RED. ABLATION: set ManifestFrameBytes: 64 << 10 in
// genesis.Options → RED on the manifest chunk ID and on the block hash, GREEN on the root.
func TestGenesisBlockHashIsPinned(t *testing.T) {
	const (
		wantHash  = "365696e5092d5a8e6723af6a7f5859a211fd64dd82d1399bb44badce60819289"
		wantRoot  = "e3f125d5606376febec8ae6791a71b6a6ec42491618e7b13bc07dbbf09acd024"
		wantChunk = "a4620d2fce514403c82c9f88356a0a0943b341cd7d9b7ad2418cdf384aa964bf"
	)
	b, h, entry, err := genesis.Build(memstore.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(h.Root[:]); got != wantRoot {
		t.Fatalf("genesis root %s, want %s — the manifesto's chunking or erasure geometry moved", got, wantRoot)
	}
	if len(entry.ManifestChunks) != 1 {
		t.Fatalf("genesis manifest is %d chunks, want exactly 1 (one true-length frame)", len(entry.ManifestChunks))
	}
	if got := hex.EncodeToString(entry.ManifestChunks[0][:]); got != wantChunk {
		t.Fatalf("genesis manifest chunk %s, want %s — the manifest FRAME moved (the root did not), and with it the block hash", got, wantChunk)
	}
	hh := b.Hash()
	if got := hex.EncodeToString(hh[:]); got != wantHash {
		t.Fatalf("genesis block hash %s, want %s — a fresh node and a node with a persisted chain now disagree at height 0", got, wantHash)
	}
}

// A fresh chain seeded with genesis has the manifesto at height 0 with
// ZERO reputation available — proving genesis bypasses the quorum gate —
// and real blocks then build at height 1.
func TestSeedsChainAtHeightZeroWithoutQuorum(t *testing.T) {
	block, _, _, err := genesis.Build(memstore.New(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := chain.New(chain.DefaultConfig(), func(ports.NodeID) int64 { return 0 })
	if err := c.AppendGenesis(block); err != nil {
		t.Fatalf("genesis rejected despite zero reputation: %v", err)
	}
	if c.Len() != 1 {
		t.Fatalf("chain length %d after genesis, want 1", c.Len())
	}
	_, nextHeight := c.Head()
	if nextHeight != 1 {
		t.Fatalf("next block height %d, want 1", nextHeight)
	}
	// A second genesis is refused.
	if err := c.AppendGenesis(block); err == nil {
		t.Fatal("second genesis must be rejected")
	}
	// A tampered genesis fails its signature check.
	bad := block
	bad.Entries = nil
	fresh := chain.New(chain.DefaultConfig(), func(ports.NodeID) int64 { return 0 })
	if err := fresh.AppendGenesis(bad); err == nil {
		t.Fatal("tampered genesis must be rejected")
	}
}

// The genesis file is retrievable: the manifesto comes back bit-perfect
// from the seeded store using the genesis link.
func TestGenesisFileRetrievable(t *testing.T) {
	store := memstore.New()
	block, h, _, err := genesis.Build(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg := oneEntryReg{entry: block.Entries[0]}
	var out bytes.Buffer
	if err := pipeline.Get(context.Background(), store, reg, h, &out); err != nil {
		t.Fatalf("retrieving genesis file: %v", err)
	}
	if !bytes.Equal(out.Bytes(), genesis.Manifesto) {
		t.Fatal("retrieved genesis file does not match the manifesto")
	}
}

// oneEntryReg is a minimal read-only registry holding just the genesis
// entry, so pipeline.Get can resolve the manifest.
type oneEntryReg struct{ entry ports.Entry }

func (r oneEntryReg) Publish(context.Context, ports.Entry) error { return nil }
func (r oneEntryReg) Lookup(_ context.Context, root ports.Hash) (ports.Entry, bool, error) {
	if root == r.entry.Root {
		return r.entry, true, nil
	}
	return ports.Entry{}, false, nil
}
func (r oneEntryReg) All(context.Context) ([]ports.Entry, error) {
	return []ports.Entry{r.entry}, nil
}

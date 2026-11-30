package node

// A takedown of one root must remove that root and nothing else. A holder learns
// which root a shard belongs to from the storage proof the shard arrives with, and
// a proof is only checked for self-consistency on arrival: any Merkle tree that
// contains the shard as a leaf passes. So a peer that has the shard's bytes (any
// reader of the object does) can push the same shard again under a tree of its own
// choosing, and the holder's record of the shard's root is overwritten. When the
// chosen root is later taken down, the honouring holder purges, and refuses to
// serve, a shard of an object nobody listed, and the transparency log names only
// the other root.

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/core/manifest"
	"github.com/nerolabs/silt/ports"
)

func TestATakedownOfOneRootRemovesNoShardOfAnother(t *testing.T) {
	t.Run("control: no re-label", func(t *testing.T) { takedownOfAnotherRoot(t, false) })
	t.Run("a reader re-labels the shard under R", func(t *testing.T) { takedownOfAnotherRoot(t, true) })
}

func takedownOfAnotherRoot(t *testing.T, relabel bool) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	ledger := credit.New(50_000, 0)
	repFn := func(n ports.NodeID) int64 { return ledger.Reputation(n) }

	holderID := identity.FromSeed(7101)
	holder := New(holderID.NodeID(), DefaultConfig(), sched, net.Endpoint(holderID.NodeID()), memstore.New())
	holder.SetLedger(ledger)

	// The innocent object A: a shard X under A's tree, placed on the holder by its publisher.
	shard := []byte("a shard of the innocent object A, encrypted and erasure-coded")
	x := ports.HashBytes(shard)
	treeA := manifest.BuildTree([]ports.Hash{x, ports.HashBytes([]byte("A's other shard"))})
	rootA := treeA.Root()
	pa, err := treeA.Prove(0)
	if err != nil {
		t.Fatal(err)
	}

	// The object R the attacker publishes: its tree has X as a leaf too, beside bytes of its own.
	treeR := manifest.BuildTree([]ports.Hash{x, ports.HashBytes([]byte("the attacker's own shard"))})
	rootR := treeR.Root()
	pr, err := treeR.Prove(0)
	if err != nil {
		t.Fatal(err)
	}

	// Both roots are published on the chain the holder follows; the holder honours takedowns.
	prop := identity.FromSeed(7102)
	ch := chain.New(chain.DefaultConfig(), repFn)
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{
		{Root: rootA, ManifestChunks: []ports.ChunkID{ports.HashBytes([]byte("mA"))}},
		{Root: rootR, ManifestChunks: []ports.ChunkID{ports.HashBytes([]byte("mR"))}},
	}}
	chain.Sign(g, prop.Signer())
	if err := ch.AppendGenesis(*g); err != nil {
		t.Fatalf("genesis: %v", err)
	}
	holder.EnableChain(ch, holderID.Signer())
	holder.SetHonorChainRevocations(true)

	send := func(fromSeed int64, proof manifest.Proof, root ports.Hash) bool {
		from := identity.FromSeed(fromSeed).NodeID()
		ep := net.Endpoint(from)
		var acked, ok bool
		ep.SetHandler(func(_ ports.NodeID, m ports.Message) {
			if m.Kind == ports.MsgStoreChunkAck {
				acked, ok = true, m.OK
			}
		})
		if err := ep.Send(holderID.NodeID(), ports.Message{
			Kind: ports.MsgStoreChunk, RID: uint64(fromSeed), ChunkID: x, Data: shard,
			Proof: &ports.StorageProof{Root: root, Index: proof.Index, Total: proof.Total, Path: proof.Path, Column: 0, LeafBytes: 64},
		}); err != nil {
			t.Fatal(err)
		}
		sched.RunUntil(sched.Now() + ports.Time(5e9))
		return acked && ok
	}

	if !send(7103, pa, rootA) {
		t.Fatal("precondition: the publisher's placement of A's shard was refused")
	}
	if has, _ := holder.store.Has(bg(), x); !has {
		t.Fatal("precondition: the holder does not hold A's shard")
	}

	// The attacker, a reader of A, pushes the same bytes again under R's tree. A holder that
	// refuses the re-label (the first proof binds) has already defended itself; the takedown of R
	// below must then purge nothing of A either way, which is what this test checks.
	if relabel && !send(7104, pr, rootR) {
		t.Log("the re-labelled push was refused: the first proof binds the shard to A")
	}

	// R is taken down. A is not.
	commitRevocation(t, ch, prop.Signer(), repFn, ledger, prop.NodeID(), rootR)
	holder.honourTakedowns()

	if holder.WouldDeny(rootA) {
		t.Fatal("precondition: A itself was never taken down")
	}
	has, _ := holder.store.Has(bg(), x)
	if !has {
		t.Errorf("the takedown of R purged a shard of A, a root nobody listed (the log names only R)")
	}
	if holder.chunkDenied(x) {
		t.Errorf("the holder refuses to serve a shard of A because a third party re-labelled it under R")
	}
}

// The same re-label, with no takedown at all, takes an honest holder's shard out of its object:
// the holder stops answering for the object's column key (so it is neither found by readers nor
// re-announced there), and the proof it answers an audit of that object with names the other
// root, so it fails the audit for bytes it genuinely holds.
func TestAThirdPartyCannotReassignAHeldShardToAnotherRoot(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	holderID := identity.FromSeed(7201)
	holder := New(holderID.NodeID(), DefaultConfig(), sched, net.Endpoint(holderID.NodeID()), memstore.New())

	shard := []byte("a shard of the object A, held by an honest node")
	x := ports.HashBytes(shard)
	treeA := manifest.BuildTree([]ports.Hash{x, ports.HashBytes([]byte("A's other shard"))})
	rootA := treeA.Root()
	pa, _ := treeA.Prove(0)
	treeR := manifest.BuildTree([]ports.Hash{x, ports.HashBytes([]byte("anything"))})
	pr, _ := treeR.Prove(0)

	push := func(seed int64, p manifest.Proof, root ports.Hash) {
		from := identity.FromSeed(seed).NodeID()
		ep := net.Endpoint(from)
		ep.SetHandler(func(ports.NodeID, ports.Message) {})
		if err := ep.Send(holderID.NodeID(), ports.Message{
			Kind: ports.MsgStoreChunk, RID: uint64(seed), ChunkID: x, Data: shard,
			Proof: &ports.StorageProof{Root: root, Index: p.Index, Total: p.Total, Path: p.Path, Column: 3, LeafBytes: 64},
		}); err != nil {
			t.Fatal(err)
		}
		sched.RunUntil(sched.Now() + ports.Time(5e9))
	}
	push(7202, pa, rootA)
	keyA := colKey(rootA, 3)
	if !holder.holdsKey(keyA) {
		t.Fatal("precondition: the holder answers for A's column")
	}

	push(7203, pr, treeR.Root()) // a reader of A pushes the same bytes under another tree

	holder.heldKeys = nil // the index is rebuilt on age; force the rebuild a later lookup would do
	if !holder.holdsKey(keyA) {
		t.Errorf("the holder no longer answers for A's column key: the shard is undiscoverable there")
	}
	stored, ok, _ := holder.proofs.Get(x)
	if !ok || !verifyStorageProofAgainst(stored, x, rootA) {
		t.Errorf("the holder's audit answer for A's shard no longer verifies under A (it names %s), so it fails A's audit", stored.Root)
	}
}

package node

// The first proof a node accepts for a shard binds it to that proof's root: a re-push under
// another tree is refused. The check reads the RESIDENT proof index (proofMeta), and after a
// restart that index is rebuilt asynchronously from the persisted proofs — on a large store it is
// empty for seconds to minutes while the node is already up and accepting stores. In that window
// the binding is invisible: a reader of object A pushes A's shard again under a tree R of its own,
// the push is accepted, and the persisted proof is overwritten with R's. The re-label the binding
// exists to refuse lands anyway, durably: the holder no longer answers for A's column and its
// audit answer for A names R, and a takedown of R then purges a shard of A.

import (
	"testing"

	"github.com/nerolabs/silt/adapters/diskproofs"
	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/manifest"
	"github.com/nerolabs/silt/ports"
)

func TestARestartDoesNotOpenAWindowToRelabelAHeldShard(t *testing.T) {
	shard := []byte("a shard of the object A, held by an honest node across a restart")
	x := ports.HashBytes(shard)
	treeA := manifest.BuildTree([]ports.Hash{x, ports.HashBytes([]byte("A's other shard"))})
	rootA := treeA.Root()
	pa, _ := treeA.Prove(0)
	treeR := manifest.BuildTree([]ports.Hash{x, ports.HashBytes([]byte("anything"))})
	pr, _ := treeR.Prove(0)
	const column = 3

	// The disk the restarted node boots from: A's shard and its persisted proof under A.
	ds, err := diskproofs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := memstore.New()
	if err := store.Put(bg(), ports.Chunk{ID: x, Data: shard}); err != nil {
		t.Fatal(err)
	}
	if err := ds.Put(x, ports.StorageProof{Root: rootA, Index: pa.Index, Total: pa.Total, Path: pa.Path, Column: column, LeafBytes: 64}); err != nil {
		t.Fatal(err)
	}

	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	holderID := identity.FromSeed(7301)
	holder := New(holderID.NodeID(), DefaultConfig(), sched, net.Endpoint(holderID.NodeID()), store)
	holder.SetProofStore(ds)

	// The daemon's boot order: the listener is up, and the proof index reload is scheduled on
	// the loop. A push that arrives before the reload has run is handled against a cold index.
	from := identity.FromSeed(7302).NodeID()
	ep := net.Endpoint(from)
	acked := false
	ep.SetHandler(func(_ ports.NodeID, m ports.Message) {
		if m.Kind == ports.MsgStoreChunkAck && m.OK {
			acked = true
		}
	})
	holder.handle(from, ports.Message{
		Kind: ports.MsgStoreChunk, RID: 1, ChunkID: x, Data: shard,
		Proof: &ports.StorageProof{Root: treeR.Root(), Index: pr.Index, Total: pr.Total, Path: pr.Path, Column: column, LeafBytes: 64},
	})
	holder.StartProofReload(nil)
	sched.RunUntil(sched.Now() + ports.Time(5e9))

	stored, ok, _ := holder.proofs.Get(x)
	holder.heldKeys = nil
	t.Logf("re-label push acked: %v; persisted proof root is A: %v; answers for A's column: %v",
		acked, ok && stored.Root == rootA, holder.holdsKey(colKey(rootA, column)))
	if !ok || !verifyStorageProofAgainst(stored, x, rootA) {
		t.Errorf("a push under another tree, made before the restarted node reloaded its proof index, replaced the persisted proof of A's shard: its audit answer for A now names %s", stored.Root)
	}
	if !holder.holdsKey(colKey(rootA, column)) {
		t.Errorf("after the restart-window re-label the holder no longer answers for A's column key")
	}
}

package node

// A caretaker judging a repair claim fetches the stripe's survivors into its own store and drops
// them when the judgment ends, keeping any shard it already held. "Already held" is read once, when
// the judgment starts. A shard placed on the judge by an ordinary store while the judgment is still
// fetching is then deleted with the borrowed copies: the placer was told the store succeeded, the
// judge still names itself as a provider of the column, and the bytes are gone. The claimant
// controls when a judgment starts, so it controls when a placement is silently discarded.

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/manifest"
	"github.com/nerolabs/silt/ports"
)

func TestAShardPlacedDuringAJudgmentIsKept(t *testing.T) {
	t.Run("control: no judgment in flight", func(t *testing.T) { placementDuringJudgment(t, false) })
	t.Run("placed while a judgment fetches survivors", func(t *testing.T) { placementDuringJudgment(t, true) })
}

func placementDuringJudgment(t *testing.T, judging bool) {
	sched := simclock.New()
	net := simnet.New(sched, 3, simnet.DefaultConfig())
	cfg := DefaultConfig()

	mk := func(seed int64) *Node {
		id := identity.FromSeed(seed).NodeID()
		return New(id, cfg, sched, net.Endpoint(id), memstore.New())
	}
	judge := mk(8101)
	holder := mk(8102)
	// A survivor holder that never answers keeps the judgment's fetch open for a while.
	silentID := identity.FromSeed(8103).NodeID()
	net.Endpoint(silentID).SetHandler(func(ports.NodeID, ports.Message) {})

	s1 := []byte("survivor shard at column 0 of the object, ciphertext")
	s2 := []byte("survivor shard at column 1 of the object, ciphertext")
	id1, id2 := ports.HashBytes(s1), ports.HashBytes(s2)
	tree := manifest.BuildTree([]ports.Hash{id1, id2})
	root := tree.Root()
	p1, err := tree.Prove(0)
	if err != nil {
		t.Fatal(err)
	}
	if err := holder.Store().Put(bg(), ports.Chunk{ID: id1, Data: s1}); err != nil {
		t.Fatal(err)
	}
	judge.provs.Add(ports.ProviderRecord{Key: colKey(root, 1), ID: silentID})
	judge.provs.Add(ports.ProviderRecord{Key: colKey(root, 0), ID: holder.ID()})

	judged := false
	if judging {
		// The silent column is fetched first, so the window is open before column 0 is reached.
		refs := []shardRef{{id: id2, stripe: 0, pos: 1, leafIdx: 1}, {id: id1, stripe: 0, pos: 0, leafIdx: 0}}
		judge.fetchSurvivors(root, 2, refs, func(map[int][]byte, int) { judged = true })
		sched.RunUntil(sched.Now() + ports.Time(1e8))
		if judged {
			t.Fatal("precondition: the judgment finished before the placement")
		}
	}

	// An ordinary placement of column 0 on the judge.
	placerID := identity.FromSeed(8104).NodeID()
	placer := net.Endpoint(placerID)
	var acked, ok bool
	placer.SetHandler(func(_ ports.NodeID, m ports.Message) {
		if m.Kind == ports.MsgStoreChunkAck {
			acked, ok = true, m.OK
		}
	})
	if err := placer.Send(judge.ID(), ports.Message{
		Kind: ports.MsgStoreChunk, RID: 1, ChunkID: id1, Data: s1,
		Proof: &ports.StorageProof{Root: root, Index: p1.Index, Total: p1.Total, Path: p1.Path, Column: 0, LeafBytes: 64},
	}); err != nil {
		t.Fatal(err)
	}
	sched.RunUntil(sched.Now() + ports.Time(5e8))
	if !acked || !ok {
		t.Fatal("precondition: the placement was refused")
	}
	sched.Run()
	if judging && !judged {
		t.Fatal("precondition: the judgment never finished")
	}

	has, _ := judge.Store().Has(bg(), id1)
	advertised := false
	for _, p := range judge.provs.IDs(colKey(root, 0)) {
		advertised = advertised || p == judge.ID()
	}
	if !has {
		t.Errorf("a shard the judge acknowledged storing is gone from its store (still advertised as provider: %v)", advertised)
	}
	if _, ok := judge.proofMeta[id1]; !ok {
		t.Errorf("the acknowledged shard's storage proof was discarded, so the judge cannot answer an audit for it")
	}
}

package node

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/manifest"
	"github.com/nerolabs/silt/ports"
)

// TestAPiecePlacedDuringAFetchSurvivesItsCleanup: a fetch drops, when it settles, only the pieces
// it pulled itself. A piece that a real placement stored on this node while the fetch was running
// is hosted, and the cleanup must leave it — the fetch-path twin of the judge-borrow defect
// (second red team, F4 follow-up). The control: a piece the fetch pulled and nobody placed is
// dropped as before.
func TestAPiecePlacedDuringAFetchSurvivesItsCleanup(t *testing.T) {
	for _, placed := range []bool{false, true} {
		name := "control: pulled only, dropped at settle"
		if placed {
			name = "placed while the fetch ran, kept at settle"
		}
		t.Run(name, func(t *testing.T) {
			sched := simclock.New()
			net := simnet.New(sched, 1, simnet.DefaultConfig())
			id := identity.FromSeed(7401)
			nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())

			data := []byte("a piece the node pulls for its own fetch")
			x := ports.HashBytes(data)
			nd.wantWorking([]ports.ChunkID{x})
			if err := nd.putPulled(ports.Chunk{ID: x, Data: data}); err != nil {
				t.Fatal(err)
			}
			if !nd.workingPulled[x] {
				t.Fatal("FIXTURE: the pulled piece is not marked as the fetch's own")
			}
			if placed {
				tree := manifest.BuildTree([]ports.Hash{x, ports.HashBytes([]byte("sibling"))})
				p, _ := tree.Prove(0)
				from := identity.FromSeed(7402).NodeID()
				ep := net.Endpoint(from)
				ep.SetHandler(func(ports.NodeID, ports.Message) {})
				if err := ep.Send(id.NodeID(), ports.Message{
					Kind: ports.MsgStoreChunk, RID: 1, ChunkID: x, Data: data,
					Proof: &ports.StorageProof{Root: tree.Root(), Index: p.Index, Total: p.Total, Path: p.Path, Column: 0, LeafBytes: 64},
				}); err != nil {
					t.Fatal(err)
				}
				sched.RunUntil(sched.Now() + ports.Time(ports.Second))
			}
			nd.releasePulled([]ports.ChunkID{x}, true)
			has, _ := nd.store.Has(bg(), x)
			if placed && !has {
				t.Fatal("the fetch's cleanup dropped a piece a placement stored on this node while it ran")
			}
			if !placed && has {
				t.Fatal("the fetch's cleanup kept a piece it pulled only to read")
			}
		})
	}
}

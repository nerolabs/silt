package node

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/ports"
)

// TestABorrowedPieceIsNotCountedAsHeld: a survivor a repair judgment borrowed sits in the judge's
// store for a moment, but the judge is not its holder. Its own repair sweep must not count it as
// reachable, and its HasChunk answer to a caretaker must not either — otherwise a real loss looks
// healed while the judgment runs and no repair is ever claimed. The control: the same piece held
// to keep is counted and answered for.
func TestABorrowedPieceIsNotCountedAsHeld(t *testing.T) {
	for _, mode := range []string{"control: held to keep", "borrowed by a judgment", "a lease (cache copy)"} {
		name := mode
		borrowed := mode != "control: held to keep"
		t.Run(name, func(t *testing.T) {
			sched := simclock.New()
			net := simnet.New(sched, 1, simnet.DefaultConfig())
			id := identity.FromSeed(7501)
			nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
			data := []byte("a survivor shard")
			x := ports.HashBytes(data)
			if err := nd.store.Put(bg(), ports.Chunk{ID: x, Data: data}); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "borrowed by a judgment":
				nd.judgeBorrows[x] = 1
			case "a lease (cache copy)":
				nd.takeLease(x)
			}

			var local bool
			nd.probeShard(x, ports.Hash(x), true, func(ok bool, _ map[uint64]bool, _ map[ports.NodeID]bool) { local = ok })
			sched.RunUntil(sched.Now() + ports.Time(30*ports.Second))

			asker := identity.FromSeed(7502).NodeID()
			ep := net.Endpoint(asker)
			var found, answered bool
			ep.SetHandler(func(_ ports.NodeID, m ports.Message) {
				if m.Kind == ports.MsgHasChunkReply {
					found, answered = m.Found, true
				}
			})
			if err := ep.Send(id.NodeID(), ports.Message{Kind: ports.MsgHasChunk, RID: 1, ChunkID: x}); err != nil {
				t.Fatal(err)
			}
			sched.RunUntil(sched.Now() + ports.Time(ports.Second))
			if !answered {
				t.Fatal("FIXTURE: no HasChunk reply")
			}
			if borrowed && (local || found) {
				t.Fatalf("a transient piece (%s) counted as held: own sweep reachable=%v, HasChunk found=%v", mode, local, found)
			}
			if !borrowed && (!local || !found) {
				t.Fatalf("a piece held to keep was not counted: own sweep reachable=%v, HasChunk found=%v", local, found)
			}
		})
	}
}

// TestACompleteHolderReplacementIsEvidenceOfLoss: a judge whose sweeps confirmed holders A for a
// position, and later confirm only B (none of A), has seen the position lost and re-placed even if
// no sweep landed in the gap. A partial change (A still among the holders) is not a loss.
func TestACompleteHolderReplacementIsEvidenceOfLoss(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	id := identity.FromSeed(7601)
	nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
	a, b, c := identity.FromSeed(7602).NodeID(), identity.FromSeed(7603).NodeID(), identity.FromSeed(7604).NodeID()

	partial := bountyPosKey{root: ports.HashBytes([]byte("r")), stripe: 0, pos: 1}
	nd.noteHolders(partial, map[ports.NodeID]bool{a: true})
	nd.noteHolders(partial, map[ports.NodeID]bool{a: true, b: true}) // a still holds it
	if _, lost := nd.lossSeen[partial]; lost {
		t.Fatal("a holder set that still includes the old holder was recorded as a loss")
	}

	replaced := bountyPosKey{root: ports.HashBytes([]byte("r")), stripe: 0, pos: 2}
	nd.noteHolders(replaced, map[ports.NodeID]bool{a: true})
	nd.noteHolders(replaced, map[ports.NodeID]bool{b: true, c: true}) // a gone, only new holders
	if _, lost := nd.lossSeen[replaced]; !lost {
		t.Fatal("a complete replacement of the position's holders was not recorded as a loss")
	}
}

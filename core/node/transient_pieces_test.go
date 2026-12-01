package node

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/repairproof"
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

// TestPriorHoldersAreThoseConfirmedBeforeTheClaimedHolder: a judge's record of a position
// accumulates every holder its sweeps confirmed. The holders a claim must show lost are those
// first confirmed before the claimed holder.
//   - honest repair: A held it; a later sweep sees only the rebuilt copies B and C. A is prior.
//   - a copier during a blip (R3-2): A held it; one sweep misses A and sees only the copy X. A
//     stays on record and is prior, so the judge asks A, which still serves.
//   - siblings: B and C, first confirmed in the same sweep, are not each other's prior holder.
//
// ADVERSARY-HOLDS: SiblingAsPriorHolder -- a copy first confirmed during an outage of the
// original holder, and holders first confirmed in the same sweep as the claimed one.
// CAPABILITY-CONTROL: SiblingAsPriorHolder -- the honest-repair arm of this test: B and C are
// first confirmed in the same sweep, and only A (confirmed earlier) is a prior holder of B.
func TestPriorHoldersAreThoseConfirmedBeforeTheClaimedHolder(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	id := identity.FromSeed(7601)
	nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
	a, b, c, x := identity.FromSeed(7602).NodeID(), identity.FromSeed(7603).NodeID(), identity.FromSeed(7604).NodeID(), identity.FromSeed(7605).NodeID()
	claimant := identity.FromSeed(7606).NodeID()
	k := bountyPosKey{root: ports.HashBytes([]byte("r")), stripe: 0, pos: 1}
	claim := func(holder ports.NodeID) repairproof.RepairClaim {
		return repairproof.RepairClaim{Root: k.root, Stripe: k.stripe, ShardPos: k.pos, Holder: holder}
	}
	tick := func() { sched.RunUntil(sched.Now() + ports.Time(60e9)) }

	nd.noteHolders(k, map[ports.NodeID]bool{a: true})
	tick()
	nd.noteHolders(k, map[ports.NodeID]bool{b: true, c: true}) // A gone; the rebuilt copies
	if got := nd.priorHolders(k, claim(b), claimant); len(got) != 1 || got[0] != a {
		t.Fatalf("honest repair onto B: prior holders %v, want just A", got)
	}

	k2 := bountyPosKey{root: k.root, stripe: 0, pos: 2}
	nd.noteHolders(k2, map[ports.NodeID]bool{a: true})
	tick()
	nd.noteHolders(k2, map[ports.NodeID]bool{x: true}) // one sweep misses A, sees only the copy
	tick()
	nd.noteHolders(k2, map[ports.NodeID]bool{a: true, x: true}) // A answers again
	if got := nd.priorHolders(k2, repairproof.RepairClaim{Root: k2.root, Stripe: 0, ShardPos: 2, Holder: x}, claimant); len(got) != 1 || got[0] != a {
		t.Fatalf("copy X after a blip: prior holders %v, want A (it must be asked)", got)
	}
}

package node

// A piece a node holds only because a fetch of its own is assembling it is not hosted: the node
// does not advertise it (withSelfIfHeld), because naming itself as a holder of what it is reading
// links the node to the content. The direct questions a peer can ask about one piece must keep the
// same silence. A HasChunk or FetchChunk answered from the working set tells any peer that knows an
// object's public manifest ids which nodes are reading that object right now.

import (
	"io"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/ports"
)

func TestAPeerCannotLearnWhatANodeIsFetchingByAskingForAPiece(t *testing.T) {
	r := newNetgetRig(t)
	fetcher := r.nodes[9]
	ids := r.candidates(t)
	if r.heldOf(fetcher, ids) != 0 {
		t.Fatal("precondition: the fetcher must host nothing of the object")
	}

	probeID := identity.FromSeed(9911).NodeID()
	probe := r.net.Endpoint(probeID)
	type answer struct {
		kind  ports.MsgKind
		found bool
	}
	answers := map[uint64]answer{}
	probe.SetHandler(func(_ ports.NodeID, m ports.Message) {
		answers[m.RID] = answer{m.Kind, m.Found}
	})
	ask := func(rid uint64, kind ports.MsgKind, id ports.ChunkID) {
		if err := probe.Send(fetcher.ID(), ports.Message{Kind: kind, RID: rid, ChunkID: id, Ephemeral: true}); err != nil {
			t.Fatal(err)
		}
	}

	// Control: before any fetch, the node answers that it has none of the object's pieces.
	ask(1, ports.MsgHasChunk, ids[0])
	r.sched.RunUntil(r.sched.Now() + ports.Time(2e9))
	if a, ok := answers[1]; !ok || a.found {
		t.Fatalf("control: a node holding nothing of the object answered %+v", a)
	}

	done := false
	fetcher.NetGet(r.reg, r.h, io.Discard, func(error) { done = true })

	// Step the fetch until a piece of the object sits in the fetcher's working set.
	var reading ports.ChunkID
	for steps := 0; steps < 1_000_000 && !done && reading == (ports.ChunkID{}); steps++ {
		if !r.sched.Step() {
			break
		}
		for _, id := range ids {
			if fetcher.workingWant[id] > 0 {
				if ok, _ := (workingStore{fetcher}).Has(bg(), id); ok {
					reading = id
					break
				}
			}
		}
	}
	if reading == (ports.ChunkID{}) {
		t.Fatal("precondition: never observed a piece in the fetch's working set")
	}
	for _, rec := range fetcher.withSelfIfHeld(ports.Hash(reading), nil) {
		if rec.ID == fetcher.ID() {
			t.Fatal("precondition: the node advertised a working-set piece")
		}
	}

	ask(2, ports.MsgHasChunk, reading)
	ask(3, ports.MsgFetchChunk, reading)
	for steps := 0; steps < 1_000_000 && (len(answers) < 3); steps++ {
		if !r.sched.Step() {
			break
		}
	}
	if a := answers[2]; a.found {
		t.Errorf("HasChunk on a piece held only for the node's own fetch answered Found: a peer learns the node is reading this object")
	}
	if a := answers[3]; a.found {
		t.Errorf("FetchChunk on a piece held only for the node's own fetch served it: a peer learns the node is reading this object")
	}
	r.sched.Run()
	if !done {
		t.Fatal("the fetch never completed")
	}
}

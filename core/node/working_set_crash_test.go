package node

// A fetch's working set is written into the node's store while the fetch runs and is dropped when
// it ends. Whether a piece is "only being read" is remembered in memory alone (workingWant,
// workingPulled). If the process stops between the pull and the cleanup — a crash, a kill, a
// power cut — the pieces stay in the store, and the restarted node has no way to tell them from
// pieces it hosts. It then answers HasChunk and FetchChunk for them and advertises itself as their
// provider: the (fetcher, content) link the working-set rules exist to withhold, now published to
// the DHT and left on disk indefinitely.

import (
	"io"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/ports"
)

func TestAFetchInterruptedByARestartLeavesNoTraceOfWhatWasRead(t *testing.T) {
	r := newNetgetRig(t)
	fetcher := r.nodes[9]
	ids := r.candidates(t)
	if r.heldOf(fetcher, ids) != 0 {
		t.Fatal("precondition: the fetcher must host nothing of the object")
	}

	fetcher.NetGet(r.reg, r.h, io.Discard, func(error) {})

	// Step the fetch until several pieces of the object sit in the fetcher's working set.
	var reading []ports.ChunkID
	for steps := 0; steps < 1_000_000 && len(reading) < 3; steps++ {
		if !r.sched.Step() {
			break
		}
		reading = reading[:0]
		for _, id := range ids {
			if fetcher.workingPulled[id] {
				reading = append(reading, id)
			}
		}
	}
	if len(reading) == 0 {
		t.Fatal("precondition: never observed a piece in the fetch's working set")
	}

	// The process stops here. What survives is what the store holds; everything in memory is
	// gone. The disk is copied so the dead process's pending callbacks cannot touch it.
	disk := memstore.New()
	all, _ := fetcher.Store().List(bg())
	for _, id := range all {
		c, err := fetcher.Store().Get(bg(), id)
		if err != nil {
			t.Fatal(err)
		}
		if err := disk.Put(bg(), c); err != nil {
			t.Fatal(err)
		}
	}
	onDisk := 0
	for _, id := range reading {
		if ok, _ := disk.Has(bg(), id); ok {
			onDisk++
		}
	}
	// With the working set kept in scratch, nothing reaches the hosted store, and the checks below
	// pass trivially. Before the fix this was 3 of 3.

	// Restart: the same identity, the same store, a fresh process, as the daemon boots.
	restarted := New(fetcher.ID(), fetcher.cfg, r.sched, r.net.Endpoint(fetcher.ID()), disk)
	restarted.Bootstrap([]ports.NodeID{r.nodes[0].ID(), r.nodes[1].ID()}, func() {
		restarted.AnnounceHeld(func(int) {})
	})
	r.sched.RunUntil(r.sched.Now() + ports.Time(30e9))

	probeID := identity.FromSeed(9912).NodeID()
	probe := r.net.Endpoint(probeID)
	found := map[uint64]bool{}
	answered := map[uint64]bool{}
	probe.SetHandler(func(_ ports.NodeID, m ports.Message) { found[m.RID], answered[m.RID] = m.Found, true })
	for i, id := range reading {
		_ = probe.Send(restarted.ID(), ports.Message{Kind: ports.MsgHasChunk, RID: uint64(2*i + 1), ChunkID: id, Ephemeral: true})
		_ = probe.Send(restarted.ID(), ports.Message{Kind: ports.MsgFetchChunk, RID: uint64(2*i + 2), ChunkID: id, Ephemeral: true})
	}
	r.sched.RunUntil(r.sched.Now() + ports.Time(5e9))

	leakedHas, leakedFetch, advertised := 0, 0, 0
	for i, id := range reading {
		if found[uint64(2*i+1)] {
			leakedHas++
		}
		if found[uint64(2*i+2)] {
			leakedFetch++
		}
		for _, rec := range restarted.withSelfIfHeld(ports.Hash(id), nil) {
			if rec.ID == restarted.ID() {
				advertised++
			}
		}
	}
	// Who, among the other nodes, now lists the restarted fetcher as a provider of a piece it
	// only ever read?
	listedBy := 0
	for _, nd := range r.nodes {
		if nd.ID() == fetcher.ID() {
			continue
		}
		for _, id := range reading {
			for _, p := range nd.provs.IDs(ports.Hash(id)) {
				if p == fetcher.ID() {
					listedBy++
				}
			}
		}
	}
	t.Logf("working-set pieces at the crash: %d (on disk: %d); after restart: HasChunk yes %d, FetchChunk served %d, self-advertised %d, DHT records naming the fetcher %d",
		len(reading), onDisk, leakedHas, leakedFetch, advertised, listedBy)
	if leakedHas+leakedFetch+advertised+listedBy > 0 {
		t.Errorf("after a restart mid-fetch the node answers for, serves and advertises pieces it only read: any peer that knows the object's public piece ids learns this node fetched it")
	}
}

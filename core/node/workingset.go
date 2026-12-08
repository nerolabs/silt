package node

import (
	"context"
	"errors"

	"github.com/nerolabs/silt/ports"
)

// A fetch's WORKING SET is the pieces it pulls to assemble a file and then drops. It is not hosting:
// nothing is announced and nothing is kept. So a node whose pledge is full must still be able to
// fetch. Before this, the pull wrote each piece into the pledge-capped store, a full store refused
// it with ErrStoreFull, the refusal read as an unreachable holder, and the fetch failed as "no
// shards available at all" — on a network that held every byte (seen on the flixz node at a full
// 5 GB pledge, 2026-11-27).
//
// A piece the pledge refuses is held in memory for the life of the fetch instead, and only when the
// fetch registered it as wanted: the same pull routine serves repair, which must never be told a
// piece arrived that the node cannot actually host. The overflow is never hosted, proven or
// announced, and a retaining fetch (-serve-fetched) does not retain it — the pledge decides what a
// node hosts, and a full pledge hosts nothing more.

// THE WORKING SET NEVER ENTERS THE HOSTED STORE. A piece a fetch pulls that the node did not
// already hold goes to a separate scratch store. A daemon backs it with a directory it wipes at
// boot. Before this, pulled pieces sat in the hosted store, and only an in-memory mark said they
// were being read, not hosted. A crash between pull and cleanup left them on disk, and the
// restarted node answered for, served and announced them: the (fetcher, content) link the working
// set exists to withhold (third red team, R3-1, 1 Dec 2026). Keeping them apart also means
// dropping a working set can never delete a hosted piece, the defect class of F4's follow-up.

// SetScratchStore sets where a fetch's working set is held. The daemon passes a disk store in a
// directory it clears at boot, so a large fetch does not sit in RAM and a crash leaves nothing
// that reads as hosted. Unset, the node uses memory (sims, tests). Call before any fetch.
func (n *Node) SetScratchStore(s ports.ChunkStore) {
	if s != nil {
		n.scratch = s
	}
}

func (n *Node) scratchStore() ports.ChunkStore {
	if n.scratch == nil {
		n.scratch = memScratch{}
	}
	return n.scratch
}

// wantWorking marks ids as part of an in-flight fetch's working set.
func (n *Node) wantWorking(ids []ports.ChunkID) {
	if n.workingWant == nil {
		n.workingWant = make(map[ports.ChunkID]int)
	}
	for _, id := range ids {
		n.workingWant[id]++
	}
}

// releaseWorking ends a fetch's claim on ids, dropping any of them held in the overflow.
func (n *Node) releaseWorking(ids []ports.ChunkID) {
	for _, id := range ids {
		if n.workingWant[id] <= 1 {
			delete(n.workingWant, id)
			delete(n.workOverflow, id)
			delete(n.workingPulled, id)
		} else {
			n.workingWant[id]--
		}
	}
}

// putPulled stores a pulled piece. A piece a fetch wants that the node does not already host goes
// to the scratch store, never the hosted one. A piece nobody fetches (a repair's survivor pull)
// goes to the hosted store as before; if the full pledge refuses one a fetch wants, it is held in
// memory for that fetch. Every other refusal stands.
func (n *Node) putPulled(c ports.Chunk) error {
	wanted := n.workingWant[c.ID] > 0
	if wanted {
		if had, _ := n.store.Has(bg(), c.ID); !had {
			if err := n.scratchStore().Put(bg(), c); err != nil {
				return err
			}
			if n.workingPulled == nil {
				n.workingPulled = make(map[ports.ChunkID]bool)
			}
			n.workingPulled[c.ID] = true
			return nil
		}
	}
	err := n.store.Put(bg(), c)
	if err == nil || !errors.Is(err, ports.ErrStoreFull) || n.workingWant[c.ID] == 0 {
		return err
	}
	if n.workOverflow == nil {
		n.workOverflow = make(map[ports.ChunkID][]byte)
	}
	n.workOverflow[c.ID] = c.Data
	n.Stats.WorkingSetOverflow++
	return nil
}

// overflowed reports whether id is held only in the working-set overflow.
func (n *Node) overflowed(id ports.ChunkID) bool {
	_, ok := n.workOverflow[id]
	return ok
}

// workingStore reads a fetch's working set: the node's store, then the overflow. Writes go to the
// store. It is handed to assembly, never to anything that hosts.
type workingStore struct{ n *Node }

var _ ports.ChunkStore = workingStore{}

func (w workingStore) Put(ctx context.Context, c ports.Chunk) error { return w.n.store.Put(ctx, c) }

func (w workingStore) Get(ctx context.Context, id ports.ChunkID) (ports.Chunk, error) {
	if data, ok := w.n.workOverflow[id]; ok {
		c := ports.Chunk{ID: id, Data: data}
		if !c.Verify() {
			return ports.Chunk{}, ports.ErrNotFound
		}
		return c, nil
	}
	if w.n.workingPulled[id] {
		if c, err := w.n.scratchStore().Get(ctx, id); err == nil {
			return c, nil
		}
	}
	return w.n.store.Get(ctx, id)
}

func (w workingStore) Has(ctx context.Context, id ports.ChunkID) (bool, error) {
	if w.n.overflowed(id) {
		return true, nil
	}
	if w.n.workingPulled[id] {
		if ok, _ := w.n.scratchStore().Has(ctx, id); ok {
			return true, nil
		}
	}
	return w.n.store.Has(ctx, id)
}

func (w workingStore) List(ctx context.Context) ([]ports.ChunkID, error) {
	ids, err := w.n.store.List(ctx)
	for id := range w.n.workOverflow {
		ids = append(ids, id)
	}
	for id := range w.n.workingPulled {
		ids = append(ids, id)
	}
	return ids, err
}

func (w workingStore) Delete(ctx context.Context, id ports.ChunkID) error {
	delete(w.n.workOverflow, id)
	if w.n.workingPulled[id] {
		_ = w.n.scratchStore().Delete(ctx, id)
	}
	return w.n.store.Delete(ctx, id)
}

// releasePulled ends a fetch's claim on ids and returns the pieces the fetch pulled into scratch
// (for a retaining fetch to host instead). With drop, it deletes those scratch copies once no other
// fetch still wants them. It never touches the hosted store: a piece the node held before, or that
// a placement stored while the fetch ran, is in the hosted store and stays there.
func (n *Node) releasePulled(ids []ports.ChunkID, drop bool) (pulled []ports.ChunkID) {
	seen := make(map[ports.ChunkID]bool, len(ids))
	for _, id := range ids {
		if n.workingPulled[id] && !seen[id] {
			seen[id] = true
			pulled = append(pulled, id)
		}
	}
	n.releaseWorking(ids)
	if drop {
		for _, id := range pulled {
			n.dropScratch(id)
		}
	}
	return pulled
}

// dropScratch deletes id's scratch copy unless a fetch still wants it.
func (n *Node) dropScratch(id ports.ChunkID) {
	if n.workingWant[id] == 0 {
		_ = n.scratchStore().Delete(bg(), id)
	}
}

// transient reports whether this node holds id only for a moment: a piece a fetch pulled to read
// (workingPulled) or a survivor a repair judgment borrowed (judgeBorrows). Such a piece is not
// hosting. Counting it as reachable — in this node's own repair sweep, or in its HasChunk answer
// to a peer's — makes a real loss look healed while a judgment runs: the two-sweep confirmation
// resets, no repair is claimed, and the loss stays (the repair-bounty CI failures of 28–30 Nov
// 2026, where a caretaker's reachable count flickered 21 → 23 → 21 after the kill).
//
// A fetch's working set is not listed here: it is in the scratch store, which neither HasChunk,
// FetchChunk nor the repair sweep reads.
//
// A demand-driven cache copy (a lease) is transient too. It serves reads (FetchChunk) — that is
// its purpose — but it expires 180 s after reads stop, so it is not a holder for durability: a
// position whose only copies are leases is lost, and must be repaired. Counted as held, a lease
// spread by the very reads that repair judging makes kept a killed position "served", and the
// judge denied the repair as "no prior loss" (CI, 28 Nov–1 Dec 2026).
func (n *Node) transient(id ports.ChunkID) bool {
	_, leased := n.leases[id]
	return leased || n.judgeBorrows[id] > 0
}

// memScratch is the default scratch store: a map, for nodes with no disk (sims, tests). The core
// may not import adapters (internal/depcheck), so it does not borrow memstore.
type memScratch map[ports.ChunkID][]byte

var _ ports.ChunkStore = memScratch{}

func (m memScratch) Put(_ context.Context, c ports.Chunk) error {
	m[c.ID] = append([]byte(nil), c.Data...)
	return nil
}

func (m memScratch) Get(_ context.Context, id ports.ChunkID) (ports.Chunk, error) {
	d, ok := m[id]
	if !ok {
		return ports.Chunk{}, ports.ErrNotFound
	}
	c := ports.Chunk{ID: id, Data: d}
	if !c.Verify() {
		return ports.Chunk{}, ports.ErrNotFound
	}
	return c, nil
}

func (m memScratch) Has(_ context.Context, id ports.ChunkID) (bool, error) {
	_, ok := m[id]
	return ok, nil
}

func (m memScratch) List(context.Context) ([]ports.ChunkID, error) {
	ids := make([]ports.ChunkID, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	return ids, nil
}

func (m memScratch) Delete(_ context.Context, id ports.ChunkID) error {
	delete(m, id)
	return nil
}

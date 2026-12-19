package pipeline

// THE MANIFEST IS ERASURE-CODED LIKE THE DATA.
//
// A file's data is coded k=10 of n=16 per stripe, so it survives losing any 6 pieces of every 16.
// The sealed manifest used to be stored as plain frames: every frame was needed, and each was
// protected only by replication. Losing the few holders of ONE manifest frame lost the whole file
// while every data stripe was still whole. So the README's "the file lasts until more than 6 of
// any 16 pieces are gone" was false without a caretaker.
//
// Now the manifest frames are coded with the same code (ManifestParams), stripe by stripe. Each
// piece is placed, with the same number of copies as a data shard, on the nodes closest to its own
// id, which is where a fetcher looks for it (core/node/file.go). Any 10 of every 16 manifest
// pieces rebuild the manifest, exactly as for the data.
//
// THE FORMAT TAG. A coded entry's ManifestChunks is: the data frames in order, then the n-k parity
// shards of each stripe in stripe order, then ManifestCodedTag. The tag is a fixed value, not a
// chunk: nothing stores it and nothing fetches it. With it, an entry says which layout it uses
// without a new Entry field, so the chain (which checks only that the list is non-empty) needs no
// change, and entries published before this change, which end in an ordinary chunk id, still read
// as the uncoded layout. A binary that predates the tag reads a coded entry as uncoded, tries to
// fetch the tag, and fails loudly: it never reads a wrong file.

import (
	"context"
	"fmt"

	"github.com/nerolabs/silt/core/erasure"
	"github.com/nerolabs/silt/ports"
)

// ManifestParams is the code for manifest frames. It is fixed, not per-publish, so a reader can
// derive the layout from the entry alone.
var ManifestParams = erasure.DefaultParams

// ManifestCodedTag ends a coded entry's ManifestChunks. Any fixed 32 bytes would do: a chunk whose
// id equals it would need a SHA-256 preimage. It is derived from a label so its origin is readable.
var ManifestCodedTag = ports.ChunkID(ports.HashBytes([]byte("silt/manifest/coded/v1: a format tag, never a stored chunk")))

// ManifestLayout is how an entry's manifest pieces are arranged.
type ManifestLayout struct {
	Coded  bool
	Data   []ports.ChunkID // the sealed blob's frames, in order
	Parity []ports.ChunkID // Coded only: n-k per stripe, stripe after stripe
}

// ParseManifestLayout reads the layout from an entry. A coded entry whose length fits no frame
// count is malformed and refused.
func ParseManifestLayout(e ports.Entry) (ManifestLayout, error) {
	ids := e.ManifestChunks
	if len(ids) == 0 {
		return ManifestLayout{}, fmt.Errorf("manifest: entry %s has no manifest pointers", e.Root)
	}
	if ids[len(ids)-1] != ManifestCodedTag {
		return ManifestLayout{Data: ids}, nil
	}
	total := len(ids) - 1
	f := manifestFramesFor(total)
	if f < 1 {
		return ManifestLayout{}, fmt.Errorf("manifest: entry %s: %d coded pieces fit no frame count", e.Root, total)
	}
	return ManifestLayout{Coded: true, Data: ids[:f], Parity: ids[f:total]}, nil
}

// manifestPieces is how many pieces f frames code to: f plus n-k parity per stripe.
func manifestPieces(f int) int {
	return f + ManifestParams.ParityShards()*ManifestParams.Stripes(f)
}

// manifestFramesFor inverts manifestPieces (strictly increasing in f), or returns 0.
func manifestFramesFor(total int) int {
	for f := 1; f <= total; f++ {
		if p := manifestPieces(f); p == total {
			return f
		} else if p > total {
			break
		}
	}
	return 0
}

// All lists every stored piece (the tag excluded): data, then parity.
func (l ManifestLayout) All() []ports.ChunkID {
	return append(append([]ports.ChunkID{}, l.Data...), l.Parity...)
}

// Stripes is the number of stripes; an uncoded layout is one "stripe" per frame for the purpose of
// fetching, and Stripes reports 0 for it.
func (l ManifestLayout) Stripes() int {
	if !l.Coded {
		return 0
	}
	return ManifestParams.Stripes(len(l.Data))
}

// Stripe returns stripe s as n slots (data positions first, parity after) and how many leading
// data positions are real frames; the rest of the data positions are implicit zeros and their
// slots hold the zero id.
func (l ManifestLayout) Stripe(s int) (slots []ports.ChunkID, realData int) {
	p := ManifestParams
	slots = make([]ports.ChunkID, p.N)
	lo := s * p.K
	realData = min(p.K, len(l.Data)-lo)
	copy(slots, l.Data[lo:lo+realData])
	copy(slots[p.K:], l.Parity[s*p.ParityShards():(s+1)*p.ParityShards()])
	return slots, realData
}

// Positions maps each stored piece to its stripe and its slot (0..n-1) in that stripe. An uncoded
// layout has no positions (an empty map).
func (l ManifestLayout) Positions() map[ports.ChunkID][2]int {
	out := map[ports.ChunkID][2]int{}
	for s := 0; s < l.Stripes(); s++ {
		slots, realData := l.Stripe(s)
		for j, id := range slots {
			if j < ManifestParams.K && j >= realData {
				continue // implicit zero, not stored
			}
			out[id] = [2]int{s, j}
		}
	}
	return out
}

// ManifestRecoverable reports whether the pieces have() says are present rebuild every stripe;
// if not, it names the first stripe that falls short. An uncoded layout needs every frame.
func ManifestRecoverable(l ManifestLayout, have func(ports.ChunkID) bool) (ok bool, stripe, present, need int) {
	if !l.Coded {
		n := 0
		for _, id := range l.Data {
			if have(id) {
				n++
			}
		}
		return n == len(l.Data), 0, n, len(l.Data)
	}
	for s := 0; s < l.Stripes(); s++ {
		slots, realData := l.Stripe(s)
		n := 0
		for j, id := range slots {
			if j < ManifestParams.K && j >= realData {
				continue
			}
			if have(id) {
				n++
			}
		}
		// Implicit zeros count as present, so a short stripe of r frames needs any r pieces.
		if n < realData {
			return false, s, n, realData
		}
	}
	return true, -1, 0, 0
}

// manifestStripeShards reads stripe s from store into n slots, nil where a piece is missing or
// fails its hash. Implicit zero positions stay nil (ReconstructStripe fills them).
func manifestStripeShards(ctx context.Context, store ports.ChunkStore, l ManifestLayout, s int) ([][]byte, int, int) {
	slots, realData := l.Stripe(s)
	shards := make([][]byte, ManifestParams.N)
	present := 0
	for j, id := range slots {
		if j < ManifestParams.K && j >= realData {
			continue
		}
		if c, err := store.Get(ctx, id); err == nil && c.Verify() && c.ID == id {
			shards[j] = c.Data
			present++
		}
	}
	return shards, realData, present
}

// rebuildManifestStripe returns stripe s's n shards, all present and each checked against its
// id, rebuilding missing ones from any realData of them.
func rebuildManifestStripe(ctx context.Context, store ports.ChunkStore, l ManifestLayout, s int) ([][]byte, int, error) {
	shards, realData, present := manifestStripeShards(ctx, store, l, s)
	if present == realData+ManifestParams.ParityShards() {
		return shards, realData, nil // whole: nothing to rebuild
	}
	if err := erasure.ReconstructStripe(ManifestParams, shards, realData); err != nil {
		return nil, 0, fmt.Errorf("manifest stripe %d: %w", s, err)
	}
	slots, _ := l.Stripe(s)
	for j, id := range slots {
		if j < ManifestParams.K && j >= realData {
			continue
		}
		if shards[j] == nil || ports.NewChunk(shards[j]).ID != id {
			// The code is MDS, so a rebuilt piece that does not hash to its id means a piece
			// we were handed was wrong in a way its own hash did not show: refuse, never guess.
			return nil, 0, fmt.Errorf("manifest stripe %d: rebuilt piece %d does not match its id", s, j)
		}
	}
	return shards, realData, nil
}

// codedManifestFrames returns the sealed blob's frames of a coded layout, rebuilding any missing
// frame from its stripe's other pieces.
func codedManifestFrames(ctx context.Context, store ports.ChunkStore, l ManifestLayout) ([][]byte, error) {
	frames := make([][]byte, 0, len(l.Data))
	for s := 0; s < l.Stripes(); s++ {
		shards, realData, err := rebuildManifestStripe(ctx, store, l, s)
		if err != nil {
			return nil, err
		}
		frames = append(frames, shards[:realData]...)
	}
	return frames, nil
}

// HealManifest rebuilds every missing piece of a coded manifest into store, so a holder of the
// care link keeps the whole coded manifest and can re-seed any piece the swarm lost. It returns how
// many pieces it rebuilt. An uncoded layout is left as it is (it has no parity to rebuild from).
func HealManifest(ctx context.Context, store ports.ChunkStore, e ports.Entry) (int, error) {
	l, err := ParseManifestLayout(e)
	if err != nil || !l.Coded {
		return 0, err
	}
	rebuilt := 0
	for s := 0; s < l.Stripes(); s++ {
		slots, realData := l.Stripe(s)
		var missing []int
		for j, id := range slots {
			if j < ManifestParams.K && j >= realData {
				continue
			}
			if ok, _ := store.Has(ctx, id); !ok {
				missing = append(missing, j)
			}
		}
		if len(missing) == 0 {
			continue
		}
		shards, _, err := rebuildManifestStripe(ctx, store, l, s)
		if err != nil {
			return rebuilt, err
		}
		for _, j := range missing {
			if err := store.Put(ctx, ports.NewChunk(shards[j])); err != nil {
				return rebuilt, fmt.Errorf("manifest stripe %d: storing rebuilt piece %d: %w", s, j, err)
			}
			rebuilt++
		}
	}
	return rebuilt, nil
}

// codeManifestFrames stores the parity of the sealed blob's frames and returns the coded entry's
// ManifestChunks: data ids, parity ids, then the tag.
func codeManifestFrames(ctx context.Context, store ports.ChunkStore, frames [][]byte, dataIDs []ports.ChunkID) ([]ports.ChunkID, error) {
	p := ManifestParams
	var parityIDs []ports.ChunkID
	for lo := 0; lo < len(frames); lo += p.K {
		hi := min(lo+p.K, len(frames))
		parity, err := erasure.EncodeStripe(p, frames[lo:hi])
		if err != nil {
			return nil, fmt.Errorf("coding manifest stripe %d: %w", lo/p.K, err)
		}
		for q, shard := range parity {
			c := ports.NewChunk(shard)
			if err := store.Put(ctx, c); err != nil {
				return nil, fmt.Errorf("storing manifest parity %d of stripe %d: %w", q, lo/p.K, err)
			}
			parityIDs = append(parityIDs, c.ID)
		}
	}
	out := append(append(append([]ports.ChunkID{}, dataIDs...), parityIDs...), ManifestCodedTag)
	return out, nil
}

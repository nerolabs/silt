package node

import (
	"fmt"
	"sort"

	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/ports"
)

// manifestPieces lists the stored pieces of entry's manifest: its frames, and for a coded manifest
// its parity too (never the format tag, which is not a chunk). An entry whose layout does not parse
// yields its raw list, so the fetch that follows fails loudly on it rather than here.
func manifestPieces(entry ports.Entry) []ports.ChunkID {
	l, err := pipeline.ParseManifestLayout(entry)
	if err != nil {
		return entry.ManifestChunks
	}
	return l.All()
}

// fetchManifest pulls enough of entry's manifest to open it. An uncoded manifest needs every frame.
// A coded one (pipeline/manifestcode.go) fetches its frames first, then the parity of only the
// stripes missing a frame, and succeeds when every stripe has as many pieces as it has frames: any
// 10 of 16 for a full stripe. pipeline.LoadBlob then rebuilds the missing frames from what is in
// the store. done gets nil on success, or an error naming the stripe that fell short.
func (n *Node) fetchManifest(entry ports.Entry, done func(error)) {
	l, err := pipeline.ParseManifestLayout(entry)
	if err != nil {
		done(err)
		return
	}
	n.fetchAll(l.Data, func(missing []ports.ChunkID) {
		if len(missing) == 0 {
			done(nil)
			return
		}
		if !l.Coded {
			done(fmt.Errorf("%d of %d manifest chunks unreachable", len(missing), len(l.Data)))
			return
		}
		pos := l.Positions()
		short := map[int]bool{}
		for _, id := range missing {
			short[pos[id][0]] = true
		}
		stripes := make([]int, 0, len(short))
		for s := range short {
			stripes = append(stripes, s)
		}
		sort.Ints(stripes)
		var parity []ports.ChunkID
		for _, s := range stripes {
			slots, _ := l.Stripe(s)
			parity = append(parity, slots[pipeline.ManifestParams.K:]...)
		}
		n.fetchAll(parity, func(pmiss []ports.ChunkID) {
			gone := map[ports.ChunkID]bool{}
			for _, id := range append(missing, pmiss...) {
				gone[id] = true
			}
			if ok, s, have, need := pipeline.ManifestRecoverable(l, func(id ports.ChunkID) bool { return !gone[id] }); !ok {
				done(fmt.Errorf("manifest stripe %d unrecoverable: %d of its pieces reachable, need %d", s, have, need))
				return
			}
			done(nil)
		})
	})
}

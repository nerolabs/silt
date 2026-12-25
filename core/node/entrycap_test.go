package node

import (
	"fmt"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// paddedEntry is a distinct entry of at least size encoded bytes (an endorsed entry at k = 2 is about
// 8.6 KB).
func paddedEntry(tag string, size int) ports.Entry {
	e := ports.Entry{Root: ports.HashBytes([]byte(tag)), FileSize: 1 << 20}
	for i := 0; chain.EntryBytes(e) < size; i++ {
		e.ManifestChunks = append(e.ManifestChunks, ports.HashBytes([]byte(fmt.Sprintf("%s/%d", tag, i))))
	}
	return e
}

func foldOn(t *testing.T, strict bool, budget int64, pending []ports.Entry) (folded []ports.Entry, kept int) {
	t.Helper()
	id := identity.FromSeed(48901)
	ch := chain.New(chain.Config{Quorum: 1, StrictPayloads: strict}, func(ports.NodeID) int64 { return 0 })
	g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g-489"))}}}
	chain.Sign(&g, id.Signer())
	if err := ch.AppendGenesis(g); err != nil {
		t.Fatal(err)
	}
	nd := nodeForChain(t, id, ch)
	nd.cfg.MaxEntryBytesPerBlock = budget
	for _, e := range pending {
		nd.pendingEntries = append(nd.pendingEntries, pendingEntry{E: e})
	}
	var b chain.Block
	nd.foldPendingEntries(&b)
	return b.Entries, len(nd.pendingEntries)
}

// TestTheProposerFoldsWithinTheEntryCeiling: on a strict network the proposer never folds more entry
// bytes than the genesis ceiling, whatever its own budget, so it never builds a block the network
// refuses; every entry a block can carry stays queued until one commits it, and an entry larger than
// the ceiling, which no block can carry, is dropped. Controls: one endorsed-size entry always folds, and a
// network without strict payloads keeps the operator's budget.
func TestTheProposerFoldsWithinTheEntryCeiling(t *testing.T) {
	var pending []ports.Entry
	for i := 0; i < 5; i++ {
		pending = append(pending, paddedEntry(fmt.Sprintf("endorsed-size-%d", i), 8613))
	}
	folded, kept := foldOn(t, true, 64<<10, pending)
	sum := 0
	for _, e := range folded {
		sum += chain.EntryBytes(e)
	}
	if sum > chain.DefaultEntryBytesCap || len(folded) != 3 || kept != 5 {
		t.Fatalf("a strict proposer must fold within the %d-byte ceiling: folded %d entries (%d bytes), kept %d", chain.DefaultEntryBytesCap, len(folded), sum, kept)
	}
	if one, _ := foldOn(t, true, 64<<10, pending[:1]); len(one) != 1 {
		t.Fatal("control: one endorsed entry must always fold")
	}
	huge := paddedEntry("over-the-ceiling", chain.DefaultEntryBytesCap+1)
	if f, kept := foldOn(t, true, 64<<10, []ports.Entry{huge}); len(f) != 0 || kept != 0 {
		t.Fatalf("an entry larger than the ceiling can never commit: folded %d, kept %d", len(f), kept)
	}
	if f, _ := foldOn(t, false, 64<<10, pending); len(f) != 5 {
		t.Fatalf("control: without strict payloads the operator's 64 KiB budget folds all five, got %d", len(f))
	}
}

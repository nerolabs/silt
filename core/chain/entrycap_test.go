package chain

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// sizedEntry is a distinct entry whose canonical encoding is at least size bytes: its manifest
// pointers pad it.
func sizedEntry(tag string, size int) ports.Entry {
	e := ports.Entry{Root: ports.HashBytes([]byte(tag)), FileSize: 1 << 20}
	for i := 0; EntryBytes(e) < size; i++ {
		e.ManifestChunks = append(e.ManifestChunks, ports.HashBytes([]byte(fmt.Sprintf("%s/%d", tag, i))))
	}
	return e
}

// TestStrictEntryCeilingOnBothPaths: on a strict network a block whose entries' encoded bytes exceed
// the genesis entry ceiling is refused by the node and by the v5 composition the floor box runs,
// alike; a block exactly at the ceiling is accepted by both and commits under a floor box (the
// positive control). A network without strict payloads keeps no ceiling.
func TestStrictEntryCeilingOnBothPaths(t *testing.T) {
	f := buildStructFixture(t)
	f.c.cfg.StrictPayloads = true
	a, b := sizedEntry("cap-a", 9000), sizedEntry("cap-b", 9000)
	atCap := EntryBytes(a) + EntryBytes(b)

	f.c.cfg.EntryBytesCap = atCap - 1
	over := f.mkBlock(t, func(bl *Block) { bl.Entries = []ports.Entry{a, b} })
	if err := f.c.ValidateCommit(&over); !errors.Is(err, ErrStrictPayload) {
		t.Fatalf("the node must refuse a block one byte over the entry ceiling as strict payload; got %v", err)
	}
	if out, err := ValidateCommitV5(liveView{f.c}, &over); out == Accept || !errors.Is(err, ErrStrictPayload) {
		t.Fatalf("the box's composition must refuse it too; got %s / %v", out, err)
	}

	f.c.cfg.EntryBytesCap = atCap
	at := f.mkBlock(t, func(bl *Block) { bl.Entries = []ports.Entry{a, b} })
	assertHonestTwinAccepts(t, f.c, at)
	commitAndBox(t, f, at)

	if got := (Config{}).entryBytesCap(); got != 0 {
		t.Fatalf("a network without strict payloads keeps no entry ceiling, got %d", got)
	}
	if got := (Config{StrictPayloads: true}).entryBytesCap(); got != DefaultEntryBytesCap {
		t.Fatalf("a strict genesis that commits no ceiling uses the default %d, got %d", DefaultEntryBytesCap, got)
	}
}

// TestTheEntryCeilingIsGenesisCommitted: the ceiling is carried in the committed params, so two
// founders who differ on it mint different networks.
func TestTheEntryCeilingIsGenesisCommitted(t *testing.T) {
	p := ParamsFromConfig(Config{StrictPayloads: true, EntryBytesCap: 16 << 10}, 0, 0)
	q := ParamsFromConfig(Config{StrictPayloads: true, EntryBytesCap: 32 << 10}, 0, 0)
	if p.EntryBytesCap != 16<<10 || len(p.Diff(q)) == 0 {
		t.Fatalf("the entry ceiling must be committed and diffed: %+v %v", p.EntryBytesCap, p.Diff(q))
	}
	if d := ParamsFromConfig(Config{}, 0, 0); d.EntryBytesCap != 0 {
		t.Fatal("control: a config without the ceiling commits nothing for it")
	}
}

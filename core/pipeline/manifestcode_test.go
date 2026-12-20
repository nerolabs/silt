package pipeline_test

import (
	"bytes"
	"context"
	"math/rand"
	"testing"

	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/core/crypto"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/ports"
)

// stageWideManifest stages a file whose sealed manifest spans three stripes (two full, one short),
// and returns the store, the entry and the manifest blob as published.
func stageWideManifest(t *testing.T) (*memstore.Store, ports.Entry, []byte) {
	t.Helper()
	data := make([]byte, 4<<20)
	rand.New(rand.NewSource(1)).Read(data)
	st := memstore.New()
	_, e, err := pipeline.Stage(context.Background(), st, bytes.NewReader(data),
		pipeline.Options{ChunkSize: 4096, Mode: crypto.Convergent})
	if err != nil {
		t.Fatal(err)
	}
	l, err := pipeline.ParseManifestLayout(e)
	if err != nil || !l.Coded {
		t.Fatalf("layout coded=%v err=%v", l.Coded, err)
	}
	if l.Stripes() < 3 || len(l.Data)%pipeline.ManifestParams.K == 0 {
		t.Fatalf("premise: want >= 3 manifest stripes with a short last one, got %d frames", len(l.Data))
	}
	blob, err := pipeline.LoadBlob(context.Background(), st, e)
	if err != nil {
		t.Fatal(err)
	}
	return st, e, blob
}

// cloneStore copies every chunk of src into a fresh store.
func cloneStore(t *testing.T, src *memstore.Store) *memstore.Store {
	t.Helper()
	ctx := context.Background()
	dst := memstore.New()
	ids, _ := src.List(ctx)
	for _, id := range ids {
		c, err := src.Get(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := dst.Put(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

// TestManifestSurvivesLosingAnySixOfEverySixteen is the README's claim for the manifest: with any
// n-k pieces of EVERY stripe gone at once (any 6 of 16, and as many of a short stripe), the
// manifest still opens to the exact published bytes. One more piece gone from any stripe fails
// loudly, never with a wrong manifest.
func TestManifestSurvivesLosingAnySixOfEverySixteen(t *testing.T) {
	ctx := context.Background()
	st, e, blob := stageWideManifest(t)
	l, _ := pipeline.ParseManifestLayout(e)
	pieces := func(s int) []ports.ChunkID {
		slots, realData := l.Stripe(s)
		var out []ports.ChunkID
		for j, id := range slots {
			if j < pipeline.ManifestParams.K && j >= realData {
				continue
			}
			out = append(out, id)
		}
		return out
	}
	rng := rand.New(rand.NewSource(7))
	slack := pipeline.ManifestParams.ParityShards()
	for trial := 0; trial < 300; trial++ {
		lose := 0
		if trial%2 == 1 {
			lose = 1 // odd trials take one piece too many from one stripe
		}
		victim := rng.Intn(l.Stripes())
		work := cloneStore(t, st)
		for s := 0; s < l.Stripes(); s++ {
			ps := pieces(s)
			rng.Shuffle(len(ps), func(i, j int) { ps[i], ps[j] = ps[j], ps[i] })
			n := slack
			if s == victim {
				n += lose
			}
			for _, id := range ps[:n] {
				if err := work.Delete(ctx, id); err != nil {
					t.Fatal(err)
				}
			}
		}
		got, err := pipeline.LoadBlob(ctx, work, e)
		if lose == 0 {
			if err != nil {
				t.Fatalf("trial %d: 6 of every 16 pieces gone and the manifest did not open: %v", trial, err)
			}
			if !bytes.Equal(got, blob) {
				t.Fatalf("trial %d: the rebuilt manifest differs from the published one", trial)
			}
		} else if err == nil {
			t.Fatalf("trial %d: 7 pieces of stripe %d gone and the manifest still \"opened\"", trial, victim)
		}
	}
}

// TestUncodedManifestEntriesStillRead: an entry published before the manifest was coded (plain
// frames, no format tag) still reads, so upgrading a node never orphans existing links.
func TestUncodedManifestEntriesStillRead(t *testing.T) {
	st, e, blob := stageWideManifest(t)
	l, _ := pipeline.ParseManifestLayout(e)
	old := e
	old.ManifestChunks = append([]ports.ChunkID{}, l.Data...)
	ol, err := pipeline.ParseManifestLayout(old)
	if err != nil || ol.Coded {
		t.Fatalf("an untagged entry parsed as coded=%v err=%v", ol.Coded, err)
	}
	got, err := pipeline.LoadBlob(context.Background(), st, old)
	if err != nil || !bytes.Equal(got, blob) {
		t.Fatalf("an uncoded entry did not read back: err=%v equal=%v", err, bytes.Equal(got, blob))
	}
}

// TestHealManifestRebuildsLostPieces: a care-link holder missing pieces of every stripe rebuilds
// them all into its store, so it can re-seed the swarm with the whole coded manifest.
func TestHealManifestRebuildsLostPieces(t *testing.T) {
	ctx := context.Background()
	st, e, _ := stageWideManifest(t)
	l, _ := pipeline.ParseManifestLayout(e)
	work := cloneStore(t, st)
	lost := 0
	for s := 0; s < l.Stripes(); s++ {
		slots, _ := l.Stripe(s)
		for _, j := range []int{0, pipeline.ManifestParams.K} { // one frame and one parity piece
			if err := work.Delete(ctx, slots[j]); err != nil {
				t.Fatal(err)
			}
			lost++
		}
	}
	n, err := pipeline.HealManifest(ctx, work, e)
	if err != nil || n != lost {
		t.Fatalf("HealManifest rebuilt %d of %d lost pieces: %v", n, lost, err)
	}
	for _, id := range l.All() {
		if ok, _ := work.Has(ctx, id); !ok {
			t.Fatalf("piece %s still missing after HealManifest", id)
		}
	}
}

// TestMalformedCodedEntryIsRefused: a tagged entry whose piece count fits no frame count is
// refused when parsed, before anything is fetched.
func TestMalformedCodedEntryIsRefused(t *testing.T) {
	e := ports.Entry{ManifestChunks: []ports.ChunkID{ports.HashBytes([]byte("a")), ports.HashBytes([]byte("b")), pipeline.ManifestCodedTag}}
	if _, err := pipeline.ParseManifestLayout(e); err == nil {
		t.Fatal("2 coded pieces (no frame count codes to 2) parsed without error")
	}
	if _, err := pipeline.ParseManifestLayout(ports.Entry{ManifestChunks: []ports.ChunkID{pipeline.ManifestCodedTag}}); err == nil {
		t.Fatal("a bare format tag parsed without error")
	}
}

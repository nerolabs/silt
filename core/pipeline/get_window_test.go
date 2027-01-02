package pipeline_test

import (
	"bytes"
	"context"
	"math/rand"
	"testing"

	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/core/crypto"
	"github.com/nerolabs/silt/core/erasure"
	"github.com/nerolabs/silt/core/pipeline"
	"github.com/nerolabs/silt/core/registry"
	"github.com/nerolabs/silt/ports"
)

// openReads is a store that records how many chunk reads happen between two writes of the output.
type openReads struct {
	ports.ChunkStore
	since, most int
}

func (o *openReads) Get(ctx context.Context, id ports.ChunkID) (ports.Chunk, error) {
	o.since++
	o.most = max(o.most, o.since)
	return o.ChunkStore.Get(ctx, id)
}

type writeMark struct {
	bytes.Buffer
	o *openReads
}

func (w *writeMark) Write(p []byte) (int, error) { w.o.since = 0; return w.Buffer.Write(p) }

// TestGetWritesALargeFileAWindowAtATime: a file of many windows comes back exact in both modes
// and two codings, with a shard lost in each window, and Get never reads more than a window's chunks
// (and a rebuilt stripe's) before writing some of the file. It used to read all of it first, so a
// 1 GB film needed about 2 GB of memory.
func TestGetWritesALargeFileAWindowAtATime(t *testing.T) {
	ctx := context.Background()
	data := make([]byte, 700*testChunkSize+123)
	rand.New(rand.NewSource(3)).Read(data)
	for _, mode := range []crypto.Mode{crypto.Convergent, crypto.Private} {
		for _, params := range []erasure.Params{{K: 4, N: 6}, erasure.DefaultParams} {
			mem := memstore.New()
			reg := registry.New()
			h, err := pipeline.Add(ctx, mem, reg, bytes.NewReader(data),
				pipeline.Options{ChunkSize: testChunkSize, Mode: mode, Erasure: params, Rand: rand.New(rand.NewSource(7))})
			if err != nil {
				t.Fatal(err)
			}
			m, err := pipeline.OpenManifest(ctx, mem, reg, h)
			if err != nil {
				t.Fatal(err)
			}
			if m.K > 0 {
				for i := 5; i < len(m.ChunkIDs()); i += 60 {
					mem.Delete(ctx, m.ChunkIDs()[i])
				}
			}
			o := &openReads{ChunkStore: mem}
			out := &writeMark{o: o}
			o.since, o.most = 0, 0
			if err := pipeline.Get(ctx, o, reg, h, out); err != nil {
				t.Fatalf("%s, K=%d: %v", mode, m.K, err)
			}
			if !bytes.Equal(out.Bytes(), data) {
				t.Fatalf("%s, K=%d: the file came back wrong", mode, m.K)
			}
			if o.most > len(m.ChunkIDs())/3 {
				t.Fatalf("%s, K=%d: %d chunk reads before a write, of a %d-chunk file", mode, m.K, o.most, len(m.ChunkIDs()))
			}
		}
	}
}

// TestGetFailsWhenALaterWindowIsLost: what was written is a correct prefix, and the error says so.
func TestGetFailsWhenALaterWindowIsLost(t *testing.T) {
	ctx := context.Background()
	data := make([]byte, 300*testChunkSize)
	rand.New(rand.NewSource(4)).Read(data)
	mem := memstore.New()
	reg := registry.New()
	h, err := pipeline.Add(ctx, mem, reg, bytes.NewReader(data), pipeline.Options{ChunkSize: testChunkSize, Mode: crypto.Convergent})
	if err != nil {
		t.Fatal(err)
	}
	m, err := pipeline.OpenManifest(ctx, mem, reg, h)
	if err != nil {
		t.Fatal(err)
	}
	for i := 250; i < 250+m.N-m.K+1; i++ { // one more than the stripe can lose
		mem.Delete(ctx, m.ChunkIDs()[i])
	}
	var out bytes.Buffer
	if err := pipeline.Get(ctx, mem, reg, h, &out); err == nil {
		t.Fatal("Get succeeded on a file with a lost stripe")
	}
	if out.Len() == 0 || out.Len() >= len(data) || !bytes.Equal(out.Bytes(), data[:out.Len()]) {
		t.Fatalf("%d bytes were written; want a correct, short prefix of %d", out.Len(), len(data))
	}
}

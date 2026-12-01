package diskplot

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/ports"
)

type memLayers struct{ nb int }

type memBlocks struct{ b [][]byte }

func (m *memBlocks) ReadBlock(i int, into []byte) error {
	if m.b[i] == nil {
		return fmt.Errorf("no block %d", i)
	}
	copy(into, m.b[i])
	return nil
}
func (m *memBlocks) WriteBlock(i int, b []byte) error { m.b[i] = append([]byte(nil), b...); return nil }
func (m *memBlocks) BlockRef(i int) []byte            { return m.b[i] }

func (m memLayers) Layer(int) (ports.PlotBlocks, error) {
	return &memBlocks{b: make([][]byte, m.nb)}, nil
}
func (m memLayers) Drop(int) error { return nil }

// TestStackStoreSealsTheSamePlotAsMemory: sealing a stacked plot through the on-disk,
// memory-mapped layer store gives the same roots as sealing in memory, and drops lower layers.
func TestStackStoreSealsTheSamePlotAsMemory(t *testing.T) {
	pk := []byte("validator-key-A")
	const size, L = 512 << 10, 3
	st, err := OpenStack(t.TempDir(), ports.NodeID{7}, bond.NumBlocks(size))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	disk, err := bond.SealStacked(pk, size, L, st, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	mem, err := bond.SealStacked(pk, size, L, memLayers{nb: bond.NumBlocks(size)}, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	for j := range mem.Roots {
		if disk.Roots[j] != mem.Roots[j] {
			t.Fatalf("layer %d root differs between disk and memory seals", j)
		}
	}
	for j := 0; j < L-1; j++ {
		if _, err := os.Stat(st.layerPath(j)); !os.IsNotExist(err) {
			t.Fatalf("lower layer %d was not dropped from disk", j)
		}
	}
}

// TestStackStoreSealTimeMeasure times sealing a 64 MiB layer 1 from a memory-mapped layer 0 on
// disk. Set SILT_MEASURE=1 to run.
func TestStackStoreSealTimeMeasure(t *testing.T) {
	if os.Getenv("SILT_MEASURE") == "" {
		t.Skip("measurement: set SILT_MEASURE=1")
	}
	pk := []byte("validator-key-A")
	const size = 64 << 20
	st, _ := OpenStack(t.TempDir(), ports.NodeID{8}, bond.NumBlocks(size))
	defer st.Close()
	sp := bond.NewStackedPlot(pk, size, 4)
	d0, _ := st.Layer(0)
	start := time.Now()
	if err := sp.SealLayerInto(0, d0, 256<<20); err != nil {
		t.Fatal(err)
	}
	t0 := time.Since(start)
	d1, _ := st.Layer(1)
	start = time.Now()
	if err := sp.SealLayerInto(1, d1, 256<<20); err != nil {
		t.Fatal(err)
	}
	t1 := time.Since(start)
	t.Logf("64 MiB on disk: layer 0 %v, layer 1 (mmap reads of layer 0) %v", t0, t1)
}

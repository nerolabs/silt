package diskplot

// StackStore holds a stacked (v6) bond plot's layers on disk while it is sealed and initialized:
// one preallocated raw file per layer under <dir>/<id>/, read back memory-mapped once complete
// (BlockRef), because sealing layer j reads ExpanderDegree random labels of layer j−1 per label.
// It implements core/bond.LayerStores.

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/nerolabs/silt/ports"
)

// StackStore is a per-identity directory of layer files.
type StackStore struct {
	dir    string
	blocks int
	layers map[int]*layerFile
}

// OpenStack opens (creating) the layer directory for id under root, for plots of nBlocks blocks.
func OpenStack(root string, id ports.NodeID, nBlocks int) (*StackStore, error) {
	dir := filepath.Join(root, "stack-"+id.String())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("diskplot: %w", err)
	}
	return &StackStore{dir: dir, blocks: nBlocks, layers: map[int]*layerFile{}}, nil
}

// Dir is where the layers live.
func (s *StackStore) Dir() string { return s.dir }

func (s *StackStore) layerPath(j int) string {
	return filepath.Join(s.dir, fmt.Sprintf("layer-%d.bin", j))
}

// Layer creates (truncating) layer j's file, preallocated to the plot's size.
func (s *StackStore) Layer(j int) (ports.PlotBlocks, error) {
	if old, ok := s.layers[j]; ok {
		old.close()
	}
	f, err := os.OpenFile(s.layerPath(j), os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	if err := f.Truncate(int64(s.blocks) * blockSize); err != nil {
		f.Close()
		return nil, err
	}
	l := &layerFile{f: f, n: s.blocks}
	s.layers[j] = l
	return l, nil
}

// Drop closes and deletes layer j.
func (s *StackStore) Drop(j int) error {
	if l, ok := s.layers[j]; ok {
		l.close()
		delete(s.layers, j)
	}
	if err := os.Remove(s.layerPath(j)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Close closes every open layer, keeping the files.
func (s *StackStore) Close() {
	for _, l := range s.layers {
		l.close()
	}
}

// layerFile is random access to one layer file.
type layerFile struct {
	f   *os.File
	n   int
	mem []byte // read-only mapping, made on the first BlockRef (the layer is complete by then)
}

func (l *layerFile) ReadBlock(i int, into []byte) error {
	if i < 0 || i >= l.n || len(into) != blockSize {
		return fmt.Errorf("diskplot: layer block %d out of range or bad buffer", i)
	}
	_, err := l.f.ReadAt(into, int64(i)*blockSize)
	return err
}

func (l *layerFile) WriteBlock(i int, b []byte) error {
	if i < 0 || i >= l.n || len(b) != blockSize {
		return fmt.Errorf("diskplot: layer block %d out of range or bad length", i)
	}
	if l.mem != nil {
		return fmt.Errorf("diskplot: layer is mapped read-only")
	}
	_, err := l.f.WriteAt(b, int64(i)*blockSize)
	return err
}

// BlockRef returns block i without copying, from a read-only memory map of the file. It returns
// nil if the platform cannot map (the caller falls back to ReadBlock).
func (l *layerFile) BlockRef(i int) []byte {
	if i < 0 || i >= l.n {
		return nil
	}
	if l.mem == nil {
		m, err := mmapFile(l.f, l.n*blockSize)
		if err != nil {
			return nil
		}
		l.mem = m
	}
	off := i * blockSize
	return l.mem[off : off+blockSize : off+blockSize]
}

func (l *layerFile) close() {
	if l.mem != nil {
		munmapFile(l.mem)
		l.mem = nil
	}
	l.f.Close()
}

// Existing opens layer j's file from an earlier run for reading, without truncating it, so a
// restarted node can reload a final layer the chain has already bound instead of re-sealing.
func (s *StackStore) Existing(j int) (ports.PlotBlocks, bool) {
	f, err := os.Open(s.layerPath(j))
	if err != nil {
		return nil, false
	}
	if st, err := f.Stat(); err != nil || st.Size() != int64(s.blocks)*blockSize {
		f.Close()
		return nil, false
	}
	l := &layerFile{f: f, n: s.blocks}
	s.layers[j] = l
	return l, true
}

// Package epochrecords stores a node's epoch-handoff records on disk, one file per boundary
// height. The records are verified by the light clients that read them, never by this store.
package epochrecords

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Disk is a directory of <height>.rec files.
type Disk struct{ dir string }

// New returns a store rooted at dir (created on first write).
func New(dir string) *Disk { return &Disk{dir: dir} }

// PutEpochRecord writes one record atomically.
func (d *Disk) PutEpochRecord(height uint64, rec []byte) error {
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(d.dir, ".rec-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(rec); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	return os.Rename(name, filepath.Join(d.dir, fmt.Sprintf("%d.rec", height)))
}

// EpochRecords loads every record.
func (d *Disk) EpochRecords() (map[uint64][]byte, error) {
	out := map[uint64][]byte{}
	ents, err := os.ReadDir(d.dir)
	if os.IsNotExist(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".rec") {
			continue
		}
		h, perr := strconv.ParseUint(strings.TrimSuffix(n, ".rec"), 10, 64)
		if perr != nil {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(d.dir, n))
		if rerr != nil {
			return nil, rerr
		}
		out[h] = raw
	}
	return out, nil
}

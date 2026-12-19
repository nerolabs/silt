// Package servestore persists a node's daily serve reservation (ports.ServeDay), so the
// -serve-daily ceiling holds across a restart instead of starting from zero.
package servestore

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nerolabs/silt/ports"
)

// Disk stores the reservation in one JSON file, replaced atomically
// (write temp, fsync file, rename, fsync dir).
type Disk struct{ path string }

func New(path string) *Disk { return &Disk{path: path} }

type diskDay struct {
	Day      int64 `json:"day"`
	Reserved int64 `json:"reserved"`
}

func (d *Disk) Load() (ports.ServeDay, bool, error) {
	raw, err := os.ReadFile(d.path)
	if os.IsNotExist(err) {
		return ports.ServeDay{}, false, nil
	}
	if err != nil {
		return ports.ServeDay{}, false, err
	}
	// A corrupt file refuses the start rather than resetting the count: starting from zero is
	// exactly the reset this store exists to prevent.
	var v diskDay
	if err := json.Unmarshal(raw, &v); err != nil {
		return ports.ServeDay{}, false, fmt.Errorf("serve reservation %s is corrupt: %w", d.path, err)
	}
	if v.Day < 0 || v.Reserved < 0 {
		return ports.ServeDay{}, false, fmt.Errorf("serve reservation %s is corrupt: negative day or bytes", d.path)
	}
	return ports.ServeDay{Day: v.Day, Reserved: v.Reserved}, true, nil
}

func (d *Disk) Save(v ports.ServeDay) error {
	raw, err := json.Marshal(diskDay{Day: v.Day, Reserved: v.Reserved})
	if err != nil {
		return err
	}
	dir := filepath.Dir(d.path)
	tmp, err := os.CreateTemp(dir, ".serveday-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, d.path); err != nil {
		os.Remove(name)
		return err
	}
	if df, err := os.Open(dir); err == nil {
		_ = df.Sync()
		df.Close()
	}
	return nil
}

// Mem is the in-memory variant for tests and the sim. Sharing one Mem between two nodes
// simulates a restart.
type Mem struct {
	v    ports.ServeDay
	set  bool
	Fail error // when non-nil, Save returns it (to test the fail-closed path)
}

func NewMem() *Mem { return &Mem{} }

func (m *Mem) Load() (ports.ServeDay, bool, error) { return m.v, m.set, nil }
func (m *Mem) Save(v ports.ServeDay) error {
	if m.Fail != nil {
		return m.Fail
	}
	m.v, m.set = v, true
	return nil
}

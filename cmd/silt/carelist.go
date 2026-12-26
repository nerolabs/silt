package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nerolabs/silt/core/link"
)

// careList is the file of care links for content this daemon published through its own UI with
// -care-published on. A daemon cares for each one again when it restarts, so its UI publishes do
// not lose their caretaker when the process stops. A care link grants repair, never reading.
type careList struct {
	path string
	mu   sync.Mutex
}

// careListFile is the list's name inside the store directory.
const careListFile = "care-published.txt"

func newCareList(storeDir string) *careList {
	return &careList{path: filepath.Join(storeDir, careListFile)}
}

// Load returns the saved care links, one per root. A line that does not parse refuses the load:
// silently dropping one would silently stop caring for that file.
func (c *careList) Load() ([]link.CareHandle, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loadLocked()
}

func (c *careList) loadLocked() ([]link.CareHandle, error) {
	f, err := os.Open(c.path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []link.CareHandle
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		ch, err := link.ParseCare(line)
		if err != nil {
			return nil, fmt.Errorf("%s line %d: %w", c.path, n, err)
		}
		if k := ch.Root.String(); !seen[k] {
			seen[k] = true
			out = append(out, ch)
		}
	}
	return out, sc.Err()
}

// Add saves ch durably (write temp, fsync, rename, fsync dir). A root already listed is a no-op.
func (c *careList) Add(ch link.CareHandle) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	have, err := c.loadLocked()
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, h := range have {
		if h.Root == ch.Root {
			return nil
		}
		b.WriteString(h.String() + "\n")
	}
	b.WriteString(ch.String() + "\n")
	dir := filepath.Dir(c.path)
	tmp, err := os.CreateTemp(dir, ".care-published-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.WriteString(b.String()); err != nil {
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
	if err := os.Chmod(name, 0o600); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, c.path); err != nil {
		os.Remove(name)
		return err
	}
	if df, err := os.Open(dir); err == nil {
		_ = df.Sync()
		df.Close()
	}
	return nil
}

// careForPublished saves a UI publish's care link and starts caring for it. It reports whether
// the link was saved; caring starts either way, but an unsaved link would not survive a restart.
func (s *uiServer) careForPublished(ch link.CareHandle) bool {
	saved := true
	if s.careList != nil {
		if err := s.careList.Add(ch); err != nil {
			fmt.Fprintf(os.Stderr, "care-published: could not save the care link for %s (it will not be cared for after a restart): %v\n", ch.Root, err)
			saved = false
		}
	}
	s.loop.Post("care", func() { s.nd.Care(s.reg, ch) }) // not waited for: a busy node starts it when it can, and the user has the link
	return saved
}

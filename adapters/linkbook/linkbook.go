// Package linkbook persists the silt links a user holds — the files
// they actually have keys for. This is the honest core of the client's
// "library": the chain lists opaque roots the network hosts, but only a
// link (root + key) opens one, and keys arrive out of band (or via a
// resolver like Aslan). So a user's library IS their link book, not the
// registry. Stored as JSON, deduped by root, newest first.
package linkbook

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/nerolabs/silt/core/link"
)

// Item is one saved link with optional user-supplied label and the time
// it was added. Label is the ONLY place human meaning touches the
// client — supplied by the user, never learned from the network.
type Item struct {
	Link  string `json:"link"`
	Label string `json:"label,omitempty"`
	Added int64  `json:"added"`
}

type Book struct {
	mu    sync.Mutex
	path  string
	items []Item
}

func Open(path string) (*Book, error) {
	b := &Book{path: path}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &b.items); err != nil {
		return nil, err
	}
	return b, nil
}

// ErrDifferentKey is the refusal to replace a saved link by one that names the same file with
// another key. At most one of the two opens the file, and the saved one may be the only copy of
// the key that does.
var ErrDifferentKey = errors.New("your library already has a link to this file with a different key, and it was kept; to replace it, remove the saved link first")

// Add validates the link, dedupes by root (updating the label), and
// persists. Returns the file's root hex for the UI. A change that could not be
// saved is not made.
func (b *Book) Add(rawLink, label string) (string, error) {
	h, err := link.Parse(rawLink)
	if err != nil {
		return "", err
	}
	root := h.Root.String()
	b.mu.Lock()
	defer b.mu.Unlock()
	next := append([]Item(nil), b.items...)
	for i := range next {
		lh, err := link.Parse(next[i].Link)
		if err != nil || lh.Root != h.Root {
			continue
		}
		if lh.Key != h.Key {
			return "", ErrDifferentKey
		}
		if label != "" {
			next[i].Label = label
		}
		if h.Network != "" {
			next[i].Link = rawLink // the same key, with the network it belongs to
		}
		return root, b.commit(next)
	}
	next = append([]Item{{Link: rawLink, Label: label, Added: time.Now().Unix()}}, next...)
	return root, b.commit(next)
}

// Remove drops the link whose root matches (hex).
func (b *Book) Remove(rootHex string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := make([]Item, 0, len(b.items))
	for _, it := range b.items {
		if lh, err := link.Parse(it.Link); err == nil && lh.Root.String() == rootHex {
			continue
		}
		kept = append(kept, it)
	}
	return b.commit(kept)
}

func (b *Book) Items() []Item {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]Item, len(b.items))
	copy(out, b.items)
	return out
}

// commit writes items durably (temporary file, fsync, rename) and only then makes them the
// book's. It assumes the lock is held.
func (b *Book) commit(items []Item) error {
	raw, err := json.MarshalIndent(items, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(b.path)
	tmp, err := os.CreateTemp(dir, ".links-*") // created 0600
	if err != nil {
		return err
	}
	_, err = tmp.Write(raw)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), b.path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync()
		d.Close()
	}
	b.items = items
	return nil
}

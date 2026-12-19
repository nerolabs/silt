package node

import (
	"bytes"
	"context"
	"testing"

	"github.com/nerolabs/silt/ports"
)

// countingRegistry counts Lookups on the registry it wraps.
type countingRegistry struct {
	ports.Registry
	lookups int
}

func (c *countingRegistry) Lookup(ctx context.Context, root ports.Hash) (ports.Entry, bool, error) {
	c.lookups++
	return c.Registry.Lookup(ctx, root)
}

// TestNetGetLooksTheEntryUpOnce: a NetGet resolves its entry once, and its final verification
// on the node's loop reads that resolved entry, never the registry again. A second Lookup there
// is what held a validator's thread for 30 s per UI fetch: its registry is the chainhost
// adapter, whose Lookup posts a task to that same loop and waits for it.
func TestNetGetLooksTheEntryUpOnce(t *testing.T) {
	r := newNetgetRig(t)
	reg := &countingRegistry{Registry: r.reg}
	var buf bytes.Buffer
	var gotErr error
	done := false
	r.nodes[1].NetGet(reg, r.h, &buf, func(err error) { gotErr, done = err, true })
	r.sched.Run()
	if !done || gotErr != nil {
		t.Fatalf("NetGet done=%v err=%v", done, gotErr)
	}
	if !bytes.Equal(buf.Bytes(), r.data) {
		t.Fatal("NetGet returned the wrong bytes")
	}
	if reg.lookups != 1 {
		t.Fatalf("NetGet looked the entry up %d times, want 1 (the resolution; the final check must reuse it)", reg.lookups)
	}
}

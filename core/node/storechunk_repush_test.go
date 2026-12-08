package node

import (
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/manifest"
	"github.com/nerolabs/silt/ports"
)

// A shard an honest node holds for an object must stay until the node itself decides otherwise.
// A store with the lease flag set is how a demand-driven cache copy arrives, and a leased copy is
// dropped once reads stop refreshing it. Pushing a held shard again with the flag set turns the
// node's permanent copy into such a lease, so any reader of the object can make every holder
// delete it a few minutes later: a removal with no takedown, no curator and no log entry, on
// operators that honour nothing.
func TestARePushedLeaseDoesNotExpireAHeldShard(t *testing.T) {
	for _, repush := range []bool{false, true} {
		name := "control: no re-push"
		if repush {
			name = "a reader re-pushes the shard as a lease"
		}
		t.Run(name, func(t *testing.T) {
			sched := simclock.New()
			net := simnet.New(sched, 1, simnet.DefaultConfig())
			holderID := identity.FromSeed(7301)
			holder := New(holderID.NodeID(), DefaultConfig(), sched, net.Endpoint(holderID.NodeID()), memstore.New())

			shard := []byte("a cold shard of an object nobody took down")
			x := ports.HashBytes(shard)
			tree := manifest.BuildTree([]ports.Hash{x, ports.HashBytes([]byte("its sibling"))})
			p, _ := tree.Prove(0)
			push := func(seed int64, lease bool) {
				from := identity.FromSeed(seed).NodeID()
				ep := net.Endpoint(from)
				ep.SetHandler(func(ports.NodeID, ports.Message) {})
				if err := ep.Send(holderID.NodeID(), ports.Message{
					Kind: ports.MsgStoreChunk, RID: uint64(seed), ChunkID: x, Data: shard, Lease: lease,
					Proof: &ports.StorageProof{Root: tree.Root(), Index: p.Index, Total: p.Total, Path: p.Path, Column: 0, LeafBytes: 64},
				}); err != nil {
					t.Fatal(err)
				}
				sched.RunUntil(sched.Now() + ports.Time(ports.Second))
			}
			push(7302, false) // the publisher's placement: a permanent copy
			if repush {
				push(7303, true)
			}
			cfg := DefaultConfig()
			sched.RunUntil(sched.Now() + ports.Time(cfg.LeaseTTL+3*cfg.DemandInterval))
			if has, _ := holder.store.Has(bg(), x); !has {
				t.Errorf("the holder deleted a shard it was placed to keep, %ds after a third party re-pushed it as a lease", int64(cfg.LeaseTTL+3*cfg.DemandInterval)/int64(ports.Second))
			}
		})
	}
}

// TestACacheCopyThatIsThenPlacedIsKept is the other direction of the same rule: a chunk that
// arrived as a demand-driven cache copy and is then placed for keeping (a publish or a repair
// choosing this node) stops being a lease. Otherwise the node would drop a placement it acked.
func TestACacheCopyThatIsThenPlacedIsKept(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	holderID := identity.FromSeed(7311)
	holder := New(holderID.NodeID(), DefaultConfig(), sched, net.Endpoint(holderID.NodeID()), memstore.New())
	shard := []byte("first a cache copy, then a placement")
	x := ports.HashBytes(shard)
	tree := manifest.BuildTree([]ports.Hash{x, ports.HashBytes([]byte("sibling"))})
	p, _ := tree.Prove(0)
	push := func(seed int64, lease bool) {
		from := identity.FromSeed(seed).NodeID()
		ep := net.Endpoint(from)
		ep.SetHandler(func(ports.NodeID, ports.Message) {})
		if err := ep.Send(holderID.NodeID(), ports.Message{
			Kind: ports.MsgStoreChunk, RID: uint64(seed), ChunkID: x, Data: shard, Lease: lease,
			Proof: &ports.StorageProof{Root: tree.Root(), Index: p.Index, Total: p.Total, Path: p.Path, Column: 0, LeafBytes: 64},
		}); err != nil {
			t.Fatal(err)
		}
		sched.RunUntil(sched.Now() + ports.Time(ports.Second))
	}
	push(7312, true)  // a cache copy
	push(7313, false) // then placed to keep
	cfg := DefaultConfig()
	sched.RunUntil(sched.Now() + ports.Time(cfg.LeaseTTL+3*cfg.DemandInterval))
	if has, _ := holder.store.Has(bg(), x); !has {
		t.Fatal("the holder dropped a chunk it was placed to keep because it had first arrived as a cache copy")
	}
	if holder.LeasedCount() != 0 {
		t.Fatalf("the placed chunk is still a lease (%d leased)", holder.LeasedCount())
	}
}

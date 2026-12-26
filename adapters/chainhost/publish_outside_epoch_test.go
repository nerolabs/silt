package chainhost

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	"github.com/nerolabs/silt/adapters/eventloop"
	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/tcpnet"
	"github.com/nerolabs/silt/adapters/walltime"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// TestAValidatorThatCannotProposeStillTakesPublishes: on an objective chain a publish goes to the
// mempool for whichever validator proposes next, so the registry node need not be a proposer itself.
// Here it is a validator but not a launch anchor of a young network, which is the same position as a
// validator that bonded after a mature epoch froze its set (the cohort field run, 2 Dec 2026: the
// only registry sat outside the epoch, refused every publish, and the chain went idle at h107).
func TestAValidatorThatCannotProposeStillTakesPublishes(t *testing.T) {
	host, loop, nd := newHost(t)

	e := ports.Entry{Root: ports.HashBytes([]byte("a publish")), FileSize: 1, ManifestChunks: []ports.ChunkID{ports.ChunkID(ports.HashBytes([]byte("manifest")))}}
	var asProposer error
	done := make(chan struct{})
	loop.Post("t", func() { asProposer = nd.ValidateEntryProposal(e); close(done) })
	<-done
	if asProposer == nil {
		t.Fatal("precondition: this node should not qualify to propose (it is not a launch anchor)")
	}
	if err := host.PublishAsync(context.Background(), e); err != nil {
		t.Fatalf("a validator that cannot propose refused a publish it should pass to the proposers: %v", err)
	}
}

// A validator publishing from its own page has no HTTP client to ask again for it, so Publish does.
func TestPublishAsksAgainWhenTheEntryCannotBeTakenYet(t *testing.T) {
	host, _, _ := newHost(t)
	e := ports.Entry{Root: ports.HashBytes([]byte("a busy publish")), FileSize: 1, ManifestChunks: []ports.ChunkID{ports.ChunkID(ports.HashBytes([]byte("manifest")))}}
	tries := 0
	err := host.Via(func(ports.Entry) error {
		if tries++; tries < 3 {
			return ports.ErrEntryRetryLater
		}
		return nil
	}).Publish(context.Background(), e)
	if tries != 3 || errors.Is(err, ports.ErrEntryRetryLater) {
		t.Fatalf("offered the entry %d times and ended with %v, want 3 offers", tries, err)
	}
}

// newHost is a registry on a validator of an objective chain that holds only its genesis.
func newHost(t *testing.T) (*Host, *eventloop.Loop, *node.Node) {
	t.Helper()
	ident, err := identity.Generate(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	anchor := identity.FromSeed(9901)
	loop := eventloop.New()
	go loop.Run()
	t.Cleanup(loop.Stop)
	tr, err := tcpnet.New(loop, ident, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tr.Close() })
	nd := node.New(ident.NodeID(), node.DefaultConfig(), walltime.New(loop), tr, memstore.New())
	cfg := chain.Config{Quorum: 1, MinBond: 1 << 20, Anchors: map[ports.NodeID]bool{anchor.NodeID(): true}, AnchorQuorum: 1, MatureValidators: 99}
	ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("genesis")), FileSize: 1}}}
	chain.Sign(g, anchor.Signer())
	if err := ch.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	nd.EnableChain(ch, ident.Signer())
	nd.EnableObjectiveChain()
	return &Host{Loop: loop, Node: nd, Timeout: 2 * time.Second}, loop, nd
}

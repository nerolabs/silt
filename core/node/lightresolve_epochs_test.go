package node

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/markstore"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/ports"
)

// THE NODE LIGHT CLIENT ON AN EPOCHS-ON, PRE-HAND-OFF NETWORK (Aslan's shape), on the launch line:
// stacked bonds and the init-challenge beacon from height 1. With epochs on,
// keys freeze at every boundary, so every certificate names its anchors by id. The client reads
// them from a provider's served state, keeps a key only if it hashes to its signer's id
// (lightVerifyHead), and certifies the head under the launch rule. These tests drive that path
// end to end: a real served chain, real wire requests, and a provider that lies about keys.

// lightEpochsNet is four anchors, each bonded with a stacked plot (keys therefore frozen at every
// boundary), epochs of 2, stacked bonds and the init-challenge beacon from height 1, never handed
// off, committed to a head several boundaries in.
type lightEpochsNet struct {
	sched   *simclock.Scheduler
	net     *simnet.Network
	nodes   []*Node
	ids     []*identity.Identity
	chainID ports.Hash
	params  chain.ConsensusParams
}

// newLightEpochsNet builds the network the way a launch network runs: a params-carrying genesis
// stacked from height 1 (the launch line refuses any other, chain.ErrSingleLayerBonds), each
// anchor sealing a stacked plot and initializing it on chain through the proposals the beacon's
// designees make, every node syncing with the others under the clock. It runs until all four are
// bonded and at least two more boundaries have frozen their keys, so the head's certificate names
// the anchors by id, then switches the network to held delivery for the verifications.
func newLightEpochsNet(t *testing.T, top uint64) lightEpochsNet {
	t.Helper()
	sched := simclock.New()
	net := simnet.New(sched, 1, simnet.DefaultConfig())
	ids := make([]*identity.Identity, 4)
	anchors := map[ports.NodeID]bool{}
	for i := range ids {
		ids[i] = identity.FromSeed(int64(7900 + i))
		anchors[ids[i].NodeID()] = true
	}
	const epoch = 2
	cfg := chain.Config{Quorum: 1, MinBond: 128 << 10, ByzantineQuorum: true, Anchors: anchors,
		MatureValidators: 99, Era3ActivationHeight: 1, Era4ActivationHeight: 1, EpochBlocks: epoch,
		StackedActivationHeight: 1, DrawWindowSeconds: 5}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("g-light-epochs")}}
	p := chain.ParamsFromConfig(cfg, 0)
	g.Params = &p
	chain.Sign(g, ids[0].Signer())
	const bondSize = int64(256) << 10
	nodes := make([]*Node, len(ids))
	for i, id := range ids {
		nd := New(id.NodeID(), DefaultConfig(), sched, net.Endpoint(id.NodeID()), memstore.New())
		nd.SetLedger(credit.New(50_000, 0))
		stores := &memLayerStores{nb: bond.NumBlocks(bondSize), dropped: map[int]bool{}}
		if _, err := nd.EnableStackedBond(id.Signer(), bondSize, stores); err != nil {
			t.Fatal(err)
		}
		ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatalf("genesis: %v", err)
		}
		nd.EnableChain(ch, id.Signer())
		nd.EnableObjectiveChain()
		if err := nd.SetSignMarkStore(markstore.NewMem()); err != nil {
			t.Fatal(err)
		}
		nodes[i] = nd
	}
	all := make([]ports.NodeID, len(ids))
	for i, id := range ids {
		all[i] = id.NodeID()
	}
	for i, nd := range nodes {
		var peers []ports.NodeID
		for j, id := range all {
			if j != i {
				peers = append(peers, id)
			}
		}
		if i > 0 {
			nd.Bootstrap([]ports.NodeID{all[0]}, func() {})
		}
		nd.StartChainSync(peers, nil)
	}
	ln := lightEpochsNet{sched: sched, net: net, nodes: nodes, ids: ids, chainID: nodes[0].chain.ChainID()}
	params, err := chain.LightGenesisParams(ln.chainID, *g)
	if err != nil {
		t.Fatal(err)
	}
	ln.params = params
	// Run until every anchor is bonded, then until the head is two boundaries past that and past
	// top: the boundary after the last bond freezes every key, and the next certificate names them.
	ch := nodes[0].chain
	bondedAt := uint64(0)
	end := sched.Now().Add(nodes[0].cfg.ChainSyncInterval * 200)
	for sched.Now() < end {
		sched.RunUntil(sched.Now().Add(ports.Second))
		_, next := ch.Head()
		if bondedAt == 0 {
			done := true
			for _, nd := range nodes {
				if !ch.IsBonded(nd.id) {
					done = false
				}
			}
			if done {
				bondedAt = next - 1
			}
			continue
		}
		if next-1 >= bondedAt+2*epoch+1 && next-1 >= top {
			break
		}
		// An idle chain commits nothing once the bonds are done: keep work arriving, as publishes do.
		for _, nd := range nodes {
			nd.queuePendingEntry(mkEntry(fmt.Sprintf("light-epochs-%d", next)))
		}
	}
	_, next := ch.Head()
	if bondedAt == 0 || next-1 < bondedAt+2*epoch+1 {
		t.Fatalf("setup: the anchors did not all bond and freeze their keys (bonded at %d, head %d)", bondedAt, next-1)
	}
	// Quiesce: from here messages move only when a verification drains them.
	net.EnableHeldDelivery()
	return ln
}

// lightProxy is a provider that serves the honest node's chain and witnesses, except that it may
// rewrite the attester-key leaves it serves. Every other answer is the honest node's own.
type lightProxy struct {
	id     ports.NodeID
	honest *Node
	// keyLeaf decides what the proxy serves for signer id's key leaf: the honest answer (nil
	// return, true), a replacement value (value, true), or a refusal (nil, false).
	keyLeaf func(id ports.NodeID, honest []byte) ([]byte, bool)
	keyOf   map[string]ports.NodeID // the attester-key leaf keys this proxy may rewrite
}

func (ln lightEpochsNet) proxy(t *testing.T, seed int64, keyLeaf func(ports.NodeID, []byte) ([]byte, bool)) *lightProxy {
	t.Helper()
	pid := identity.FromSeed(seed).NodeID()
	px := &lightProxy{id: pid, honest: ln.nodes[0], keyLeaf: keyLeaf, keyOf: map[string]ports.NodeID{}}
	for _, id := range ln.ids {
		px.keyOf[string(chain.LightFrozenKeyKey(id.NodeID()))] = id.NodeID()
		px.keyOf[string(chain.LightLiveKeyKey(id.NodeID()))] = id.NodeID()
	}
	ep := ln.net.Endpoint(pid)
	ep.SetHandler(func(from ports.NodeID, msg ports.Message) {
		ch := px.honest.chain
		var resp ports.Message
		switch msg.Kind {
		case ports.MsgGetChainHead:
			hh, next := ch.Head()
			resp = ports.Message{Kind: ports.MsgChainHeadReply, OK: true, Height: next - 1, Data: hh[:]}
		case ports.MsgGetChain:
			resp = ports.Message{Kind: ports.MsgChainReply, OK: true, Data: chain.EncodeBlocks(ch.Blocks(msg.Height))}
		case ports.MsgGetWitness:
			resp = px.honest.serveWitness(msg)
			var req witnessReq
			if cbor.Unmarshal(msg.Data, &req) == nil && req.Call == witnessCallLeaf {
				if id, isKey := px.keyOf[string(req.Key)]; isKey && px.keyLeaf != nil {
					var r witnessResp
					if cbor.Unmarshal(resp.Data, &r) != nil {
						t.Fatal("proxy: undecodable honest witness")
					}
					v, serve := px.keyLeaf(id, r.Value)
					switch {
					case !serve:
						resp = witnessDeclined()
					case v != nil:
						r.Value = v
						raw, _ := cbor.Marshal(r)
						resp.Data = raw
					}
				}
			}
		default:
			return
		}
		resp.RID = msg.RID
		_ = ep.Send(from, resp)
	})
	return px
}

// client is a chainless node holding only the network's genesis-derived anchor.
func (ln lightEpochsNet) client(t *testing.T, seed int64, provider ports.NodeID) *Node {
	t.Helper()
	cid := identity.FromSeed(seed).NodeID()
	c := New(cid, DefaultConfig(), ln.sched, ln.net.Endpoint(cid), memstore.New())
	if err := c.SetLightAnchor(LightAnchor{ChainID: ln.chainID, Params: ln.params, Providers: []ports.NodeID{provider}}); err != nil {
		t.Fatal(err)
	}
	return c
}

// verifyHead runs the client's real verification of the provider's head (head, block, key leaves,
// hand-off leaf), and returns the height it certified.
func (ln lightEpochsNet) verifyHead(t *testing.T, c *Node, provider ports.NodeID) (uint64, error) {
	t.Helper()
	var got lightAnswer
	var gerr error
	called := false
	c.lightVerifyAt(provider, ln.ids[1].NodeID(), nil, 0, func(a lightAnswer, err error) { got, gerr, called = a, err, true })
	drainHeld(t, ln.net, fifo)
	if !called {
		t.Fatal("the light verification never finished")
	}
	return got.height, gerr
}

// TestNodeLightClientCertifiesAPreHandOffHeadOnEpochs: a head three or more boundaries in, whose
// certificate names every anchor by id, is certified by a real client from an honest provider.
// Then each way a provider can lie about keys is refused, failing closed: a key that does not hash
// to its signer, no keys at all, and keys for only the proposer and one more anchor (two of four,
// below the majority of three). A client that skipped the resolution would count only the
// proposer, so the honest case is also the resolution's red-on-ablation control.
func TestNodeLightClientCertifiesAPreHandOffHeadOnEpochs(t *testing.T) {
	const top = 9 // boundaries at 2, 4, 6 and 8 lie below the head
	ln := newLightEpochsNet(t, top)
	honest := ln.nodes[0]
	_, next := honest.chain.Head()
	head := next - 1
	if head < 3*ln.params.EpochBlocks+1 {
		t.Fatalf("setup: head %d is not three boundaries in", head)
	}
	x := honest.chain.BlockAt(head)
	byID := chain.LightBySignerIDs(x.Atts)
	if len(byID) < 3 {
		t.Fatalf("setup: the head's certificate names %d signers by id; with epochs on it must name the anchors by id, or this test exercises nothing", len(byID))
	}
	if honest.chain.HandedOff() {
		t.Fatal("setup: the network must still be in launch mode")
	}

	// CONTROL: honest serving is certified.
	good := ln.proxy(t, 7950, nil)
	if h, err := ln.verifyHead(t, ln.client(t, 7960, good.id), good.id); err != nil || h != head {
		t.Fatalf("an honest provider's head %d must be certified: got %d, %v", head, h, err)
	}

	proposer := x.ProposerID()
	other := ports.NodeID{}
	for _, id := range byID {
		if id != proposer {
			other = id
			break
		}
	}
	wrongKey := ln.nodes[3].signer.Public() // a real hybrid key, but another identity's
	for _, tc := range []struct {
		name    string
		keyLeaf func(ports.NodeID, []byte) ([]byte, bool)
	}{
		{"a key that does not hash to its signer's id", func(id ports.NodeID, v []byte) ([]byte, bool) {
			if id == ln.ids[3].NodeID() {
				return nil, true
			}
			return append([]byte(nil), wrongKey...), true
		}},
		{"no keys at all", func(ports.NodeID, []byte) ([]byte, bool) { return nil, false }},
		{"keys for the proposer and one more anchor only", func(id ports.NodeID, v []byte) ([]byte, bool) {
			return nil, id == proposer || id == other
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			px := ln.proxy(t, 7951+int64(len(tc.name)), tc.keyLeaf)
			c := ln.client(t, 7970+int64(len(tc.name)), px.id)
			h, err := ln.verifyHead(t, c, px.id)
			if err == nil {
				t.Fatalf("certified head %d on keys the provider lied about", h)
			}
			// FAIL CLOSED. The launch rule counts too few anchors (ErrLightQuorum), so the client
			// tries the post-hand-off walk, and a network that never handed off has no epoch record
			// to walk: nothing is certified, and nothing is recorded as seen.
			if !errors.Is(err, ErrLightNoProvider) {
				t.Fatalf("want a refusal with nothing certified (ErrLightNoProvider), got %v", err)
			}
			if c.light.seen.MaxHeight != 0 || c.light.height != 0 {
				t.Fatalf("a refused head left verified state behind (max %d, height %d)", c.light.seen.MaxHeight, c.light.height)
			}
		})
	}
	if bytes.Equal(wrongKey, ln.nodes[1].signer.Public()) {
		t.Fatal("rig: the wrong key must belong to a different identity")
	}
}

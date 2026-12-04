package node

import (
	"testing"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/adapters/memstore"
	"github.com/nerolabs/silt/adapters/simclock"
	"github.com/nerolabs/silt/adapters/simnet"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/credit"
	"github.com/nerolabs/silt/ports"
)

// askServer sends m from n2 to n1 and runs the simulation until the reply lands.
func askServer(t *testing.T, n2, n1 *Node, sched *simclock.Scheduler, m ports.Message) ports.Message {
	t.Helper()
	var got ports.Message
	done := false
	n2.request(n1.ID(), m, func(resp ports.Message, err error) {
		if err != nil {
			t.Errorf("request %v: %v", m.Kind, err)
		}
		got, done = resp, true
	})
	sched.Run()
	if !done {
		t.Fatalf("request %v never answered", m.Kind)
	}
	return got
}

// TestServeLimitsCoverChainSyncAndWitnesses: chain windows and witnesses are charged against a
// stranger's limits like pieces are. A window is clamped to what the day has left, and past the
// daily ceiling both are declined with OK=false. A writer is never charged or declined.
func TestServeLimitsCoverChainSyncAndWitnesses(t *testing.T) {
	n1, n2, a1, a2, sched := windowedPair(t, 0, 0) // unbounded windows: one reply carries the suffix
	growChain(t, n1, a1, a2, 24)
	n1.SetWriterOracle(writerSet{}) // n2 is a stranger
	suffix := int64(len(chain.EncodeBlocks(n1.Chain().Blocks(0))))
	oneBlock := int64(len(chain.EncodeBlocks(n1.Chain().Blocks(0)[:1])))
	n1.SetServeLimits(0, suffix+suffix/2)

	getChain := ports.Message{Kind: ports.MsgGetChain, Height: 0}
	r := askServer(t, n2, n1, sched, getChain)
	if !r.OK || int64(len(r.Data)) != suffix {
		t.Fatalf("first sync: ok=%v %d B, want the whole %d B suffix", r.OK, len(r.Data), suffix)
	}
	if n1.serveLim.servedDay != suffix {
		t.Fatalf("a chain window was not charged: servedDay=%d, want %d", n1.serveLim.servedDay, suffix)
	}
	raw, _ := cbor.Marshal(witnessReq{Call: witnessCallEpochRecords, K: 0})
	witness := ports.Message{Kind: ports.MsgGetWitness, Data: raw}
	before := n1.serveLim.servedDay
	w := askServer(t, n2, n1, sched, witness)
	if len(w.Data) == 0 || n1.serveLim.servedDay != before+int64(len(w.Data)) {
		t.Fatalf("a witness reply was not charged: %d -> %d for %d B", before, n1.serveLim.servedDay, len(w.Data))
	}
	left := n1.serveLim.daily - n1.serveLim.servedDay
	r = askServer(t, n2, n1, sched, getChain)
	if !r.OK || int64(len(r.Data)) > left+oneBlock {
		t.Fatalf("the window was not clamped to the day's remainder: ok=%v %d B, %d B left", r.OK, len(r.Data), left)
	}
	for i := 0; i < 10 && n1.serveLim.servedDay < n1.serveLim.daily; i++ {
		askServer(t, n2, n1, sched, getChain)
	}
	if r = askServer(t, n2, n1, sched, getChain); r.OK {
		t.Fatal("a chain window was served past the daily ceiling")
	}
	if w = askServer(t, n2, n1, sched, witness); w.OK {
		t.Fatal("a witness was served past the daily ceiling")
	}
	if resp, err := decodeWitnessResp(w.Data, ports.Hash{}); err != nil || resp.OK {
		t.Fatalf("a declined witness must read as 'no witness here' (OK=false), got %+v, %v", resp, err)
	}
	if n1.Stats.ServeRefusedDaily < 2 {
		t.Fatalf("refusals not counted: %d", n1.Stats.ServeRefusedDaily)
	}
	n1.SetWriterOracle(writerSet{n2.ID(): true})
	spent := n1.serveLim.servedDay
	if r = askServer(t, n2, n1, sched, getChain); !r.OK || int64(len(r.Data)) != suffix {
		t.Fatalf("a writer was declined or clamped: ok=%v %d B", r.OK, len(r.Data))
	}
	if n1.serveLim.servedDay != spent {
		t.Fatal("a writer's sync was charged")
	}
}

// TestChainSyncLargerThanTheBucketStillCompletes: a stranger whose bucket holds less than the
// chain it needs still syncs it, a window at a time, as the bucket refills. A server that refused
// every window larger than the bucket would stall it forever.
func TestChainSyncLargerThanTheBucketStillCompletes(t *testing.T) {
	const floor = 64 // windows of about 960 B
	n1, n2, a1, a2, sched := windowedPair(t, floor, floor)
	growChain(t, n1, a1, a2, 24)
	n1.SetWriterOracle(writerSet{})
	suffix := len(chain.EncodeBlocks(n1.Chain().Blocks(0)))
	if suffix < 3*n1.maxChainReplyBytes() {
		t.Fatalf("rig: the suffix (%d B) must span several windows", suffix)
	}
	// About three blocks a second, far less than one window: every sweep is clamped, and the
	// next window in the same sweep finds the bucket in debt and is declined.
	n1.SetServeLimits(int64(3*suffix/n1.Chain().Len()), 0)
	n1.serveCharge(n2.ID(), 4<<20, true) // drain the burst
	h1, _ := n1.Chain().Head()
	for sweep := 0; sweep < 200; sweep++ {
		n2.SyncChain([]ports.NodeID{n1.ID()}, func(int, error) {})
		sched.Run()
		if h2, _ := n2.Chain().Head(); h2 == h1 {
			if n1.Stats.ServeRefusedRate == 0 {
				t.Fatal("rig: the rate never bit, so the test proved nothing")
			}
			return
		}
		sched.RunUntil(sched.Now().Add(ports.Second))
	}
	t.Fatalf("a rate-limited sync never completed: %d of %d blocks (refused rate=%d daily=%d, windows=%d, tokens=%.0f)",
		n2.Chain().Len(), n1.Chain().Len(), n1.Stats.ServeRefusedRate, n1.Stats.ServeRefusedDaily, n2.Stats.ChainSyncWindows,
		n1.serveLim.buckets[n2.ID()].tokens)
}

// TestADeclinedChainSyncMovesToTheNextPeer: a server that declines under its serve limits is
// read as "this peer declined", not as a fault or a fork. The requester syncs from the next
// peer, and nothing is flagged undecodable or reported as a foreign network.
func TestADeclinedChainSyncMovesToTheNextPeer(t *testing.T) {
	sched := simclock.New()
	net := simnet.New(sched, 4, simnet.DefaultConfig())
	a1, a2, a3 := identity.FromSeed(46611), identity.FromSeed(46612), identity.FromSeed(46613)
	anchors := map[ports.NodeID]bool{a1.NodeID(): true, a2.NodeID(): true}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("genesis-decline")}}
	chain.Sign(g, a1.Signer())
	ccfg := chain.Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, Anchors: anchors, AnchorQuorum: 1, MatureValidators: 99}
	mk := func(id *identity.Identity) *Node {
		cfg := DefaultConfig()
		cfg.RequestSizeFloorBytesPerSec = 64
		nd := New(id.NodeID(), cfg, sched, net.Endpoint(id.NodeID()), memstore.New())
		nd.SetLedger(credit.New(50_000, 0))
		nd.EnableBond(id.Signer(), 2<<20)
		ch := chain.New(ccfg, func(ports.NodeID) int64 { return 0 })
		if err := ch.AppendGenesis(*g); err != nil {
			t.Fatal(err)
		}
		nd.EnableChain(ch, id.Signer())
		nd.EnableObjectiveChain()
		return nd
	}
	limited, requester, open := mk(a1), mk(a2), mk(a3)
	requester.Bootstrap([]ports.NodeID{a1.NodeID(), a3.NodeID()}, func() {})
	sched.Run()
	growChain(t, limited, a1, a2, 24)
	for _, b := range limited.Chain().Blocks(1) {
		if err := open.Chain().Append(b); err != nil {
			t.Fatalf("copy block %d: %v", b.Height, err)
		}
	}
	limited.SetWriterOracle(writerSet{})
	limited.SetServeLimits(0, 1)
	limited.serveCharge(requester.ID(), 1, true) // the day's ceiling is spent

	requester.SyncChain([]ports.NodeID{limited.ID(), open.ID()}, func(int, error) {})
	sched.Run()
	hl, _ := limited.Chain().Head()
	if hr, _ := requester.Chain().Head(); hr != hl {
		t.Fatalf("the requester did not sync from the next peer: %d of %d blocks", requester.Chain().Len(), limited.Chain().Len())
	}
	if limited.Stats.ServeRefusedDaily == 0 {
		t.Fatal("rig: the limited server never declined, so the test proved nothing")
	}
	if requester.Stats.ChainSyncForeignGenesis != 0 {
		t.Fatal("a declined sync was read as a foreign network")
	}
	if requester.Stats.ForeignFormatBlocks != 0 {
		t.Fatal("a declined sync was read as a foreign block format")
	}
}

// fixedAddresses is a test PeerAddressKeyer: one key per listed peer; unlisted peers have none.
type fixedAddresses map[ports.NodeID]uint64

func (f fixedAddresses) AddressKeyOf(id ports.NodeID) (uint64, bool) {
	k, ok := f[id]
	return k, ok
}

// TestServeAddressRateIsSharedByIdentitiesOnOneAddress: fresh identities from one address share
// one per-address bucket, so a stranger cannot multiply its rate by minting identities. A peer
// the transport cannot place (relayed) has no address bucket and keeps its identity's rate.
func TestServeAddressRateIsSharedByIdentitiesOnOneAddress(t *testing.T) {
	r := newNetgetRig(t)
	nd := r.nodes[4]
	nd.SetWriterOracle(writerSet{})
	const piece = 1 << 20
	same := map[ports.NodeID]uint64{}
	var ids []ports.NodeID
	for i := int64(0); i < 8; i++ {
		id := identity.FromSeed(4600 + i).NodeID()
		ids = append(ids, id)
		same[id] = 7 // all on one address
	}
	relayed := identity.FromSeed(4699).NodeID()
	nd.SetServeLimits(1<<20, 0)                         // each identity: 1 MB/s, 4 MB burst
	nd.SetServeAddressRate(1<<20, fixedAddresses(same)) // the address: the same

	served := 0
	for _, id := range ids {
		for nd.serveAllowed(id, piece) {
			served++
		}
	}
	if served != 4 {
		t.Fatalf("8 identities on one address were served %d MB in one burst, want 4 (the address's burst)", served)
	}
	relayedServed := 0
	for nd.serveAllowed(relayed, piece) {
		relayedServed++
	}
	if relayedServed != 4 {
		t.Fatalf("a relayed peer was served %d MB, want its own identity's 4 MB burst", relayedServed)
	}
	nd.SetWriterOracle(writerSet{ids[0]: true})
	if !nd.serveAllowed(ids[0], piece) {
		t.Fatal("a writer on a throttled address was refused")
	}
}

// TestBondedValidatorSyncIsOutsideTheDailyTotal: once the day's total is spent, a stranger's sync
// is declined but a bonded validator's is still answered, and is not counted toward the total. Its
// rate still applies: a validator that has drained its bucket waits like anyone else.
func TestBondedValidatorSyncIsOutsideTheDailyTotal(t *testing.T) {
	nodes, ids, net, _, _ := era4AnchorNet(t, 4)
	all := make([]ports.NodeID, len(ids))
	for i, id := range ids {
		all[i] = id.NodeID()
	}
	saturateValidatorsSeen(t, nodes, net, all)
	server, validator := nodes[0], nodes[3]
	validator.EnableBond(ids[3].Signer(), 2<<20)
	if err := proposeOnce(t, validator, net, all, "bond"); err != nil {
		t.Fatalf("the bonding proposal must commit: %v", err)
	}
	if !server.chain.IsBonded(validator.id) {
		t.Fatal("setup: the validator must be bonded on the server's chain")
	}
	stranger := ports.HashBytes([]byte("a reader"))
	server.SetWriterOracle(writerSet{})
	server.SetServeLimits(1<<20, 1000)
	server.serveCharge(stranger, 1000, true) // the day's total is spent

	if ok, _ := server.serveReplyBudget(stranger); ok {
		t.Fatal("a stranger's sync must be declined once the day's total is spent")
	}
	ok, _ := server.serveReplyBudget(validator.id)
	if !ok {
		t.Fatal("a bonded validator's sync must be answered past the day's total")
	}
	before := server.serveLim.servedDay
	server.serveSyncCharge(validator.id, 8<<20) // more than its whole burst
	if server.serveLim.servedDay != before {
		t.Fatal("a bonded validator's sync must not count toward the day's total")
	}
	if ok, _ := server.serveReplyBudget(validator.id); ok {
		t.Fatal("a bonded validator's rate must still apply once its bucket is drained")
	}
}

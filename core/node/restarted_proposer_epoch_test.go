package node

import (
	"testing"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// TestARestartedProposerAsksTheGovernedEpoch: inside a governed mature epoch, a validator that
// has just restarted — its configured seed is the launch anchors, and no bond gossip has reached
// it yet — must still ask the committed epoch's members, or it can never gather the >⅔-weight
// quorum and every round it proposes fails. The field shape: 12-chain-takedown on the maturing
// sheet (29 Nov 2026), where the relaunched val-d asked its 3 configured attesters of a 12-member
// epoch for ten minutes, "NO PREPARE QUORUM gathered=3 needed=2" every round.
func TestARestartedProposerAsksTheGovernedEpoch(t *testing.T) {
	nodes, ids, net, _ := matureWorld(t)
	all := make([]ports.NodeID, len(ids))
	for i := range ids {
		all[i] = ids[i].NodeID()
	}
	m0 := nodes[4]

	// The restart: what a validator knows before gossip catches up is its configuration.
	m0.chainSyncSeed = append([]ports.NodeID(nil), all[:4]...) // its -attesters: the anchors
	m0.staticPeers = map[ports.NodeID]bool{}
	m0.peerBonds = map[ports.NodeID]bondInfo{}

	prev, h := m0.chain.Head()
	var attesters []ports.NodeID
	for _, p := range m0.syncTargets() {
		if m0.chain.AttesterEligibleAt(p, h) {
			attesters = append(attesters, p)
		}
	}
	got := map[ports.NodeID]bool{}
	for _, a := range attesters {
		got[a] = true
	}
	for i := 5; i < 8; i++ {
		if !got[all[i]] {
			t.Fatalf("the restarted maturer would not ask epoch member %d: it asks %d attester(s), %v — "+
				"its commit needs >⅔ of the epoch's weight and cannot reach it", i, len(attesters), attesters)
		}
	}

	// And it commits with exactly that list: the selection is sufficient, not merely larger.
	b := &chain.Block{Version: 1, Height: h, Prev: prev, Entries: []ports.Entry{mkEntry("after-restart")}}
	var done bool
	var err error
	m0.proposeBlock(b, attesters, m0.syncTargets(), 0, func(e error) { done, err = true, e })
	drainHeld(t, net, fifo)
	if !done || err != nil {
		t.Fatalf("the restarted maturer's proposal did not commit: done=%v err=%v", done, err)
	}
}

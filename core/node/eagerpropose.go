package node

import "github.com/nerolabs/silt/ports"

// PROPOSING WHEN THERE IS WORK, NOT ONLY WHEN THE SWEEP COMES ROUND.
//
// The designee proposes on its sync sweep, so a publish waits up to a full
// ChainSyncInterval for the next block, and the chain commits at most one entry
// budget per interval: about 1.7 three-signature publishes a second at the shipped
// 30 s, measured on a simulated WAN. With ProposeDelay set, a publish entering the
// mempool, or a commit that leaves entries waiting, offers the designee a proposal
// that long afterwards. The same rules decide the offer as decide the sweep's
// proposal (proposeDrain), and only the round's designee may act on it, so the
// designation, the takeover walk and the sign-slot watermark are untouched. On the
// same WAN the chain then followed the offered load to 40 publishes a second with a
// p95 latency near 5 s.
//
// A peer's bond registration arms the same offer when it is queued (offerRenewal).
//
// One offer is outstanding at a time; arrivals inside the delay ride the same one,
// which is what batches them into a block.

// offerProposal arms one early proposal ProposeDelay from now, if none is armed and
// there is entry work to carry.
func (n *Node) offerProposal() {
	if n.cfg.ProposeDelay <= 0 || n.proposeArmed || n.chain == nil || len(n.pendingEntries) == 0 {
		return
	}
	n.proposeArmed = true
	n.clock.AfterFunc(n.cfg.ProposeDelay, func() {
		n.proposeArmed = false
		n.proposeDrain(true)
	})
}

// noteHead records when this node first saw its current head. Every path that moves the head
// calls it; a path that did not would only make a renewal offer later, never earlier.
func (n *Node) noteHead() {
	if n.chain == nil {
		return
	}
	if h := n.chainHeadHash(); h != n.headSeen {
		n.headSeen, n.headSeenAt = h, n.clock.Now()
	}
}

// offerRenewal arms one early proposal for a peer's bond registration that has just been queued,
// no sooner than ProposeDelay from now and no sooner than ChainSyncInterval after the head last
// moved.
//
// THE SWEEP ALONE CAN LOSE A LIVE DESIGNEE ITS ROUND. The sweep proposes only after its
// sequential head probe of every peer, and a stopped validator holds that walk up for a dial
// timeout. A registration that arrives just after one sweep waits for the next, and by the time
// that sweep's walk ends the other validators have timed the round out. With one validator of
// four stopped, every survivor's vote is needed, and if the next round's seat is the stopped one
// the height then waits out that whole, longer round too: 119 to 150 s between blocks in 4 of 36
// runs of integration/retention.
//
// THE QUIET INTERVAL IS WHAT KEEPS IT FROM FEEDING ITSELF. Standing expires in blocks and is
// renewed on a sweep, so blocks that follow renewals at once bring the next renewals due sooner
// than their owners can send them: offered on arrival alone, three blocks landed inside 0.3 s and
// a live validator's standing lapsed. A chain that is moving does not need this offer. The round
// lasts roundAdvanceSweeps (2) intervals, so an offer one interval in still falls inside it.
//
// If the head moves while an offer waits, the offer starts its quiet interval again, for as long
// as registrations are queued.
func (n *Node) offerRenewal() {
	if n.cfg.ProposeDelay <= 0 || n.renewalArmed || n.chain == nil || len(n.pendingBondRegs) == 0 {
		return
	}
	n.noteHead()
	wait := n.cfg.ProposeDelay
	if quiet := ports.Duration(n.headSeenAt.Add(n.cfg.ChainSyncInterval) - n.clock.Now()); quiet > wait {
		wait = quiet
	}
	n.renewalArmed = true
	armedOn := n.headSeen
	n.clock.AfterFunc(wait, func() {
		n.renewalArmed = false
		n.noteHead()
		if n.headSeen != armedOn {
			n.offerRenewal()
			return
		}
		n.proposeDrain(true)
	})
}

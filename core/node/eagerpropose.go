package node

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
	if len(n.pendingEntries) == 0 {
		return
	}
	n.armProposal()
}

// offerRenewal arms the same early proposal when a peer's bond registration has just been
// queued.
//
// THE SWEEP ALONE CAN LOSE A LIVE DESIGNEE ITS ROUND. The sweep proposes only after its
// sequential head probe of every peer, and a stopped validator holds that walk up for a dial
// timeout. A registration that arrives just after one sweep waits for the next, and by the time
// that sweep's walk ends the other validators have timed the round out. With one validator of
// four stopped, every survivor's vote is needed, and if the next round's seat is the stopped one
// the height then waits out that whole, longer round too: 120 to 150 s between blocks in 4 of 36
// runs of integration/retention.
//
// ONLY AN ARRIVAL ARMS IT, never a commit: a queue can still hold registrations a block already
// carried, and offering on those after each commit would spend proposals on work that is done.
// Arrivals are paced by the submitter's sweep and by allowBondSubmit.
func (n *Node) offerRenewal() {
	if len(n.pendingBondRegs) == 0 {
		return
	}
	n.armProposal()
}

func (n *Node) armProposal() {
	if n.cfg.ProposeDelay <= 0 || n.proposeArmed || n.chain == nil {
		return
	}
	n.proposeArmed = true
	n.clock.AfterFunc(n.cfg.ProposeDelay, func() {
		n.proposeArmed = false
		n.proposeDrain(true)
	})
}

package node

// A stacked bond's initialization from a validator that does not propose. A joining validator is
// not a proposer until its bond is bound, so its initialization steps cannot ride its own
// proposals: it SUBMITS each due step (MsgSubmitBondInit) to the validators it syncs from, and
// whichever proposes next carries it, as MsgSubmitBondReg carries a non-proposer's registration.
//
// A step is self-signed by its validator and validated against that validator's committed record
// (chain.ValidateBondInitStep), never against the carrier, so carrying a peer's step grants the
// carrier nothing and a forged or stale step never enters a block.
//
// ADMISSION. A Prove step carries a minute of sequential VDF work and k layer openings read from a
// real plot; a Commit step carries only a signature. A flood of Commits from fresh identities could
// crowd joiners out of block space, so a peer's first step is admitted only once it has passed a
// bond audit for a plot of that size (admitPeerBondInit), a proposer carries Prove steps first and
// at most one peer Commit per block, the queue is bounded, and a full queue sheds its oldest Commit. Each sender has
// its own budget of examined steps per sync window (bondInitSubmitBurst).

import (
	"fmt"

	"github.com/fxamacker/cbor/v2"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

const (
	// maxPendingBondInits bounds the peer steps a validator holds for its next proposals.
	maxPendingBondInits = 64
	// maxPeerBondInitsPerBlock and maxPeerBondInitCommitsPerBlock bound the peer steps one block
	// carries beside the proposer's own: a Prove step is large (k layer openings).
	maxPeerBondInitsPerBlock       = 2
	maxPeerBondInitCommitsPerBlock = 1
	// bondInitSubmitBurst caps the steps ONE sender may have examined per sync window. An honest
	// initialization is 2 steps per layer (8 in all), each sent once per peer until acknowledged;
	// a Prove step costs one layer verification and one VDF check, so 16 bounds a flooder at a
	// few hundred milliseconds of loop time per window.
	bondInitSubmitBurst = 16
)

func encBondInit(e chain.BondInit) ([]byte, error) {
	enc, err := cbor.CanonicalEncOptions().EncMode()
	if err != nil {
		return nil, err
	}
	return enc.Marshal(e)
}

// handleSubmitBondInit takes a peer's own initialization step for this node's next proposals. It
// always replies, OK only when the step verified and is queued.
func (n *Node) handleSubmitBondInit(from ports.NodeID, msg ports.Message) {
	held := false
	if n.chain != nil && n.chain.Objective() {
		var e chain.BondInit
		if !n.allowWindowed(n.bondInitSubmitRate, from, bondInitSubmitBurst) {
			n.logf(ports.LogInfo, "bond-init submit REFUSED (rate)", "from", from)
		} else if n.chain.IsSlashed(from) {
			n.logf(ports.LogInfo, "bond-init submit REFUSED (evicted)", "from", from)
		} else if err := cbor.Unmarshal(msg.Data, &e); err != nil {
			n.logf(ports.LogInfo, "bond-init submit REFUSED (decode)", "from", from, "bytes", len(msg.Data), "err", err)
		} else if vid := e.ValidatorID(); vid != from {
			// Always the sender's OWN step: a relayed third-party step is refused before the proof
			// work, so replaying one captured step cannot re-buy its verification per message.
			n.logf(ports.LogInfo, "bond-init submit REFUSED (relay)", "from", from, "validator", vid)
		} else {
			held = n.admitPeerBondInit(from, e)
		}
	}
	n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitBondInitAck, OK: held})
}

// provenBonds is the credit ledger's record of the storage each peer has proved to this node's
// bond auditor (credit.Ledger.ProvenBondBytes).
type provenBonds interface {
	ProvenBondBytes(ports.NodeID) int64
}

// admitPeerBondInit validates a decoded, sender-bound step against this node's head and queues it.
//
// STARTING costs a plot. A layer-0 Commit is only a signature, so without a further price a flood
// of fresh keys could fill the queue and the one Commit slot per block. A peer's first step is
// admitted only once that peer has passed this node's bond audit for a plot at least as large as
// the one it commits (the ledger credits one identity per plot root). An honest joiner advertises
// the plot it sealed and is audited within one audit period; its submit is retried meanwhile.
func (n *Node) admitPeerBondInit(from ports.NodeID, e chain.BondInit) bool {
	if !e.IsProve() && e.Layer == 0 {
		pb, ok := n.ledger.(provenBonds)
		if !ok && n.chain.StrictPayloads() {
			// Fail closed: a strict network never admits a starting commit it could not price.
			n.logf(ports.LogInfo, "bond-init submit REFUSED (this node keeps no bond-audit record to check against)", "from", from)
			return false
		}
		if ok && pb.ProvenBondBytes(from) < e.Size {
			n.logf(ports.LogInfo, "bond-init submit REFUSED (no audited plot yet)", "from", from, "size", e.Size, "proven", pb.ProvenBondBytes(from))
			return false
		}
		if n.startingCommitFromSameAddress(from) {
			n.logf(ports.LogInfo, "bond-init submit REFUSED (one starting commit per address at a time)", "from", from)
			return false
		}
	}
	prev, h := n.chain.Head()
	if err := n.chain.ValidateBondInitStep(e, h, prev); err != nil {
		n.logf(ports.LogInfo, "bond-init submit REFUSED", "from", from, "layer", e.Layer, "prove", e.IsProve(), "next_height", h, "err", err)
		return false
	}
	if !n.queuePeerBondInit(e) {
		n.logf(ports.LogInfo, "bond-init submit REFUSED (queue full of proofs)", "from", from)
		return false
	}
	n.logf(ports.LogInfo, "bond-init step queued for a proposal", "from", from, "layer", e.Layer, "prove", e.IsProve())
	n.maybeProposeAtRound()
	// As for this node's own due step (offerStackedStep): offer a proposal promptly instead of
	// waiting for the next sync sweep. Only the height's designee proposes between sweeps.
	n.offerPeerWork()
	return true
}

// queuePeerBondInit holds a verified step, one per validator: a newer step from the same
// validator replaces its older one in place (its place in line is kept). A full queue sheds its
// oldest Commit; a queue full of Prove steps refuses.
func (n *Node) queuePeerBondInit(e chain.BondInit) bool {
	id := e.ValidatorID()
	for i, q := range n.pendingBondInits {
		if q.ValidatorID() == id {
			n.pendingBondInits[i] = e
			return true
		}
	}
	if len(n.pendingBondInits) >= maxPendingBondInits {
		shed := -1
		for i, q := range n.pendingBondInits {
			if !q.IsProve() {
				shed = i
				break
			}
		}
		if shed < 0 {
			return false
		}
		n.pendingBondInits = append(n.pendingBondInits[:shed], n.pendingBondInits[shed+1:]...)
	}
	n.pendingBondInits = append(n.pendingBondInits, e)
	return true
}

// foldPeerBondInits adds held peer steps to a block being proposed: Prove steps first, then at
// most one Commit, each re-validated for this exact block. Steps the chain has moved past (their
// validator's record advanced, or expired) are dropped; carried ones stay until a commit makes
// them stale, so a proposal that fails to commit loses nothing.
func (n *Node) foldPeerBondInits(b *chain.Block) {
	if len(n.pendingBondInits) == 0 || !n.chain.StackedActiveAt(b.Height) {
		return
	}
	in := make(map[ports.NodeID]bool, len(b.BondInits))
	for _, e := range b.BondInits {
		in[e.ValidatorID()] = true
	}
	keep := make([]chain.BondInit, 0, len(n.pendingBondInits))
	carried, commits := 0, 0
	for _, prove := range []bool{true, false} {
		for _, e := range n.pendingBondInits {
			if e.IsProve() != prove {
				continue
			}
			id := e.ValidatorID()
			if in[id] {
				keep = append(keep, e)
				continue
			}
			full := carried >= maxPeerBondInitsPerBlock || (!prove && commits >= maxPeerBondInitCommitsPerBlock)
			if full {
				keep = append(keep, e)
				continue
			}
			if err := n.chain.ValidateBondInitStep(e, b.Height, b.Prev); err != nil {
				n.logf(ports.LogDebug, "bond-init step dropped (stale)", "validator", id, "layer", e.Layer, "err", err)
				continue
			}
			b.BondInits = append(b.BondInits, e)
			in[id] = true
			carried++
			if !prove {
				commits++
			}
			keep = append(keep, e)
		}
	}
	n.pendingBondInits = keep
}

// submitOwnBondInit sends this node's due initialization step to peers, so that it is carried even
// when this node does not propose. The step is built once per committed record state (a Prove step
// reads k openings from disk) and sent to each peer until that peer acknowledges holding it; a new
// record state starts over.
func (n *Node) submitOwnBondInit(peers []ports.NodeID) {
	if n.stacked == nil || n.chain == nil || !n.chain.Objective() || len(peers) == 0 {
		return
	}
	_, h := n.chain.Head()
	if !n.ownBondInitDue(h) {
		return
	}
	rec, ok := n.chain.BondInitOf(n.id)
	key := fmt.Sprint(ok, rec.Layer, rec.Proved, rec.Root, rec.CommitHeight, rec.CooldownUntil, rec.Final)
	if n.ownInitSubmitKey != key || n.ownInitSubmitRaw == nil {
		step, due := n.bondInitStep(h, true)
		if !due {
			return
		}
		raw, err := encBondInit(step)
		if err != nil {
			return
		}
		n.ownInitSubmitKey, n.ownInitSubmitRaw = key, raw
		n.ownInitSubmitAcks = map[ports.NodeID]bool{}
		n.ownInitSubmitGen++
		n.logf(ports.LogInfo, "stacked bond: initialization step submitted to peers", "layer", step.Layer, "prove", step.IsProve(), "peers", len(peers))
	}
	raw, acks := n.ownInitSubmitRaw, n.ownInitSubmitAcks
	for _, p := range peers {
		if p == n.id || acks[p] {
			continue
		}
		p := p
		n.sendOwnBondInit(p, raw, acks, n.ownInitSubmitGen, 0)
	}
}

// carriesLayerProof reports whether a block carries a stacked bond's layer proof, which the
// digest-relay form would shed and no receiver can refill.
func carriesLayerProof(b *chain.Block) bool {
	for i := range b.BondInits {
		if len(b.BondInits[i].Proof) > 0 {
			return true
		}
	}
	return false
}

// prunePeerBondInits drops held steps the chain has moved past (their validator's record advanced
// or expired), after every commit, so a held step is always work a proposal can carry. It uses
// the cheap order check; a proposal re-validates in full.
func (n *Node) prunePeerBondInits() {
	if len(n.pendingBondInits) == 0 || n.chain == nil {
		return
	}
	prev, h := n.chain.Head()
	keep := make([]chain.BondInit, 0, len(n.pendingBondInits))
	for _, e := range n.pendingBondInits {
		if n.chain.BondInitStepInOrder(e, h, prev) {
			keep = append(keep, e)
		}
	}
	n.pendingBondInits = keep
}

// peerBondInitsDue reports whether this node holds a peer's step a proposal should carry.
func (n *Node) peerBondInitsDue() bool { return len(n.pendingBondInits) > 0 }

// bondInitSubmitRetry is how soon a refused submit is re-sent to that peer, and how many times per
// step: a submit sent the moment this node commits a block can reach a peer that has not committed
// it yet, which judges the step against the record before it and refuses it as out of order.
const (
	bondInitSubmitRetry      = ports.Second
	bondInitSubmitRetryLimit = 3
)

func (n *Node) sendOwnBondInit(p ports.NodeID, raw []byte, acks map[ports.NodeID]bool, gen uint64, attempt int) {
	n.request(p, ports.Message{Kind: ports.MsgSubmitBondInit, Data: raw}, func(resp ports.Message, err error) {
		if err == nil && resp.OK {
			acks[p] = true // a later state's map is a new one, so a late ack cannot mark it
			return
		}
		if err == nil && attempt < bondInitSubmitRetryLimit {
			n.clock.AfterFunc(bondInitSubmitRetry, func() {
				// Only while this is still the step being submitted and the peer has not taken it.
				if gen != n.ownInitSubmitGen || acks[p] {
					return
				}
				n.sendOwnBondInit(p, raw, acks, gen, attempt+1)
			})
		}
	})
}

// offerPeerWork offers a prompt proposal for a peer's initialization step, as offerStackedStep does
// for this node's own step, instead of leaving it for the next sync sweep. (Registrations keep the
// sweep cadence: prompting on them changed which blocks a harness-driven proposer commits, and the
// renewal and release rules are tuned to that cadence.) Only the height's designee proposes between sweeps (proposeDrain's early
// rule), so a non-designee's offer is a no-op.
func (n *Node) offerPeerWork() {
	if n.peerStepArmed {
		return
	}
	n.peerStepArmed = true
	n.clock.AfterFunc(stackedStepDelay, func() {
		n.peerStepArmed = false
		n.proposeDrain(true)
	})
}

// startingCommitFromSameAddress reports whether another identity connecting from from's address
// already has a layer-0 Commit waiting in this node's queue. Starting commits are the steps one
// block carries fewest of, so one address holding many audited identities could otherwise keep
// every other newcomer waiting; one at a time per address shares the slot. A peer whose address
// is unknown (relayed, local) is not limited here; the audit gate above still applies.
func (n *Node) startingCommitFromSameAddress(from ports.NodeID) bool {
	if n.addrKeys == nil {
		return false
	}
	k, ok := n.addrKeys.AddressKeyOf(from)
	if !ok {
		return false
	}
	for _, q := range n.pendingBondInits {
		if q.IsProve() || q.Layer != 0 {
			continue
		}
		qid := q.ValidatorID()
		if qid == from {
			continue // the same identity replaces its own step
		}
		if qk, ok := n.addrKeys.AddressKeyOf(qid); ok && qk == k {
			return true
		}
	}
	return false
}

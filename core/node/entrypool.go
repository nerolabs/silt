// The entry mempool, direction A: publish entries are MEMPOOL CONTENT the
// single (h, r) designee's block folds in — the leader-carries-the-mempool
// shape of every mature BFT SMR — never a second proposal stream. The pre-fix
// ProposeEntry client raced the drain designee for the same (h, r0) prepare
// slots and could win no round of any height: the round machinery's new-view
// seat re-proposed only drain blocks and its escape armed only on drain work,
// so on a matured network publishes starved outright (a field run recorded zero
// entry-blocks post-latch) and on a launch network a crossed publish race had
// no escape driver (a soak run recorded a 361s height stall vs the 160s
// computed bound). The mirror of the MsgSubmitBondReg path: submit →
// validate-on-arrival → FIFO queue → designee folds under a SEPARATE byte
// budget → client polls for finality.
package node

import (
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// pendingEntry is one mempool slot: the entry plus the local chain height at
// which it was first queued (FIFO order is arrival order; the height is
// observability — which submissions are aging — not an ordering key beyond it).
type pendingEntry struct {
	E  ports.Entry
	At uint64
	// KeyWait is set while the entry is held for a token signer's issuer key (holdForKeys), and
	// KeyWaitSince is when that began.
	KeyWait      bool
	KeyWaitSince ports.Time
}

// mempoolKeyWait bounds how long the mempool holds an entry whose token it could not check for a
// missing or re-checked signer key, and maxMempoolKeyWaiting how many it holds at once. A key from
// a reachable signer arrives within seconds; past either bound the entry is dropped and the client's
// resubmit loop, which reads inclusion from the chain, sends it again.
const (
	mempoolKeyWait       = 120 * ports.Second
	maxMempoolKeyWaiting = 256
)

// entryEncode / entryDecode ride the block-CBOR wrapper exactly as bond-reg
// submissions do (bondRegEncode), so a submitted entry travels the wire
// without a new codec and version-checks like any block payload.
func entryEncode(e ports.Entry) []byte {
	b := chain.Block{Version: chain.BlockVersion, Entries: []ports.Entry{e}}
	return chain.Encode(&b)
}

func entryDecode(raw []byte) (ports.Entry, error) {
	b, err := chain.Decode(raw)
	if err != nil || len(b.Entries) != 1 {
		return ports.Entry{}, fmt.Errorf("bad entry payload")
	}
	return b.Entries[0], nil
}

// maxMempool bounds each proposer mempool (pendingEntries by distinct root,
// pendingBondRegs by validator). The entry pool dedups by ROOT, so a remote party
// with valid publish tokens could submit distinct roots faster than the designee
// drains them and grow it without bound — a resident-memory DoS (boundedness audit
// A2). Past the cap a new arrival is REJECTED rather than admitted, which preserves
// the FIFO seniority the research pinned ("waiting cannot lose seniority") — dropping
// the oldest would let a flood evict entries that were first in line. Safe to reject:
// the client path is fire-and-forget + poll-for-finality, so a rejected submission is
// re-sent by the client's retry loop (and the pool has usually drained by then). Far
// above any honest in-flight publish count. The bond pool is already
// validator-bounded (one slot per validator, replace-in-place); the cap is
// defense-in-depth against a forged-ID path.
const maxMempool = 8192

// queuePendingEntry adds a validated entry to the FIFO mempool. Dedup by root:
// a root already queued keeps its original position (resubmission cannot
// queue-jump — Addition 2's fairness depends on it). Returns whether the
// entry newly entered the queue.
func (n *Node) queuePendingEntry(e ports.Entry) bool {
	if n.entryQueued(e.Root) {
		return false
	}
	if len(n.pendingEntries) >= maxMempool {
		// Full: reject the new arrival (preserve FIFO seniority; client re-sends).
		n.logf(ports.LogDebug, "entry mempool full: rejecting submission", "root", e.Root, "cap", maxMempool)
		return false
	}
	_, height := n.chain.Head()
	n.pendingEntries = append(n.pendingEntries, pendingEntry{E: e, At: height})
	n.offerProposal()
	return true
}

// EntryQueueFull reports whether this node proposes blocks but has no room to queue e. A
// submission is answered from this: accepting an entry nobody holds would tell the client its
// publish is on its way when it is not.
func (n *Node) EntryQueueFull(e ports.Entry) bool {
	if n.chain == nil || !n.chain.ProposerEligible(n.id) || len(n.pendingEntries) < maxMempool {
		return false
	}
	return !n.entryQueued(e.Root)
}

func (n *Node) entryQueued(root ports.Hash) bool {
	for i := range n.pendingEntries {
		if n.pendingEntries[i].E.Root == root {
			return true
		}
	}
	return false
}

// SubmitEntry broadcasts a publish entry to peers so whichever eligible
// proposer makes the next block folds it in — the client path (submit,
// never propose; poll for finality). Fire-and-forget, like
// SubmitBondRenewal: a dropped submission is re-sent by the client's retry
// loop, and inclusion is read from the chain. The entry ALSO enters this
// node's own mempool when it is itself proposer-eligible (the registry
// validator publishing through its own replica — the common daemon path).
//
// EVERY ELIGIBLE PROPOSER, NOT ONLY THE CONFIGURED PEERS. peers is the static
// -attesters list, fixed at boot. A validator that bonded later, or a host
// started with no list, is missing from it, and the entry then reaches the
// round's designee only through a view change: a publish waited a full round
// timeout (30–90 s) whenever the next designee was not this node. The chain's
// own proposer set is the list that matters, so the entry goes to it as well.
// Receivers queue without re-broadcasting, so the union cannot loop.
func (n *Node) SubmitEntry(e ports.Entry, peers []ports.NodeID) {
	if n.chain == nil {
		return
	}
	if n.chain.ProposerEligible(n.id) {
		n.queuePendingEntry(e)
	}
	raw := entryEncode(e)
	sent := map[ports.NodeID]bool{n.id: true}
	for _, p := range append(append([]ports.NodeID{}, peers...), n.chain.EligibleProposers()...) {
		if sent[p] {
			continue
		}
		sent[p] = true
		n.request(p, ports.Message{Kind: ports.MsgSubmitEntry, Data: raw}, func(ports.Message, error) {})
	}
}

// ForwardEntry hands an entry to peers for whichever of them proposes next, without holding a
// chain. It is the submit an ephemeral publishing client makes: the receivers learn the
// entry and the client's throwaway identity, nothing more. A validator publishing its own
// content uses it so the entry never leaves under the validator's durable identity.
func (n *Node) ForwardEntry(e ports.Entry, peers []ports.NodeID) {
	raw := entryEncode(e)
	for _, p := range peers {
		if p == n.id {
			continue
		}
		n.request(p, ports.Message{Kind: ports.MsgSubmitEntry, Data: raw}, func(ports.Message, error) {})
	}
}

// foldPendingEntries appends mempool entries to a block under construction —
// FIFO, re-validated against the CURRENT head (a root committed or a token
// serial spent since submit is dropped, exactly the reg queue's discipline;
// one poisoned entry never kills the block), under the SEPARATE entry byte
// budget (never the reg budget — Addition 1; at least one entry always folds
// so an oversized entry cannot stall the queue). The queue keeps every
// still-valid entry, the embedded ones too: a proposal can fail after this, and a
// submitter that has been answered may not send again. They leave when a block
// carrying them commits (dropCommitted) — the durable-queue rule.
// Dedup within the block by root AND token serial: two mempool entries can
// each be valid against the chain yet conflict inside one block.
func (n *Node) foldPendingEntries(b *chain.Block) {
	if len(n.pendingEntries) == 0 {
		return
	}
	// A strict network's entry ceiling is a validity rule, so the budget never exceeds it, and an
	// entry larger than the ceiling can never commit.
	budget := n.cfg.MaxEntryBytesPerBlock
	capBytes := int64(n.chain.EntryBytesCap())
	if capBytes > 0 && (budget <= 0 || budget > capBytes) {
		budget = capBytes
	}
	used := int64(0)
	roots := make(map[ports.Hash]bool, len(b.Entries))
	serials := map[string]bool{}
	for _, e := range b.Entries {
		used += int64(chain.EntryBytes(e))
		roots[e.Root] = true
		if e.Token != nil {
			serials[string(e.Token.Serial)] = true
		}
	}
	kept := n.pendingEntries[:0]
	held := 0
	for _, pe := range n.pendingEntries {
		if err := n.chain.ValidateEntry(pe.E); err != nil {
			// A token this node could not check yet (a signer's key not held, or being
			// re-checked) is not dead weight: hold the entry, fetch the keys, re-fold later.
			if out := n.tokenCheckOutcome(err, pe.E.Token); errors.Is(out, ErrTokenSignerKeysUnavailable) && n.holdForKeys(&pe, &held, out) {
				kept = append(kept, pe)
				continue
			}
			// Stale against the current head (committed root, spent serial, …):
			// dead weight either way — drop, and say so (B5: never silently).
			n.logf(ports.LogDebug, "entry mempool: dropped at fold", "root", pe.E.Root, "err", err)
			continue
		}
		pe.KeyWait = false
		if roots[pe.E.Root] || (pe.E.Token != nil && serials[string(pe.E.Token.Serial)]) {
			// This block already carries it, or spends its serial. The block may still fail, so it
			// waits, after the checks above so that the key wait's bounds count it.
			kept = append(kept, pe)
			continue
		}
		sz := int64(chain.EntryBytes(pe.E))
		if capBytes > 0 && sz > capBytes {
			n.logf(ports.LogWarn, "entry mempool: dropped an entry larger than the network's entry ceiling", "root", pe.E.Root, "bytes", sz, "ceiling", capBytes)
			continue
		}
		if budget > 0 && len(b.Entries) > 0 && used+sz > budget {
			kept = append(kept, pe) // still valid, out of budget — next block's work
			continue
		}
		b.Entries = append(b.Entries, pe.E)
		kept = append(kept, pe) // embedded is not committed: it leaves when a block commits it
		roots[pe.E.Root] = true
		if pe.E.Token != nil {
			serials[string(pe.E.Token.Serial)] = true
		}
		used += sz
	}
	n.pendingEntries = append([]pendingEntry(nil), kept...)
}

// pendingBondReg is one reg-queue slot. The queue is FIFO BY ARRIVAL — the
// same no-priority rule the research pinned for entries (Addition
// 2): with the byte budget admitting ~one plot-sized reg per block, any
// priority order (the old validator-ID sort) starves whoever sorts last for
// as long as higher-priority traffic flows (a confirm field run recorded a
// first-time maturer reg queued 22 minutes behind lower-ID renewals).
type pendingBondReg struct {
	R chain.BondReg
	// D is sha256 of R.Answer, computed ONCE when the registration is queued.
	//
	// It is cached rather than derived because of what it costs: the answer carries
	// the whole space-time proof, and digesting it runs on the single serialized loop
	// (core/node/bondreg_digest_cost_measure_test.go measures it). This
	// node reports its held digests on every chain-sync sweep, to every peer, so
	// deriving them there would put a term proportional to the validator set on a
	// 30-second timer, forever — and growing that set is the point. Arrival is
	// already paying a full space-time verification, so one more hash there is in
	// the noise. Build-immutable #8: measure the production cost, not the output.
	D ports.Hash
}

// maxRootClaims bounds the registrations queued for one plot root.
const maxRootClaims = 2

// queuePendingBondReg records a peer-submitted (or refill-modeled) bond
// registration for the next proposal to fold — one slot per validator. A
// resubmission from an already-queued validator REPLACES its bytes IN PLACE
// (the fresh nonce wins) but keeps its original FIFO position: renewing
// cannot queue-jump, and waiting cannot lose seniority.
// It reports whether the registration is now HELD, which is what the submitter's
// acknowledgement is about: the digest relay sheds a proposal's proofs only to peers
// it has a receipt from, so a receipt for bytes this node rejected would send it a
// block it cannot rebuild.
func (n *Node) queuePendingBondReg(reg chain.BondReg) bool {
	vid := reg.ValidatorID()
	// The proposer writes this field when it builds a block. It is outside the registration's
	// signature, so a submitted value is the sender's choice, and one a block's version does not
	// allow would refuse the whole block.
	reg.AnswerDigest = nil
	// A block takes one validator per plot root, so of the claims on one root this node holds the
	// first and one standby. More would crowd out registrations that can be used, and the fold
	// would drop them after they had been acknowledged.
	claims := 0
	for i := range n.pendingBondRegs {
		if n.pendingBondRegs[i].R.Root == reg.Root && n.pendingBondRegs[i].R.ValidatorID() != vid {
			claims++
		}
	}
	if claims >= maxRootClaims {
		n.logf(ports.LogDebug, "bond-reg refused: its plot root already has a claim and a standby", "validator", vid)
		return false
	}
	d := chain.AnswerDigestOf(reg.Answer)
	for i := range n.pendingBondRegs {
		if n.pendingBondRegs[i].R.ValidatorID() == vid {
			n.pendingBondRegs[i].R = reg
			n.pendingBondRegs[i].D = d
			return true
		}
	}
	if len(n.pendingBondRegs) >= maxMempool {
		// Defense-in-depth: the pool is validator-bounded (one slot each), but a
		// forged/unbonded-ID path must not grow it without bound. Reject when full.
		n.logf(ports.LogDebug, "bond-reg mempool full: rejecting submission", "validator", vid, "cap", maxMempool)
		return false
	}
	n.pendingBondRegs = append(n.pendingBondRegs, pendingBondReg{R: reg, D: d})
	return true
}

// dropCommitted takes the work b carried off this node's queues. Every append calls it, whoever
// proposed b, and so does a proposer whose own rules refuse b.
func (n *Node) dropCommitted(b *chain.Block) {
	n.dropBondRegs(b.BondRegs)
	n.dropEntries(b.Entries)
}

// dropEntries takes entries off the queue, by root as the queue dedups them, and with them, where
// the chain requires tokens, any entry that spends the same one. One left behind would only be dropped at the next fold, and
// until then it counts as work: it arms the drain and the round clock for a block that would carry
// nothing.
func (n *Node) dropEntries(entries []ports.Entry) {
	if len(entries) == 0 || len(n.pendingEntries) == 0 {
		return
	}
	roots := make(map[ports.Hash]bool, len(entries))
	serials := map[string]bool{}
	for i := range entries {
		roots[entries[i].Root] = true
		if entries[i].Token != nil && n.chain.TokenQuorum() > 0 { // else a spent serial bars nothing
			serials[string(entries[i].Token.Serial)] = true
		}
	}
	kept := n.pendingEntries[:0:0]
	for _, pe := range n.pendingEntries {
		if !roots[pe.E.Root] && (pe.E.Token == nil || !serials[string(pe.E.Token.Serial)]) {
			kept = append(kept, pe)
		}
	}
	n.pendingEntries = kept
}

// dropBondRegs takes regs off the queue. A submitter sends its registration to every peer, so each holds a
// copy, and a copy left behind once one of them commits it is work that makes the next designee
// propose again at once. The signature identifies a registration, so a newer one from the same
// validator stays.
func (n *Node) dropBondRegs(regs []chain.BondReg) {
	if len(regs) == 0 || len(n.pendingBondRegs) == 0 {
		return
	}
	gone := make(map[string]bool, len(regs))
	for i := range regs {
		gone[string(regs[i].Validator)+string(regs[i].Sig)] = true
	}
	kept := n.pendingBondRegs[:0:0]
	for _, pr := range n.pendingBondRegs {
		if !gone[string(pr.R.Validator)+string(pr.R.Sig)] {
			kept = append(kept, pr)
		}
	}
	n.pendingBondRegs = kept
}

// holdForKeys keeps pe in the mempool while its token's signer keys are fetched, within
// mempoolKeyWait of when its wait began and maxMempoolKeyWaiting held entries per fold (held counts
// them). It starts the fetch and, when it lands, offers a proposal so the entry is folded again.
// It reports whether pe is held; an entry past either bound is dropped, and says so.
func (n *Node) holdForKeys(pe *pendingEntry, held *int, why error) bool {
	now := n.clock.Now()
	if !pe.KeyWait {
		pe.KeyWait, pe.KeyWaitSince = true, now
	}
	if now >= pe.KeyWaitSince.Add(mempoolKeyWait) || *held >= maxMempoolKeyWaiting {
		n.logf(ports.LogInfo, "entry mempool: dropped — its token's signer keys did not arrive in time", "root", pe.E.Root, "err", why)
		return false
	}
	*held++
	// Re-offer only when a fetch ran and the keys have landed. A prefetch with nothing to ask (keys
	// asked recently, or a re-check in flight) finishes at once, inside this fold; re-offering then
	// would refold the same held entry in a loop. The next proposal refolds it anyway.
	e, fetched := pe.E, false
	n.PrefetchTokenIssuerKeys(e, func() {
		if fetched && len(n.tokenSignersMissingKeys([]*ports.PublishToken{e.Token})) == 0 {
			n.offerProposal()
		}
	})
	fetched = true
	return true
}

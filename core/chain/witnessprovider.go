package chain

import (
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/core/translog"
	"github.com/nerolabs/silt/ports"
)

// WitnessProvider is the SERVING half of the witness seam: a full node's answer to a box that
// holds no tree. It reads one chain's committed v5 leaf set and produces, for any key the box
// asks about, the value and the inclusion/exclusion proof that binds it to the committed
// StateRoot — plus the whole-set member lists, the bounded ancestor window, and the
// transparency-log extension proofs the composition needs.
//
// IT IS NOT A TRUSTED ROLE, and that is the design rather than a caveat on it. Everything a
// provider returns is checked by the reader against a root the reader already holds: point
// leaves by statehash.Resolve, whole sets by the RFC-6962 MTH over the claimed id-list
// against the committed digest root, ancestors by Prev-linkage, extensions by the consistency
// proof. A provider that lies produces a STALL, never an acceptance. So a floor box may point
// at any node at all — including a hostile one — without extending it trust, and needs no
// relationship with that node beyond reachability.
//
// It is the production counterpart of the prover-backed source the box's own gates already
// run against, over a live chain instead of a fixture. Serving honestly is the whole job; a
// provider has no policy and no discretion.
//
// SNAPSHOT, NOT A LIVE READ. A provider is built over the leaf set as it stood at one head and
// does not follow the chain forward. A box validating the block after h needs the leaves as of
// h, so a provider that silently advanced under it would answer some reads from one state and
// some from another, and the composition would stall on the seam with no way to say why.
// Rebuild per head; that is what Head reports and what a serving node keys its cache on.
//
// NOT SAFE FOR CONCURRENT CONSTRUCTION with chain mutation. A node runs on one scheduler
// thread with no locks (core/node), and this type inherits that: build it on the loop, from
// the same callback that would otherwise read the chain.
type WitnessProvider struct {
	head    ports.Hash
	next    uint64
	prover  *statehash.Prover
	leaves  map[string][]byte
	members map[string][]ports.NodeID
	chain   []ports.Hash
	// log is the chain's transparency log — the tree extension proofs start from. Extensions
	// are served off a CLONE, never this one: a provider answers questions, it does not
	// advance the node's own log to do so.
	log *translog.Log
	// snap is a private copy of the chain as it stood at this head — a chain the provider can
	// APPLY a candidate block to without touching the node's own. The bundle is built by diffing
	// the committed leaf set across that apply, so the changed-key set the box will derive is
	// arrived at by running the transition rather than by a second implementation of every class's
	// write-set living on the serving side. It is also what proves the class-M maturity set, which
	// is anchored against the block's OWN post-apply root and so cannot come from a snapshot of
	// the parent state at all.
	snap *Chain
	// built is whether the leaf set, prover, member lists and ancestor window have been derived
	// from snap. A retained head is frozen cheaply at commit (snap alone) and built only when a
	// box names it (ensure).
	built bool
}

// A provider IS the serving half of the witness seam, and the compiler is what keeps that
// true: if the seam gains a method, this assertion fails here rather than at the one call
// site that wires a real node to a real box.
var _ WitnessSource = (*WitnessProvider)(nil)

// ancestorWindow is the number of parent-linked block hashes a provider retains. The
// bond-registration nonce rule walks a bounded header window; retaining more than the rule can
// ask for is dead weight on the serving node, and retaining fewer stalls an honest box.
const ancestorWindow = 64

// NewWitnessProvider builds a provider over c's committed v5 leaf set at its current head. It
// returns false if the chain cannot produce a prover over its own leaves — a node with nothing
// to serve says so, rather than serving an empty tree that would answer every read with a
// confident absence.
func NewWitnessProvider(c *Chain) (*WitnessProvider, bool) {
	p := freezeHead(c)
	if p == nil || !p.ensure() {
		return nil, false
	}
	return p, true
}

// freezeHead records c's current head as a private copy of the chain (cloneForDryRun shares the
// persistent block vector, byRoot and spent, and copies the validator-sized maps), without
// deriving anything from it. It is cheap enough to do at every commit.
func freezeHead(c *Chain) *WitnessProvider {
	if c == nil {
		return nil
	}
	head, next := c.Head()
	snap := c.cloneForDryRun()
	return &WitnessProvider{head: head, next: next, snap: snap, log: snap.revLog}
}

// ensure derives what the provider serves from its frozen copy, once. It reports false if the
// copy cannot produce a prover over its own leaves.
func (p *WitnessProvider) ensure() bool {
	if p.built {
		return p.prover != nil
	}
	p.built = true
	c := p.snap
	leafSet := c.stateRootLeavesV5()
	pr, err := statehash.NewProver(leafSet)
	if err != nil {
		return false
	}
	p.prover = pr
	p.leaves = make(map[string][]byte, len(leafSet))
	for _, l := range leafSet {
		p.leaves[string(l.Key)] = l.Value
	}
	// The whole-set keyspaces the composition folds. Each is served as the COMPLETE
	// claimed id-list; the reader checks completeness itself by re-deriving the MTH and
	// comparing it against the committed digest root, so one omitted or injected id stalls.
	p.members = make(map[string][]ports.NodeID, 7)
	p.members[tagEpochSetRoot] = sortIDs(weightedIDs(c.epochSet))
	p.members[tagQualifiedRoot] = sortIDs(weightedIDs(c.qualified))
	p.members[tagBondedRoot] = sortIDs(weightedIDs(c.bonded))
	p.members[tagValidatorsSeenRoot] = sortIDs(flaggedIDs(c.validatorsSeen))
	p.members[tagSlashedRoot] = sortIDs(flaggedIDs(c.slashed))
	p.members[tagValidatorKeyRoot] = sortIDs(keyIDs(c.validatorKey))
	p.members[tagEpochKeyRoot] = sortIDs(keyIDs(c.epochKey))

	cur := p.head
	for i := 0; i < ancestorWindow; i++ {
		p.chain = append(p.chain, cur)
		blk, ok := c.blockByHash(cur)
		if !ok || blk.Height == 0 {
			break
		}
		cur = blk.Prev
	}
	return true
}

// Head reports the head hash this provider was built over, and the height the chain would
// commit next. A serving node keys its provider cache on the hash, and a box that asked about
// a different head is told so rather than answered from the wrong state.
func (p *WitnessProvider) Head() (ports.Hash, uint64) { return p.head, p.next }

// Leaf serves one committed leaf and its proof. ok == false means "I have no witness for this
// key", which stalls the read that wanted it — it does NOT mean the leaf is absent. Absence is
// itself a proven fact (an exclusion proof), and conflating the two would let an unreachable
// provider masquerade as a proof of non-membership.
func (p *WitnessProvider) Leaf(key []byte) ([]byte, statehash.Witness, bool) {
	w, err := p.prover.Prove(key)
	if err != nil {
		return nil, statehash.Witness{}, false
	}
	return p.leaves[string(key)], w, true
}

// Members serves the complete claimed member id-list of a whole-set keyspace. A keyspace this
// provider has no entry for is an EMPTY complete list rather than a refusal: an empty keyspace
// genuinely has an empty member set, its committed digest root is the empty MTH, and the reader
// checks that exactly as it checks a populated one.
func (p *WitnessProvider) Members(digestTag string) ([]ports.NodeID, bool) {
	ids, ok := p.members[digestTag]
	if !ok {
		return nil, true
	}
	out := make([]ports.NodeID, len(ids))
	copy(out, ids)
	return out, true
}

// Ancestors serves up to k parent-linked block hashes ending at this provider's head, most
// recent first. Self-authenticating by Prev-linkage, so a short or forged window is caught by
// the reader walking the links rather than by trusting the count.
func (p *WitnessProvider) Ancestors(k int) ([]ports.Hash, bool) {
	if len(p.chain) == 0 || k <= 0 {
		return nil, false
	}
	if k > len(p.chain) {
		k = len(p.chain)
	}
	out := make([]ports.Hash, k)
	copy(out, p.chain[:k])
	return out, true
}

// LogExtension serves the RFC-6962 proofs that a block's committed log root is the parent's
// transparency log extended by exactly the supplied leaves: one consistency proof from m, plus
// one inclusion proof per appended leaf.
//
// The append happens on a CLONE, which is what keeps the provider side-effect free — two
// callers asking about two different candidate blocks must not see each other's leaves, and
// neither may advance the node's own log.
func (p *WitnessProvider) LogExtension(m int, leaves []ports.Hash) ([]ports.Hash, [][]ports.Hash, bool) {
	if p.log == nil || m < 0 {
		return nil, nil, false
	}
	ext := p.log.Clone()
	for _, lf := range leaves {
		ext.Append(lf)
	}
	n := ext.Size()
	cons, err := ext.ConsistencyProof(m, n)
	if err != nil {
		return nil, nil, false
	}
	incl := make([][]ports.Hash, 0, len(leaves))
	for j := range leaves {
		pf, iErr := ext.InclusionProof(m+j, n)
		if iErr != nil {
			return nil, nil, false
		}
		incl = append(incl, pf)
	}
	return cons, incl, true
}

// weightedIDs and flaggedIDs project the chain's two member-map shapes onto plain id lists.
// The bonded/qualified/epoch maps carry a weight per member and every key is a member; the
// seen/slashed maps carry a flag, and only the true entries are members.
func weightedIDs(m map[ports.NodeID]int64) []ports.NodeID {
	out := make([]ports.NodeID, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	return out
}

func flaggedIDs(m map[ports.NodeID]bool) []ports.NodeID {
	out := make([]ports.NodeID, 0, len(m))
	for id, v := range m {
		if v {
			out = append(out, id)
		}
	}
	return out
}

// ProviderCache holds the providers a serving node answers from: one per recent head it
// committed, up to ProviderRetain of them, so a run of witness requests about the same head pays
// for the leaf set and the prover once.
//
// WHY RECENT HEADS ARE RETAINED, and it is not an optimization. A box validates the block at h+1
// against the committed state at h, and it names h on every request of that validation so the
// answers cannot come from two states. Meanwhile the serving node keeps committing. A box that
// is still validating, or has fallen a few blocks behind on a slow link, asks about a head the
// node has already moved past; refusing it makes the box re-anchor and race the chain forever.
// The node therefore freezes each head it commits (Retain), and serves any of the last
// ProviderRetain of them by name; it does so whether or not a box is following yet, because a
// box's FIRST request names its operator's checkpoint, which the node may have committed before
// the box connected. A box further behind than that is refused, and must re-anchor on a newer
// checkpoint.
//
// BOUNDED BY CONSTRUCTION. Only heads this node itself committed are ever held, never a head a
// peer names, so a stranger cannot make the node build provers; and there are at most
// ProviderRetain of them.
type ProviderCache struct {
	held []*WitnessProvider // oldest first
}

// ProviderRetain is how many recent heads a serving node keeps a witness snapshot of: how far
// behind the chain a following box can fall and still catch up.
const ProviderRetain = 8

func (pc *ProviderCache) find(head ports.Hash) *WitnessProvider {
	for _, p := range pc.held {
		if p.head == head {
			return p
		}
	}
	return nil
}

func (pc *ProviderCache) push(p *WitnessProvider) {
	pc.held = append(pc.held, p)
	if len(pc.held) > ProviderRetain {
		pc.held = append([]*WitnessProvider(nil), pc.held[len(pc.held)-ProviderRetain:]...)
	}
}

// For returns a provider over the head the caller NAMED. A retained snapshot that matches is
// served as it stands; otherwise the cache builds one over the chain's current head. The zero
// hash means "whatever head you are on", which is how a box discovers the head to anchor its
// first request against.
func (pc *ProviderCache) For(c *Chain, want ports.Hash) (*WitnessProvider, bool) {
	if c == nil {
		return nil, false
	}
	if want != (ports.Hash{}) {
		if p := pc.find(want); p != nil {
			return p, p.ensure()
		}
	}
	head, _ := c.Head()
	p := pc.find(head)
	if p == nil {
		if p = freezeHead(c); p == nil {
			return nil, false
		}
		pc.push(p)
	}
	if !p.ensure() {
		return nil, false
	}
	return p, true
}

// Retain freezes the chain's current head, if it is not held already. A serving node calls it at
// every commit, so the heads a box will ask about exist when it asks — including a box whose first
// request names a checkpoint the node committed before the box ever connected. Freezing is cheap;
// the leaf set and prover are built only for a head a box actually names.
func (pc *ProviderCache) Retain(c *Chain) {
	if c == nil {
		return
	}
	head, _ := c.Head()
	if pc.find(head) != nil {
		return
	}
	if p := freezeHead(c); p != nil {
		pc.push(p)
	}
}

// RetainedHeights reports the next-heights of the retained snapshots, oldest first.
func (pc *ProviderCache) RetainedHeights() []uint64 {
	out := make([]uint64, 0, len(pc.held))
	for _, p := range pc.held {
		_, next := p.Head()
		out = append(out, next)
	}
	return out
}

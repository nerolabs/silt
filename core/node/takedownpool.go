package node

import (
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// THIS NODE'S OWN TAKEDOWNS, WAITING FOR A BLOCK.
//
// A takedown used to be only a proposal of its own, retried until one won its round. On a busy
// network every round has a designated proposer with publishes to carry, so the takedown raced that
// proposer each time and nothing bounded how often it lost. Now it also waits here, and every block
// this node proposes carries it, as it carries queued publishes. The turn to propose rotates, so the
// takedown commits within a rotation. The queue holds what this node's operator asked for and is not
// filled from the network.

// pendingTakedown is one listing waiting to commit. Auth is nil on a chain older than curators.
type pendingTakedown struct {
	Root ports.Hash
	Auth *chain.TakedownAuth
}

func (p pendingTakedown) curator() ports.NodeID {
	if p.Auth == nil {
		return ports.NodeID{}
	}
	return p.Auth.CuratorID()
}

// takedownTurnWait is how long a takedown leaves one round to its designated proposer before this
// node proposes anyway. A designee with work proposes well inside it. One that holds none (only this
// node may hold the work that made it wait) would never move, and the takedown would wait for the
// round to time out.
const takedownTurnWait = 10 * ports.Second

// maxPendingTakedowns bounds the queue.
const maxPendingTakedowns = 1024

// takedownWait is the round a takedown is leaving to its designated proposer, and since when.
type takedownWait struct {
	Height, Round uint64
	Since         ports.Time
}

// ErrTakedownWaiting is a takedown that is queued and has not been proposed yet: another node has
// the turn to propose, and it has work to carry. It is not a refusal. This node proposes the
// takedown when its turn comes.
var ErrTakedownWaiting = errors.New("node: takedown queued until this node's turn to propose")

// queueTakedown holds a listing until a block commits it. The same curator listing the same root
// again replaces its authority and keeps its place.
func (n *Node) queueTakedown(p pendingTakedown) error {
	for i := range n.pendingTakedowns {
		if q := n.pendingTakedowns[i]; q.Root == p.Root && q.curator() == p.curator() {
			n.pendingTakedowns[i] = p
			return nil
		}
	}
	if len(n.pendingTakedowns) >= maxPendingTakedowns {
		return errors.New("node: too many takedowns are waiting to commit")
	}
	n.pendingTakedowns = append(n.pendingTakedowns, p)
	return nil
}

// foldPendingTakedowns puts the waiting takedowns in b. Each is checked alone first, so one the
// chain now refuses is dropped here and does not refuse the block. A carried one stays queued until
// a block commits it (dropTakedowns). It runs after the entries are folded: a fee token an entry in
// b already spends makes its takedown wait.
func (n *Node) foldPendingTakedowns(b *chain.Block) {
	if len(n.pendingTakedowns) == 0 {
		return
	}
	serials := map[string]bool{}
	for i := range b.Entries {
		if t := b.Entries[i].Token; t != nil {
			serials[string(t.Serial)] = true
		}
	}
	listed := map[ports.Hash]bool{} // before curators, a root is listed once whoever asks
	kept := n.pendingTakedowns[:0:0]
	for _, p := range n.pendingTakedowns {
		if err := n.takedownRefused(p, b.Height); err != nil {
			n.logf(ports.LogInfo, "takedown queue: dropped at fold", "root", p.Root, "err", err)
			continue
		}
		kept = append(kept, p)
		if p.Auth != nil && p.Auth.Token != nil {
			s := string(p.Auth.Token.Serial)
			if serials[s] {
				continue
			}
			serials[s] = true
		}
		if p.Auth == nil {
			if listed[p.Root] {
				continue
			}
			listed[p.Root] = true
		}
		b.Revocations = append(b.Revocations, p.Root)
		if p.Auth != nil {
			b.TakedownAuths = append(b.TakedownAuths, *p.Auth)
		}
	}
	n.pendingTakedowns = kept
}

// takedownRefused says why no block at height could carry p. Before curators the chain itself allows
// a root to be listed again, and a queue that carried it would list it in every block.
func (n *Node) takedownRefused(p pendingTakedown, height uint64) error {
	if n.chain.MintVersion(height) < chain.BlockVersionWitnessable && n.chain.Revoked(p.Root) {
		return fmt.Errorf("%w: %s", chain.ErrAlreadyListed, p.Root)
	}
	return n.chain.ValidateTakedown(p.Root, p.Auth, height)
}

// dropTakedowns takes the listings b carries off the queue.
func (n *Node) dropTakedowns(b *chain.Block) {
	if len(b.Revocations) == 0 || len(n.pendingTakedowns) == 0 {
		return
	}
	kept := n.pendingTakedowns[:0:0]
	for _, p := range n.pendingTakedowns {
		if !carriesListing(b, p) {
			kept = append(kept, p)
		}
	}
	n.pendingTakedowns = kept
}

func carriesListing(b *chain.Block, p pendingTakedown) bool {
	for i, r := range b.Revocations {
		if r != p.Root {
			continue
		}
		if p.Auth == nil || i >= len(b.TakedownAuths) || b.TakedownAuths[i].CuratorID() == p.curator() {
			return true
		}
	}
	return false
}

// takedownMustWait reports whether proposing a takedown now would only race the round's designated
// proposer: another node has the turn, and this node holds work that node is probably carrying. It
// says so for at most takedownTurnWait in one round, and never on a node that may not propose, whose
// caller needs the real refusal.
func (n *Node) takedownMustWait(height uint64) bool {
	round := n.roundsFor().Round
	if !n.chain.Objective() || !n.chain.ProposerEligible(n.id) || n.designatedProposer(height, round) == n.id {
		return false
	}
	if len(n.pendingEntries) == 0 && len(n.pendingBondRegs) == 0 {
		return false
	}
	now := n.clock.Now()
	if w := n.takedownWait; w.Height != height || w.Round != round || w.Since == 0 {
		n.takedownWait = takedownWait{Height: height, Round: round, Since: now}
		return true
	}
	return now < n.takedownWait.Since.Add(takedownTurnWait)
}

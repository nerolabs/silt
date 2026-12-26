// Takedown enforcement on a node. A node no-ops on a denied root: it
// won't accept its chunks, serve them, prove them, announce them, or
// repair the file. See.
//
// Governance note baked into the shape of this code: there is NO
// built-in list and NO privileged authority. A node's denials come only
// from (a) the on-chain revocation records its own replica has committed
// by reputation quorum, and (b) a local list its OPERATOR chose to load.
// The software ships the mechanism; it never ships a list and never
// phones home. Whoever runs the network runs the policy — the project
// that publishes this code does not.
package node

import (
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/denylist"
	"github.com/nerolabs/silt/ports"
)

// SetDenylist gives the node an operator-loaded denylist (may be nil).
func (n *Node) SetDenylist(d *denylist.Set) { n.denylist = d }

// SetHonorChainRevocations subscribes (or unsubscribes) this operator to the
// chain's on-chain takedown records. It defaults to OFF: a node that follows
// the chain does not thereby inherit every quorum-committed revocation —
// honoring is a per-operator choice, "proportional to who trusts you" (TENETS
// §9), never a global switch. An operator that wants to enforce on-chain
// takedowns opts in with this. The operator-local denylist (SetDenylist) is
// always honored regardless.
//
// Honouring runs forward from here: the takedowns already in the log are this
// node's startup purge to apply (EnforceDenylist), and each new one is dropped as
// it commits and recorded with its receipt (honourTakedowns).
func (n *Node) SetHonorChainRevocations(honor bool) {
	n.honorChainRevocations = honor
	if honor && n.chain != nil {
		n.takedownLogSeen = uint64(n.chain.RevocationLogSize())
	}
}

// SetHonorCurators makes this node honour the on-chain takedowns of the named curators, and only
// theirs (chain/curator.go). Anyone can be a curator, so following one is a choice of whose
// judgment to trust; a node following none honours no on-chain takedown. As with
// SetHonorChainRevocations, honouring runs forward from here.
func (n *Node) SetHonorCurators(curators []ports.NodeID) {
	n.honorCurators = append([]ports.NodeID(nil), curators...)
	if len(curators) > 0 && n.chain != nil {
		n.takedownLogSeen = uint64(n.chain.RevocationLogSize())
	}
}

// honours reports whether this operator follows the listing's curator (a zero curator is a
// takedown from before curators, honoured under SetHonorChainRevocations).
func (n *Node) honours(l chain.Listing) bool {
	if l.Curator == (ports.NodeID{}) {
		return n.honorChainRevocations
	}
	for _, c := range n.honorCurators {
		if c == l.Curator {
			return true
		}
	}
	return false
}

// isDenied is the node's effective takedown check: the operator's local list
// (always), plus — only if the operator has subscribed — the roots its chain
// replica has committed as revoked. Neither source is controlled by any
// central party, and chain revocations are opt-in.
func (n *Node) isDenied(root ports.Hash) bool {
	if n.denylist.Denied(root) {
		return true
	}
	if n.chain == nil {
		return false
	}
	return (n.honorChainRevocations && n.chain.Revoked(root)) || n.chain.ListedBy(root, n.honorCurators)
}

// WouldDeny reports this node's EFFECTIVE, per-operator takedown decision for
// root: its operator-local denylist (always), plus on-chain revocations ONLY if
// the operator subscribed (SetHonorChainRevocations). Operator-facing
// observability — a dashboard answering "does my node take this hash down?" —
// and the outcome the F5 accountability regression asserts: honoring is
// proportional to who trusts you, never a global switch.
func (n *Node) WouldDeny(root ports.Hash) bool { return n.isDenied(root) }

// chunkDenied reports whether a held chunk belongs to a denied root
// (known via the storage proof the chunk arrived with). While a restart is still loading the
// resident index, a piece missing from it is looked up in the proof store: the purge of taken-down
// pieces waits for that load, and until it runs this answer is all that withholds them.
func (n *Node) chunkDenied(id ports.ChunkID) bool {
	if m, ok := n.proofMeta[id]; ok {
		return n.isDenied(m.Root)
	}
	if !n.proofsLoading && !n.proofsUnread[id] {
		return false
	}
	p, ok, err := n.proofs.Get(id)
	if err != nil {
		return n.honoursTakedowns() // which file it belongs to is unknown, so it is withheld
	}
	// Only an answer. Indexing the piece here would put it ahead of the load, where a takedown could
	// purge it before the load reaches it.
	return ok && n.isDenied(p.Root)
}

// retryUnreadProofs reads again the proofs the load could not read, once that load is over. A piece
// whose proof now reads is indexed, so it is announced under its own key, or purged if its file is
// taken down. One still unreadable stays withheld until the next sweep.
func (n *Node) retryUnreadProofs() {
	if n.proofsLoading {
		return
	}
	for id := range n.proofsUnread {
		p, ok, err := n.proofs.Get(id)
		if err != nil {
			continue
		}
		held, err := n.store.Has(bg(), id)
		if err != nil {
			continue
		}
		delete(n.proofsUnread, id)
		if !ok || !held {
			continue // a proof whose piece is gone says nothing is held
		}
		n.proofMeta[id] = metaOf(p)
		if n.isDenied(p.Root) {
			n.dropHosted(id)
		}
	}
}

// honoursTakedowns reports whether this node takes anything down: a list of its own, or takedowns
// on its chain that it follows.
func (n *Node) honoursTakedowns() bool {
	return (n.denylist != nil && n.denylist.Len() > 0) || n.honorChainRevocations || len(n.honorCurators) > 0
}

// announceDenied is chunkDenied for the announce sweep, which goes over every piece held and so
// cannot read each proof from disk. While the index loads, a node that honours takedowns leaves out
// every piece it can't place yet. The daemon announces again when the load ends.
func (n *Node) announceDenied(id ports.ChunkID) bool {
	if m, ok := n.proofMeta[id]; ok {
		return n.isDenied(m.Root)
	}
	if !n.honoursTakedowns() {
		return false
	}
	if n.proofsUnlisted {
		return n.chunkDenied(id) // no load is coming to place it, so its proof is read here
	}
	return n.proofsLoading || n.proofsUnread[id]
}

// EnforceDenylist sweeps everything the node holds and physically drops
// chunks belonging to denied roots — bytes, proof and resident metadata.
// It does NOT retract provider records already published for them: the DHT
// carries no per-key retraction, so a record announced before the purge stands
// until its TTL expires. What it buys is that the bytes are gone, so a fetch
// following that stale record finds nothing to serve, and no later announce or
// reprovide sweep can re-publish it.
//
// IT READS THE RESIDENT INDEX, SO IT IS ONLY CORRECT ONCE THAT INDEX IS FULL.
// On a daemon restart the index is rebuilt asynchronously (StartProofReload), and
// this is a ONE-SHOT sweep with no later pass to correct a miss — call it from that
// scan's completion callback, never at config time. Called at config time it purges
// nothing and says so in a way indistinguishable from having nothing to purge.
// Called after a revocation commits or the operator's list changes,
// it turns a policy decision into deleted bytes. Returns how many chunks
// were purged.
func (n *Node) EnforceDenylist() int {
	purged := 0
	for id, m := range n.proofMeta {
		if n.isDenied(m.Root) {
			n.dropHosted(id) // bytes + proof gone; serving already no-ops
			purged++
		}
	}
	return purged
}

func (n *Node) noteUnreadProof(id ports.ChunkID) {
	if n.proofsUnread == nil {
		n.proofsUnread = make(map[ports.ChunkID]bool)
	}
	n.proofsUnread[id] = true
}

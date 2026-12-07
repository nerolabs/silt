package node

import (
	"bytes"
	"crypto/rsa"
	"sort"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// PUBLISH KEYS ON CHAIN, the node's side (core/chain/publishkey.go). On a strict network that pins
// no issuer keys, a token signature counts only under a key its signer committed on chain. So:
//
//   - a token issuer registers its own key (ownPublishKeyRegDue), carries it when it proposes, and
//     otherwise submits it to peers, riding MsgSubmitIssuerKeyReg in the same one-registration
//     wrapper as a demand-issuer key;
//   - a proposer carries peers' registrations that are admissible at its height;
//   - a publisher blinds only against a signer's committed key (blindKey), and refuses a signer
//     whose served key differs from it.

// ownPublishKeyRegDue returns this validator's registration of its current issuer key when the
// network takes registrations and the chain does not already commit that key; nil otherwise.
func (n *Node) ownPublishKeyRegDue() *chain.PublishKeyReg {
	if n.chain == nil || n.tokenIssuerKey == nil || n.signer == nil || !n.chain.PublishKeysOnChain() {
		return nil
	}
	if n.ownPublishKeyReg == nil {
		r, err := chain.SignPublishKeyReg(n.signer, n.tokenIssuerKey, n.chain.ChainID())
		if err != nil {
			n.logf(ports.LogInfo, "publish-key registration NOT signed", "err", err)
			return nil
		}
		n.ownPublishKeyReg = &r
	}
	if n.chain.PublishKeyRegCommitted(*n.ownPublishKeyReg) {
		return nil
	}
	return n.ownPublishKeyReg
}

// publishKeysForBlock is the registrations this node carries in a block at height h: its own and
// its peers', each admissible at h on its own, sorted by registrant. Committed or inadmissible peer
// registrations are dropped from the queue; a registration's admissibility next to the others is
// the block's own validity, which the proposer's pre-check runs.
func (n *Node) publishKeysForBlock(h uint64) []chain.PublishKeyReg {
	if n.chain == nil || !n.chain.PublishKeysOnChain() || n.chain.MintVersion(h) < chain.BlockVersionWitnessable {
		return nil
	}
	byID := map[ports.NodeID]chain.PublishKeyReg{}
	for id, r := range n.pendingPeerPublishKeys {
		if n.chain.PublishKeyRegCommitted(r) || n.chain.PublishKeyRegAdmissible(r, h) != nil {
			delete(n.pendingPeerPublishKeys, id)
			continue
		}
		byID[id] = r
	}
	if own := n.ownPublishKeyRegDue(); own != nil && n.chain.PublishKeyRegAdmissible(*own, h) == nil {
		byID[n.id] = *own
	}
	out := make([]chain.PublishKeyReg, 0, len(byID))
	for _, r := range byID {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i].RegistrantID(), out[j].RegistrantID()
		return bytes.Compare(a[:], b[:]) < 0
	})
	return out
}

// publishKeysFoldable reports whether the next block this node would propose carries a
// registration: designee work, as a foldable demand-issuer key is.
func (n *Node) publishKeysFoldable() bool {
	if n.chain == nil || !n.chain.PublishKeysOnChain() {
		return false
	}
	_, next := n.chain.Head()
	return len(n.publishKeysForBlock(next)) > 0
}

// queuePeerPublishKey queues a peer's own registration if it is admissible at our next height.
func (n *Node) queuePeerPublishKey(from ports.NodeID, r chain.PublishKeyReg) {
	if n.chain == nil || !n.chain.PublishKeysOnChain() {
		n.logf(ports.LogInfo, "publish-key submit REFUSED (this network takes none)", "from", from)
		return
	}
	if r.RegistrantID() != from {
		n.logf(ports.LogInfo, "publish-key submit REFUSED (relay)", "from", from, "registrant", r.RegistrantID())
		return
	}
	if n.chain.PublishKeyRegCommitted(r) {
		return
	}
	_, next := n.chain.Head()
	if err := n.chain.PublishKeyRegAdmissible(r, next); err != nil {
		n.logf(ports.LogInfo, "publish-key submit REFUSED", "from", from, "err", err)
		return
	}
	if _, held := n.pendingPeerPublishKeys[from]; !held && len(n.pendingPeerPublishKeys) >= maxMempool {
		n.logf(ports.LogDebug, "publish-key mempool full: rejecting submission", "from", from, "cap", maxMempool)
		return
	}
	n.pendingPeerPublishKeys[from] = r
}

// submitOwnPublishKey sends this validator's due registration to peers, so whoever proposes next
// carries it. Retried every sweep until committed.
func (n *Node) submitOwnPublishKey(peers []ports.NodeID) {
	own := n.ownPublishKeyRegDue()
	if own == nil {
		return
	}
	raw := chain.Encode(&chain.Block{Version: chain.BlockVersion, PublishKeys: []chain.PublishKeyReg{*own}})
	for _, p := range peers {
		if p != n.id {
			n.request(p, ports.Message{Kind: ports.MsgSubmitIssuerKeyReg, Data: raw}, func(ports.Message, error) {})
		}
	}
}

// committedPublishKey is v's committed publish key as this node knows it, and whether this node is
// on a network that commits them: from its own chain, or, for a chainless publisher, from the
// canonical issuer answer two validators agreed on.
func (n *Node) committedPublishKey(v ports.NodeID) (key []byte, ok, onChain bool) {
	if n.chain != nil {
		if !n.chain.PublishKeysOnChain() {
			return nil, false, false
		}
		k, has := n.chain.CommittedPublishKey(v)
		return k, has, true
	}
	if n.learnedPublishKeys == nil {
		return nil, false, false
	}
	k, has := n.learnedPublishKeys[v]
	return k, has && len(k) > 0, true
}

// blindKey is the key this node blinds against for issuer v. On a network that commits publish
// keys it is v's committed key and nothing else: no committed key, no blinding; and a served key
// that differs from the committed one is refused, since an issuer serving one publisher its own
// key could tell that publisher's tokens apart. Elsewhere it is the served key, as before.
func (n *Node) blindKey(v ports.NodeID, served func(ports.NodeID) *rsa.PublicKey) *rsa.PublicKey {
	committed, ok, onChain := n.committedPublishKey(v)
	if !onChain {
		return served(v)
	}
	if !ok {
		n.logf(ports.LogDebug, "token gather: issuer has no committed publish key; not blinding", "issuer", v)
		return nil
	}
	if pub := served(v); pub != nil && !bytes.Equal(blindtoken.MarshalPub(pub), committed) {
		n.logf(ports.LogInfo, "token gather: issuer served a key that is not its committed one; refusing to blind", "issuer", v)
		return nil
	}
	pub, err := blindtoken.ParsePub(committed)
	if err != nil {
		return nil
	}
	return pub
}

// publishKeyRegDecode reads a submission carrying exactly one publish-key registration and nothing
// else; ok=false for any other payload (a demand-issuer key's, or garbage).
func publishKeyRegDecode(raw []byte) (chain.PublishKeyReg, bool) {
	b, err := chain.Decode(raw)
	if err != nil || len(b.PublishKeys) != 1 || len(b.IssuerKeys) != 0 {
		return chain.PublishKeyReg{}, false
	}
	return b.PublishKeys[0], true
}

// ProposeOwnPublishKey proposes a block whose only payload is this validator's due registration:
// the legacy (non-objective) network's way to land it. There a block is proposed only for a
// publish, and on a network that commits publish keys no publish can carry a valid token until a
// key is committed, so without this the first registration would never ride. done(nil) when
// nothing is due. Objective networks carry registrations through the drain instead.
func (n *Node) ProposeOwnPublishKey(attesters, broadcast []ports.NodeID, quorum int, done func(error)) {
	if n.chain == nil || n.chain.Objective() || n.ownPublishKeyRegDue() == nil {
		done(nil)
		return
	}
	prev, height := n.chain.Head()
	n.proposeBlock(&chain.Block{Version: chain.BlockVersion, Height: height, Prev: prev}, attesters, broadcast, quorum, done)
}

// PublishKeyRegDue reports whether this validator has a publish-key registration to land.
func (n *Node) PublishKeyRegDue() bool { return n.ownPublishKeyRegDue() != nil }

// Self-certifying provider records (M0 H5 /). A provider record is a signed "I
// hold content under key K" claim bound to the provider's identity, so a node
// that holds the k-closest slots to K cannot fabricate records for identities
// that never announced, and a fetcher a record is re-served to can verify it
// rather than trust the responder. Off by default (unsigned records flow, as
// before); RequireSignedProviders makes a node produce, store, and accept only
// signed records — the untrusted-swarm posture.
package node

import (
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// SetSigner gives the node its identity signing key for uses that are not the
// validator role — currently self-certifying provider records (H5). It is the
// SAME key whose hash is the NodeID, so a record it signs verifies against this
// node's ID. EnableChain sets the same field for validators; calling both is
// fine. No-op behavior when never called: records are left unsigned (legacy).
func (n *Node) SetSigner(priv *hybridsig.PrivateKey) { n.signer = priv }

func (n *Node) requireSignedProviders() bool { return n.cfg.RequireSignedProviders }

// providerRecord builds this node's provider record for key: signed and bound to
// its identity when a signer is set, otherwise an unsigned legacy record carrying
// just the NodeID. Expiry is stamped only when ProviderRecordTTL > 0 (a real
// clock); the sim/tests leave it 0 for determinism, and the signature still binds
// identity+key, which is what closes the forgery vector.
func (n *Node) providerRecord(key ports.Hash) ports.ProviderRecord {
	rec := ports.ProviderRecord{Key: key, ID: n.id}
	if n.signer != nil {
		rec.PubKey = append([]byte(nil), n.signer.Public()...)
		if n.cfg.ProviderRecordTTL > 0 {
			rec.Expiry = int64(n.clock.Now().Add(n.cfg.ProviderRecordTTL))
		}
		rec.Sig = n.signer.Sign(ports.ProviderSigDomain, ports.ProviderSigningBytes(key, n.id, rec.Expiry))
	}
	return rec
}

// acceptAnnounce validates a provider record arriving on MsgAddProvider from the
// authenticated sender `from` for `target`, returning the record to store. A
// record must announce the SENDER ITSELF under the queried key (no registering
// third parties), and — in strict mode — must be signed and verify. A nil record
// is the legacy self-vouch: accepted (as an unsigned record) only when not strict.
func (n *Node) acceptAnnounce(target ports.Hash, from ports.NodeID, rec *ports.ProviderRecord) (ports.ProviderRecord, bool) {
	if rec == nil {
		if n.requireSignedProviders() {
			return ports.ProviderRecord{}, false
		}
		return ports.ProviderRecord{Key: target, ID: from}, true
	}
	if rec.Key != target || rec.ID != from {
		return ports.ProviderRecord{}, false // must be a self-announce for this key
	}
	if rec.Signed() {
		if !rec.Verify(int64(n.clock.Now())) {
			return ports.ProviderRecord{}, false
		}
	} else if n.requireSignedProviders() {
		return ports.ProviderRecord{}, false
	}
	return *rec, true
}

// acceptedProviderIDs filters records served back for `key` down to the provider
// IDs this node will trust: every signed record that is FOR THIS KEY and verifies
// now, plus (only when not strict) unsigned legacy records for this key. A forged
// record, an expired one, or one validly signed for a DIFFERENT key replayed here
// — the kinds an eclipsing responder would inject — are all silently dropped.
func (n *Node) acceptedProviderIDs(key ports.Hash, recs []ports.ProviderRecord) []ports.NodeID {
	now := int64(n.clock.Now())
	out := make([]ports.NodeID, 0, len(recs))
	for _, r := range recs {
		if r.Key != key {
			continue // a record for another key cannot vouch for this one
		}
		switch {
		case r.Signed():
			if r.Verify(now) {
				out = append(out, r.ID)
			}
		case !n.requireSignedProviders():
			out = append(out, r.ID)
		}
	}
	return out
}

// SetWriterOracle tells the node which peers connect from operator-listed writer addresses
// (-writers), so it can hold a non-writer's provider records to content it already knows.
func (n *Node) SetWriterOracle(o ports.WriterOracle) { n.writers = o }

// knownKeyFor reports whether to keep from's provider record for key. A writer's always; a
// non-writer's only for a key this node, or a writer, already provides — content the operator
// published. Otherwise a joiner could announce "I hold X" for any hash and make the operator's
// nodes an index of who holds content the operator never published. A viewer re-serving the
// operator's own files announces keys that are already known, and is kept.
func (n *Node) knownKeyFor(from ports.NodeID, key ports.Hash) bool {
	if n.writers == nil || n.writers.IsWriter(from) {
		return true
	}
	for _, p := range n.provs.IDs(key) {
		if p == n.id || n.writers.IsWriter(p) {
			return true
		}
	}
	return false
}

// heldKeyIndexAge is how stale the held-key index may get. A piece stored since the last
// rebuild already has a fresh provider record from its store; one dropped since is answered
// for at most this much longer, and a fetch that finds it gone moves on.
const heldKeyIndexAge = 60 * ports.Second

// withSelfIfHeld adds a fresh, signed record for this node to recs when it holds a piece
// under key and recs does not already name it. A holder is the ground truth for what it
// holds; its own stored record could lapse (a 30-minute TTL against a re-announce sweep that
// took hours) and the node would answer "no providers" for content on its own disk — which
// is how every film re-imported more than half an hour earlier became unfindable.
func (n *Node) withSelfIfHeld(key ports.Hash, recs []ports.ProviderRecord) []ports.ProviderRecord {
	for _, r := range recs {
		if r.ID == n.id {
			return recs
		}
	}
	if !n.holdsKey(key) {
		return recs
	}
	return append(recs, n.providerRecord(key))
}

// holdsKey reports whether this node holds a piece under placement key: a piece stored under
// its own id (a manifest chunk, an uncoded chunk), or a coded shard of a column whose key it
// is (an index over proofMeta, rebuilt at most every heldKeyIndexAge).
func (n *Node) holdsKey(key ports.Hash) bool {
	if n.freeload || n.chunkDenied(ports.ChunkID(key)) {
		return false
	}
	// A piece in a fetch's working set is being READ, not hosted. Answering for it would name
	// this node as a provider of what it is fetching — the (fetcher, content) link the privacy
	// design forbids, and the leak TestPublishersAndFetchersCannotBeLinkedToTheirObjects caught.
	// A node that keeps what it fetched (-serve-fetched) hosts it through retainPulled, which
	// gives it a proof and announces it on purpose.
	if n.workingWant[ports.ChunkID(key)] > 0 {
		return false
	}
	if ok, _ := n.store.Has(bg(), ports.ChunkID(key)); ok {
		return true
	}
	now := n.clock.Now()
	// Rebuilt on age alone: rebuilding whenever proofMeta changed size meant a full pass over
	// ~10^5 entries on every lookup while a node was still reloading or taking new pieces.
	if n.heldKeys == nil || now >= n.heldKeysAt.Add(heldKeyIndexAge) {
		idx := make(map[ports.Hash]bool, len(n.proofMeta))
		denied := make(map[ports.Hash]bool)
		for id, m := range n.proofMeta {
			d, known := denied[m.Root]
			if !known {
				d = n.isDenied(m.Root)
				denied[m.Root] = d
			}
			if d {
				continue // taken down and not purged yet: refused when asked for, so not named here
			}
			idx[placementKey(m.Root, id, m.Column)] = true
		}
		n.heldKeys, n.heldKeysAt, n.heldKeysLen = idx, now, len(n.proofMeta)
	}
	return n.heldKeys[key]
}

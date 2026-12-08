package node

import (
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/publishtoken"
	"github.com/nerolabs/silt/ports"
)

// TOKEN SIGNER KEYS: A KEY THIS NODE LACKS IS "NOT CHECKED YET", NEVER "INVALID".
//
// The chain's token check counts a signature only under an issuer key this node holds, and it
// fetches an unknown one without waiting (IssuerKeyOrFetch). So a token can fall short of its
// quorum here only because this node has not learned a signer's key yet, and a signature can fail
// only because the key this node cached is one the validator has since replaced (a restored
// store, say). Neither says anything about the token. This file tells those cases apart from a
// token that is really short or really forged, so the paths that act on the answer (a submission's
// reply, the mempool) wait and re-check instead of refusing.
//
// A network that pins its issuers' keys in the genesis never fetches one and never refreshes one:
// its check reads the genesis only (chain pinnedTokenRule), and its errors are never SigErrors.
// Nor does a network that commits its publish keys on chain (chain.PublishKeysOnChain): there a
// signature counts only under the key its signer committed, which no fetch can change, so the
// committed key is the authority. Nothing here prefetches, re-asks or reclassifies on such a
// network (keysCommitted).

// ErrTokenSignerKeysUnavailable means a token could not be checked yet: a signer's issuer key is
// not held, or the one held is being re-checked. It is a not-yet, never a refusal of the token; a
// submitter should retry.
var ErrTokenSignerKeysUnavailable = errors.New("node: token signer keys unavailable — the token is not checked yet; retry")

// issuerKeyRefreshEvery is how often this node re-asks a validator for its issuer key after a
// signature failed under the cached one. Once a minute re-learns a replaced key quickly, and keeps
// a forged signature from making this node ask on every check.
const issuerKeyRefreshEvery = 60 * ports.Second

// blockTokens is every publish token block b carries: each entry's, and each curated takedown's
// fee token. These are the tokens the chain checks with fetched issuer keys.
func blockTokens(b *chain.Block) []*ports.PublishToken {
	var out []*ports.PublishToken
	for i := range b.Entries {
		if b.Entries[i].Token != nil {
			out = append(out, b.Entries[i].Token)
		}
	}
	for i := range b.TakedownAuths {
		if b.TakedownAuths[i].Token != nil {
			out = append(out, b.TakedownAuths[i].Token)
		}
	}
	return out
}

// tokenSignersMissingKeys lists the distinct signers of toks whose signature could count
// (chain.TokenSignerMayCount) and whose issuer key this node does not hold.
func (n *Node) tokenSignersMissingKeys(toks []*ports.PublishToken) []ports.NodeID {
	if n.chain == nil {
		return nil
	}
	seen := map[ports.NodeID]bool{}
	var out []ports.NodeID
	for _, tok := range toks {
		if tok == nil {
			continue
		}
		for _, s := range tok.Sigs {
			if seen[s.Validator] {
				continue
			}
			seen[s.Validator] = true
			if n.IssuerKeyOf(s.Validator) == nil && n.chain.TokenSignerMayCount(s.Validator) {
				out = append(out, s.Validator)
			}
		}
	}
	return out
}

// tokenCheckOutcome reads a validation error over toks. It returns ErrTokenSignerKeysUnavailable
// (wrapping the original) when the error may come from a key this node lacks or holds stale:
//   - a quorum shortfall while a signer that could count has no key here;
//   - a signature that failed under a FETCHED key whose re-check this starts now or is in flight
//     (refreshIssuerKey).
//
// Anything else, a forgery under a key re-checked within issuerKeyRefreshEvery included, is
// returned unchanged. A nil error stays nil.
func (n *Node) tokenCheckOutcome(err error, toks ...*ports.PublishToken) error {
	if err == nil {
		return nil
	}
	if n.keysCommitted() {
		return err // the committed key is the authority: a failure under it is a refusal
	}
	var se *publishtoken.SigError
	if errors.As(err, &se) && n.refreshIssuerKey(se.Validator) {
		return fmt.Errorf("%w: re-checking %s's issuer key (%v)", ErrTokenSignerKeysUnavailable, se.Validator, err)
	}
	if errors.Is(err, publishtoken.ErrInsufficientSigs) {
		if missing := n.tokenSignersMissingKeys(toks); len(missing) > 0 {
			return fmt.Errorf("%w: %d signer key(s) not held, first %s (%v)", ErrTokenSignerKeysUnavailable, len(missing), missing[0], err)
		}
	}
	return err
}

// refreshIssuerKey re-asks v for its issuer key after a signature failed under the key this node
// fetched from it, and replaces the cached key if v now serves a different one. The request goes
// to v itself, over its authenticated session, which is where every fetched key comes from: a
// publish-token issuer key is bound to its validator by being served by it (no network commits
// it; a closed network pins it in the genesis and never comes here). It reports whether a re-check
// is in flight: started now or still running. At most one per v per issuerKeyRefreshEvery.
func (n *Node) refreshIssuerKey(v ports.NodeID) bool {
	if n.keysCommitted() || v == n.id || n.peerIssuerKeys[v] == nil {
		return false // this node's own key, or one it never fetched: nothing cached to be stale
	}
	if n.issuerKeyRefreshing[v] {
		return true
	}
	now := n.clock.Now()
	if at, ok := n.issuerKeyRefreshed[v]; ok && now < at.Add(issuerKeyRefreshEvery) {
		return false
	}
	if len(n.issuerKeyRefreshed) >= maxIssuerKeyAsked {
		for id, at := range n.issuerKeyRefreshed {
			if now >= at.Add(issuerKeyRefreshEvery) {
				delete(n.issuerKeyRefreshed, id)
			}
		}
		if len(n.issuerKeyRefreshed) >= maxIssuerKeyAsked {
			return false
		}
	}
	n.issuerKeyRefreshed[v] = now
	if n.issuerKeyRefreshing == nil {
		n.issuerKeyRefreshing = map[ports.NodeID]bool{}
	}
	n.issuerKeyRefreshing[v] = true
	old := n.peerIssuerKeys[v]
	n.FetchIssuerKey(v, func(err error) { // replaces the cached key on success, keeps it otherwise
		delete(n.issuerKeyRefreshing, v)
		if pub := n.peerIssuerKeys[v]; err == nil && pub != nil && !pub.Equal(old) {
			n.logf(ports.LogInfo, "issuer key replaced: the validator now serves a different key", "validator", v)
		}
	})
	return true
}

// keysCommitted reports whether this node's chain checks tokens against publish keys committed on
// chain, where a fetched or cached key never decides anything.
func (n *Node) keysCommitted() bool { return n.chain != nil && n.chain.PublishKeysOnChain() }

package chain

import (
	"crypto/ed25519"
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// THE LIGHT CLIENT'S CHECKS (deploy/lightclient/DESIGN.md; MFL Council 2026-12-03).
//
// A client that holds no chain must still pin an issuer's demand key only if it is the key
// consensus committed for (issuer, epoch): the anti-fingerprinting anchor. These functions let it
// establish that from its own trust anchor, the network's genesis, and data any peer may serve,
// none of which it has to believe:
//
//   - VerifyLaunchCommittedHead: a head X is committed under the launch rule, by a majority of the
//     genesis anchors' precommits (carried in X+1's LastCommit), and gives X's state root.
//   - LightLeaf: a leaf of X's state, proven present or absent against that root.
//   - LightHandedOff and LightIssuerKeyFingerprint: the two leaves the client reads.
//
// The binding is first-write-wins, so any committed head that holds it shows the one fingerprint;
// a stale head can only lack it, and the client then refuses. Anchors' authority ends at the
// hand-off: the client proves X is before it, and bounds that trust from outside the head as well
// (core/node, monotonic state and the release's launch-trust deadline), since retired anchors could
// sign a fork that claims never to have handed off.

var (
	// ErrLightGenesis: the trust anchor is not this network's genesis, or commits no parameters.
	ErrLightGenesis = errors.New("chain: light client: the genesis is not the trusted network's, or commits no parameters")
	// ErrLightNoAnchors: the network has no launch anchors, so launch-mode trust does not apply.
	ErrLightNoAnchors = errors.New("chain: light client: the network names no launch anchors")
	// ErrLightHead: the head is not a witnessable block with a committed state root.
	ErrLightHead = errors.New("chain: light client: the head carries no committed state root")
	// ErrLightLink: the certifying block does not extend the head.
	ErrLightLink = errors.New("chain: light client: the certifying block does not extend the head")
	// ErrLightQuorum: the head's precommits do not reach the anchor majority.
	ErrLightQuorum = errors.New("chain: light client: the head's commit does not reach the genesis anchors' majority")
	// ErrLightProof: a leaf's proof does not resolve against the head's state root.
	ErrLightProof = errors.New("chain: light client: a leaf proof does not resolve against the head's state root")
)

// lightCarrierMax bounds the precommits the client will verify for one head. A served carrier is
// untrusted and each entry costs a signature check; an honest carrier holds one precommit per
// validator, far below this.
const lightCarrierMax = 1 << 12

// LightGenesisParams authenticates a genesis block against the network's identity, chainID (which
// the client holds from a trusted source: its own joined genesis, a release, or a link the user
// checked), and returns the consensus parameters it commits. A pruned genesis cannot prove its hash
// and is refused; a peer serving one has to be passed over for one that serves it whole.
func LightGenesisParams(chainID ports.Hash, g Block) (ConsensusParams, error) {
	if g.Height != 0 || g.Params == nil {
		return ConsensusParams{}, ErrLightGenesis
	}
	if len(g.PublishKeys) > 0 {
		return ConsensusParams{}, fmt.Errorf("%w: %w", ErrLightGenesis, ErrGenesisPublishKeys)
	}
	h, err := g.VerifiedHash()
	if err != nil {
		return ConsensusParams{}, fmt.Errorf("%w: %v", ErrLightGenesis, err)
	}
	if h != chainID {
		return ConsensusParams{}, fmt.Errorf("%w: it hashes to %s, not %s", ErrLightGenesis, h, chainID)
	}
	return *g.Params, nil
}

// VerifyLaunchCommittedHead checks that x is committed under the launch rule of the network chainID
// whose genesis commits p (authenticate it with LightGenesisParams), and returns x's state root.
//
// cert is x's commit certificate: the precommits x carries in its own Atts, or the ones its child
// republishes in LastCommit (LightCarrierFor). Every entry is checked here and none is trusted:
// only a v5 precommit (it signs the chain ID and the height) over x's computed hash, by a genesis
// anchor, at one round counts, and x's proposer counts when it is an anchor whose signature over x
// verifies. A majority of the anchors must support x.
//
// This is the launch rule's anchor half (v5RequireQuorumStack via v5RequiredLaunchAnchors and
// v5CountAnchorSupport), the half a client can check without state. The Byzantine count half counts
// qualified non-anchor validators too, so it is not required here: forging a head that passes this
// check still takes a majority of the genesis anchors signing two blocks at one height.
func VerifyLaunchCommittedHead(chainID ports.Hash, p ConsensusParams, x Block, cert []Attestation) (ports.Hash, error) {
	if chainID == (ports.Hash{}) {
		return ports.Hash{}, ErrLightGenesis
	}
	if len(p.Anchors) == 0 {
		return ports.Hash{}, ErrLightNoAnchors
	}
	if x.Version < BlockVersionWitnessable || x.StateRoot == nil || x.Height == 0 {
		return ports.Hash{}, fmt.Errorf("%w: height %d version %d", ErrLightHead, x.Height, x.Version)
	}
	// The body's own hash, never a declared one: a served block marked pruned would carry any hash
	// its server chose (v5 blocks never set it, so an honest head is never refused here).
	xh, err := x.VerifiedHash()
	if err != nil {
		return ports.Hash{}, fmt.Errorf("%w: %v", ErrLightHead, err)
	}
	if len(cert) > lightCarrierMax {
		return ports.Hash{}, fmt.Errorf("%w: %d precommits, ceiling %d", ErrLightQuorum, len(cert), lightCarrierMax)
	}
	anchors := make(map[ports.NodeID]bool, len(p.Anchors))
	for _, a := range p.Anchors {
		anchors[a] = true
	}
	need := len(anchors)/2 + 1
	proposer := x.ProposerID()
	proposerSupports := anchors[proposer] && keyWidthOK(x.Version, x.Proposer) &&
		(legacyEd(x.Version, x.Proposer, x.ProposerSig) && ed25519.Verify(x.Proposer, xh[:], x.ProposerSig) ||
			!legacyEd(x.Version, x.Proposer, x.ProposerSig) && hybridsig.Verify(x.Proposer, BlockSigDomain, xh[:], x.ProposerSig))
	scope := attScope{ChainID: chainID, Height: x.Height}
	byRound := map[uint64]map[ports.NodeID]bool{}
	for _, a := range cert {
		if a.Phase != PhasePrecommitV5 {
			continue // only a v5 precommit signs the chain ID and the height; older phases sign neither
		}
		id := a.AttesterID()
		if !anchors[id] {
			continue // only the genesis anchors are trusted to commit in launch mode
		}
		if !verifyAtt(a, scope, xh) {
			continue // a signature that does not verify counts for nothing
		}
		if byRound[a.Round] == nil {
			byRound[a.Round] = map[ports.NodeID]bool{}
		}
		byRound[a.Round][id] = true
	}
	best := 0
	if proposerSupports {
		best = 1
	}
	for _, set := range byRound {
		n := len(set)
		if proposerSupports && !set[proposer] {
			n++
		}
		if n > best {
			best = n
		}
	}
	if best < need {
		return ports.Hash{}, fmt.Errorf("%w: %d of %d anchors support height %d (need %d)", ErrLightQuorum, best, len(anchors), x.Height, need)
	}
	return *x.StateRoot, nil
}

// LightCarrierFor returns the precommits for x that its child next republishes (LastCommit), after
// checking next extends x. The entries themselves are checked by VerifyLaunchCommittedHead.
func LightCarrierFor(x, next Block) ([]Attestation, error) {
	xh, err := x.VerifiedHash()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrLightHead, err)
	}
	if next.Height != x.Height+1 || next.Prev != xh {
		return nil, fmt.Errorf("%w: block %d does not follow %d (%s)", ErrLightLink, next.Height, x.Height, xh)
	}
	return next.LastCommit, nil
}

// LightLeaf resolves a leaf against a verified state root: present (with its value) or proven
// absent. Anything else is an error: the client fails closed.
func LightLeaf(root ports.Hash, key, value []byte, w statehash.Witness) (present bool, v []byte, err error) {
	res := statehash.Resolve(root, key, value, w)
	switch {
	case res.IsProvenPresent():
		return true, res.Value(), nil
	case res.IsProvenAbsent():
		return false, nil, nil
	}
	return false, nil, ErrLightProof
}

// LightHandOffKey is the state key whose leaf says whether the network has handed off from its
// launch anchors, as the commit rule reads it (v5HandedOff): matureEpoch where epochs are enabled,
// everMature where they are not.
func LightHandOffKey(p ConsensusParams) []byte {
	return LightHandOffKeyFor(p.EpochBlocks, p.MinBond > 0)
}

// LightHandOffKeyFor is LightHandOffKey from the two values it depends on.
func LightHandOffKeyFor(epochBlocks uint64, objective bool) []byte {
	if epochBlocks > 0 && objective {
		return statehash.Key(tagMatureEpoch, nil)
	}
	return statehash.Key(tagEverMature, nil)
}

// LightHandedOff reads the hand-off leaf proven against root. A proven-absent leaf is "not handed
// off" only because the latch scalar is written when it first sets; anything unproven fails closed.
func LightHandedOff(p ConsensusParams, root ports.Hash, value []byte, w statehash.Witness) (bool, error) {
	present, v, err := LightLeaf(root, LightHandOffKey(p), value, w)
	if err != nil {
		return false, err
	}
	return present && boolLeaf(v), nil
}

// LightIssuerKeyKey is the state key of epoch's issuer-key commitments.
func LightIssuerKeyKey(epoch uint64) []byte { return issuerKeyBucketKey(epoch) }

// LightIssuerKeyFingerprint reads issuer's committed key fingerprint for epoch, proven against
// root. ok is false when no binding is committed (the client must then refuse).
func LightIssuerKeyFingerprint(root ports.Hash, issuer ports.NodeID, epoch uint64, value []byte, w statehash.Witness) (fp ports.Hash, ok bool, err error) {
	present, v, err := LightLeaf(root, LightIssuerKeyKey(epoch), value, w)
	if err != nil || !present {
		return ports.Hash{}, false, err
	}
	byIssuer, decoded := decodeIssuerKeyBucket(v)
	if !decoded {
		return ports.Hash{}, false, fmt.Errorf("%w: epoch %d bucket does not decode", ErrLightProof, epoch)
	}
	fp, ok = byIssuer[issuer]
	return fp, ok, nil
}

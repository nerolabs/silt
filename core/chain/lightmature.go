package chain

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"

	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/statehash"
	"github.com/nerolabs/silt/ports"
)

// LIGHT VERIFICATION AFTER THE HAND-OFF (deploy/lightclient/DESIGN.md, phase 2).
//
// Once a network hands off from its launch anchors, a block commits by more than two thirds of the
// bonded weight frozen for its epoch (v5RequireEpochWeightQuorum over v5EffectiveEpochSet). That set
// lives in state: it is frozen at each boundary block (height % EpochBlocks == 0, rotateEpoch) and
// governs every block of the next epoch. So a client walks boundaries:
//
//   - the first mature boundary is committed under the launch rule (its pre-state has not handed
//     off) and its post-state holds the first frozen set;
//   - each later boundary is committed by that set, and its post-state holds the next one;
//   - a head is committed by the set frozen at the last boundary below it.
//
// These functions check one step each. Nothing they take is trusted: the set is proven against a
// verified state root, and the certificate's signatures are checked against it.

var (
	// ErrLightSet: a weighted set does not resolve against the state root it was served for.
	ErrLightSet = errors.New("chain: light client: the epoch set does not resolve against the state root")
	// ErrLightWeight: the head's precommits do not carry more than two thirds of the set's weight.
	ErrLightWeight = errors.New("chain: light client: the head's commit does not carry more than two thirds of the epoch set's weight")
)

// lightSetMax bounds a served set; an honest frozen set is the bonded validators, far below this.
const lightSetMax = 1 << 12

// ProvenLeaf is a leaf value and its proof, as a provider served them.
type ProvenLeaf struct {
	Value []byte
	W     statehash.Witness
}

// LightEpochSetKeys are the state keys of the frozen epoch set: the digest over the member list,
// and one weight leaf per member.
// LightEpochSetDigestTag names the epoch set for WitnessSource.Members.
const LightEpochSetDigestTag = tagEpochSetRoot

func LightEpochSetDigestKey() []byte                { return statehash.Key(tagEpochSetRoot, nil) }
func LightEpochSetMemberKey(id ports.NodeID) []byte { return statehash.Key(tagEpochSet, id[:]) }

// LightEpochSet proves the frozen epoch set against root: the digest leaf must be present and equal
// the RFC-6962 hash of the member list (so no member is omitted or injected), and every member's
// weight leaf must be present. This mirrors provenView.weightedSet.
func LightEpochSet(root ports.Hash, members []ports.NodeID, digest ProvenLeaf, weights []ProvenLeaf) (map[ports.NodeID]int64, error) {
	if len(members) == 0 || len(members) > lightSetMax || len(weights) != len(members) {
		return nil, fmt.Errorf("%w: %d members, %d weights", ErrLightSet, len(members), len(weights))
	}
	present, dv, err := LightLeaf(root, LightEpochSetDigestKey(), digest.Value, digest.W)
	if err != nil || !present {
		return nil, fmt.Errorf("%w: the set digest is not proven present", ErrLightSet)
	}
	if !bytes.Equal(nodeSetMTH(members), dv) {
		return nil, fmt.Errorf("%w: the member list does not hash to the committed digest", ErrLightSet)
	}
	out := make(map[ports.NodeID]int64, len(members))
	for i, id := range members {
		if _, dup := out[id]; dup {
			return nil, fmt.Errorf("%w: member %s listed twice", ErrLightSet, id)
		}
		present, v, err := LightLeaf(root, LightEpochSetMemberKey(id), weights[i].Value, weights[i].W)
		if err != nil || !present {
			return nil, fmt.Errorf("%w: member %s has no proven weight", ErrLightSet, id)
		}
		w, ok := decodeInt64Leaf(v)
		if !ok || w < 0 {
			return nil, fmt.Errorf("%w: member %s weight does not decode", ErrLightSet, id)
		}
		out[id] = w
	}
	return out, nil
}

// ErrLightKeys: the frozen keys an epoch record carries do not resolve against the state root, or
// one does not hash to its member's id.
var ErrLightKeys = errors.New("chain: light client: the epoch's frozen keys do not resolve against the state root")

// LightFrozenKeys proves a frozen key for each of ids against root: the epochKey leaf must be present
// and its value a hybrid key whose SHA-256 is the id. An epoch record carries one per member of the
// set it freezes, proven against the boundary's own root, which is the set and the keys the next
// epoch's certificates are judged by. The same check proves the keys a boundary's own certificate
// names by id, against its parent's root.
func LightFrozenKeys(root ports.Hash, ids []ports.NodeID, leaves []ProvenLeaf) (map[ports.NodeID][]byte, error) {
	if len(ids) > lightSetMax || len(leaves) != len(ids) {
		return nil, fmt.Errorf("%w: %d ids, %d keys", ErrLightKeys, len(ids), len(leaves))
	}
	out := make(map[ports.NodeID][]byte, len(ids))
	for i, id := range ids {
		present, v, err := LightLeaf(root, LightFrozenKeyKey(id), leaves[i].Value, leaves[i].W)
		if err != nil || !present {
			return nil, fmt.Errorf("%w: member %s has no proven frozen key", ErrLightKeys, id)
		}
		if !keyHashesTo(v, id) {
			return nil, fmt.Errorf("%w: member %s's frozen key does not hash to it", ErrLightKeys, id)
		}
		out[id] = append([]byte(nil), v...)
	}
	return out, nil
}

// lightResolveFrozen applies the Signer-or-inline rule as far as a light client can: keys is the
// epoch's frozen key set as its record proved it. A by-id entry resolves from keys or counts for
// nothing, so a signer outside the record, or one whose key only an earlier record held (stale),
// is never counted. An inline entry whose signer keys holds is the non-canonical encoding and
// counts for nothing either. Every other inline entry is left as it is.
func lightResolveFrozen(cert []Attestation, keys map[ports.NodeID][]byte) []Attestation {
	out := make([]Attestation, 0, len(cert))
	for _, a := range cert {
		id := a.AttesterID()
		if a.Signer != nil {
			k, ok := keys[id]
			if !ok || len(a.PubKey) != 0 || !keyHashesTo(k, id) {
				continue
			}
			a.PubKey, a.Signer = k, nil
		} else if _, frozen := keys[id]; frozen && isV5Phase(a.Phase) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// VerifyMatureCommittedHead checks that x is committed by more than two thirds of set's weight (the
// set frozen at the last boundary below x), and returns x's state root. As in the launch rule, only
// v5 precommits over x's computed hash at one round count, and x's proposer counts when its
// signature over x verifies. keys is the frozen key set the same boundary proved (LightFrozenKeys):
// the certificate's signers are resolved against it (lightResolveFrozen) and against nothing else.
func VerifyMatureCommittedHead(chainID ports.Hash, set map[ports.NodeID]int64, keys map[ports.NodeID][]byte, x Block, cert []Attestation) (ports.Hash, error) {
	cert = lightResolveFrozen(cert, keys)
	if chainID == (ports.Hash{}) {
		return ports.Hash{}, ErrLightGenesis
	}
	if x.Version < BlockVersionWitnessable || x.StateRoot == nil || x.Height == 0 {
		return ports.Hash{}, fmt.Errorf("%w: height %d version %d", ErrLightHead, x.Height, x.Version)
	}
	xh, err := x.VerifiedHash()
	if err != nil {
		return ports.Hash{}, fmt.Errorf("%w: %v", ErrLightHead, err)
	}
	if len(cert) > lightCarrierMax {
		return ports.Hash{}, fmt.Errorf("%w: %d precommits, ceiling %d", ErrLightWeight, len(cert), lightCarrierMax)
	}
	var total int64
	for _, w := range set {
		total += w
	}
	if total <= 0 {
		return ports.Hash{}, fmt.Errorf("%w: the set carries no weight", ErrLightWeight)
	}
	proposer := x.ProposerID()
	proposerSupports := set[proposer] > 0 && keyWidthOK(x.Version, x.Proposer) &&
		(legacyEd(x.Version, x.Proposer, x.ProposerSig) && ed25519.Verify(x.Proposer, xh[:], x.ProposerSig) ||
			!legacyEd(x.Version, x.Proposer, x.ProposerSig) && hybridsig.Verify(x.Proposer, BlockSigDomain, xh[:], x.ProposerSig))
	scope := attScope{ChainID: chainID, Height: x.Height}
	byRound := map[uint64]map[ports.NodeID]bool{}
	for _, a := range cert {
		if a.Phase != PhasePrecommitV5 {
			continue
		}
		id := a.AttesterID()
		if set[id] <= 0 || !verifyAtt(a, scope, xh) {
			continue
		}
		if byRound[a.Round] == nil {
			byRound[a.Round] = map[ports.NodeID]bool{}
		}
		byRound[a.Round][id] = true
	}
	var best int64
	if proposerSupports {
		best = set[proposer]
	}
	for _, signers := range byRound {
		var support int64
		for id := range signers {
			support += set[id]
		}
		if proposerSupports && !signers[proposer] {
			support += set[proposer]
		}
		if support > best {
			best = support
		}
	}
	if 3*best <= 2*total {
		return ports.Hash{}, fmt.Errorf("%w: %d of %d at height %d", ErrLightWeight, best, total, x.Height)
	}
	return *x.StateRoot, nil
}

// ErrLightRecheck: a re-fetched record does not reproduce the boundary this client already verified.
var ErrLightRecheck = errors.New("chain: light client: the re-fetched epoch record is not the boundary this client verified")

// LightRecheckRecord re-proves the frozen keys for a boundary this client verified before it kept
// keys (light state written before they existed, or by an earlier format): the record's block must
// be the one the client verified (setBlock), its set must prove against that block's committed
// root and equal the set the client holds, and its keys must prove against the same root
// (LightFrozenKeys). Nothing is believed that the client did not already verify, except keys it
// proves here.
func LightRecheckRecord(setBlock ports.Hash, set map[ports.NodeID]int64, b Block, members []ports.NodeID,
	digest ProvenLeaf, weights, keyLeaves []ProvenLeaf) (map[ports.NodeID][]byte, error) {
	bh, err := b.VerifiedHash()
	if err != nil || setBlock == (ports.Hash{}) || bh != setBlock || b.StateRoot == nil {
		return nil, fmt.Errorf("%w: block %s, verified %s", ErrLightRecheck, bh, setBlock)
	}
	got, err := LightEpochSet(*b.StateRoot, members, digest, weights)
	if err != nil {
		return nil, err
	}
	if len(got) != len(set) {
		return nil, fmt.Errorf("%w: %d members, verified %d", ErrLightRecheck, len(got), len(set))
	}
	for id, w := range got {
		if set[id] != w {
			return nil, fmt.Errorf("%w: member %s weight %d, verified %d", ErrLightRecheck, id, w, set[id])
		}
	}
	return LightFrozenKeys(*b.StateRoot, members, keyLeaves)
}

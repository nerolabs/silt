// The validator role (M12): a node that keeps a chain replica, judges
// proposals, and helps commit blocks. All chain traffic rides the same
// Transport port as everything else, so the sim exercises consensus
// deterministically and tcpnet carries it over pinned TLS unchanged.
package node

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sort"

	"github.com/fxamacker/cbor/v2"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// EnableChain turns on the validator role: ch is this node's replica,
// priv its signing key (the SAME key whose hash is its NodeID — M10's
// identity doing double duty).
func (n *Node) EnableChain(ch *chain.Chain, priv *hybridsig.PrivateKey) {
	n.chain = ch
	n.signer = priv
	n.retainWitnessHead() // the head it starts on is servable after it commits past it
}

// FollowChain keeps ch as a NON-VOTING replica: the node syncs committed blocks,
// validates each against the same rules a validator applies, and serves reads from
// it, but never proposes, attests, changes rounds or takes submissions. A repair judge
// follows the chain this way to read who is bonded. The node's identity key, if it has
// one, is untouched: following is a role, not the absence of a key.
func (n *Node) FollowChain(ch *chain.Chain) {
	n.chain = ch
	n.following = true
	n.retainWitnessHead()
}

// ChainFollower reports whether this node keeps a replica without voting.
func (n *Node) ChainFollower() bool { return n.chainFollower() }

// chainFollower reports whether this node keeps a replica without voting.
func (n *Node) chainFollower() bool { return n.chain != nil && n.following }

// Chain exposes the local replica (dashboards, tests).
func (n *Node) Chain() *chain.Chain { return n.chain }

// SetSignMarkStore wires the durable never-sign-twice watermark and
// loads any persisted mark, so a restarted validator refuses to contradict a
// signature it released on a previous boot (the crash variant of the honest
// double-sign — without this, a crash between signing and committing wipes the
// in-memory mark and the restarted node can be permanently slashed for
// equivocating against itself). A Load error is the caller's refuse-to-start
// condition: running without the mark re-opens exactly that window.
func (n *Node) SetSignMarkStore(s ports.SignMarkStore) error {
	n.signMarkStore = s
	m, ok, err := s.Load()
	if err != nil {
		return err
	}
	if ok {
		n.signMark, n.signMarkSet = m, true
	}
	return nil
}

// signAllowedAt reports whether releasing a consensus signature over block
// (height, hash) at (round, phase) is consistent with the never-sign-twice
// watermark. rounds: the slot is (height, round, phase), ordered
// lexicographically — anything strictly above the mark's slot is fine,
// re-signing the SAME block in the same slot is idempotent, and any OTHER
// signature at or below the mark is the double-sign an honest validator must
// refuse (round-scoped: a different-hash signature at
// a HIGHER round is honest — that is the liveness escape — while at the same
// (h, r, phase) it is equivocation). The lexicographic order matches an
// honest validator's real signing order: prepare < precommit within a round,
// rounds ascend within a height, heights ascend.
func (n *Node) signAllowedAt(height, round uint64, phase uint8, h ports.Hash) bool {
	if !n.signMarkSet {
		return true
	}
	switch c := slotCompare(height, round, phase, n.signMark); {
	case c > 0:
		return true
	case c == 0:
		return h == n.signMark.Hash
	default:
		return false
	}
}

// slotCompare orders (height, round, phase) against the mark's slot.
func slotCompare(height, round uint64, phase uint8, m ports.SignMark) int {
	switch {
	case height != m.Height:
		if height > m.Height {
			return 1
		}
		return -1
	case round != m.Round:
		if round > m.Round {
			return 1
		}
		return -1
	case phase != m.Phase:
		if phase > m.Phase {
			return 1
		}
		return -1
	default:
		return 0
	}
}

// recordSign advances the watermark to slot (height, round, phase, hash) and,
// when a store is wired, makes it DURABLE before returning — the signature may
// be released to the wire only after this succeeds (mark-then-sign; a crash in
// between leaves an unused mark, which is safe). Returns false if the mark
// could not be persisted: the caller must then NOT release the signature
// (fail-safe: a missed signing turn costs one gather round; a signature
// without a durable mark risks a permanent honest self-slash).
func (n *Node) recordSign(height, round uint64, phase uint8, h ports.Hash) bool {
	if n.following {
		return false // a follower releases no consensus signature, whatever reached here
	}
	return n.recordSignLock(height, round, phase, h, nil)
}

// recordSignLock is recordSign carrying the lock: for a precommit-phase mark,
// lockQC is the CBOR prepare-QC envelope justifying it, persisted WITH the
// mark so a restarted validator re-presents its lock in a round-change.
// Preserves any existing LockQC when advancing within the same height without
// a new lock (a prepare mark after a precommit cannot occur within a height
// by slot order; a NEW height naturally clears it).
func (n *Node) recordSignLock(height, round uint64, phase uint8, h ports.Hash, lockQC []byte) bool {
	if n.signMarkSet && slotCompare(height, round, phase, n.signMark) == 0 && h == n.signMark.Hash {
		return true // idempotent re-sign of the same block in the same slot
	}
	mark := ports.SignMark{Height: height, Round: round, Phase: phase, Hash: h, LockQC: lockQC}
	if lockQC == nil && n.signMarkSet && n.signMark.Height == height {
		mark.LockQC = n.signMark.LockQC // carry the height's lock forward
	}
	if n.signMarkStore != nil {
		if err := n.signMarkStore.Save(mark); err != nil {
			n.logf(ports.LogWarn, "sign-mark persist FAILED — refusing to sign", "height", height, "round", round, "err", err)
			return false
		}
	}
	n.signMark, n.signMarkSet = mark, true
	// The audit trail of every consensus signature this node releases, written
	// after the mark is durable and before the signature leaves: an operator, or a
	// crash drill, can read across restarts that no slot was ever signed twice.
	n.logf(ports.LogDebug, "sign: mark recorded", "height", height, "round", round, "phase", phase, "hash", h)
	return true
}

// CanonicalIssuers is the deterministic, on-chain-bonded issuer set a publisher
// should acquire tokens/credits from for privacy (M0 D3 / F4 §2c): every
// publisher asks the SAME validators, so the subset chosen leaks nothing. Empty
// if there is no chain or no on-chain bonds (caller falls back to its peer list).
func (n *Node) CanonicalIssuers(max int) []ports.NodeID {
	if n.chain == nil {
		return nil
	}
	return n.chain.CanonicalIssuers(max)
}

// canonicalIssuerCap bounds the canonical issuer set a validator serves to a
// chainless publisher — enough to rank a publisher's reachable peers, small enough
// to keep the reply cheap.
const canonicalIssuerCap = 32

// servedIssuers is the canonical issuer list this validator answers a publisher with: the signers
// to ask for a publish token, in the order to ask them. n.chain must be set.
func (n *Node) servedIssuers() []ports.NodeID {
	ids := n.chain.CanonicalIssuers(canonicalIssuerCap)
	if n.chain.PublishKeysOnChain() {
		// On a network that commits publish keys a signature counts only under a committed key, so
		// a listed signer without one (a launch anchor before its key lands, say) is no signer: keep
		// those that have one.
		kept := ids[:0:0]
		for _, id := range ids {
			if _, ok := n.chain.CommittedPublishKey(id); ok {
				kept = append(kept, id)
			}
		}
		ids = kept
	}
	if len(ids) == 0 && n.chain.PublishKeysOnChain() {
		// Nobody is bonded yet (a young network): the validators that committed a publish key, in
		// ID order, are the signers a token can count under, and the same list for every publisher.
		ids = n.chain.PublishKeyHolders(canonicalIssuerCap)
	}
	return ids
}

// PublishingReadiness is whether this network can take a publish yet: Needed is the token quorum
// (the issuer signatures a publish must carry; 0 when it needs none) and Issuers how many
// validators it names to publishers as signers. Open is Issuers >= Needed. A fresh network whose
// anchors have not yet bonded (and, where keys are committed on chain, committed their publish
// keys) names fewer issuers than it needs, and refuses every publish until it names enough.
type PublishingReadiness struct {
	Needed  int  `json:"needed"`
	Issuers int  `json:"issuers"`
	Open    bool `json:"open"`
}

// PublishingReadiness reads it from this node's chain; ok=false when it holds none.
func (n *Node) PublishingReadiness() (r PublishingReadiness, ok bool) {
	if n.chain == nil {
		return r, false
	}
	r.Needed = n.chain.TokenQuorum()
	if r.Needed > 0 {
		r.Issuers = len(n.servedIssuers())
	}
	r.Open = r.Issuers >= r.Needed
	return r, true
}

// answerCanonicalIssuers replies with this node's deterministic canonical issuer
// ORDERING (validators ranked by committed bond, top first) so a chainless
// publisher can select its publish-token signers by a ledger-derived ranking that
// is the SAME for every publisher — the signer subset then stops being a
// per-publisher quasi-identifier. Encoded as concatenated 32-byte
// NodeIDs. OK=false if this node holds no chain.
func (n *Node) answerCanonicalIssuers() ports.Message {
	if n.chain == nil {
		return ports.Message{Kind: ports.MsgCanonicalIssuersReply, OK: false}
	}
	ids := n.servedIssuers()
	data := make([]byte, 0, len(ids)*len(ports.Hash{}))
	for _, id := range ids {
		data = append(data, id[:]...)
	}
	// Height carries the publish-token quorum this validator requires, so a publisher learns
	// from the same answer which signers to ask and how many tokens' signatures it needs.
	reply := ports.Message{Kind: ports.MsgCanonicalIssuersReply, OK: true, Data: data, Height: uint64(n.chain.TokenQuorum())}
	// On a network that commits publish keys, each issuer's committed key rides beside its ID
	// (empty where none is committed), so a chainless publisher blinds only against those.
	if n.chain.PublishKeysOnChain() {
		reply.IssuerKeys = make([][]byte, len(ids))
		for i, id := range ids {
			if k, ok := n.chain.CommittedPublishKey(id); ok {
				reply.IssuerKeys[i] = k
			}
		}
		if len(reply.IssuerKeys) == 0 {
			reply.IssuerKeys = [][]byte{} // still says "this network commits keys"
		}
	}
	return reply
}

// FetchCanonicalIssuers asks a chain-holding validator v for the deterministic
// canonical issuer ordering (ranked by committed bond). A chainless publisher uses
// it to pick its publish-token signers by a network-canonical ranking instead of an
// arbitrary subset of its own peer list, closing the signer-subset deanonymization
// channel. done fires with the ids (heaviest bond first) or an error.
func (n *Node) FetchCanonicalIssuers(v ports.NodeID, done func([]ports.NodeID, error)) {
	n.fetchIssuersAndQuorum(v, func(ids []ports.NodeID, _ int, _ [][]byte, err error) { done(ids, err) })
}

// fetchIssuersAndQuorum is FetchCanonicalIssuers that also returns the publish-token quorum the
// answering validator requires (0 = tokens not required there) and, on a network that commits
// publish keys, each issuer's committed key (nil keys: the network commits none).
func (n *Node) fetchIssuersAndQuorum(v ports.NodeID, done func([]ports.NodeID, int, [][]byte, error)) {
	n.request(v, ports.Message{Kind: ports.MsgGetCanonicalIssuers}, func(resp ports.Message, err error) {
		const idLen = len(ports.Hash{})
		switch {
		case err != nil:
			done(nil, 0, nil, err)
		case resp.OK && (len(resp.Data)%idLen != 0 || (resp.IssuerKeys != nil && len(resp.IssuerKeys) != len(resp.Data)/idLen)):
			done(nil, 0, nil, errMalformedIssuers)
		case resp.OK && len(resp.Data) == 0:
			// A chain-holder answered: its chain ranks no issuers. The quorum it states is still its
			// answer — on a network that requires no token, it is the whole answer. On a network that
			// commits publish keys it also says so, so the publisher blinds against no served key.
			var keys [][]byte
			if resp.IssuerKeys != nil {
				keys = [][]byte{}
			}
			done(nil, int(resp.Height), keys, errEmptyIssuerSet)
		case !resp.OK:
			done(nil, 0, nil, errNoCanonicalIssuers)
		default:
			ids := make([]ports.NodeID, 0, len(resp.Data)/idLen)
			for i := 0; i+idLen <= len(resp.Data); i += idLen {
				var id ports.NodeID
				copy(id[:], resp.Data[i:i+idLen])
				ids = append(ids, id)
			}
			var keys [][]byte
			if resp.IssuerKeys != nil {
				keys = make([][]byte, len(resp.IssuerKeys))
				copy(keys, resp.IssuerKeys)
			}
			done(ids, int(resp.Height), keys, nil)
		}
	})
}

// FetchPublishRequirementsFromAny is FetchCanonicalIssuersFromAny that also returns the
// publish-token quorum the network requires, so a publisher that was told nothing learns
// whether it needs a token and from how many signers.
func (n *Node) FetchPublishRequirementsFromAny(vs []ports.NodeID, done func(issuers []ports.NodeID, quorum int, err error)) {
	n.agreedIssuers(vs, done)
}

// FetchCanonicalIssuersFromAny asks EVERY validator concurrently for the canonical issuer
// ordering. A chainless publisher used to ask only vs[0], so a single un-synced or unreachable
// validator dropped it into the -peers fallback, which narrows the publisher anonymity set; asking
// all of them in parallel keeps one down validator from doing that. Which answer it takes is
// agreedIssuers' rule.
func (n *Node) FetchCanonicalIssuersFromAny(vs []ports.NodeID, done func([]ports.NodeID, error)) {
	n.agreedIssuers(vs, func(ids []ports.NodeID, _ int, err error) {
		if err == nil && len(ids) == 0 {
			err = errEmptyIssuerSet
		}
		done(ids, err)
	})
}

// errMalformedIssuers is an answer that can't be read. Like a disagreement, it doesn't say that the
// network needs no token.
var errMalformedIssuers = errors.New("node: a validator's canonical issuer list could not be read")

// errIssuersDisagree: the validators asked returned different issuer lists and no two agreed. It
// is not a no-chain answer, so a publisher does not read it as "this network needs no token".
var errIssuersDisagree = errors.New("node: validators returned different canonical issuer lists, and no two agreed")

// agreedIssuers asks every validator in vs for its canonical issuer list and the token quorum,
// and takes an answer two of them agree on. The ranking is deterministic, so honest replicas at
// one height return the same list. Taking the FIRST answer let a lying validator that answered
// first choose a publisher's signers, and so narrow its anonymity set. Now:
//
//   - two validators returning the same list and quorum settle it, as soon as they do;
//   - with one validator named, its answer is the answer;
//   - if only one chain-holder answered at all, nothing contradicts it and it is taken, as before
//     (one un-synced or unreachable validator must not push a publisher into the -peers fallback);
//   - answers that conflict with no two agreeing are refused (errIssuersDisagree).
//
// A chain-holder's answer that ranks no issuers is an answer too: its quorum is what a publisher
// on a token-free network needs to learn.
//
// A disagreement is asked again, up to issuerDisagreeRetries times issuerDisagreeWait apart. Two
// honest validators one block apart disagree for as long as the commit takes to reach the
// slower one: a publish key registered in the newer block is on one list and not the other.
// Failing at once failed a publish during that second (Try silt CI, 19 Dec 2026). The rule for
// taking an answer is unchanged on every attempt, so a liar can only delay a publisher, never
// choose its signers.
func (n *Node) agreedIssuers(vs []ports.NodeID, done func([]ports.NodeID, int, error)) {
	n.agreedIssuersAttempt(vs, 0, done)
}

const (
	issuerDisagreeRetries = 3
	issuerDisagreeWait    = 2 * ports.Second
)

func (n *Node) agreedIssuersAttempt(vs []ports.NodeID, attempt int, done func([]ports.NodeID, int, error)) {
	seen := make(map[ports.NodeID]bool, len(vs))
	uniq := make([]ports.NodeID, 0, len(vs))
	for _, v := range vs {
		if !seen[v] {
			seen[v] = true
			uniq = append(uniq, v)
		}
	}
	if len(uniq) == 0 {
		done(nil, 0, errNoCanonicalIssuers)
		return
	}
	need := 2
	if len(uniq) == 1 {
		need = 1
	}
	type answer struct {
		ids   []ports.NodeID
		q     int
		keys  [][]byte
		count int
	}
	// settle takes an answer, and with it the committed publish keys it carried: two validators
	// agreeing on the list agree on the keys too, since the keys are part of what they agree on.
	settle := func(a *answer) {
		n.learnedPublishKeys = nil
		if a.keys != nil {
			n.learnedPublishKeys = make(map[ports.NodeID][]byte, len(a.ids))
			for i, id := range a.ids {
				n.learnedPublishKeys[id] = a.keys[i]
			}
		}
		done(a.ids, a.q, nil)
	}
	answers := map[string]*answer{}
	pending, finished := len(uniq), false
	lastErr := errNoCanonicalIssuers
	for _, v := range uniq {
		n.fetchIssuersAndQuorum(v, func(ids []ports.NodeID, q int, keys [][]byte, err error) {
			pending--
			if finished {
				return
			}
			if (err == nil && len(ids) > 0) || errors.Is(err, errEmptyIssuerSet) {
				key := make([]byte, 0, 8+len(ids)*len(ports.Hash{}))
				key = binary.BigEndian.AppendUint64(key, uint64(q))
				for _, id := range ids {
					key = append(key, id[:]...)
				}
				if keys != nil {
					key = append(key, 1) // "commits keys", then each key's hash
					for _, k := range keys {
						h := sha256.Sum256(k)
						key = append(key, h[:]...)
					}
				}
				a := answers[string(key)]
				if a == nil {
					a = &answer{ids: ids, q: q, keys: keys}
					answers[string(key)] = a
				}
				a.count++
				if a.count >= need {
					finished = true
					settle(a)
					return
				}
			} else if err != nil && !errors.Is(lastErr, errMalformedIssuers) {
				lastErr = err
			}
			if pending > 0 {
				return
			}
			finished = true
			switch len(answers) {
			case 0:
				done(nil, 0, lastErr)
			case 1:
				for _, a := range answers {
					settle(a) // the only chain-holder that answered; nothing contradicts it
				}
			default:
				if attempt < issuerDisagreeRetries {
					n.clock.AfterFunc(issuerDisagreeWait, func() { n.agreedIssuersAttempt(vs, attempt+1, done) })
					return
				}
				done(nil, 0, errIssuersDisagree)
			}
		})
	}
}

// handleChain processes validator messages; returns false if the kind
// isn't chain-related.
func (n *Node) handleChain(from ports.NodeID, msg ports.Message) bool {
	if n.chain == nil {
		switch msg.Kind {
		case ports.MsgProposeBlock, ports.MsgCommitBlock, ports.MsgGetChain:
			n.reply(from, msg, ports.Message{Kind: replyKind(msg.Kind), OK: false})
			return true
		}
		return false
	}
	if n.chainFollower() {
		// A follower takes part in nothing that needs a signature. It refuses
		// every consensus write and keeps serving reads (GetChain, GetChainHead,
		// GetWitness, CommitBlock adoption) from the replica below.
		switch msg.Kind {
		case ports.MsgProposeBlock, ports.MsgPrepareQC, ports.MsgRoundChange, ports.MsgRoundCert,
			ports.MsgHaveBondReg, ports.MsgSubmitBondReg, ports.MsgSubmitIssuerKeyReg, ports.MsgSubmitEntry,
			ports.MsgSubmitSlash, ports.MsgSubmitAdvisory, ports.MsgSubmitBondInit:
			n.reply(from, msg, ports.Message{Kind: replyKind(msg.Kind), OK: false})
			return true
		}
	}
	switch msg.Kind {
	case ports.MsgSubmitSlash:
		n.handleSubmitSlash(from, msg)
		return true
	case ports.MsgSubmitAdvisory:
		n.handleSubmitAdvisory(from, msg)
		return true
	case ports.MsgSubmitBondInit:
		n.handleSubmitBondInit(from, msg)
		return true
	case ports.MsgProposeBlock:
		// PREPARE phase. Attest only what we would
		// accept: same rules, our reputation view. The envelope carries the
		// round and (for round > 0) the new-view certificate; a bare legacy
		// block payload is treated as (round 0, no certificate).
		var env proposeEnv
		if cbor.Unmarshal(msg.Data, &env) != nil || len(env.Raw) == 0 {
			env = proposeEnv{Raw: msg.Data} // legacy bare-block payload, round 0
		}
		b, err := chain.DecodeIngress(env.Raw)
		if err != nil {
			n.noteUndecodable(from, "prepare", err)
			n.logf(ports.LogDebug, "gather/prepare: DECODE failed", "from", from, "bytes", len(msg.Data), "err", err)
			n.reply(from, msg, ports.Message{Kind: ports.MsgAttestReply, OK: false})
			return true
		}
		// PUT BACK WHAT THE WIRE LEFT OUT, BEFORE ANYTHING JUDGES THE BLOCK. A
		// proposer may relay a bond registration's heavy proof by the digest that
		// already commits it, for a peer it has evidence holds the bytes. Refilling
		// from what this node already holds restores the exact bytes the proposer
		// committed — each candidate checked against the signed digest — so every
		// rule below runs on the full block and none of them is relaxed.
		//
		// A MISS IS NOT A VERDICT. If the proof cannot be reconstructed this node has
		// not judged the block, it never read it; it says so with NeedBody and the
		// proposer re-sends the same block carrying the proofs. Answering a transport
		// miss with a bare refusal would put "this validator rejected your block" in
		// the journal for what is actually a delivery gap — the attribution failure
		// that hid the original wedge for three billable runs.
		if !n.reconstructShedProofs(b) {
			n.logf(ports.LogInfo, "gather/prepare: proposal relayed by digest could not be reconstructed — asking for the bodies",
				"from", from, "height", b.Height, "regs", len(b.BondRegs))
			n.reply(from, msg, ports.Message{Kind: ports.MsgAttestReply, OK: false, NeedBody: true})
			return true
		}
		// Learn the block's token signers' issuer keys before judging it (bounded, as a submission
		// does), so a signer this node has not met yet costs a fetch rather than a round.
		n.PrefetchBlockTokenIssuerKeys(b, func() { n.judgeProposal(from, msg, env, b) })
	case ports.MsgPrepareQC:
		// PRECOMMIT phase: a verified prepare-QC for (h, r) IS the POL —
		// lock on its value (monotone by round, persisted with the mark) and
		// precommit it. The lock is what a round-change carries forward.
		//
		// THE SENDER SCREEN RUNS FIRST.
		// VerifyPrepareQC below pays one hybrid verify per entry of the
		// sender's list, and collectQuorumSigs records seen[id] only for
		// QUALIFIED ids — so byte-identical entries are never deduplicated.
		// One offline hybrid sign over a block the attacker chooses itself,
		// replayed to the CBOR decoder's 131,072-element ceiling, buys 131,072
		// verifies (4.19-6.89 s of one core) for 13.1 MiB of wire, from ANY
		// peer, at line rate: ~3.8-6.3 cores at 100 Mbit/s, with no bond, no
		// keypair farm and nothing stored. This arm had no screen, no rate gate
		// and no length check between the decode and the verifier.
		//
		// The screen refuses nothing honest. An honest prepare-QC arrives
		// from the block's own author, who has already passed this
		// receiver's STRONGER proposerQualifiedAt test at the prepare
		// phase (in objective mode proposerQualifiedAt implies
		// attesterQualifiedAt branch by branch); the one exception is a
		// forced re-proposal, where the sender is the round's designee —
		// and the designee is drawn from EligibleProposers by
		// construction. It is the same predicate broadcastRoundCert
		// already applies on the SEND side, and the same
		// screen-before-anything-expensive shape as the rate gate on the
		// MsgRoundCert arm one case-label below. A refusal costs a map
		// lookup and, unlike the MsgChallenge arm, costs the SENDER
		// nothing: the MsgPrecommitReply OK=false is consumed only by
		// gatherTwoPhase's gatherPrecommits callback, which logs it — no
		// ledger, no audit, no standing (contrast credit.RecordAudit on
		// the bond-challenge path).
		//
		// OBJECTIVE-GUARDED, and the guard is NOT inherited from
		// GoverningSetCap's doc claim that "no round machinery runs"
		// in legacy mode — that claim is false (gatherTwoPhase has no
		// Objective gate; see its own comment). In a trusted/demo
		// posture attesterQualifiedAt falls through to `rep >=
		// MinAttesterRep`, which a fresh honest peer fails, so an
		// unguarded screen would halt the chain there. The legacy
		// posture therefore keeps the primitive.
		//
		// The per-sender rate BUDGET that pairs with this
		// screen is NOT here: its burst constant is a security parameter
		// whose derivation needs a measured honest cadence and is
		// UNSETTLED. roundCertBurst's derivation does not transfer — one
		// proposer can gather many heights per window.
		if n.chain.Objective() && !n.chain.AttesterEligibleAt(from, n.roundsFor().Height) {
			n.logf(ports.LogDebug, "gather/precommit: REFUSED (sender outside the governing set)",
				"from", from, "height", n.roundsFor().Height, "bytes", len(msg.Data))
			n.reply(from, msg, ports.Message{Kind: ports.MsgPrecommitReply, OK: false})
			return true
		}
		var env prepareQCEnv
		if cbor.Unmarshal(msg.Data, &env) != nil {
			n.reply(from, msg, ports.Message{Kind: ports.MsgPrecommitReply, OK: false})
			return true
		}
		b, err := chain.DecodeIngress(env.Raw)
		if err != nil {
			n.noteUndecodable(from, "precommit", err)
			n.reply(from, msg, ports.Message{Kind: ports.MsgPrecommitReply, OK: false})
			return true
		}
		// Refill a digest-relayed prepare-QC before anything judges it, the same way
		// the prepare leg does and for the same reason: this node prepared on this
		// block moments ago, so it holds the proof, and the QC that carries the block
		// a second time need not carry the proof with it. A miss is a delivery gap and
		// says so rather than reading as a refusal to precommit.
		if !n.reconstructShedProofs(b) {
			n.logf(ports.LogInfo, "gather/precommit: prepare-QC relayed by digest could not be reconstructed — asking for the bodies",
				"from", from, "height", b.Height, "round", env.Round)
			n.reply(from, msg, ports.Message{Kind: ports.MsgPrecommitReply, OK: false, NeedBody: true})
			return true
		}
		if verr := n.chain.VerifyPrepareQC(b, env.QC, env.Round); verr != nil {
			n.logf(ports.LogDebug, "gather/precommit: REFUSED (prepare-QC invalid)", "from", from, "height", b.Height, "round", env.Round, "reason", verr)
			n.reply(from, msg, ports.Message{Kind: ports.MsgPrecommitReply, OK: false})
			return true
		}
		if !n.signAllowedAt(b.Height, env.Round, chain.PhasePrecommit, b.Hash()) {
			n.logf(ports.LogDebug, "gather/precommit: REFUSED (already signed this slot)", "from", from, "height", b.Height, "round", env.Round)
			n.reply(from, msg, ports.Message{Kind: ports.MsgPrecommitReply, OK: false})
			return true
		}
		rs := n.roundsFor()
		if b.Height == rs.Height {
			rs.Armed = true // a verified prepare-QC for the working height arms the round clock
			if !n.adoptLock(rs, b, env.Round, env.QC, env.Raw) {
				n.reply(from, msg, ports.Message{Kind: ports.MsgPrecommitReply, OK: false})
				return true
			}
		} else if !n.recordSign(b.Height, env.Round, chain.PhasePrecommit, b.Hash()) {
			n.reply(from, msg, ports.Message{Kind: ports.MsgPrecommitReply, OK: false})
			return true
		}
		att := chain.AttestAt(b, n.signer, env.Round, chain.PhasePrecommit, n.chainID())
		raw, _ := attEncode(att)
		n.logf(ports.LogDebug, "gather/precommit: PRECOMMITTED", "from", from, "height", b.Height, "round", env.Round)
		n.reply(from, msg, ports.Message{Kind: ports.MsgPrecommitReply, OK: true, Data: raw})
	case ports.MsgRoundChange:
		// View-change vote: verify, record, ack; recordRoundChange fires
		// the new-view proposal if we are the designated proposer for the new
		// round and the quorum is now met.
		var rc roundChangeEnv
		if cbor.Unmarshal(msg.Data, &rc) != nil {
			n.reply(from, msg, ports.Message{Kind: ports.MsgRoundChangeAck, OK: false})
			return true
		}
		rs := n.roundsFor()
		if rc.Height != rs.Height {
			// Stale (their head is behind) or ahead (ours is) — either way the
			// chain-sync sweep reconciles heads; a round-change is only
			// meaningful at the height we are both stuck on.
			n.reply(from, msg, ports.Message{Kind: ports.MsgRoundChangeAck, OK: false})
			return true
		}
		if err := n.verifyRoundChange(&rc, rs.Height); err != nil {
			n.logf(ports.LogDebug, "round-change: REFUSED", "from", from, "height", rc.Height, "round", rc.NewRound, "reason", err)
			n.reply(from, msg, ports.Message{Kind: ports.MsgRoundChangeAck, OK: false})
			return true
		}
		n.logf(ports.LogInfo, "round-change: recorded (view-change)", "from", rc.senderID(), "height", rc.Height, "round", rc.NewRound, "carries_lock", len(rc.LockQC) > 0)
		n.recordRoundChange(rs, rc.NewRound, rc.senderID(), msg.Data)
		// synchronizer ingredient (b): if the recorded round-changes above
		// our round now prove an honest member ahead (f+1 / >⅓ weight), jump —
		// responsive catch-up at message speed (PBFT), never waiting out the
		// full local timeout while the frontier moves on.
		n.maybeCatchUpRound(rs)
		n.reply(from, msg, ports.Message{Kind: ports.MsgRoundChangeAck, OK: true})
	case ports.MsgRoundCert:
		// The transferable round certificate: validated by
		// exactly the rule an attester applies to a proposal-carried
		// certificate, then recorded envelope by envelope — which arms
		// this node, advances the declared rounds, enters the round if
		// above ours and fires the designee's proposal if that is us.
		// the per-sender window budget runs FIRST (the shape) — a
		// refusal costs a map lookup; acceptRoundCert then bounds the
		// envelope count and skips a round already held BEFORE any
		// signature.
		if !n.allowRoundCert(from) {
			n.logf(ports.LogInfo, "round-cert: REFUSED (rate)", "from", from, "budget", roundCertBurst)
			n.reply(from, msg, ports.Message{Kind: ports.MsgRoundCertAck, OK: false})
			return true
		}
		var env roundCertEnv
		if cbor.Unmarshal(msg.Data, &env) != nil {
			n.reply(from, msg, ports.Message{Kind: ports.MsgRoundCertAck, OK: false})
			return true
		}
		rs := n.roundsFor()
		if err := n.acceptRoundCert(rs, &env); err != nil {
			n.logf(ports.LogDebug, "round-cert: REFUSED", "from", from, "height", env.Height, "round", env.Round, "reason", err)
			n.reply(from, msg, ports.Message{Kind: ports.MsgRoundCertAck, OK: false})
			return true
		}
		n.logf(ports.LogInfo, "round-cert: recorded (transferable certificate)", "from", from, "height", env.Height, "round", env.Round, "envelopes", len(env.Raws), "our_round", rs.Round)
		n.maybeCatchUpRound(rs)
		n.reply(from, msg, ports.Message{Kind: ports.MsgRoundCertAck, OK: true})
	case ports.MsgCommitBlock:
		b, err := chain.DecodeIngress(msg.Data)
		if err != nil {
			n.noteUndecodable(from, "commit", err)
		}
		ok := false
		if err == nil {
			aerr := n.chain.Append(*b)
			n.noteOtherValidator(aerr, "commit")
			// A token this node could not check yet only delays adoption (sync catches up); reading
			// it re-checks a cached issuer key a signature failed under.
			_ = n.tokenCheckOutcome(aerr, blockTokens(b)...)
			ok = aerr == nil
		}
		if ok {
			n.Stats.BlocksCommitted++
			n.dropCommitted(b)
			n.releaseDrainAt(b.Height)
			n.logf(ports.LogInfo, "block committed", "height", b.Height, "entries", len(b.Entries), "regs", len(b.BondRegs), "attestations", len(b.Atts), "via", "broadcast")
			if n.onCommit != nil {
				n.onCommit(*b)
			}
			n.pruneOnCommit() // shed heavy proofs below the horizon
			n.honourTakedowns()
			n.offerStackedStep()
			n.retainWitnessHead()
		}
		n.reply(from, msg, ports.Message{Kind: ports.MsgCommitAck, OK: ok})
		if ok {
			n.answerParkedProposals(func(parkedProposal) bool { return true })
			n.offerProposal()
		}
	case ports.MsgGetChain:
		blocks := n.chain.Blocks(msg.Height)
		// ADVERSARY / TEST-HARNESS: an objective-mode equivocator serves its crafted
		// LOSING fork instead of its real chain (adversary.go PlaceConflictingSigned),
		// so a peer fetches the conflicting signed block and slashes the double-sign
		// on detection. The fork is invalid (a lone prepare, quorum-short) so no
		// honest node ever ADOPTS it — it is slashable evidence only. nil on any
		// honest node.
		if n.equivServedFork != nil {
			blocks = n.equivServedFork
		}
		// Serve a byte-bounded WINDOW, not the whole suffix: marshaling a
		// bond-reg-laden chain into one buffer was the measured 144 MB serve-side
		// OOM driver. The requester loops windows (fetchFull); Reconcile validates
		// the reassembled linkage, so a windowed fetch cannot corrupt the chain.
		// The requester may ask for less: the window its path to us carries inside
		// the deadline it armed. Never more than our own bound, and a node with no
		// bound keeps the legacy whole-suffix serve.
		window := n.maxChainReplyBytes()
		if w := msg.MaxReplyBytes; w > 0 && window > 0 && w < int64(window) {
			window = int(w)
		}
		// The serve limits cover chain sync: a window is clamped to what the peer may still be
		// served, and a peer with nothing left is declined, so it syncs from another node. A
		// clamped window still carries one block (serveReplyBudget says why that is safe).
		ok, budget := n.serveReplyBudget(from)
		if !ok {
			n.reply(from, msg, ports.Message{Kind: ports.MsgChainReply, OK: false})
			return true
		}
		if budget > 0 && (window <= 0 || int64(window) > budget) {
			window = int(budget)
		}
		data := chain.EncodeBlocksUpTo(blocks, window)
		n.serveSyncCharge(from, int64(len(data)))
		n.reply(from, msg, ports.Message{Kind: ports.MsgChainReply, OK: true, Data: data})
	case ports.MsgGetWitness:
		// The witness seam: a box that holds no tree asks this node, which does, for the
		// committed leaves and proofs it needs to judge a block for itself. Serving is not a
		// trusted role and grants the asker nothing — every answer is checked against a root
		// the box already holds, so a lie here produces a stall and never an acceptance.
		// The serve limits cover witnesses too; a declined asker moves to another provider.
		if ok, _ := n.serveReplyBudget(from); !ok {
			n.reply(from, msg, witnessDeclined())
			return true
		}
		resp := n.serveWitness(msg)
		n.serveSyncCharge(from, int64(len(resp.Data)))
		n.reply(from, msg, resp)
	case ports.MsgGetChainHead:
		// Cheap head probe: answer "what is your head?" with (height, hash) so
		// a peer whose head matches ours can SKIP the full-chain fetch + re-validate.
		// A block hash commits its entire ancestry, so an identical head hash proves
		// an identical committed history — nothing to catch up, reorg, or slash.
		hh, next := n.chain.Head()
		var h uint64
		if n.chain.Len() > 0 {
			h = next - 1
		}
		// ADVERSARY / TEST-HARNESS: an objective-mode equivocator advertises its
		// crafted fork's head so a peer whose head matches the honest chain does
		// NOT skip the fetch on the head probe — it fetches, sees the
		// conflicting signed block, and slashes. Without this the probe short-
		// circuits the double-sign (the fork's L@H hashes differently than W@H).
		if fork := n.equivServedFork; fork != nil {
			last := fork[len(fork)-1]
			fh := last.Hash()
			n.reply(from, msg, ports.Message{Kind: ports.MsgChainHeadReply, OK: true, Height: last.Height, Data: fh[:], HeldRegs: n.heldRegDigests()})
			return true
		}
		n.reply(from, msg, ports.Message{Kind: ports.MsgChainHeadReply, OK: true, Height: h, Data: hh[:], HeldRegs: n.heldRegDigests()})
	case ports.MsgHaveBondReg:
		n.noteHaveBondReg(from, msg.HeldRegs)
	case ports.MsgSubmitBondReg:
		// A peer submitted a fresh bond renewal for us to include when we next
		// propose (H2 non-proposer renewal). Queue it only if it verifies for our
		// current head — a stale or forged one is dropped on arrival, and the
		// submitter resubmits on its next renewal sweep. The reg is self-signed and
		// self-verifying (bound to the submitter's own key), so accepting a peer's
		// reg grants standing to the PEER, never to us.
		//
		// THE ACKNOWLEDGEMENT IS A RECEIPT FOR BYTES HELD, NOT FOR A MESSAGE
		// RECEIVED, and it was the latter. The reply below was sent OK=true on every
		// path — after a rate refusal, a decode failure, a sender-binding refusal, a
		// validity refusal, and off the objective path entirely. The submitter writes
		// ownRegAcks from this bit and the digest relay reads THAT as "this peer holds
		// the proof", so an unconditional OK sheds a proposal to a peer that never
		// queued the bytes. The peer then answers NeedBody and the proposer re-sends
		// carried — a recovery ON the critical path, which is the cost this whole
		// route exists to avoid, and the field counted it on every seat.
		//
		// A refusal still REPLIES (never silently, B5); it replies OK=false. An older
		// submitter reads only the OK bit, so it simply records no receipt and
		// re-sends on its next sweep, which is the correct behaviour for it too.
		held := false
		if n.chain != nil && n.chain.Objective() {
			// NEVER refuse silently (B5 /): a dropped submit is indistinguishable
			// from a discovery failure to the submitter AND to a field investigator —
			// the wedge's cohort-regs-never-drain symptom was mis-attributed across
			// three runs partly because this branch ate every refusal without a line.
			//
			// The CPU gate runs FIRST (the shape): every well-formed
			// self-signed reg forces up to one VerifySpaceTime (~ms on the single
			// loop, core/bond/verifycost_bench_test.go), so submits are budgeted per
			// sender per sweep window BEFORE decode — a refusal costs a map lookup,
			// and a refused honest submit heals by the resubmit-next-sweep retry.
			if !n.allowBondSubmit(from) {
				n.logf(ports.LogInfo, "bond-reg submit REFUSED (rate)", "from", from, "budget", bondSubmitBurst)
			} else if n.chain.IsSlashed(from) {
				// Q1(a): an F2-evicted identity can never re-earn standing
				// (apply skips it), yet its reg still validated, folded, and
				// COMMITTED as a fresh ~1.5 MB block every sweep — the bond-renewal
				// storm. Refuse at arrival, before decode: the sender-binding rule
				// below guarantees a queued reg is always the sender's own, so
				// IsSlashed(from) is exactly IsSlashed(validator), for a map lookup.
				n.logf(ports.LogInfo, "bond-reg submit REFUSED (evicted)", "from", from)
			} else if reg, err := bondRegDecode(msg.Data); err != nil {
				n.logf(ports.LogInfo, "bond-reg submit REFUSED (decode)", "from", from, "bytes", len(msg.Data), "err", err)
			} else if vid := reg.ValidatorID(); vid != from {
				// A submit is always the sender's OWN renewal (SubmitBondRenewal
				// self-submits; the reg is bound to the submitter's key). A relayed
				// third-party reg is refused BEFORE signature/proof work — otherwise
				// replaying one captured valid reg re-pays the full verify
				// per message (queue dedup sits after the verify).
				n.logf(ports.LogInfo, "bond-reg submit REFUSED (relay)", "from", from, "validator", vid)
			} else if !n.chain.BondRegSeatable(vid, reg.Size) {
				// The bonded set is full and this bond does not outbid its smallest member, so it
				// could not take a seat: keep it out of the queue and every block.
				n.logf(ports.LogInfo, "bond-reg submit REFUSED (bonded set full; outbid the smallest bond to take a seat)", "from", from, "size", reg.Size)
			} else if verr := n.chain.ValidateBondRegErr(reg); verr != nil {
				// A "signature" refusal here is usually TEMPORAL, not forgery:
				// the reg is signed over the submitter's head, and this
				// replica accepts only nonces of its own last-K COMMITTED
				// heads — a reg signed over a head we haven't committed yet
				// (WAN skew: submitter ahead) fails every window nonce and
				// heals on the submitter's next-sweep resubmit (run the field
				// run: 54 refusals, all "signature", all self-healed). Log our
				// next height so a field read can correlate refusal with skew.
				_, next := n.chain.Head()
				n.logf(ports.LogInfo, "bond-reg submit REFUSED", "from", from, "validator", reg.ValidatorID(), "size", reg.Size, "next_height", next, "err", verr)
			} else {
				held = n.queuePendingBondReg(reg)
				if held {
					n.Stats.BondRegSubmitsHeld++
					// THE RECEIPT, AGAIN, AND UNSOLICITED. The acknowledgement below
					// answers a request the submitter may already have abandoned: its
					// deadline started when the first byte left, and on a link slower
					// than the deadline assumes it expires while the last bytes are
					// still crossing. The bytes are now held here regardless, and the
					// submitter is the one node that needs to know — without it, it
					// re-sends the full proof every sweep and carries it in every
					// proposal. A digest-only frame costs a few hundred bytes and rides
					// the control lane, so it is not queued behind the payload it is
					// about.
					d := chain.AnswerDigestOf(reg.Answer)
					n.send(from, ports.Message{Kind: ports.MsgHaveBondReg, HeldRegs: []ports.Hash{d}})
				}
				n.maybeProposeAtRound() // a designee that already holds its round certificate proposes now
			}
		}
		n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitBondRegAck, OK: held})
	case ports.MsgSubmitIssuerKeyReg:
		// A publish-key registration rides the same one-registration wrapper (publishkeys.go).
		if reg, ok := publishKeyRegDecode(msg.Data); ok {
			switch {
			case n.chain == nil:
			case !n.allowIssuerKeySubmit(from):
				n.logf(ports.LogInfo, "publish-key submit REFUSED (rate)", "from", from, "budget", issuerKeySubmitBurst)
			case n.chain.IsSlashed(from):
				n.logf(ports.LogInfo, "publish-key submit REFUSED (evicted)", "from", from)
			default:
				n.queuePeerPublishKey(from, reg)
			}
			n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitIssuerKeyRegAck, OK: true})
			return true
		}
		// A peer submitted its per-epoch demand-issuer key registration for
		// us to fold when we next propose — the non-proposer path for the
		// keyspace committed (an attest-only validator's key was
		// otherwise never committed). Same gate order as
		// MsgSubmitBondReg, every refusal LOGGED (B5/): rate before decode;
		// slashed sender; decode pinned to ONE reg; SENDER-BINDING (issuer ==
		// from, so a relayed reg is refused before the verify); signature;
		// the epoch window validateIssuerKeys will apply, against OUR head;
		// already committed (append-only); and the BONDED clause — the one
		// that bounds DISTINCT senders, since a fresh keypair is a fresh
		// budget. Inside Objective only, as the bond gate is: objective ⇔
		// MinBond > 0 with a verifier, which is what makes the bonded bound
		// real.
		if n.chain != nil && n.chain.Objective() {
			if !n.allowIssuerKeySubmit(from) {
				n.logf(ports.LogInfo, "issuer-key submit REFUSED (rate)", "from", from, "budget", issuerKeySubmitBurst)
			} else if n.chain.IsSlashed(from) {
				n.logf(ports.LogInfo, "issuer-key submit REFUSED (evicted)", "from", from)
			} else if reg, err := issuerKeyRegDecode(msg.Data); err != nil {
				n.logf(ports.LogInfo, "issuer-key submit REFUSED (decode)", "from", from, "bytes", len(msg.Data), "err", err)
			} else if iid := reg.IssuerID(); iid != from {
				n.logf(ports.LogInfo, "issuer-key submit REFUSED (relay)", "from", from, "issuer", iid)
			} else if !chain.VerifyIssuerKeyReg(reg) {
				n.logf(ports.LogInfo, "issuer-key submit REFUSED (signature)", "from", from, "epoch", reg.Epoch)
			} else if _, next := n.chain.Head(); reg.Epoch < n.chain.BlockEpoch(next) || reg.Epoch > n.chain.BlockEpoch(next)+chain.IssuerKeyPrePublish {
				// TEMPORAL, usually: the submitter's epoch view leads or lags ours. It
				// heals on the submitter's next-sweep resubmit; log our epoch so a field
				// read can correlate refusal with skew.
				n.logf(ports.LogInfo, "issuer-key submit REFUSED (epoch)", "from", from, "epoch", reg.Epoch, "our_next_epoch", n.chain.BlockEpoch(next), "window", chain.IssuerKeyPrePublish)
			} else if _, committed := n.chain.IssuerKeyCommitment(iid, reg.Epoch); committed {
				n.logf(ports.LogDebug, "issuer-key submit ignored (already committed)", "from", from, "epoch", reg.Epoch)
			} else if !n.chain.MayIssue(iid) {
				n.logf(ports.LogInfo, "issuer-key submit REFUSED (not a token issuer of this network)", "from", from, "epoch", reg.Epoch)
			} else if !n.chain.IssuerKeyRegAdmissible(iid) {
				n.logf(ports.LogInfo, "issuer-key submit REFUSED (unbonded)", "from", from, "epoch", reg.Epoch)
			} else {
				n.queuePendingPeerIssuerKey(reg)
			}
		}
		n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitIssuerKeyRegAck, OK: true})
	case ports.MsgSubmitEntry:
		// A publisher submitted an entry for this node's next block to
		// carry — entries are MEMPOOL CONTENT, never a second proposal
		// stream. Validate on arrival against the current head and
		// refuse invalid ones SYNCHRONOUSLY with the reason: the
		// client learns immediately, an invalid-entry flood never
		// reaches the designee's fold, and nothing is dropped silently
		// — B5.
		if n.chain == nil {
			n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitEntryAck, OK: false, Data: []byte("no chain")})
			return true
		}
		// CPU gate FIRST:
		// under -require-tokens, ValidateEntry runs an RSA verify per token
		// signature, so an un-budgeted flood rides per-message crypto onto the
		// single loop. Charge one unit before decode; a refusal is a map lookup,
		// and a refused honest submit heals by the client's resubmit (B5 NAK).
		if !n.allowEntrySubmit(from) {
			n.logf(ports.LogInfo, "entry submit REFUSED (rate)", "from", from, "budget", n.entrySubmitBudget(from))
			n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitEntryAck, OK: false, Data: []byte("rate limited")})
		} else if e, err := entryDecode(msg.Data); err != nil {
			n.logf(ports.LogInfo, "entry submit REFUSED (decode)", "from", from, "bytes", len(msg.Data), "err", err)
			n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitEntryAck, OK: false, Data: []byte(err.Error())})
		} else {
			// Learn the token's signers' keys before checking it, as the registry does
			// (PrefetchTokenIssuerKeys): a signature under a key still being fetched would not count.
			n.PrefetchTokenIssuerKeys(e, func() {
				if verr := n.ValidateEntrySubmission(e); verr != nil {
					_, next := n.chain.Head()
					n.logf(ports.LogInfo, "entry submit REFUSED", "from", from, "root", e.Root, "next_height", next, "err", verr)
					n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitEntryAck, OK: false, Data: []byte(verr.Error())})
					return
				}
				if !n.queuePendingEntry(e) && !n.entryQueued(e.Root) {
					n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitEntryAck, OK: false, Data: []byte("publish queue full; retry later")})
					return
				}
				n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitEntryAck, OK: true})
				n.maybeProposeAtRound() // a designee that already holds its round certificate proposes now
			})
		}
	default:
		return false
	}
	return true
}

// judgeProposal is the PREPARE phase's verdict on proposal b, once its token signers' keys have
// been fetched: validate, check the round's certificate and locks, then sign and reply.
func (n *Node) judgeProposal(from ports.NodeID, msg ports.Message, env proposeEnv, b *chain.Block) {
	verr := n.chain.ValidateProposal(b)
	if verr != nil {
		n.noteOtherValidator(verr, "proposal")
		if errors.Is(verr, chain.ErrWrongParent) && n.parkProposal(from, msg, b.Height) {
			return // answered when the parent lands or the hold expires
		}
		// A token this node could not check yet is refused for this round only (no evidence, no
		// penalty); reading it here re-checks a cached key a signature failed under.
		verr = n.tokenCheckOutcome(verr, blockTokens(b)...)
		n.logf(ports.LogDebug, "gather/prepare: REJECTED (ValidateProposal)", "from", from, "height", b.Height, "bytes", len(msg.Data), "regs", len(b.BondRegs), "reason", verr)
		n.reply(from, msg, ports.Message{Kind: ports.MsgAttestReply, OK: false})
		return
	}
	if ts, now, ahead := n.timestampAhead(b); ahead {
		n.logf(ports.LogInfo, "gather/prepare: REFUSED (timestamp ahead of this node's clock)", "from", from, "height", b.Height, "timestamp", ts, "now", now)
		n.reply(from, msg, ports.Message{Kind: ports.MsgAttestReply, OK: false})
		return
	}
	rs := n.roundsFor()
	if b.Height == rs.Height {
		rs.Armed = true // a verified proposal for the working height arms the round clock
		// A round > 0 needs its new-view certificate, and the certificate
		// FORCES the proposer's value: re-propose the highest carried lock
		// or (only if none was carried) fresh. A proposer that ignores the
		// forced value is refused — that refusal is what carries a
		// potentially-committed value forward.
		forced, nerr := n.newViewFor(b.Height, env.Round, env.NewView)
		if nerr != nil {
			n.logf(ports.LogDebug, "gather/prepare: REFUSED (new-view certificate)", "from", from, "height", b.Height, "round", env.Round, "reason", nerr)
			n.reply(from, msg, ports.Message{Kind: ports.MsgAttestReply, OK: false})
			return
		}
		// synchronizer ingredient (b), second face: a VALID new-view
		// certificate for a round above ours is quorum-grade proof the
		// network is there — jump before attesting, so our round state
		// (and our subsequent round-changes) track the frontier instead
		// of climbing to it one timeout at a time.
		if env.Round > rs.Round {
			n.advanceToRound(rs, env.Round, "new-view")
		}
		if forced != nil && forced.Hash != b.Hash() {
			n.logf(ports.LogInfo, "gather/prepare: REFUSED — proposal ignores the new-view's carried lock (safety)", "from", from, "height", b.Height, "round", env.Round)
			n.reply(from, msg, ports.Message{Kind: ports.MsgAttestReply, OK: false})
			return
		}
		// Defensive lock rule (Tendermint's belt over PBFT's braces): if WE
		// hold a lock on a different value and this proposal's certificate
		// does not carry a lock at least as high, refuse — our own lock is
		// evidence of a possibly-committed value the certificate missed.
		if rs.Lock != nil && rs.Lock.Hash != b.Hash() && (forced == nil || forced.Round < rs.Lock.Round) {
			n.logf(ports.LogInfo, "gather/prepare: REFUSED — locked on a different value the new-view does not supersede ", "from", from, "height", b.Height, "round", env.Round, "lock_round", rs.Lock.Round)
			n.reply(from, msg, ports.Message{Kind: ports.MsgAttestReply, OK: false})
			return
		}
	}
	// Never equivocate within a slot: the mark is (height, round, phase)-
	// scoped and made durable BEFORE the
	// prepare leaves. A different block at a HIGHER round is honest — the
	// liveness escape; at the SAME (h, r, prepare) it is refused.
	if !n.signAllowedAt(b.Height, env.Round, chain.PhasePrepare, b.Hash()) {
		n.logf(ports.LogDebug, "gather/prepare: REFUSED (already signed this slot)", "from", from, "height", b.Height, "round", env.Round)
		n.reply(from, msg, ports.Message{Kind: ports.MsgAttestReply, OK: false})
		return
	}
	if !n.recordSign(b.Height, env.Round, chain.PhasePrepare, b.Hash()) {
		n.reply(from, msg, ports.Message{Kind: ports.MsgAttestReply, OK: false})
		return
	}
	att := chain.AttestAt(b, n.signer, env.Round, chain.PhasePrepare, n.chainID())
	raw, _ := attEncode(att)
	n.logf(ports.LogDebug, "gather/prepare: PREPARED", "from", from, "height", b.Height, "round", env.Round, "bytes", len(msg.Data), "regs", len(b.BondRegs))
	n.reply(from, msg, ports.Message{Kind: ports.MsgAttestReply, OK: true, Data: raw})
}

func replyKind(k ports.MsgKind) ports.MsgKind {
	switch k {
	case ports.MsgProposeBlock:
		return ports.MsgAttestReply
	case ports.MsgCommitBlock:
		return ports.MsgCommitAck
	case ports.MsgGetChainHead:
		return ports.MsgChainHeadReply
	case ports.MsgGetWitness:
		return ports.MsgWitnessReply
	case ports.MsgSubmitEntry:
		return ports.MsgSubmitEntryAck
	case ports.MsgSubmitBondInit:
		return ports.MsgSubmitBondInitAck
	default:
		return ports.MsgChainReply
	}
}

// OnCommit registers a callback fired when a block lands in the local
// replica (daemon logging/persistence).
func (n *Node) OnCommit(fn func(chain.Block)) { n.onCommit = fn }

// OnSlash registers a callback fired when this node slashes a validator for a
// proven equivocation (double-sign) detected while reconciling a fork — so the
// daemon can surface this significant accountability event on stdout, not only in
// the debug log. Fired once per distinct culprit per detection.
func (n *Node) OnSlash(fn func(culprit ports.NodeID, height uint64)) { n.onSlash = fn }

// OnReorg registers a callback fired when reconciling a peer's chain REORGS the
// local replica — adopts a heavier competing fork that DROPS previously-committed
// blocks (not a plain catch-up extension). `dropped` is how many committed blocks
// the reorg replaced; newHeight is the height of the new head. A significant,
// operator-visible consensus event (and how the partition→heal is observed): a
// partitioned validator, on heal, reorgs its lighter fork onto the heavier one.
func (n *Node) OnReorg(fn func(dropped int, newHeight uint64)) { n.onReorg = fn }

// reorgDropped counts blocks in the pre-reconcile chain (above genesis) that the
// reconciled chain no longer holds at the same height — i.e. blocks a reorg replaced.
// Zero for a pure catch-up extension (the old chain is a prefix of the new one).
func reorgDropped(old, now []chain.Block) int {
	dropped := 0
	for i := 1; i < len(old); i++ { // genesis (i=0) is shared by construction
		if i >= len(now) || old[i].Hash() != now[i].Hash() {
			dropped++
		}
	}
	return dropped
}

// pruneOnCommit sheds the heavy bond proofs below this node's retention horizon after a
// commit (the enablement that closes the MATURING OOM). It is a no-op until BFT
// finality gives an immutable anchor (pruneFloor returns 0 otherwise) and with a degenerate
// BondTTL. A behind peer safely catches up AROUND the pruned window via suffix-sync from its
// own finalized head; a deep-cold node is told to use a checkpoint/archive (ErrNeedCheckpoint).
func (n *Node) pruneOnCommit() {
	if n.chain == nil {
		return
	}
	if pruned := n.chain.PruneBelowHorizon(); pruned > 0 {
		n.logf(ports.LogDebug, "pruned heavy bond proofs below the retention horizon", "blocks", pruned)
	}
}

// reconstructFork prepends this node's OWN verified prefix below the served start height to
// a peer-served run of blocks, so the reused genesis-rooted Reconcile sees a full chain
// (M1). It keys off what the peer ACTUALLY served (served[0].Height), not what we
// requested: a peer honoring our suffix request serves [Fh, peerHead] (start Fh ⇒ we prepend
// [0, Fh), a peer that serves the whole chain — an old peer, or an adversary serving a
// genesis-rooted fork — serves start 0 (we use it as-is). Either way our own prefix is
// authoritative (the peer supplies nothing below the served start we anchor on), and our own
// pruned prefix (below our trustFloor) is accepted by the slice-3 Q2 gate during replay,
// while Reconcile's pinned override (tmp.trustFloorOverride = c.trustFloor) keeps that floor
// OUR own, never the fork's. A peer that diverges below the anchor is caught by Reconcile
// (ErrWrongParent / the finality gate).
func (n *Node) reconstructFork(served []chain.Block) ([]chain.Block, error) {
	start := served[0].Height
	if start == 0 {
		return served, nil // genesis-rooted (full chain / no finality / adversary fork) — as-is
	}
	prefix := n.chain.Blocks(0)
	if uint64(len(prefix)) < start {
		return nil, fmt.Errorf("local chain len %d < served start height %d", len(prefix), start)
	}
	full := make([]chain.Block, 0, int(start)+len(served))
	full = append(full, prefix[:start]...)
	full = append(full, served...)
	return full, nil
}

// holdsAll reports whether every served block is the block this node already
// holds at that height. Such a window has nothing to adopt, and a block that is our
// own carries no conflicting signature to slash, so the genesis replay it would
// otherwise reach could only re-prove our own history. A peer a block behind when
// probed, which commits that block before serving, answers with exactly this window.
//
// Below the horizon this compares a DECLARED hash with a declared hash (Block.Hash of a pruned
// block). That is safe here and only here: a match makes the window a no-op that adopts nothing,
// so a forged body under a real hash is skipped, never applied.
func (n *Node) holdsAll(served []chain.Block) bool {
	start := served[0].Height
	ours := n.chain.Blocks(start)
	if len(ours) < len(served) {
		return false
	}
	for i := range served {
		if served[i].Height != start+uint64(i) || served[i].Hash() != ours[i].Hash() {
			return false
		}
	}
	return true
}

// appendExtension adopts a served window iff it provably EXTENDS this node's
// exact committed head, through the normal Append commit path. The
// proof is the hash chain: the served block at our next height carrying
// Prev == our head hash commits, transitively, to our entire validated
// history — so re-validating that history (the slow path's genesis replay)
// proves nothing new, and only the suffix needs validation. Served blocks at
// or below our head height are skipped unexamined: whatever the peer claims
// there, the Prev linkage pins the adopted blocks to OUR prefix (the C1/
// long-range posture is unchanged — we still anchor on our own chain, never
// a peer's). Each adopted block runs the full Append validation (ancestry,
// quorum/commit re-proof, bond re-verification), so a lying peer wastes only
// the suffix's validation time and cannot feed us an invalid block.
//
// A window made only of blocks this node already holds (holdsAll) is an extension of zero: the
// caller fetches the next window. Returns ext=false when the window is not a provable extension (no block at
// our next height, or its Prev differs — a divergent or equal-height fork, a
// peer behind us, or a gap): the caller falls back to the slow reconcile
// path, which keeps the reorg/equivocation/finality-gate guarantees for
// those shapes. err != nil means the append stopped mid-suffix; blocks
// already appended (counted in appended) are fully validated committed
// state and are kept.
//
// MUST only be called when BFT finality is active on the local chain: that is
// what makes "extension" the only adoptable shape (Reconcile's gate refuses
// any fork not containing our committed head) and makes adoption without a
// heavier comparison sound (every appended block re-proves a super-quorum
// commit and is strictly taller by construction, which is exactly what heavier
// — height → head-hash — would select).
func (n *Node) appendExtension(window []chain.Block) (appended int, ext bool, err error) {
	head, next := n.chain.Head()
	i := 0
	for i < len(window) && window[i].Height < next {
		i++
	}
	if i == len(window) && n.holdsAll(window) {
		// Every served block is one this node already holds, byte for byte: the window is the
		// overlap at our own finalized head and nothing past it. That happens whenever the
		// head block alone fills the reply window (a block larger than the window is still
		// served, alone) — with hybrid signatures and a full registration budget, an ordinary
		// event. It is an extension of zero blocks, not a fork, so the caller asks for the
		// next window rather than falling back to a full reconcile from genesis.
		return 0, true, nil
	}
	if i == len(window) || window[i].Height != next || window[i].Prev != head {
		return 0, false, nil
	}
	for ; i < len(window); i++ {
		if aerr := n.chain.Append(window[i]); aerr != nil {
			n.noteOtherValidator(aerr, "sync")
			// The sweep drops this peer until the next one; a token this node could not check
			// yet (a key missing or stale here) is re-checked before then.
			return appended, true, n.tokenCheckOutcome(aerr, blockTokens(&window[i])...)
		}
		n.dropCommitted(&window[i])
		appended++
		n.Stats.ChainSyncSuffixAppends++
	}
	return appended, true, nil
}

var ErrNoChain = errors.New("node: validator role not enabled")

// ErrNeedCheckpoint signals that this node is behind by more than the weak-subjectivity
// window (safetyDepth ≈ 2·BondTTL): the peer has pruned the heavy bond proofs across the
// gap, so this node cannot re-verify the intervening history and MUST NOT trust it from a
// peer (the C1/long-range guard). Cold sync in a weakly-subjective system needs
// an out-of-band anchor: obtain a recent -ws-checkpoint (socially), or sync from an
// archive node that retains full history. Surfaced (not silently swallowed) so an
// operator sees the remedy rather than an unexplained failure-to-catch-up (S5/I4).
var ErrNeedCheckpoint = errors.New("node: behind the weak-subjectivity window and the peer has pruned the gap — obtain a recent -ws-checkpoint out-of-band or sync from an archive node")

// ProposeEntry runs one round of consensus: build a block at the local
// head, sign it, gather attestations from attesters until quorum,
// commit locally, then broadcast the committed block to every replica
// holder in broadcast (validators attest; ALL replicas hear commits).
// done receives nil once the block is in the LOCAL replica and the
// broadcast has been attempted; peers that missed it will sync.
// chainNext is the height this node's replica would propose next.
func (n *Node) chainNext() uint64 { _, h := n.chain.Head(); return h }

// withGovernedEpoch returns the caller's attesters plus the governed epoch's members at height h
// (none outside a mature epoch). ProposeRevocation (the daemon's -revoke) passes the -attesters
// flag as it is;
// once a mature epoch governs, a commit needs >⅔ of its frozen weight, and on the maturing cloud
// sheet that flag named three of a fourteen-member epoch, so -revoke never committed
// (12-chain-takedown, 29 Nov 2026: "NO PREPARE QUORUM gathered=3 needed=2", five rounds, twice).
// ProposeEntry and the round machinery's callers pass explicit lists whose exact membership is part
// of their contract (the sim's capture drill asks a cohort only itself), and are left alone.
func (n *Node) withGovernedEpoch(attesters []ports.NodeID, h uint64) []ports.NodeID {
	governed := n.chain.GovernedEpochMembers(h)
	if len(governed) == 0 {
		return attesters
	}
	out := append([]ports.NodeID(nil), attesters...) // never mutate the caller's shared config slice
	have := make(map[ports.NodeID]bool, len(out)+len(governed))
	for _, v := range out {
		have[v] = true
	}
	for _, v := range governed {
		if v != n.id && !have[v] {
			out = append(out, v)
			have[v] = true
		}
	}
	n.logf(ports.LogDebug, "propose: asking the governed epoch", "height", h,
		"configured", len(attesters), "members", len(governed), "asked", len(out))
	return out
}

func (n *Node) ProposeEntry(e ports.Entry, attesters, broadcast []ports.NodeID, quorum int, done func(error)) {
	if n.chain == nil {
		done(ErrNoChain)
		return
	}
	prev, height := n.chain.Head()
	n.proposeBlock(&chain.Block{Version: chain.BlockVersion, Height: height, Prev: prev, Entries: []ports.Entry{e}},
		attesters, broadcast, quorum, done)
}

// ValidateEntryProposal runs the local pre-check for publishing e: this node's
// eligibility to propose, then the entry-level refusals a client must learn
// synchronously (no publish token when required, a durable Publisher identity the
// refuse-to-surveil chain rejects, a double-spent token). The async publish path
// (chainhost.Host.PublishAsync) returns these refusals to the HTTP client at once and
// leaves the commit to the block pipeline.
//
// It runs on the event loop once per submitted publish, so it never builds a
// candidate block: the post-apply roots such a block would carry cost a rebuild of
// the whole state tree, and they depend on how the proposer assembles the block, not
// on e. Every block is still held to its roots when it is proposed, attested and
// committed.
func (n *Node) ValidateEntryProposal(e ports.Entry) error {
	if n.chain == nil {
		return ErrNoChain
	}
	return n.chain.ValidateSubmission(n.signer.Public(), e)
}

// ValidateEntrySubmission checks an entry this node will hand to the mempool for whichever validator
// proposes next (objective chains: SubmitEntry), not propose itself. It is the check a receiving
// proposer applies to a submitted entry (MsgSubmitEntry): the entry's own validity, not whether
// THIS node may propose. A validator outside the current epoch's set (one that bonded after the
// boundary froze it, say) still accepts publishes and passes them on; refusing them stalled a
// field network whose only registry was such a node.
//
// A token it could not check yet, because a signer's issuer key is not held here or is being
// re-checked, is answered ErrTokenSignerKeysUnavailable (retry), never as a short or forged token.
func (n *Node) ValidateEntrySubmission(e ports.Entry) error {
	if n.chain == nil {
		return ErrNoChain
	}
	if err := n.unqueueable(e); err != nil {
		return err
	}
	return n.tokenCheckOutcome(n.chain.ValidateEntry(e), e.Token)
}

// ErrEntryTooLarge refuses an entry no block of this network can carry.
var ErrEntryTooLarge = errors.New("node: the entry is larger than this network allows")

// unqueueable refuses an entry that could wait in the publish queue but never commit from it: one
// larger than a block's entry ceiling, or one whose token already pays for another entry in the
// queue. Without the second, one token attached to many roots could fill the queue.
func (n *Node) unqueueable(e ports.Entry) error {
	if limit, size := n.chain.EntryBytesCap(), chain.EntryBytes(e); limit > 0 && size > limit {
		return fmt.Errorf("%w: %d bytes, and at most %d fit in a block", ErrEntryTooLarge, size, limit)
	}
	if e.Token == nil || n.chain.TokenQuorum() == 0 { // no token needed: a serial bars nothing
		return nil
	}
	for i := range n.pendingEntries {
		q := &n.pendingEntries[i].E
		if q.Root != e.Root && q.Token != nil && bytes.Equal(q.Token.Serial, e.Token.Serial) {
			return fmt.Errorf("%w: another entry waiting to commit uses it", chain.ErrTokenSpent)
		}
	}
	return nil
}

// ProposeRevocation runs consensus on a TAKEDOWN: an append-only block that records curators'
// listings of roots. Each root carries its curator's authority (auths[i] for roots[i]: the
// curator's signature and, where publishing needs a token, a token as the fee). It needs the same
// quorum as a publication, the record is immutable and replicated, and it names its curator;
// whether any node drops the bytes is up to each operator, by the curators it follows.
//
// The takedowns are queued first (takedownpool.go), and every block this node proposes carries them
// until one commits. A block is proposed at once unless that would only race the round's designated
// proposer, in which case done gets ErrTakedownWaiting. Calling again for the same listing is safe:
// it replaces the queued one.
func (n *Node) ProposeRevocation(roots []ports.Hash, auths []chain.TakedownAuth, attesters, broadcast []ports.NodeID, quorum int, done func(error)) {
	if n.chain == nil {
		done(ErrNoChain)
		return
	}
	prev, height := n.chain.Head()
	for i, root := range roots {
		p := pendingTakedown{Root: root}
		if i < len(auths) {
			auth := auths[i]
			p.Auth = &auth
		}
		err := n.takedownRefused(p, height)
		if err == nil {
			err = n.queueTakedown(p)
		}
		if err != nil {
			done(fmt.Errorf("propose: takedown of %s: %w", root, err))
			return
		}
	}
	if n.takedownMustWait(height) {
		done(ErrTakedownWaiting)
		return
	}
	b := &chain.Block{Version: chain.BlockVersion, Height: height, Prev: prev}
	n.proposeBlock(b, n.withGovernedEpoch(attesters, height), broadcast, quorum, func(err error) {
		// The block may have committed without a takedown whose fee an entry in it spends.
		for i := 0; err == nil && i < len(roots); i++ {
			p := pendingTakedown{Root: roots[i]}
			if i < len(auths) {
				p.Auth = &auths[i]
			}
			if !carriesListing(b, p) {
				err = ErrTakedownWaiting
			}
		}
		done(err)
	})
}

// proposeBlock signs b, gathers attestations to quorum, commits locally,
// and broadcasts — shared by entry and revocation proposals. The round and
// its new-view certificate are derived from this node's round state.
func (n *Node) proposeBlock(b *chain.Block, attesters, broadcast []ports.NodeID, quorum int, done func(error)) {
	n.proposeBlockAt(b, attesters, broadcast, quorum, nil, done)
}

// viewAt is a caller-supplied (round, new-view certificate) for a proposal —
// the designee's certificate from recordRoundChange. When supplied
// it is used VERBATIM: proposeBlockAt no longer re-derives the round from
// rs.Round, which on the field run made the (43, r1) designee — holding a
// quorum-grade r1 certificate with rs.Round == 3 — assemble Changes[3]
// instead, fail "new-view certificate not ready" four times in 20 ms, and
// never reach the wire (M2).
type viewAt struct {
	Round   uint64
	NewView [][]byte
}

// foldPeerBondRegs adds queued peer registrations to a block under construction.
//
// Fold in peer-submitted renewals (H2 /): an attest-only validator can't
// propose, so it SUBMITS its fresh BondReg (MsgSubmitBondReg) and whoever
// proposes next records it — renewing that validator's TTL clock without
// it ever proposing. Include only regs still valid for THIS head
// (ValidateBondReg), so one stale or forged submission can't poison the
// block. FIFO BY ARRIVAL — never sorted by validator ID: with the byte
// budget admitting ~one plot-sized reg per block, ID order is a strict
// PRIORITY that starves the highest-ID submitter for as long as lower-ID
// traffic flows confirm run the field run: the 3rd maturer's first-time
// reg sat queued for 22 minutes while lower-ID renewals won every slot —
// the same starvation class FIFO closed for entries. Arrival order is deterministic for THIS proposer's
// block, which is all block-byte determinism requires — the single (h, r)
// designee builds it.
func (n *Node) foldPeerBondRegs(b *chain.Block) {
	if n.chain.Objective() && len(n.pendingBondRegs) > 0 {
		fresh := n.pendingBondRegs[:0:0]
		for _, pr := range n.pendingBondRegs {
			// The IsSlashed re-check covers the race the arrival
			// gate cannot: a reg queued while its owner's slash was still in
			// flight. Dropping it here is proposer POLICY, not validity — an
			// attester still accepts a block carrying such a reg, so a
			// mixed-version swarm cannot fork on it.
			if vid := pr.R.ValidatorID(); vid != n.id && !n.chain.IsSlashed(vid) && n.chain.BondRegSeatable(vid, pr.R.Size) && n.chain.ValidateBondReg(pr.R) {
				fresh = append(fresh, pr)
			}
		}
		// Layer 2b: cap the total BYTES of bond registrations embedded per block. A
		// fresh multi-validator genesis where every founding validator submits its space-time
		// proof otherwise piles into one block that grows with the founding set, which the
		// quorum gather has to move and re-verify over a WAN. The founding set are
		// anchors, so genesis commits SMALL on the anchor bootstrap while the deferred
		// registrations drain over the next blocks. A BYTE budget (not a count) is the right
		// lever: a full proof at the bond floor is ~120 KB, and small steady-state renewals
		// pack more per block so an attest-only validator is never starved under a
		// tight TTL (sim/bond_renewal). Embed in ARRIVAL order; account for the proposer's
		// own reg (F6) already appended.
		budget := n.cfg.MaxBondRegBytesPerBlock
		used := int64(0)
		for _, r := range b.BondRegs { // the proposer's own reg (F6), if any, spends budget first
			used += int64(len(bondRegEncode(r)))
		}
		// Two rules hold for the block and not for a registration alone: one validator per plot
		// root, and at most RegCap registrations. One that would break either waits for a later
		// block, so it cannot take the others down with this one.
		rootOwner := make(map[ports.Hash]ports.NodeID, len(b.BondRegs)+len(fresh))
		for _, r := range b.BondRegs {
			rootOwner[r.Root] = r.ValidatorID()
		}
		for _, pr := range fresh {
			if len(b.BondRegs) >= chain.RegCap {
				break
			}
			vid := pr.R.ValidatorID()
			if owner, taken := rootOwner[pr.R.Root]; taken && owner != vid {
				continue
			}
			sz := int64(len(bondRegEncode(pr.R)))
			// Always embed at least one reg (never stall the queue on a single oversized
			// proof); otherwise skip regs that would blow the budget — LATER, SMALLER
			// regs may still fit, and a skipped reg keeps its FIFO seniority for the
			// next block (fix B's durable queue).
			if budget > 0 && len(b.BondRegs) > 0 && used+sz > budget {
				continue
			}
			b.BondRegs = append(b.BondRegs, pr.R)
			rootOwner[pr.R.Root] = vid
			used += sz
		}
		// (B) Durable pending queue: every valid reg STAYS QUEUED, in arrival order. The ones the
		// byte cap left out keep their seniority for the next block; the ones embedded leave when a
		// block carrying them commits (dropCommitted, at each append). Regs no longer valid for this
		// head are dropped here, and the submitter's next sweep resubmits.
		//
		// EMBEDDED IS NOT COMMITTED. A proposal can still fail below, on a new-view certificate that
		// is not complete yet or on a gather short of quorum. Its submitter holds this node's
		// receipt and does not send the same registration again while the head stands still
		// (SubmitBondRenewal), so a registration taken off the queue by a failed attempt was held by
		// nobody who could propose it. Seen with one validator of four stopped: each designee in
		// turn spent the only pending renewal on an attempt made a moment before its certificate
		// completed, then had nothing to carry, and no block committed for over four minutes.
		//
		// Of the ones left out, one waits per plot root. That holds for the whole queue, whatever
		// kept them out, so claims on one root cannot fill it.
		embedded := make(map[string]bool, len(b.BondRegs))
		for _, r := range b.BondRegs {
			embedded[string(r.Validator)+string(r.Sig)] = true
		}
		waiting := make(map[ports.Hash]bool, len(fresh))
		kept := fresh[:0]
		for _, pr := range fresh {
			if !embedded[string(pr.R.Validator)+string(pr.R.Sig)] {
				if waiting[pr.R.Root] {
					continue
				}
				waiting[pr.R.Root] = true
			}
			kept = append(kept, pr)
		}
		n.pendingBondRegs = kept
	}
}

// proposeBlockAt is proposeBlock with an optional caller-supplied view (nil ⇒
// derive from the round state, exactly as before).
func (n *Node) proposeBlockAt(b *chain.Block, attesters, broadcast []ports.NodeID, quorum int, view *viewAt, done func(error)) {
	// refused is called when this node's own rules refuse the block. The registrations and entries it
	// carried were each valid alone, and one of them may be what the whole block's rules refuse, so
	// none stays to be folded again at this head. Takedowns go first: whoever asked for one asks
	// again until it commits, and if the fault is elsewhere the next block, made without them,
	// finds it.
	refused := func() {
		if len(b.Revocations) > 0 {
			n.dropTakedowns(b)
			return
		}
		n.dropCommitted(b)
	}
	// `quorum` is the caller's floor only; the gather target is raised to
	// max(caller's floor, Config.Quorum, RequiredQuorum) inside
	// gatherTwoPhase, the one choke point every proposal path shares.
	// Objective fork-choice (F6): a proposer attaches its own live bond
	// registration, so proposing IS registering — an anchor bootstrapping the
	// network records its real bond in its first block, and every validator
	// renews as it proposes. No-op in legacy mode (BondRegs are ignored) and
	// when the node holds no bond.
	//
	// ONLY when a (re)registration is actually due (BondRenewalDue): not yet in the
	// objective set, or past the TTL renewal point. Re-embedding the full space-time
	// proof in EVERY proposal bought nothing (the latest registration already stands)
	// and on a real cross-region network bloated every block past what attestation
	// could carry in time — WEDGING the chain right after the first bond.
	if n.chain.Objective() && n.bond != nil && !n.chain.IsSlashed(n.id) && n.chain.BondRenewalDue(n.id) {
		// The IsSlashed gate: an evicted id's BondRenewalDue is
		// true forever (bonded[id] deleted), and self-embedding a reg the apply
		// path will discard only bloats the block (~120 KB) for nothing.
		if reg, ok := n.ownRegForBlock(b.Prev); ok && n.chain.BondRegSeatable(n.id, reg.Size) {
			b.BondRegs = append(b.BondRegs, reg)
		}
	}
	// A stacked plot's next initialization step (stackedbond.go): proposing carries it, as
	// proposing carries the node's own registration.
	// It is checked as it is folded, as the mempool checks entries: a step this node's own chain
	// refuses would refuse the whole proposal at its local pre-check, every time this node is the
	// designee, so it is left out (ownStepCarried says why and what happens to it) and the block
	// goes out without it.
	if step, ok := n.ownBondInitStep(b.Height); ok && n.ownStepCarried(step, b) {
		b.BondInits = append(b.BondInits, step)
	}
	// And peers' steps: a validator that does not propose yet submits its own (stackedsubmit.go).
	n.foldPeerBondInits(b)
	n.foldPeerBondRegs(b)
	// fold mempool ENTRIES into this block too — the fix's core. Entries
	// are content the single (h, r) designee carries (FIFO, re-validated,
	// under the SEPARATE entry byte budget), so a publish never has to win
	// a proposal race it structurally lost: whichever proposal commits
	// this height — drain sweep, new-view re-proposal, or a direct
	// ProposeEntry — carries the queued entries with it.
	n.foldPendingEntries(b)
	n.foldPendingTakedowns(b)
	// Record any equivocations we detected on-chain, so every replica evicts
	// the culprit from the objective set in lockstep (F2). Drop only records
	// the chain already confirms (IsSlashed); everything else RIDES THIS
	// BLOCK AND STAYS QUEUED until a commit confirms it. pack under
	// chain.SlashesBytesCap — the per-block encoded-BYTE ceiling every
	// replica enforces (validateSlashes). Evidence is now always a FULL body
	// pair, so a backlog of fat proofs can exceed one block; a proposal over
	// the cap would be rejected by every replica while the queue requeued it
	// forever (the doomed-proposal loop). So: embed in arrival order, always
	// at least one, skip what would overflow (a later, smaller proof may
	// still fit), and KEEP the rest queued — the drain proceeds at the cap
	// rate with seniority preserved, the same shape as the bond-reg byte
	// budget above.
	if len(n.pendingSlashes) > 0 {
		var still []chain.Equivocation
		for _, e := range n.pendingSlashes {
			if n.chain.IsSlashed(e.CulpritID()) {
				continue
			}
			// THE DRAIN RE-CHECKS ADMISSIBILITY (M2). Detection and drain are separated in time,
			// and on the LATCH route (Era4ActivationHeight = 0) the era floor at a FIXED height
			// RISES when era4LockedIn latches: evidence admissible when it was queued becomes
			// inadmissible before it is drained, and embedding it makes this node's own P8 reject
			// its own proposal — forever. Proposer POLICY, never validity, exactly like the
			// IsSlashed filter above and the stale-registration drop below: an attester's
			// acceptance rule is untouched, so a mixed swarm cannot fork on it. A dropped proof
			// costs a declined slash; an embedded one costs this node its proposer role
			// permanently. Release the on-chain latch so a later, admissible proof for the same
			// culprit can still be queued.
			//
			// VACUOUS ON THE RC ROUTE, and that is said rather than assumed: with
			// Era4ActivationHeight = 1 the floor is a genesis constant, so MintVersion is
			// time-invariant and admissible-at-detection implies admissible-at-drain. The guard is
			// built anyway because the latch route is still reachable by configuration, and "it
			// cannot happen on our genesis" is not a property of the code.
			if err := chain.CheckEquivocation(&e, n.chainID(), n.eraFloor()); err != nil {
				delete(n.slashQueued, e.CulpritID())
				n.logf(ports.LogWarn, "dropping queued equivocation proof that is no longer admissible at this height", "culprit", e.CulpritID(), "height", e.A.Height, "err", err)
				continue
			}
			// THE CULPRIT'S STANDING MOVES TOO. A strict chain refuses evidence against an identity
			// that is not a qualified validator, and a culprit qualified when the proof was queued
			// stops being one when its bond lapses or the validator set turns over. One such proof
			// refused every block this node proposed until it restarted, and the culprit can send it
			// to every anchor. Dropped, it can be queued again if the culprit bonds again.
			if !n.chain.SlashAdmissible(e) {
				delete(n.slashQueued, e.CulpritID())
				n.logf(ports.LogInfo, "dropping queued slash proof this chain now refuses", "culprit", e.CulpritID())
				continue
			}
			if chain.SlashesEncodedSize([]chain.Equivocation{e}) > chain.SlashesBytesCap {
				// Can never commit anywhere (see slashEquivocators): DROP, never embed —
				// embedding it would doom this and every later proposal by this node.
				// Release the on-chain latch so a later, smaller proof can be queued.
				delete(n.slashQueued, e.CulpritID())
				n.logf(ports.LogWarn, "dropping queued equivocation proof over SlashesBytesCap", "culprit", e.CulpritID(), "height", e.A.Height)
				continue
			}
			still = append(still, e)
			if len(b.Slashes) > 0 && chain.SlashesEncodedSize(append(b.Slashes[:len(b.Slashes):len(b.Slashes)], e)) > chain.SlashesBytesCap {
				continue // carried to a later block
			}
			b.Slashes = append(b.Slashes, e)
		}
		n.pendingSlashes = still
	}
	// the maintainers' version-floor advisory, if one is owed to the chain (versionfloor.go).
	n.foldAdvisory(b)
	// fold this node's staged per-epoch demand-issuer key commitments in. v5-ONLY —
	// the era-3 leaf set does not commit this keyspace, so a v4 block carrying one
	// is REJECTED (chain.validateIssuerKeys); staging them below the era-4 boundary
	// would make our own proposal invalid. Registrations RIDE AND STAY QUEUED until
	// the chain confirms the commitment, the same discipline
	// pendingSlashes uses: a commitment whose carrier proposal failed to gather
	// quorum must not be silently lost, or the issuer's keys stay unresolvable
	// forever.
	if len(n.pendingIssuerKeys) > 0 && n.chain.MintVersion(b.Height) >= chain.BlockVersionWitnessable {
		var still []chain.IssuerKeyReg
		blockEpoch := n.chain.BlockEpoch(b.Height)
		for _, r := range n.pendingIssuerKeys {
			if _, committed := n.chain.IssuerKeyCommitment(r.IssuerID(), r.Epoch); committed {
				continue // already bound; append-only, never re-submit
			}
			// STALE REGISTRATION → DROP IT. validateIssuerKeys REJECTS a
			// backdated registration — that rule is correct, since
			// committing key_E after epoch E has run is the equivocation
			// move. But a staged reg that missed its own epoch (the node was
			// not the designee inside its boot epoch, or it booted before
			// the era-4 flip, or it restarted late in an epoch) used to RIDE
			// AND STAY QUEUED, so every later proposal failed this node's
			// OWN local pre-check with ErrIssuerKeyEpoch — a permanent,
			// restart-only proposer mute. Drop it here instead and let the
			// rotation schedule re-stage a registration for an epoch that is
			// still registrable. Proposer POLICY, never validity: an
			// attester's acceptance rule is untouched, so a mixed swarm
			// cannot fork on it (the same shape as the IsSlashed filter on
			// pending bond regs).
			if r.Epoch < blockEpoch {
				continue
			}
			// C2, the proposer self-wedge: validateIssuerKeys reads the bond ledger
			// PRE-apply, so folding a registration into the very block that first
			// records its issuer's bond fails our own local pre-check below — and the
			// registration stays queued, so every later proposal fails the same way.
			// DEFER instead: keep it staged and fold it once the bond is committed.
			// Proposer POLICY only (IssuerKeyRegAdmissible mirrors the validity clause
			// but decides nothing) — an attester still accepts a block carrying a reg
			// we deferred, so a mixed swarm cannot fork on it.
			if !n.chain.IssuerKeyRegAdmissible(r.IssuerID()) {
				still = append(still, r)
				continue
			}
			b.IssuerKeys = append(b.IssuerKeys, r)
			still = append(still, r)
		}
		n.pendingIssuerKeys = still
	}
	// fold PEER-submitted registrations, after our own, under the same v5 era gate. A
	// peer reg RIDES AND STAYS QUEUED until the chain confirms its commitment (the
	// carrier proposal may fail quorum), then drops; one that is no longer in-window,
	// is slashed, or is no longer admissible is DROPPED — never deferred (the
	// defer above is for our OWN self-wedge; a peer resubmits
	// next sweep, and deferral would be unbounded retention). Proposer POLICY only: an
	// attester's acceptance rule is untouched.
	if len(n.pendingPeerIssuerKeys) > 0 && n.chain.MintVersion(b.Height) >= chain.BlockVersionWitnessable {
		blockEpoch := n.chain.BlockEpoch(b.Height)
		kept := n.pendingPeerIssuerKeys[:0:0]
		for _, r := range n.pendingPeerIssuerKeys {
			iid := r.IssuerID()
			if _, committed := n.chain.IssuerKeyCommitment(iid, r.Epoch); committed {
				continue
			}
			if r.Epoch < blockEpoch || r.Epoch > blockEpoch+chain.IssuerKeyPrePublish || n.chain.IsSlashed(iid) || !n.chain.IssuerKeyRegAdmissible(iid) {
				continue // drop, never defer
			}
			b.IssuerKeys = append(b.IssuerKeys, r)
			kept = append(kept, r)
		}
		n.pendingPeerIssuerKeys = kept
	}
	// Publish-key registrations: our own and peers', each admissible at this height (publishkeys.go).
	b.PublishKeys = n.publishKeysForBlock(b.Height)
	// Mint-flip (era-3 build step 2c, extended for era-4 step 4d): at/above the era-4
	// activation boundary the chain mints v5 with populated committed roots (the era-3
	// leaves PLUS the maintenance-spine keyspaces); at/above the era-3 boundary, v4; below
	// both, v2 (the two-phase-certificate era). The chain owns the activation state,
	// so ask it — MintVersion(height) is a pure function of committed history, identical on
	// every honest proposer at this head (I5). PopulateEra{3,4}Roots runs AFTER all
	// apply-affecting content (BondRegs, entries, slashes) is folded in above, so the roots
	// cover the block as it will actually commit (post-apply state). era-4 is checked first
	// (MintVersion returns v5 only where v4 also holds, H_era4 >= H_era3). Below both
	// boundaries the path is byte-for-byte the old v2 behavior.
	// The empty-block rule is ValidateProposal's, but
	// checking it here — after every fold, BEFORE the era root population (the floor-box
	// SMT path) and the signature — makes a workless attempt cost nothing; the as-built
	// first cut paid PopulateEra4Roots + Sign ~40 times in one round on a designee whose
	// forward had not landed. Same predicate as chain.go "chain: empty block".
	// The init-challenge beacon's fields, after every other fold: whether a block with nothing
	// else is work depends on them (chain beacon.go).
	n.foldBeacon(b)
	// The committed roots read who proposes (the beacon writes the proposer's onion), so the
	// proposer is set before they are populated; Sign sets the same key again.
	b.Proposer = append([]byte(nil), n.signer.Public()...)
	if n.chain.EmptyBlockRefused(b) {
		done(fmt.Errorf("propose: nothing to carry (empty block — waiting for forwarded or submitted work)"))
		return
	}
	if mv := n.chain.MintVersion(b.Height); mv >= chain.BlockVersionWitnessable {
		// era-4 (v5) ATTESTATION CARRIER. Attach the PARENT's
		// precommits BEFORE populating the roots: the carrier is folded into Hash
		// and it is the v5 validatorsSeen transition input, so the roots must cover
		// it and the Sign below must sign it. That IS the fix — the proposer holds
		// these bytes before it gathers, so the root it signs is the root the block
		// commits, and a certificate that would seat a new attester no longer makes
		// its own block invalid.
		//
		// THE DISCRETION IS UNENFORCEABLE: "carry everything you hold" cannot be a validity rule,
		// because no replica can know what this proposer held. It is DOWNWARD-ONLY — signatures are
		// genuine and unforgeable, so a proposer can DELAY a seating by omitting a signer but can
		// never FORGE one, and an under-carrying proposer harms only its own fork.
		//
		// WHAT THIS ACTUALLY CARRIES, precisely: the PARENT'S STORED
		// CERTIFICATE, which is the FIRST-TO-QUORUM PREFIX, not "everything this node holds".
		// finishPC snapshots pcs when the predicate holds and discards every later reply
		// (see the gather loop below). So this is honest-maximal for a proposer that did NOT itself
		// gather the parent, and it UNDER-CARRIES for a node proposing consecutive heights — an
		// HONEST proposer can therefore also delay a seating, not only a malicious one. A slow
		// attester is seated once it makes a first-to-quorum prefix at some height: a latency
		// condition, not a permanent ceiling. See Chain.HeadCarrier.
		b.LastCommit = n.chain.HeadCarrier()
		if err := n.chain.PopulateEra4Roots(b); err != nil {
			refused()
			done(fmt.Errorf("propose: era-4 root population: %w", err))
			return
		}
	} else if mv >= chain.BlockVersionStateRoot {
		if err := n.chain.PopulateEra3Roots(b); err != nil {
			refused()
			done(fmt.Errorf("propose: era-3 root population: %w", err))
			return
		}
	} else {
		b.Version = chain.BlockVersionRounds // era 2: minted blocks carry two-phase certificates
	}
	if !chain.CarriesTakedownAuthority(b) {
		b.TakedownAuths = nil // an older era's takedowns are bare, under its frozen rules
	}
	chain.Sign(b, n.signer)
	if err := n.chain.ValidateProposal(b); err != nil {
		refused()
		done(fmt.Errorf("propose: local pre-check: %w", err))
		return
	}
	// The round this proposal runs at, with its new-view certificate for any
	// round > 0: the caller's certificate when supplied (the designee's),
	// else this node's round state (assembled by recordRoundChange; a
	// proposer cannot invent a round — attesters verify the certificate).
	rs := n.roundsFor()
	round := uint64(0)
	var newView [][]byte
	if view != nil {
		round, newView = view.Round, view.NewView
	} else if b.Height == rs.Height {
		round = rs.Round
		if round > 0 {
			for _, r := range rs.Changes[round] {
				newView = append(newView, r)
			}
		}
	}
	if round > 0 {
		// The forced-value rule binds US too: if the certificate carries a
		// lock for a different value, this fresh proposal must yield (the
		// caller's work stays pending; the locked value is re-proposed by
		// proposeAtNewView).
		if forced, err := n.newViewFor(b.Height, round, newView); err != nil {
			done(fmt.Errorf("propose height %d round %d: new-view certificate not ready: %w", b.Height, round, err))
			return
		} else if forced != nil && forced.Hash != b.Hash() {
			done(fmt.Errorf("propose height %d round %d: the new-view carries a lock for a different value — re-propose that ", b.Height, round))
			return
		}
	}
	n.gatherTwoPhase(b, attesters, broadcast, quorum, round, newView, nil, done)
}

// gatherTwoPhase runs the two-phase gather for b at (b.Height, round):
// prepare quorum → prepare-QC → lock (durable) → precommit quorum → commit +
// broadcast. b may be this node's own freshly-signed proposal OR a FORCED
// re-proposal from a new-view certificate — a re-proposed block keeps its
// ORIGINAL author (re-signing would change the hash and orphan the lock).
// The gatherer always contributes its own prepare/precommit: as an attester
// they count like any other's; as the AUTHOR they count toward nothing
// (validation counts the proposer by authorship) but are REQUIRED evidence —
// the round-scoped self-prepare is what makes a double-proposal at one (h, r)
// slashable (chain.requireProposerPrepare). `carried` is the forced lock's
// prepare-QC on a re-proposal (nil otherwise): the absent original author's
// self-prepare is lifted from it into the fresh certificate, still valid at
// its lower round (the hash excludes the round; the author is exempt from the
// round-exactness rule).
func (n *Node) gatherTwoPhase(b *chain.Block, attesters, broadcast []ports.NodeID, quorum int, round uint64, newView [][]byte, carried []chain.Attestation, done func(error)) {
	// THE GATHER TARGET, raised HERE and nowhere else: max(caller's floor,
	// Config.Quorum, RequiredQuorum) on EVERY proposal path — Quorum stays a
	// proposer-side gather target. Four paths reach
	// this function: client publish (chainhost → ProposeEntry →
	// proposeBlockAt, passing the operator's -quorum), the bond-reg drain
	// (maybeProposeBondDrain → proposeBlock, 0), the new-view FRESH leg
	// (proposeAtNewView → proposeBlockAt, 0) and the new-view FORCED leg
	// (proposeAtNewView → here directly, 0 — the re-proposal of a locked
	// value, the path a view change exists for). Before direction (1) the
	// 0-passers picked Config.Quorum up through RequiredQuorum's max; with
	// the local floor out of the validity rule the raise must live at the
	// choke point all four share, or the target is path-dependent and an
	// un-upgraded
	// -quorum 3 peer (old rule: max(3, bft) = 3) refuses a 2-attestation block —
	// The strand via version skew, the forced leg.
	// RequiredQuorum: what ValidateCommit will demand —
	// under-gathering would just fail our own Append; redundant for
	// validity (supportMet enforces it) but it keeps the NO-QUORUM
	// error and the gather logs truthful.
	if q := n.chain.ConfigQuorum(); q > quorum {
		quorum = q
	}
	// The operator's floor is node policy (chain.GatherFloor): dropped in a mature epoch, where the
	// frozen-weight rule is the bar, and capped before the hand-off at what the governing set can
	// supply. RequiredQuorum below is validity and is never capped.
	quorum = n.chain.GatherFloor(quorum, b.Height, b.ProposerID())
	if req := n.chain.RequiredQuorum(); req > quorum {
		quorum = req
	}
	// THE PRODUCER SCREEN (step 1): one screen, both closures.
	//
	// `attesters` is the caller's list. On the round-machinery paths
	// (proposeAtNewView, maybeProposeBondDrain) it is already filtered by
	// AttesterEligibleAt; on the CLIENT-PUBLISH path (ProposeEntry /
	// ProposeRevocation, via chainhost.Host.Attesters) it is the `-attesters`
	// flag, UNFILTERED — and every peer in it replies, because the
	// MsgProposeBlock arm attests for anyone whose block passes
	// ValidateProposal with no test of the REPLIER's own qualification. So
	// the shipped honest maximum for len(env.QC) was `2 + |-attesters|`: a
	// consensus-adjacent quantity that is a function of LOCAL CONFIG rather
	// than of the chain (the class, canon rule 8), which blocks any wire
	// bound expressed over committed quantities. Under this screen it is `2 +
	// |Q(h)|`, and GoverningSetCap dominates |Q(h)| in every objective
	// branch.
	//
	// It removes NOTHING an honest gather needed, and the argument is an
	// identity rather than an estimate: the predicate, the height and the node
	// are the SAME ones this gather's own stop condition uses. supportMet ->
	// SupportMeetsQuorum skips every id failing attesterQualifiedAt(id,
	// b.Height), and collectQuorumSigs applies that identical test at Append. A
	// peer removed here could never have moved supportMet, and supportMet is the
	// conjunct that decides completion.
	//
	// OBJECTIVE-GUARDED for the same reason the receive-side screen is: in a
	// trusted/demo posture attesterQualifiedAt is `rep >= MinAttesterRep`,
	// which an honest fresh peer fails. Note that GoverningSetCap is 0 in
	// that posture; this screen never reads it — it reads the predicate the
	// cap is an upper bound OF — so the zero is not a hazard here. An
	// objective chain with no anchors and no bonds does screen every peer
	// away, and loses nothing: with |Q| = 0 the gather cannot satisfy
	// supportMet today either.
	if n.chain.Objective() {
		screened := make([]ports.NodeID, 0, len(attesters)) // never mutate the caller's slice: chainhost.Host.Attesters is shared config
		for _, v := range attesters {
			if v == n.id || n.chain.AttesterEligibleAt(v, b.Height) {
				screened = append(screened, v)
			}
		}
		if len(screened) != len(attesters) {
			n.logf(ports.LogDebug, "gather: solicitation set screened to the governing set",
				"height", b.Height, "round", round, "asked", len(attesters), "governing", len(screened))
		}
		attesters = screened
	}
	// Never sign twice in a slot: our PREPARE enters the same
	// never-sign-twice ledger as any attestation, durable BEFORE
	// anything is released — whether or not it ever commits. A
	// different block at a HIGHER round stays signable: that is the
	// liveness escape the height-only mark lacked.
	if !n.signAllowedAt(b.Height, round, chain.PhasePrepare, b.Hash()) {
		done(fmt.Errorf("propose height %d round %d: already signed a different block in this slot (never-sign-twice,)", b.Height, round))
		return
	}
	if !n.recordSign(b.Height, round, chain.PhasePrepare, b.Hash()) {
		done(fmt.Errorf("propose height %d: sign-mark could not be persisted — refusing to sign (Q1b)", b.Height))
		return
	}
	n.logf(ports.LogDebug, "propose: signed own proposal", "height", b.Height, "round", round, "hash", b.Hash(), "entries", len(b.Entries))
	raw := chain.Encode(b)
	envRaw, err := cbor.Marshal(proposeEnv{Raw: raw, Round: round, NewView: newView})
	if err != nil {
		done(fmt.Errorf("propose: encode envelope: %w", err))
		return
	}
	// THE SAME BLOCK WITH THE HEAVY PROOFS LEFT OUT, for peers that already hold
	// them. Prune drops BondReg.Answer and keeps the AnswerDigest the v5 preimage
	// folds in its place, so this block HASHES IDENTICALLY to the one above: every
	// attester signs the same hash whichever form it was sent, and nothing about the
	// committed bytes, the validity rule or fork-choice changes. It is transport.
	//
	// Encoded ONCE rather than per peer. The choice below is per peer; the two
	// encodings are not.
	//
	// NOT WHEN THE BLOCK CARRIES A LAYER PROOF. Prune sheds a stacked bond's initialization proofs as
	// well, and a receiver refills only registration proofs (reconstructShedProofs), so it judged such
	// a block "pruned" and refused it: the chain stalled on the first block that carried a peer's
	// initialization step beside a relayed registration. Carried whole, it is judged whole.
	var shedEnv []byte
	if len(b.BondRegs) > 0 && b.Version >= chain.BlockVersionWitnessable && !carriesLayerProof(b) {
		shed := b.Prune()
		if se, serr := cbor.Marshal(proposeEnv{Raw: chain.Encode(&shed), Round: round, NewView: newView}); serr == nil {
			shedEnv = se
		}
	}
	n.logf(ports.LogDebug, "gather: starting (two-phase)", "height", b.Height, "round", round, "bytes", len(raw), "regs", len(b.BondRegs), "quorum", quorum, "attesters", len(attesters))

	// supportMet: would this coalition commit? The count floor is the
	// caller's `quorum`; the chain adds the regime gates (anchor majority /
	// mature >⅔ weight) directly — identical for BOTH phases (POL threshold
	// = commit threshold).
	supportMet := func(atts []chain.Attestation) bool {
		ids := make([]ports.NodeID, 0, len(atts))
		for _, a := range atts {
			ids = append(ids, a.AttesterID())
		}
		// Counted around the block's AUTHOR (which may not be this node on a
		// new-view re-proposal) — mirrors ValidateCommit exactly.
		return n.chain.SupportMeetsQuorum(b.ProposerID(), ids, b.Height)
	}
	// counted: the caller's `quorum` floor is a NON-AUTHOR attestation
	// count (the proposer is counted by authorship, never by signature —
	// the arithmetic), so the author's own required self-signatures in
	// the certificate must not satisfy it. Mirrors collectQuorumSigs's
	// proposer-skip exactly.
	counted := func(atts []chain.Attestation) int {
		nc := 0
		for _, a := range atts {
			if a.AttesterID() != b.ProposerID() {
				nc++
			}
		}
		return nc
	}

	// THE PRECOMMIT LEG: runs once the prepare-QC is assembled and
	// locked. the collection is CONCURRENT — the prepare-QC is
	// broadcast to every attester at once and replies are collected
	// until the quorum predicate holds. Gather latency = the slowest
	// NEEDED (live) replier; an unreachable member's transport timeout
	// fires off the critical path (the sequential ask-chain paid every
	// dead peer's full retry budget before asking the next — ~34s each
	// in the field, the 10a stall's mechanism). Safe because no
	// property is order-sensitive: there is ONE gatherer per proposal,
	// the QC is carried in the block (never re-derived), and the stop
	// predicate below is the SAME arithmetic ValidateCommit demands.
	gatherPrecommits := func(qc []chain.Attestation) {
		qcRaw, err := cbor.Marshal(prepareQCEnv{Raw: raw, Round: round, QC: qc})
		if err != nil {
			done(fmt.Errorf("propose: encode prepare-QC: %w", err))
			return
		}
		// AND AGAIN FOR THE PRECOMMIT LEG, where the evidence is stronger than any
		// receipt. The prepare-QC carries the WHOLE BLOCK a second time, so without
		// this the heavy proof crosses to every attester TWICE per round and shedding
		// only the proposal halves a cost that is paid twice.
		//
		// A peer named in this QC PREPARED on this block: it received it, validated
		// it, and signed its hash. It cannot have done that without holding the proof
		// — reconstruction restores the committed bytes before anything validates, so
		// a prepare is proof of possession in a way an ack is not. Every other peer
		// gets the block carried, as before.
		var shedQCRaw []byte
		prepared := make(map[ports.NodeID]bool, len(qc))
		for _, a := range qc {
			prepared[a.AttesterID()] = true
		}
		if shedEnv != nil {
			shedBlk := b.Prune()
			if sq, sqerr := cbor.Marshal(prepareQCEnv{Raw: chain.Encode(&shedBlk), Round: round, QC: qc}); sqerr == nil {
				shedQCRaw = sq
			}
		}
		// Our own precommit ALWAYS — as attester it counts; as author it is
		// count-neutral extra evidence (mark already durable: adoptLock /
		// recordSign ran before gatherPrecommits was entered).
		pcs := []chain.Attestation{chain.AttestAt(b, n.signer, round, chain.PhasePrecommit, n.chainID())}
		finishedPC := false
		outstanding := 0
		sending := true
		finishPC := func() {
			if finishedPC {
				return
			}
			if counted(pcs) >= quorum && supportMet(pcs) {
				finishedPC = true
				b.CommitRound = round
				b.PrepareQC = chain.DedupAttestations(qc)
				// COPY at capture: replies landing after completion must never
				// mutate a committed certificate's backing array. One entry per signer, so a
				// retried reply never puts a signer in twice (a strict network refuses that).
				b.Atts = chain.DedupAttestations(pcs)
				// The wire votes are inline; the block carries each in the form its validation
				// demands: by id for a signer in the frozen key set, inline otherwise.
				n.chain.CanonicalCertificate(b)
				if err := n.chain.Append(*b); err != nil {
					done(fmt.Errorf("propose: commit rejected by own replica: %w", err))
					return
				}
				n.dropCommitted(b)
				n.Stats.BlocksCommitted++
				n.releaseDrainAt(b.Height)
				n.logf(ports.LogInfo, "block committed", "height", b.Height, "round", round, "entries", len(b.Entries), "regs", len(b.BondRegs), "attestations", len(b.Atts), "via", "proposal")
				if n.onCommit != nil {
					n.onCommit(*b)
				}
				n.pruneOnCommit() // shed heavy proofs below the horizon
				n.honourTakedowns()
				n.offerStackedStep()
				n.retainWitnessHead()
				n.broadcastCommit(b, broadcast, func() { done(nil) })
				n.offerProposal()
				return
			}
			if outstanding == 0 && !sending {
				finishedPC = true
				n.logf(ports.LogDebug, "gather: NO PRECOMMIT QUORUM", "height", b.Height, "round", round, "gathered", counted(pcs), "needed", quorum)
				done(fmt.Errorf("propose height %d round %d: %w: %d precommits of %d gathered",
					b.Height, round, chain.ErrNoQuorum, counted(pcs), quorum))
				return
			}
		}
		for _, v := range attesters {
			if v == n.id {
				continue
			}
			v := v
			outstanding++
			qcPayload := qcRaw
			qcShed, qcWhy := false, carryNoDigestForm
			if shedQCRaw != nil {
				if qcShed, qcWhy = n.shedQCLegFor(v, b, prepared); qcShed {
					qcPayload = shedQCRaw
				}
			}
			n.noteGatherLeg(qcShed, qcWhy)
			n.logf(ports.LogDebug, "gather: requesting precommit", "to", v, "height", b.Height, "round", round, "bytes", len(qcPayload), "digest-relayed", qcShed, "carry-reason", qcWhy.String())
			n.request(v, ports.Message{Kind: ports.MsgPrepareQC, Data: qcPayload},
				func(resp ports.Message, err error) {
					outstanding--
					if finishedPC {
						return
					}
					switch {
					case err != nil:
						n.logf(ports.LogDebug, "gather: precommit request FAILED", "to", v, "height", b.Height, "err", err)
					case resp.NeedBody && qcShed:
						// It prepared and then could not reconstruct — its queue turned
						// over between the two legs. Re-send this leg carrying the block.
						n.Stats.DigestRelayResends++
						n.logf(ports.LogInfo, "gather: peer could not reconstruct a digest-relayed prepare-QC — re-sending with the proofs carried",
							"to", v, "height", b.Height, "round", round)
						outstanding++
						n.request(v, ports.Message{Kind: ports.MsgPrepareQC, Data: qcRaw},
							func(resp2 ports.Message, err2 error) {
								outstanding--
								if finishedPC {
									return
								}
								if err2 == nil && resp2.OK {
									if att, aerr := attDecode(resp2.Data); aerr == nil {
										pcs = append(pcs, att)
									}
								}
								finishPC()
							})
						return
					case !resp.OK:
						n.logf(ports.LogDebug, "gather: precommit REFUSED", "to", v, "height", b.Height)
					default:
						if att, aerr := attDecode(resp.Data); aerr == nil {
							pcs = append(pcs, att)
						}
					}
					finishPC()
				})
		}
		sending = false
		finishPC()
	}

	// THE PREPARE LEG: gather prepare signatures to the quorum, assemble the
	// prepare-QC, LOCK on it (durable — the lock is what a round-change
	// carries), then run the precommit phase. The gatherer's own prepare goes
	// in first (recorded above); on a forced re-proposal the ORIGINAL author's
	// self-prepare is lifted from the carried lock QC so the fresh certificate
	// keeps satisfying requireProposerPrepare (the author may be down — the
	// reason the view changed).
	atts := []chain.Attestation{chain.AttestAt(b, n.signer, round, chain.PhasePrepare, n.chainID())}
	if n.id != b.ProposerID() {
		// The carried self-prepare is in the WIRE FORM of the block's own era (era 4 renames the
		// two steps to PhasePrepareV5 / PhasePrecommitV5). Matching the canonical constant here
		// would silently find nothing on a v5 re-proposal, drop the author's self-prepare from
		// the fresh certificate and fail requireProposerPrepare at commit.
		wantPrep := chain.AttPhase(b.Version, chain.PhasePrepare)
		for _, a := range carried {
			if a.Phase == wantPrep && a.AttesterID() == b.ProposerID() {
				atts = append(atts, a)
				break
			}
		}
	}
	finishedPrep := false
	outstandingPrep := 0
	sendingPrep := true
	finishPrep := func() {
		if finishedPrep {
			return
		}
		if counted(atts) >= quorum && supportMet(atts) {
			finishedPrep = true
			// COPY at capture: late replies must never mutate the QC.
			qc := append([]chain.Attestation(nil), atts...)
			if b.Height == n.roundsFor().Height {
				if !n.adoptLock(n.roundsFor(), b, round, qc, raw) {
					done(fmt.Errorf("propose height %d: lock could not be persisted — refusing to precommit ", b.Height))
					return
				}
			} else if !n.recordSign(b.Height, round, chain.PhasePrecommit, b.Hash()) {
				done(fmt.Errorf("propose height %d: sign-mark could not be persisted (Q1b)", b.Height))
				return
			}
			n.logf(ports.LogDebug, "gather: prepare-QC assembled — LOCKED", "height", b.Height, "round", round, "prepares", len(qc))
			gatherPrecommits(qc)
			return
		}
		if outstandingPrep == 0 && !sendingPrep {
			finishedPrep = true
			n.logf(ports.LogDebug, "gather: NO PREPARE QUORUM", "height", b.Height, "round", round, "bytes", len(raw), "gathered", counted(atts), "needed", quorum)
			done(fmt.Errorf("propose height %d round %d: %w: %d prepares of %d gathered",
				b.Height, round, chain.ErrNoQuorum, counted(atts), quorum))
			return
		}
	}
	for _, v := range attesters {
		if v == n.id {
			continue
		}
		v := v
		outstandingPrep++
		// Relay by digest only where there is a RECEIPT that this peer holds the
		// proofs; everyone else is sent them carried, exactly as before.
		payload, shed := envRaw, false
		can, why := n.peerCanReconstruct(v, b)
		if shedEnv != nil && can {
			payload, shed = shedEnv, true
		} else if shedEnv == nil {
			why = carryNoDigestForm
		}
		n.noteGatherLeg(shed, why)
		n.logf(ports.LogDebug, "gather: requesting prepare", "to", v, "height", b.Height, "round", round, "bytes", len(payload), "digest-relayed", shed, "carry-reason", why.String(), "have", counted(atts), "need", quorum)
		n.request(v, ports.Message{Kind: ports.MsgProposeBlock, Data: payload},
			func(resp ports.Message, err error) {
				outstandingPrep--
				if finishedPrep {
					return
				}
				switch {
				case err != nil:
					n.logf(ports.LogDebug, "gather: prepare request FAILED", "to", v, "height", b.Height, "err", err)
				case resp.NeedBody && shed:
					// The receipt was stale: this peer no longer holds what it
					// acknowledged. Re-send the same block CARRYING the proofs, to
					// this one peer, and stop shedding for it until it acknowledges
					// again. One round trip on a miss, which the measurement priced
					// as worse than carrying — which is why it is a recovery and
					// never the plan.
					//
					// THE COUNTER HAND-OFF RESTS ON B2, so say so. This callback has
					// already decremented outstandingPrep; the increment below
					// re-arms it for the replacement request, and the `return` skips
					// the trailing finishPrep() because the inner callback owns it.
					// Between that decrement and this increment the count is one
					// low, and a finishPrep() from another peer observing zero there
					// would declare NO PREPARE QUORUM on a round still in flight.
					// Nothing can observe it: node logic runs on ONE serialized loop
					// with no goroutines (B2), so no other callback interleaves
					// between two statements here. If that ever stops being true
					// this hand-off is the first thing that breaks, and it will
					// break as a spurious no-quorum rather than as a crash.
					delete(n.ownRegAcks, v)
					n.Stats.DigestRelayResends++
					n.logf(ports.LogInfo, "gather: peer could not reconstruct a digest-relayed proposal — re-sending with the proofs carried",
						"to", v, "height", b.Height, "round", round)
					outstandingPrep++
					n.request(v, ports.Message{Kind: ports.MsgProposeBlock, Data: envRaw},
						func(resp2 ports.Message, err2 error) {
							outstandingPrep--
							if finishedPrep {
								return
							}
							if err2 == nil && resp2.OK {
								if att, aerr := attDecode(resp2.Data); aerr == nil {
									atts = append(atts, att)
								}
							}
							finishPrep()
						})
					return
				case !resp.OK:
					n.logf(ports.LogDebug, "gather: prepare REFUSED", "to", v, "height", b.Height)
				default:
					if att, aerr := attDecode(resp.Data); aerr == nil {
						atts = append(atts, att)
						n.logf(ports.LogDebug, "gather: prepare collected", "from", v, "height", b.Height, "have", counted(atts), "need", quorum)
					} else {
						n.logf(ports.LogDebug, "gather: prepare DECODE failed", "from", v, "height", b.Height, "err", aerr)
					}
				}
				finishPrep()
			})
	}
	sendingPrep = false
	finishPrep()
}

// proposeAtNewView is the view-change proposal path: fired by
// recordRoundChange when this node is the designated proposer for (height,
// round) and the round-change quorum is assembled. Re-proposes the FORCED
// value (the certificate's highest carried lock — keeping its ORIGINAL author,
// straight into the two-phase gather) if any; otherwise a fresh drain proposal
// for the pending queue via proposeBlock. Attesters re-verify the same
// certificate, so an equivocating designated proposer gains nothing.
func (n *Node) proposeAtNewView(rs *heightRounds, round uint64, newView [][]byte, forced *nodeLock) bool {
	if n.bondDrainInFlight {
		return false // one proposal in flight at a time; the next arrival or sweep retries
	}
	peers := n.syncTargets()
	attesters := make([]ports.NodeID, 0, len(peers))
	for _, p := range peers {
		if n.chain.AttesterEligibleAt(p, rs.Height) {
			attesters = append(attesters, p)
		}
	}
	if g := n.chain.GovernedEpochMembers(n.chainNext()); len(g) > 0 {
		n.logf(ports.LogDebug, "propose: attester selection", "syncTargets", len(peers), "eligible", len(attesters), "governed", len(g))
	}
	if len(attesters) == 0 {
		return false
	}
	seq := n.startDrain(rs.Height)
	fin := func(err error) {
		n.endDrain(seq)
		if err != nil {
			n.logf(ports.LogDebug, "new-view proposal not committed", "height", rs.Height, "round", round, "err", err)
		}
	}
	n.logf(ports.LogInfo, "new-view proposal (view-change)", "height", rs.Height, "round", round, "forced", forced != nil)
	if forced != nil {
		lb, err := chain.DecodeIngress(forced.Block)
		if err != nil {
			fin(err)
			return true
		}
		// A lock holds the bytes the wire delivered, and a prepare-QC relayed by digest
		// delivered the block with its bond proofs shed. Put them back before gathering,
		// as the prepare and precommit handlers do before they judge a block: the gather
		// decides per peer what to shed from the FULL block, and this node's own commit
		// of a shed block is refused at the trust floor. A designee that cannot rebuild
		// the proofs declines the round instead of gathering on a block it can never
		// commit, and the round times out to the next designee.
		if !n.reconstructShedProofs(lb) {
			fin(fmt.Errorf("locked block at height %d relayed by digest could not be reconstructed — declining to re-propose", lb.Height))
			return true
		}
		n.gatherTwoPhase(lb, attesters, peers, 0, round, newView, forced.QC, fin)
		return true
	}
	prevHead, height := n.chain.Head()
	if height != rs.Height {
		fin(nil)
		return false
	}
	// The fresh proposal runs at the CERTIFICATE's round with the
	// certificate we were handed — never at a round re-derived from local
	// state (the forced leg above already passed them through).
	n.proposeBlockAt(&chain.Block{Version: chain.BlockVersionRounds, Height: height, Prev: prevHead}, attesters, peers, 0, &viewAt{Round: round, NewView: newView}, fin)
	return true
}

// broadcastCommit sends a committed block to every validator at once and calls done
// when each has answered or timed out. Sent one after another, the last validator
// heard of the commit a round trip per peer late, and a dead peer held back every
// peer after it for its full request deadline; until a validator hears of the commit
// it cannot judge the next height's proposal.
func (n *Node) broadcastCommit(b *chain.Block, validators []ports.NodeID, done func()) {
	raw := chain.Encode(b)
	pending := 0
	for _, v := range validators {
		if v != n.id {
			pending++
		}
	}
	if pending == 0 {
		done()
		return
	}
	for _, v := range validators {
		if v == n.id {
			continue
		}
		n.request(v, ports.Message{Kind: ports.MsgCommitBlock, Data: raw}, func(ports.Message, error) {
			if pending--; pending == 0 {
				done()
			}
		})
	}
}

// slashEquivocators finds validators who signed a different block at the same
// height across two competing histories and slashes each in the local ledger —
// a proven double-sign costs standing. Called on DETECTION (every fetched
// peer chain vs the local one), not only on adoption, so a double-sign
// onto a losing fork is caught too. The evidence is self-verifying
// (chain.VerifyEquivocation, inside FindEquivocations), so this cannot be
// triggered by an honest validator signing sequential heights. On-chain
// inclusion so every replica evicts in lockstep is the recorded follow-up (the
// pendingSlashes queue); here each validator acts on what it sees.
// chainID is this node's NETWORK IDENTITY — the genesis block's hash, which the era-4 consensus
// preimage binds (chain.ChainID). The ZERO hash when this node holds no chain at all; that is the
// SAFE direction in both roles, because verifyAtt refuses every era-4 signature form under a zero
// chain id, so a chainless node convicts nobody on era-4 evidence and mints no era-4 signature a
// peer would accept. A chainless node cannot know which network it is on, and guessing is the one
// thing it must not do.
func (n *Node) chainID() ports.Hash {
	if n.chain == nil {
		return ports.Hash{}
	}
	return n.chain.ChainID()
}

// eraFloor is this node's chain-derived ERA FLOOR — the minimum evidence form admissible at a
// given height (chain.EraFloor, i.e. MintVersion). NIL when this node holds no chain, which
// chain.CheckEquivocation treats as a REFUSAL, and that is the same safe direction chainID takes
// with its zero hash: a node that cannot know which network it is on convicts nobody. Detection
// must use exactly what the write path uses, or this node queues evidence its own
// v5ValidateSlashes rejects and every later proposal it makes is invalid.
func (n *Node) eraFloor() chain.EraFloor {
	if n.chain == nil {
		return nil
	}
	return n.chain.EraFloor()
}

// queueSlash queues one verified slash proof for on-chain recording, once per culprit,
// unless the culprit is already slashed or the proof alone exceeds SlashesBytesCap (it
// could never commit, and queuing it would make every later proposal invalid). The
// caller has verified e.
func (n *Node) queueSlash(e chain.Equivocation) {
	cid := e.CulpritID()
	if n.chain == nil || n.chain.IsSlashed(cid) {
		return
	}
	// One proof per culprit, unless the chain has stopped admitting the one held: then a proof it
	// does admit takes its place.
	held := slices.IndexFunc(n.pendingSlashes, func(p chain.Equivocation) bool { return p.CulpritID() == cid })
	if n.slashQueued[cid] && (held < 0 || n.chain.SlashAdmissible(n.pendingSlashes[held])) {
		return
	}
	if n.chain.StrictPayloads() {
		// A strict network records only the compact vote form, which carries no block bytes.
		compact, ok := chain.CompactEquivocation(e, n.chainID())
		if !ok {
			n.logf(ports.LogInfo, "slash proof has no compact vote form: not recorded on this strict network", "culprit", cid)
			return
		}
		e = compact
	} else if n.chain.Objective() && n.chain.BondedSize(cid) <= 0 {
		// Evidence against an identity that holds no bond slashes nothing, and it is committed
		// to the chain whole: two blocks the "culprit" signed, with any content it chose. A
		// throwaway key could otherwise have this node record arbitrary bytes forever.
		n.logf(ports.LogInfo, "slash proof against an unbonded identity: not recorded", "culprit", cid)
		return
	}
	if sz := chain.SlashesEncodedSize([]chain.Equivocation{e}); sz > chain.SlashesBytesCap {
		if !n.slashOverCapLogged[cid] {
			n.slashOverCapLogged[cid] = true
			n.logf(ports.LogWarn, "equivocation proof exceeds SlashesBytesCap; not queued for on-chain slashing", "culprit", cid, "height", e.A.Height, "bytes", sz, "cap", chain.SlashesBytesCap)
		}
		return
	}
	if !n.chain.SlashAdmissible(e) {
		n.logf(ports.LogInfo, "slash proof this chain would refuse: not recorded", "culprit", cid)
		return
	}
	if held >= 0 {
		n.pendingSlashes[held] = e
	} else {
		n.pendingSlashes = append(n.pendingSlashes, e)
	}
	n.slashQueued[cid] = true
}

// handleSubmitSlash takes slash evidence from a node that does not propose (a repair
// judge reporting a false claim). It is verified exactly as this node verifies its own,
// against its own chain id and era floor, so a forged accusation is refused here and
// could not commit anyway.
func (n *Node) handleSubmitSlash(from ports.NodeID, msg ports.Message) {
	var e chain.Equivocation
	if err := cbor.Unmarshal(msg.Data, &e); err != nil {
		n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitSlashAck, OK: false})
		return
	}
	if err := chain.CheckEquivocation(&e, n.chainID(), n.eraFloor()); err != nil {
		n.logf(ports.LogInfo, "submitted slash proof refused", "from", from, "err", err)
		n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitSlashAck, OK: false})
		return
	}
	n.queueSlash(e)
	n.logf(ports.LogWarn, "slash proof accepted for on-chain recording", "culprit", e.CulpritID(), "from", from, "falseRepair", e.FalseRepair != nil)
	n.reply(from, msg, ports.Message{Kind: ports.MsgSubmitSlashAck, OK: true})
}

// SubmitSlash records a verified slash proof this node found: queued here if this node
// proposes, and sent to every validator it syncs from, whichever of them proposes next.
func (n *Node) SubmitSlash(e chain.Equivocation) {
	if n.chain == nil {
		return
	}
	if !n.chainFollower() && n.signer != nil {
		n.queueSlash(e)
	}
	raw, err := encSlash(e)
	if err != nil {
		return
	}
	for _, p := range n.syncTargets() {
		if p == n.id {
			continue
		}
		n.request(p, ports.Message{Kind: ports.MsgSubmitSlash, Data: raw}, func(ports.Message, error) {})
	}
}

func (n *Node) slashEquivocators(a, b []chain.Block) {
	if n.ledger == nil {
		return
	}
	for _, e := range chain.FindEquivocationsWithKeys(a, b, n.chainID(), n.eraFloor(), n.chain.KnownKey) {
		cid := e.CulpritID()
		// Idempotent-once: a live fork is re-observed by EVERY reconcile sweep
		// until it heals, so the same double-sign is re-detected over and over —
		// the field wedge re-slashed and re-logged both culprits every ~2s
		// indefinitely. The local penalty, warn line, and callback fire once per
		// culprit; the ON-CHAIN record has its own lifecycle (pendingSlashes
		// requeues until a commit confirms it). Queue the proof for on-chain
		// recording so the OBJECTIVE set evicts the culprit in lockstep on every
		// replica (F2), not just this local ledger. The on-chain latch
		// (slashQueued) is SEPARATE from the local one below: a culprit whose
		// first proof could not be queued must still get a later one queued.
		//
		// A proof that ALONE exceeds chain.SlashesBytesCap can never commit
		// on any replica, so it is never queued — queuing it would make
		// every proposal by this node invalid for good (the local pre-check
		// fails forever; the only removal is IsSlashed, which never flips).
		// The local ledger penalty below still applies. Reachable by one
		// Byzantine validator that signs a fat garbage block at a height it
		// also honestly attested and serves it as a peer, so it is logged by
		// name, once per culprit; the culprit keeps its on-chain seat —
		// the cap's second face, see SlashesBytesCap.
		n.queueSlash(e)
		if n.slashedLocal[cid] {
			continue
		}
		n.slashedLocal[cid] = true
		n.ledger.SlashEquivocation(cid) // legacy/rep path
		n.logf(ports.LogWarn, "validator slashed for equivocation", "culprit", cid, "height", e.A.Height)
		if n.onSlash != nil {
			n.onSlash(cid, e.A.Height)
		}
	}
}

// SyncChain reconciles the local replica against peers — how a latecomer or a
// restarted daemon catches up AND how a partitioned validator heals a fork
// (D2). For each peer it first sends a CHEAP HEAD PROBE: if the peer's
// head hash equals ours we are provably on the identical committed history (a
// block hash commits its whole ancestry), so there is nothing to catch up,
// reorg, or slash — we skip the peer entirely. Only on a head DIFFERENCE (peer
// ahead, or a divergent fork) — or when a peer is too old to answer the probe —
// do we fall back to fetching the peer's FULL chain and asking the replica to
// Reconcile: a peer that merely extends us is adopted as a catch-up, a peer on a
// heavier competing fork triggers a reorg, and an equal-or-lighter history is
// ignored — one uniform path (an equal-length fork, invisible to "give me blocks
// above my head", is exactly why we compare whole chains, not suffixes). Every
// block is fully re-validated inside Reconcile, so a lying peer wastes our time
// but cannot feed us an invalid or foreign chain.
//
// The head probe is what makes steady-state sync cheap: without it every sweep
// re-fetched and re-validated every peer's ENTIRE chain — O(chain × peers) bytes
// and CPU per sweep even when the whole network already agreed. It
// is trust-NEUTRAL: the full fetch + Reconcile + equivocation scan is unchanged
// and runs on every real difference; the probe only elides work when the peer's
// head is byte-identical to ours. (A genuine genesis-to-head block DIFF within
// Reconcile is a further follow-up; this closes the dominant no-op-sweep cost.)
func (n *Node) SyncChain(peers []ports.NodeID, done func(added int, err error)) {
	if n.chain == nil {
		done(0, ErrNoChain)
		return
	}
	added := 0
	// Per-sweep diagnostic: every failure branch of this walk logs at debug
	// or not at all, which left the field run val-c catch-up stall
	// (100+ min of no-progress sweeps, info-level field capture)
	// structurally unattributable. When a sweep ends with ZERO adopted
	// blocks while a probe showed a peer ahead (or every probe failed), ONE
	// warn line names what each branch did — so the next field occurrence
	// carries its mechanism.
	diag := struct {
		probeFails, headMatches, windows, suffixAppends, reconciles int
		maxPeerHead                                                 uint64
		peerAhead                                                   bool
		lastErr                                                     string
	}{}
	var ask func(i int)
	// fetchFull runs the full-chain fetch + slash + Reconcile against peer p, then
	// advances to the next peer. Used whenever the head probe shows a difference or
	// cannot be answered. WINDOWED: the peer serves byte-bounded windows
	// (EncodeBlocksUpTo), and this loop re-requests from each window's last decoded
	// height until it holds the peer's whole suffix — each raw reply buffer is
	// decoded and released per iteration, so the only accumulation is the decoded
	// []Block itself (the requester-retention axis, the, unchanged). peerHead
	// (when known, from the head probe) ends the loop without a final empty-window
	// round-trip; against a pre-window server that returns the whole suffix in one
	// over-full reply the same loop accepts it and terminates on the next request
	// (accept-and-cap — the transport's maxFrame bounds any single reply).
	fetchFull := func(p ports.NodeID, peerHead uint64, peerHeadKnown bool, next func()) {
		n.Stats.ChainSyncFullFetches++
		// Suffix-sync (M1): request from our OWN finalized head, not genesis, so a
		// peer that has pruned its old heavy bond proofs still serves us un-pruned blocks
		// across the gap. reqHeight is 0 without BFT finality (no immutable anchor) ⇒ a
		// full-genesis fetch, unchanged. The peer serves [reqHeight, peerHead]; we anchor it
		// on our OWN verified prefix (never a peer-served head — the C1/long-range guard).
		reqHeight, finActive := n.chain.FinalizedHeight()
		var served []chain.Block
		finish := func() {
			if len(served) == 0 || n.holdsAll(served) {
				next()
				return
			}
			full, ferr := n.reconstructFork(served)
			if ferr != nil {
				diag.lastErr = fmt.Sprintf("reconstruct from %x: %v", p[:4], ferr)
				n.logf(ports.LogDebug, "could not reconstruct fork from peer suffix", "peer", p, "err", ferr)
				next()
				return
			}
			before := n.chain.Len()
			old := n.chain.Blocks(0) // snapshot to catch cross-fork double-signs
			// Slash on DETECTION, not on adoption. Scan the reconstructed
			// fork against our LOCAL one for cross-fork double-signs BEFORE the
			// heavier test and regardless of whether we adopt: a validator that
			// signed a block at a height we hold AND a conflicting block at that
			// height is provably guilty even if its fork is LIGHTER and never
			// reconciled onto. The evidence is self-verifying
			// (chain.VerifyEquivocation), so an honest sequential signer is never
			// caught. Detection now covers heights ≥ reqHeight (our finalized head)
			// — where forks can exist; below it, finality forbids a fork, so a
			// sub-finalized double-sign is either already-slashed at commit or a
			// >f attack out of the safety model.
			// candidate selection body-hashes both sides, and
			// reconstructFork is genesis-rooted, so scanning `full` would
			// re-hash our own verified prefix twice per sweep (the class,
			// measured 43 µs → 228 ms at n=600). The prefix below the
			// served start is OUR OWN blocks on both sides (identical,
			// never a candidate), so scan only the heights the peer
			// actually served: a cross-fork double-sign can exist only
			// there.
			cmp := old
			if start := served[0].Height; start > 0 && uint64(len(old)) >= start {
				cmp = old[start:]
			}
			n.slashEquivocators(cmp, served)
			n.Stats.ChainSyncFullReconciles++
			diag.reconciles++
			if ok, rerr := n.chain.Reconcile(full); ok {
				now := n.chain.Blocks(0)
				for i := range served {
					n.dropCommitted(&served[i])
				}
				if d := n.chain.Len() - before; d > 0 {
					added += d
				}
				if dropped := reorgDropped(old, now); dropped > 0 && n.onReorg != nil {
					n.onReorg(dropped, uint64(len(now)-1))
				}
				n.logf(ports.LogInfo, "chain reconciled from peer", "peer", p, "len", n.chain.Len())
				n.honourTakedowns()
				n.retainWitnessHead()
			} else if errors.Is(rerr, chain.ErrWeakSubjectivityGap) {
				// Proven, not claimed: the fork replayed and still lies past the period, or an
				// archive's genuinely committed block was shed above our anchor. Not a retry: stop.
				n.weakSubjectivityFatal(rerr)
			} else if errors.Is(rerr, chain.ErrPrunedAboveHorizon) {
				// Deep-cold (behind > safetyDepth): the peer pruned the gap and we
				// cannot re-verify it — refuse to trust it from a peer (C1 guard).
				// SIGNAL the remedy, never silently fail to adopt (I4/S5).
				n.Stats.ChainSyncNeedCheckpoint++
				n.logf(ports.LogWarn, "cannot catch up from peer: behind the weak-subjectivity window and the peer pruned the gap — obtain a recent -ws-checkpoint out-of-band or sync from an archive node", "peer", p, "err", ErrNeedCheckpoint)
			} else if errors.Is(rerr, chain.ErrForeignGenesis) {
				// LOUD, not LogDebug. A foreign genesis is not a routine non-adoption: since the
				// genesis hash commits the consensus-critical config (chain.ConsensusParams), the
				// overwhelmingly likely cause is that THIS node is configured for a different
				// network — a divergent -min-bond, -quorum, -bond-label-k, era height or anchor set.
				// At LogDebug the operator saw a node that never synced and said nothing: the gap
				// between "detected at handshake" and what actually shipped. The remedy is
				// nameable, so name it.
				diag.lastErr = fmt.Sprintf("foreign genesis from %x: %v", p[:4], rerr)
				n.Stats.ChainSyncForeignGenesis++
				n.logf(ports.LogWarn, "peer is on a DIFFERENT NETWORK: its genesis is not ours, so no block from it can ever be adopted — the genesis hash commits the consensus-critical config, so check -min-bond, -quorum, -anchors, -epoch-blocks and -bond-label-k against the network you meant to join, and confirm both nodes run the same BUILD",
					"peer", p, "err", rerr)
			} else if n.noteOtherValidator(rerr, "reconcile") {
				diag.lastErr = fmt.Sprintf("not adopted from %x: %v", p[:4], rerr)
			} else if rerr != nil {
				diag.lastErr = fmt.Sprintf("not adopted from %x: %v", p[:4], rerr)
				n.logf(ports.LogDebug, "peer chain not adopted", "peer", p, "err", rerr)
			}
			next()
		}
		var fetchWindow func(h uint64)
		fetchWindow = func(h uint64) {
			n.request(p, ports.Message{Kind: ports.MsgGetChain, Height: h, MaxReplyBytes: n.chainWindowFor(p)},
				func(resp ports.Message, err error) {
					if err != nil || !resp.OK {
						// Mid-loop failure: the partial suffix is DISCARDED, never
						// reconciled — sync fails closed for this peer this sweep and
						// the next sweep retries.
						diag.lastErr = fmt.Sprintf("window@%d from %x: %v (ok=%v)", h, p[:4], err, resp.OK)
						if len(served) > 0 {
							n.logf(ports.LogDebug, "windowed chain fetch aborted mid-loop", "peer", p, "at-height", h, "err", err)
						}
						next()
						return
					}
					window, derr := chain.DecodeBlocks(resp.Data)
					if derr != nil {
						n.noteUndecodable(p, "chain-sync", derr)
						diag.lastErr = fmt.Sprintf("undecodable window@%d from %x: %v", h, p[:4], derr)
						n.logf(ports.LogDebug, "windowed chain fetch: undecodable reply", "peer", p, "err", derr)
						next()
						return
					}
					if len(window) == 0 {
						finish() // nothing above h: the suffix is complete
						return
					}
					n.Stats.ChainSyncWindows++
					diag.windows++
					last := window[len(window)-1].Height
					// fast path — a window that provably EXTENDS our exact
					// committed head is adopted through the normal Append commit
					// path, validating ONLY the new blocks. The slow tail below
					// re-validates the WHOLE reconstructed fork from genesis (every
					// reg block re-verified, ON the event loop), which is O(height)
					// per catch-up: at h≈56 under MATURING reg weight one
					// reconcile outlasted the round durations, starved the sweeps,
					// and wedged the chain (the field-measured knee). Gated on
					// finality being ACTIVE: Reconcile's finality gate then
					// refuses any fork that does not contain our committed head,
					// so an extension is the only adoptable shape — and each
					// appended block re-proves a super-quorum commit inside Append
					// (strictly greater height), so adoption here is exactly the
					// outcome heavier would force. Gated on len(served)==0 so a
					// window run is judged in ONE mode, never spliced across fast
					// and slow handling; loop occupancy per callback is bounded by
					// the window byte budget, and control returns to the loop
					// between windows.
					if finActive && len(served) == 0 {
						var k int
						var ext bool
						var aerr error
						// A peer whose head is more than the weak-subjectivity period past our anchor
						// is not appended block by block: its whole fork goes through Reconcile, which
						// checks the gap after a full replay, so a peer that lies about its head can
						// only fail to be followed, never stop this node.
						if !(peerHeadKnown && n.chain.PastWeakSubjectivity(peerHead)) {
							k, ext, aerr = n.appendExtension(window)
						}
						if errors.Is(aerr, chain.ErrPrepareQCShedNeedsReplay) {
							// The peer is an archive serving shed history at or below this node's
							// checkpoint: fall through to the slow path, whose Reconcile takes the whole
							// fork on the archive-replay path after linking it to the checkpoint.
							ext = false
						}
						if ext {
							added += k
							diag.suffixAppends += k
							if k > 0 {
								n.logf(ports.LogInfo, "chain caught up from peer (suffix append)", "peer", p, "appended", k, "len", n.chain.Len())
								n.honourTakedowns()
								n.retainWitnessHead()
							}
							if aerr != nil {
								diag.lastErr = fmt.Sprintf("suffix stop@%d from %x: %v", h, p[:4], aerr)
								// Mid-suffix stop: blocks appended so far are fully
								// validated committed blocks (the same state as having
								// synced one sweep earlier) — keep them; drop the peer
								// for this sweep. A pruned gap keeps the slice-5 deep-cold
								// signal: refuse-to-trust + name the remedy (I4/S5).
								if errors.Is(aerr, chain.ErrWeakSubjectivityGap) {
									n.weakSubjectivityFatal(aerr)
								} else if errors.Is(aerr, chain.ErrPrunedAboveHorizon) {
									n.Stats.ChainSyncNeedCheckpoint++
									n.logf(ports.LogWarn, "cannot catch up from peer: behind the weak-subjectivity window and the peer pruned the gap — obtain a recent -ws-checkpoint out-of-band or sync from an archive node", "peer", p, "err", ErrNeedCheckpoint)
								} else {
									n.logf(ports.LogDebug, "suffix append stopped mid-window", "peer", p, "err", aerr)
								}
								next()
								return
							}
							if peerHeadKnown && last >= peerHead {
								next() // caught up to the probed head; nothing to reconcile
								return
							}
							fetchWindow(last + 1)
							return
						}
						// Not a provable extension (divergent fork, equal-height fork,
						// peer behind, or a gap) — fall through to the slow path, which
						// keeps every reorg / equivocation-scan / finality-gate guarantee.
					}
					served = append(served, window...)
					if last < h {
						// A server whose windows do not advance is broken or lying;
						// stop rather than loop — Reconcile fails closed on whatever
						// this produced.
						finish()
						return
					}
					if peerHeadKnown && last >= peerHead {
						finish()
						return
					}
					fetchWindow(last + 1)
				})
		}
		fetchWindow(reqHeight)
	}
	ask = func(i int) {
		if i >= len(peers) {
			// A no-progress sweep while demonstrably behind (a probe
			// showed a peer ahead), or blind (every probe failed), is the
			// exact state the field run val-c stall sat in silently
			// for 100+ minutes. Name the branch at WARN so the field
			// capture carries the mechanism.
			if added == 0 && (diag.peerAhead || (diag.probeFails > 0 && diag.headMatches == 0)) {
				_, ourNext := n.chain.Head()
				n.logf(ports.LogWarn, "chain sync sweep made NO progress while behind",
					"our-next", ourNext, "max-peer-head", diag.maxPeerHead,
					"peers", len(peers), "probe-fails", diag.probeFails,
					"head-matches", diag.headMatches, "windows", diag.windows,
					"suffix-appends", diag.suffixAppends, "reconciles", diag.reconciles,
					"last-err", diag.lastErr)
			}
			done(added, nil)
			return
		}
		if peers[i] == n.id {
			ask(i + 1)
			return
		}
		p := peers[i]
		// Head probe first. Compare against our CURRENT head each peer (it may have
		// moved if we adopted from an earlier peer this sweep).
		n.request(p, ports.Message{Kind: ports.MsgGetChainHead},
			func(resp ports.Message, err error) {
				ourHead, ourNext := n.chain.Head()
				peerHeadHeight, peerHeadKnown := uint64(0), false
				if err == nil && resp.Kind == ports.MsgChainHeadReply && resp.OK {
					// The probe's height also serves the windowed fetch: it
					// ends the window loop without a final empty-window round-trip.
					peerHeadHeight, peerHeadKnown = resp.Height, true
					// And it carries what this peer can rebuild, which is what lets a
					// block's heavy proofs be relayed to it by digest. Recorded on
					// EVERY reply including an empty one, so a peer whose queue has
					// drained stops being shed to rather than keeping stale evidence.
					n.noteHeldRegs(p, resp.HeldRegs)
					n.Stats.ChainHeadProbesAnswered++
					if peerHeadHeight > diag.maxPeerHead {
						diag.maxPeerHead = peerHeadHeight
					}
					if peerHeadHeight >= ourNext {
						diag.peerAhead = true
					}
					if len(resp.Data) == len(ourHead) {
						var peerHead ports.Hash
						copy(peerHead[:], resp.Data)
						if peerHead == ourHead {
							// Identical head ⇒ identical committed history: nothing to do.
							n.Stats.ChainSyncHeadMatches++
							diag.headMatches++
							ask(i + 1)
							return
						}
					}
				} else {
					diag.probeFails++
					n.Stats.ChainHeadProbesLost++
					if err != nil {
						diag.lastErr = fmt.Sprintf("head probe %x: %v", p[:4], err)
					}
				}
				// Head differs, or the peer is too old to answer the probe (or it
				// timed out) — fall back to the full fetch, which preserves every
				// catch-up / reorg / equivocation-detection guarantee.
				fetchFull(p, peerHeadHeight, peerHeadKnown, func() { ask(i + 1) })
			})
	}
	ask(0)
}

// StartChainSync begins the periodic reconciliation sweep in which this
// validator catches its replica up against the validators it knows — the
// restart/partition recovery path (F1). It fires once now and then reschedules
// on ChainSyncInterval. Catch-up MUST retry rather than fire once at boot: a
// restarted node re-earns its view of peer reputation live via bond audits, so
// the peers whose blocks it needs to adopt may not clear the qualification bar
// the instant the daemon starts — a later sweep, once audits have landed,
// succeeds. seed is the explicit -attesters set (may be empty); every validator
// this node has since learned a bond from is also a target, so a node restarted
// WITHOUT -attesters still catches up. onCatchUp fires (added > 0) after an
// adoption so the caller can persist the grown chain.
func (n *Node) StartChainSync(seed []ports.NodeID, onCatchUp func(added int)) {
	if n.chain == nil || n.chainSyncRunning {
		return
	}
	n.chainSyncRunning = true
	n.chainSyncSeed = seed
	n.chainSyncOnCatchUp = onCatchUp
	n.chainSyncTick()
	// The prompt offers run after each commit, and at start-up there has been none: offer now, so a
	// node with work (its own initialization step, a waiting draw) does not wait for the first
	// sweep's reconcile, which waits out the request budget on any validator that is offline.
	n.offerStackedStep()
}

// chainHeadHash is the replica's head block hash, or zero with no chain.
func (n *Node) chainHeadHash() ports.Hash {
	if n.chain == nil || n.chain.Len() == 0 {
		return ports.Hash{}
	}
	h, _ := n.chain.Head()
	return h
}

func (n *Node) chainSyncTick() {
	n.noteVersionFloor()
	peers := n.syncTargets()
	if n.chainFollower() {
		// A follower only reconciles: it proposes, renews and submits nothing, and a
		// round change is a signed vote it does not cast.
		if len(peers) > 0 {
			was := n.chainHeadHash()
			n.SyncChain(peers, func(added int, _ error) {
				if (added > 0 || n.chainHeadHash() != was) && n.chainSyncOnCatchUp != nil {
					n.chainSyncOnCatchUp(added)
				}
			})
		}
		n.clock.AfterFunc(n.cfg.ChainSyncInterval, n.chainSyncTick)
		return
	}
	if len(peers) > 0 {
		was := n.chainHeadHash()
		n.SyncChain(peers, func(added int, _ error) {
			// A changed head is reported even when no block was added: an equal-height reorg
			// replaces the head without lengthening the chain, and the caller persists on this call.
			if (added > 0 || n.chainHeadHash() != was) && n.chainSyncOnCatchUp != nil {
				n.chainSyncOnCatchUp(added)
			}
			// Drain pending bond registrations AFTER the reconcile settles, so the
			// proposal builds on the freshest head this sweep can know.
			n.maybeProposeBondDrain()
		})
		// Renew objective standing without proposing (H2 /): submit a
		// fresh bond proof to the same validator set we reconcile against,
		// so an attest-only validator sustains its TTL-bound standing.
		// No-op off the objective path or with no bond.
		n.SubmitBondRenewal(peers)
		n.submitOwnBondInit(peers) // a stacked bond's due initialization step, for a proposer to carry
		n.prunePeerIssuerKeys()    // collect dead peer slots on every sweep that has peers, proposer or not
		// likewise submit our staged, still-uncommitted demand-issuer key
		// registrations to the same validator set, so an attest-only validator's
		// key is committed by whoever proposes next. Retried every sweep until
		// committed.
		n.SubmitIssuerKeyRegs(peers)
		n.submitOwnPublishKey(peers) // this validator's publish key, until committed
	}
	// count non-progress sweeps and fire a round-change when the working
	// height is stuck with pending work (the deterministic,
	// quorum-observable view-change trigger). ON THE TICK, not in the
	// SyncChain callback: the escape needs only local state (pending
	// work + the sweep count), and the callback fires only after the
	// sequential peer walk completes — dead peers stretch that walk by
	// their full retry budgets, which in the field held the first
	// round-change to ~8min against a 430s bound (the field run 10a).
	// Tick cadence is also the Q3 premise: the cross-node skew bound (<
	// ChainSyncInterval) assumes the escape runs once per interval. The
	// DRAIN stays in the callback — proposing wants the freshest head,
	// and once the escape fires, the new-view proposal path is
	// message-driven at the designee (recordRoundChange), independent of
	// any walk.
	n.maybeAdvanceRound()
	n.clock.AfterFunc(n.cfg.ChainSyncInterval, n.chainSyncTick)
}

// maybeProposeBondDrain is the REACTIVE drain: a proposer-eligible
// validator holding peer-submitted bond registrations (or whose own
// registration is due) proposes a BondRegs-only block, so a young objective
// network drains its deferred founding bonds WITHOUT depending on unrelated
// publish traffic. Before this, pending registrations were only ever folded
// into publish/revocation proposals — on an idle young network nothing
// proposed, the deferred regs sat forever, no validator (anchors
// included) earned committed standing, and maturity was unreachable (the
// `nakamoto 0 bonds` local state; the "anchors hadn't banked the Sybil bonds"
// field GAP). Reactive, not eager (B6): it fires only when pending state
// exists and quiesces when the queue is empty and every bond is current; the
// per-block registration byte budget applies inside proposeBlock as
// on any other proposal. Racing drains from two eligible proposers converge
// like racing publishes (fork-choice; under §3 finality a quorum commit is
// final), and the loser's peers simply resubmit.
func (n *Node) maybeProposeBondDrain() { n.proposeDrain(false) }

// proposeDrain is the drain decision. early marks an offer between sweeps
// (eagerpropose.go): it may only let the round's designee propose sooner. It never
// counts as an idle sweep, so it cannot hurry the takeover walk, and a blocked sign
// slot is the sweep's to report.
func (n *Node) proposeDrain(early bool) {
	if n.chain == nil || !n.chain.Objective() || n.signer == nil || n.following || n.bondDrainInFlight {
		return
	}
	// The IsSlashed gate: an evicted node's BondRenewalDue
	// reads true forever, and without the gate own-due kept arming drain sweeps
	// for a registration the chain will never honor. (In practice an evicted
	// node also fails ProposerEligible below — this keeps the quiescence rule
	// (B6) honest on its own terms.)
	ownDue := n.bond != nil && !n.chain.IsSlashed(n.id) && n.chain.BondRenewalDue(n.id)
	// pending mempool ENTRIES are designee work exactly like pending regs — the
	// designee's block carries them (foldPendingEntries), so an entry-only queue must
	// fire this sweep too, or a publish on an idle chain would wait for unrelated
	// renewal traffic to move it. B6 quiescence holds when truly idle: no regs, no
	// entries, no own renewal due. a FOLDABLE issuer-key registration (own or peer; v5
	// at the next height, in-window, uncommitted, admissible) is designee work too — an
	// idle objective chain would otherwise never carry it, and since epoch =
	// height/EpochBlocks the reg would never even expire (the failure, one keyspace
	// over). Keyed on FOLDABLE, never on queue length: a queue whose contents all drop
	// at fold would arm a proposal with no content, which fails the proposer's own
	// empty-block check and spins on the sign slot.
	issuerKeysDue := n.issuerKeysFoldable() || n.publishKeysFoldable()
	// A QUEUED EQUIVOCATION PROOF IS DESIGNEE WORK, and leaving it out of this rule
	// made the replicated eviction wait on traffic that has nothing to do with it.
	// slashEquivocators queues the proof so "the OBJECTIVE set evicts the culprit in
	// lockstep on every replica (F2), not just this local ledger" — but the proof
	// rides only a block someone proposes, and nothing here armed a proposal BECAUSE
	// one was held. On a busy chain an unrelated renewal or entry carried it along
	// soon enough to hide that; on an idle one it never landed at all.
	//
	// AND IDLE IS THE CASE THAT MATTERS: an attacker equivocates and then goes quiet,
	// which is exactly the chain with no other work to arm the sweep. Measured on a
	// three-anchor equivocation topology 2026-09-19 — both honest nodes committed,
	// slashed the culprit, and then committed nothing for the rest of the window,
	// with no sign-slot block, no round advance and no stall line. The chain was not
	// wedged; it was quiescent, holding an eviction it had already proven.
	//
	// It cannot arm an empty proposal: proposeBlock's own empty-block check counts
	// len(b.Slashes), so a slash-only block is carried, not refused.
	// An own stacked-plot initialization step is designee work too: an idle chain would otherwise
	// never carry it, and the initialization would expire.
	_, nextH := n.chain.Head()
	initDue := n.ownBondInitDue(nextH)
	// A committed layer waiting for its challenge draw is designee work too (chain beacon.go):
	// on an idle chain nothing else would move the beacon, and the initialization would expire.
	beaconDue := n.beaconWorkDue(nextH)
	if len(n.pendingBondRegs) == 0 && len(n.pendingEntries) == 0 && len(n.pendingTakedowns) == 0 && len(n.pendingSlashes) == 0 && !ownDue && !issuerKeysDue && !n.advisoryPending() && !initDue && !n.peerBondInitsDue() && !beaconDue {
		n.drainWaitSweeps = 0
		return // nothing pending — stay quiet (B6)
	}
	if !n.chain.ProposerEligible(n.id) {
		return // not our block to make (a young non-anchor waits for an anchor to drain it)
	}
	prevHead, height := n.chain.Head()
	// NEVER sign twice at one height (Tendermint locking): if we already
	// signed a block at this height — attested OR proposed — a drain
	// proposal here would be a second signature on a different block, which
	// a peer's cross-fork scan reads as equivocation. the check is
	// SLOT-scoped — a fresh proposal needs the (height, current round,
	// prepare) slot to sit strictly above the mark; a marked slot at this
	// height no longer blocks the height forever, because maybeAdvanceRound
	// moves the round and the next round's slot is signable (the liveness
	// escape).
	if rs := n.roundsFor(); n.signMarkSet && slotCompare(height, rs.Round, chain.PhasePrepare, n.signMark) <= 0 {
		if early {
			return
		}
		// NEVER refuse silently when work is being blocked (B5 /): pending
		// regs + a blocked slot, sweep after sweep, is the wedge signature —
		// the one line that would have named the field stall on the first run.
		// maybeAdvanceRound (same sweep cadence) is what unblocks it.
		if len(n.pendingBondRegs) > 0 || len(n.pendingEntries) > 0 || len(n.pendingTakedowns) > 0 || issuerKeysDue {
			n.logf(ports.LogInfo, "bond-reg drain blocked at own sign slot — awaiting round advance ",
				"height", height, "round", rs.Round, "mark_height", n.signMark.Height, "mark_round", n.signMark.Round, "pending", len(n.pendingBondRegs), "pending_entries", len(n.pendingEntries), "pending_takedowns", len(n.pendingTakedowns), "issuer_keys_due", issuerKeysDue)
		}
		return
	}
	// One designated drain proposer per height, derived from COMMITTED state so
	// every honest replica agrees (chain.EligibleProposers is sorted): this
	// makes an honest drain race structurally impossible, rather than merely
	// unlikely.
	//
	// Two race-closures on top of the designated rule:
	//
	// · SUBMIT-DON'T-PROPOSE (Q2b-2): our OWN renewal being due is never by
	// itself a reason for a NON-designated proposer to propose —
	// SubmitBondRenewal already broadcast the fresh reg on this same sweep
	// (chainSyncTick), so it sits in every eligible proposer's pending queue
	// and the DESIGNATED one drains it. This removes the field wedge's
	// driver: genesis-aligned renewal clocks made two anchors both propose
	// the same height (the field run).
	//
	// · STAGGERED TAKEOVER (Q2b-1): if the designated proposer hasn't drained
	// after 3 idle sweeps, eligible proposers take over ONE PER SWEEP in
	// rank order (rank distance from the designated), instead of all rushing
	// at once — a dual-proposer race can then only arise if a takeover
	// proposer is itself silent for a full sweep, and the never-sign-twice
	// watermark still bounds that residue.
	dist := 0
	props := n.chain.EligibleProposers()
	beacon := n.chain.BeaconActiveAt(height)
	if beacon {
		// On a beacon network the rotation is the per-height beacon ranking, the same one
		// designatedProposer and the chain's reveal rule use (chain beacon.go).
		props = n.chain.DesigneeOrder(height)
	}
	if len(props) > 0 {
		self := -1
		for i, p := range props {
			if p == n.id {
				self = i
				break
			}
		}
		if self >= 0 {
			// Rank distance is measured from the
			// ROUND's designee, props[(height+round) mod N] — the seat the
			// round actually blames — not from the height's. Before this
			// the walk was height-keyed, so at a round > 0 whose designee
			// held no work the escape was a rank walk from the wrong seat
			// (bounded at (N+2)·ChainSyncInterval, the backstop, but not
			// at the published ≤ f+1 rounds). The accumulated wait is NOT
			// reset on round entry (see advanceToRound): the walk stays
			// monotone.
			dist = drainDistance(len(props), self, height, n.roundsFor().Round, beacon)
		}
	}
	if dist > 0 && early {
		return // only the designee proposes between sweeps
	}
	// A LOCKED VALUE IS THE ONLY THING THIS ROUND CAN COMMIT. When the round's certificate carries
	// a lock, every attester refuses a fresh block (the forced-value rule), and so does our own
	// proposeBlock, so a fresh drain here can never succeed. Re-propose the forced value instead,
	// as the round's designee does from fireDesignee.
	//
	// Who may: the designee and the first LIVE member after it at once, and the k-th live member
	// once k-1 sweeps have passed in the round without a commit. The first live rank goes with the
	// designee because the designee's one attempt may already be spent, and a member that entered
	// the round late (by timeout rather than catch-up) starts its sweep count a sweep behind the
	// cohort: waiting one sweep for rank 1 cost a rotation on one of 60 proposer orders. The rank walk below exists to keep two members from proposing
	// DIFFERENT fresh blocks at one (h, r); a forced re-proposal is the same block under the same
	// certificate whoever carries it, so there is no second value to race and no reason to make the
	// round wait out its whole duration for a designee that is silent, or whose single attempt was
	// lost. Without this, a cohort that catch-up landed on a dead designee's round could leave it
	// only by its timeout, and the timeout grows with the round (sweepsForRound).
	//
	// STAGGERED, because a gather is not cheap: every prepare leg carries the whole block (only the
	// bond proofs inside it are relayed by digest, and only to a peer that evidences holding them),
	// so N members gathering at once is N full block broadcasts per sweep. Two carriers at entry
	// and one more per sweep keep the escape inside the bound and the load small. Ranks whose member
	// has sent no round-change for this round are skipped: the certificate is the evidence of who is
	// live, so a dead rank does not cost the cohort a sweep (liveRankFrom).
	if rs := n.roundsFor(); rs.Round > 0 && rs.Height == height {
		if c := rs.Certs[rs.Round]; c != nil && c.Forced != nil {
			if dist == 0 || rs.Sweeps >= n.liveRankFrom(rs, height, dist)-1 {
				n.drainWaitSweeps = 0
				n.Stats.DrainProposalsArmed++
				n.proposeAtNewView(rs, rs.Round, c.Raws, c.Forced)
			}
			return
		}
	}
	if dist > 0 {
		// A queued equivocation proof is takeover-worthy for the same reason pending
		// entries are: the designation is height-keyed, a silent designee stalls the
		// head, and the eviction has nowhere else to ride. Omitting it here would arm
		// the sweep above and then hand the proof back to a designee that is not
		// proposing.
		if len(n.pendingBondRegs) == 0 && len(n.pendingEntries) == 0 && len(n.pendingTakedowns) == 0 && len(n.pendingSlashes) == 0 && !issuerKeysDue && !n.advisoryPending() && !beaconDue {
			// Own renewal only, and we are not the designated proposer:
			// submit, never propose (Q2b-2). The reg reaches the chain via
			// the designated proposer's queue; nothing to take over for.
			// Pending ENTRIES count as takeover-worthy work: a silent
			// designee must not strand the mempool. So does a FOLDABLE
			// issuer-key registration: the designation is height-keyed and
			// the head is what a dead designee stalls, so without this term
			// a foldable key on an idle chain waited forever.
			n.drainWaitSweeps = 0
			return
		}
		if n.drainWaitSweeps < 3+dist {
			n.drainWaitSweeps++
			return
		}
		// designated (and every closer rank) idle past its window — our turn
	}
	n.drainWaitSweeps = 0
	// Attesters: only peers whose attestation will actually COUNT (the gather
	// collects any verifying signature, but ValidateCommit skips unqualified
	// ones — soliciting them would fail our own commit). Broadcast: everyone we
	// sync with, so non-attester replicas hear the commit too.
	peers := n.syncTargets()
	attesters := make([]ports.NodeID, 0, len(peers))
	for _, p := range peers {
		if n.chain.AttesterEligibleAt(p, height) {
			attesters = append(attesters, p)
		}
	}
	if g := n.chain.GovernedEpochMembers(n.chainNext()); len(g) > 0 {
		n.logf(ports.LogDebug, "propose: attester selection", "syncTargets", len(peers), "eligible", len(attesters), "governed", len(g))
	}
	if len(attesters) == 0 {
		return // no qualified co-signer reachable; retry next sweep
	}
	b := &chain.Block{Version: chain.BlockVersion, Height: height, Prev: prevHead}
	n.Stats.DrainProposalsArmed++
	seq := n.startDrain(height)
	n.proposeBlock(b, attesters, peers, 0, func(err error) {
		n.endDrain(seq)
		if err != nil {
			// A lost race or a not-yet-warm quorum — peers resubmit and the next
			// sweep retries; debug-level because this is the normal retry path.
			n.logf(ports.LogDebug, "bond-reg drain proposal not committed", "height", height, "err", err)
			return
		}
		n.logf(ports.LogInfo, "bond-reg drain: pending registrations committed", "height", height)
	})
}

// liveRankFrom is this node's rank among the round's LIVE members, counting from the round's
// designee: 1 for the first live member after it. dist is the raw rank distance. A member counts as
// live when it has declared this round or a later one (a round-change it signed), which is what
// the round's certificate is assembled from; a rank with no such declaration is skipped, the way a
// dead rank should not hold up the takeover.
func (n *Node) liveRankFrom(rs *heightRounds, height uint64, dist int) int {
	props := n.chain.EligibleProposers()
	if len(props) == 0 || dist <= 0 {
		return dist
	}
	declared := rs.declaredRounds()
	d := int((height + rs.Round) % uint64(len(props)))
	rank := 1
	for k := 1; k < dist; k++ {
		if declared[props[(d+k)%len(props)]] >= rs.Round {
			rank++
		}
	}
	return rank
}

// syncTargets is the set of validators to reconcile against this sweep: the
// explicit seed, the CONFIGURED static consensus tier (-persistent-peers), every
// peer we've learned a storage bond from (a bond is what a validator
// advertises), and — once a mature epoch governs — its committed members, minus
// ourselves. The static tier is included because it IS the
// consensus set by definition: a validator whose attester seed holds no
// chain-carrying peer (the cloud sybil cohort — its -attesters are only other
// sybils) and whose bond gossip hasn't warmed yet otherwise has NO path to the
// committed chain — it can neither catch up nor submit its bond registration,
// which is exactly the "sybil never synced a committed chain (head 0)" field
// GAP. The rest is learned lazily from gossip, so the set fills in as the swarm
// comes into view — a node restarted with only a -bootstrap peer still
// discovers the rest and catches up.
func (n *Node) syncTargets() []ports.NodeID {
	set := make(map[ports.NodeID]bool, len(n.chainSyncSeed)+len(n.staticPeers)+len(n.peerBonds))
	for _, id := range n.chainSyncSeed {
		if id != n.id {
			set[id] = true
		}
	}
	for id := range n.staticPeers {
		if id != n.id {
			set[id] = true
		}
	}
	for id := range n.peerBonds {
		if id != n.id {
			set[id] = true
		}
	}
	// THE GOVERNED EPOCH, FROM THE CHAIN. Once a mature epoch governs, a commit needs >⅔ of its
	// frozen weight, and its members are committed state. Learned lazily from bond gossip alone,
	// a validator restarted with only its configured -attesters asked those few for ten minutes
	// and never reached the weight quorum: the other members' round-changes reached it inside
	// forwarded certificates, which carry no bond (12-chain-takedown on the maturing sheet,
	// 29 Nov 2026 — every round "NO PREPARE QUORUM gathered=3 needed=2", attesters=3 of 12).
	if n.chain != nil {
		_, next := n.chain.Head()
		for _, id := range n.chain.GovernedEpochMembers(next) {
			if id != n.id {
				set[id] = true
			}
		}
	}
	out := make([]ports.NodeID, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	// Deterministic order (B2): this list drives gather ask-order, round-change
	// broadcast order, and — in the model-check — the entire schedule. Returning
	// raw map-iteration order made every gather's QC composition a per-call
	// dice-roll (caught by the fixture flaking 2-in-10 under -count=10:
	// the sybil author's prepare-QC landed on order-lucky subsets). ID-sort is
	// safe here: ask ORDER is not an inclusion-fairness surface (any assembled
	// quorum is valid) — unlike the reg/entry queues, which are FIFO.
	// EligibleProposers sorts for the same reason.
	sort.Slice(out, func(i, j int) bool { return bytes.Compare(out[i][:], out[j][:]) < 0 })
	return out
}

// attestations share the block CBOR mode via small wrappers. The wrapper
// is a chain.Block, so it carries the current version like any other —
// chain.Decode (used by attDecode) requires it.
func attEncode(a chain.Attestation) ([]byte, error) {
	b := chain.Block{Version: chain.BlockVersion, Atts: []chain.Attestation{a}}
	return chain.Encode(&b), nil
}

func attDecode(raw []byte) (chain.Attestation, error) {
	b, err := chain.Decode(raw)
	if err != nil || len(b.Atts) != 1 {
		return chain.Attestation{}, fmt.Errorf("bad attestation payload")
	}
	return b.Atts[0], nil
}

// bond renewals ride the same block-CBOR wrapper as attestations, so a submitted
// BondReg (MsgSubmitBondReg) travels the wire without a new codec.
func bondRegEncode(r chain.BondReg) []byte {
	b := chain.Block{Version: chain.BlockVersion, BondRegs: []chain.BondReg{r}}
	return chain.Encode(&b)
}

func bondRegDecode(raw []byte) (chain.BondReg, error) {
	b, err := chain.Decode(raw)
	if err != nil || len(b.BondRegs) != 1 {
		return chain.BondReg{}, fmt.Errorf("bad bondreg payload")
	}
	return b.BondRegs[0], nil
}

// issuerKeyRegEncode / issuerKeyRegDecode ride the same block-CBOR wrapper. The
// decoder pins the payload to exactly ONE registration BEFORE any verify: the per-sender
// budget bounds messages, so an unbounded list would let one budget unit buy N hybrid
// verifies on the consensus loop (8,192 regs pack into ~1.1 MB).
func issuerKeyRegEncode(r chain.IssuerKeyReg) []byte {
	b := chain.Block{Version: chain.BlockVersion, IssuerKeys: []chain.IssuerKeyReg{r}}
	return chain.Encode(&b)
}

func issuerKeyRegDecode(raw []byte) (chain.IssuerKeyReg, error) {
	b, err := chain.Decode(raw)
	if err != nil || len(b.IssuerKeys) != 1 {
		return chain.IssuerKeyReg{}, fmt.Errorf("bad issuer-key payload")
	}
	return b.IssuerKeys[0], nil
}

// prunePeerIssuerKeys drops peer registrations that can never ride: already committed, or
// outside the window the next block's epoch will accept. The fold prunes too, but a bonded
// receiver that is never proposer-eligible would otherwise accumulate one dead slot per
// issuer per epoch turn until maxMempool and then refuse honest arrivals — the own queue's
// exact hazard (demandkeys.go, build-immutable #8), one node over. Called on every sync
// tick and before every enqueue.
func (n *Node) prunePeerIssuerKeys() {
	if n.chain == nil || len(n.pendingPeerIssuerKeys) == 0 {
		return
	}
	_, next := n.chain.Head()
	epoch := n.chain.BlockEpoch(next)
	live := n.pendingPeerIssuerKeys[:0]
	for _, r := range n.pendingPeerIssuerKeys {
		if r.Epoch < epoch || r.Epoch > epoch+chain.IssuerKeyPrePublish {
			continue
		}
		if _, committed := n.chain.IssuerKeyCommitment(r.IssuerID(), r.Epoch); committed {
			continue
		}
		live = append(live, r)
	}
	for i := len(live); i < len(n.pendingPeerIssuerKeys); i++ {
		n.pendingPeerIssuerKeys[i] = chain.IssuerKeyReg{} // let the tail be collected
	}
	n.pendingPeerIssuerKeys = live
}

// queuePendingPeerIssuerKey queues a peer's registration: ONE slot per (issuer, epoch),
// latest wins (append-only on the chain means a re-point is impossible, so "latest" is the
// same binding resubmitted); capped at maxMempool as defense in depth — the arrival gate's
// bonded clause is what actually bounds distinct submitters.
func (n *Node) queuePendingPeerIssuerKey(reg chain.IssuerKeyReg) {
	n.prunePeerIssuerKeys()
	iid := reg.IssuerID()
	for i := range n.pendingPeerIssuerKeys {
		if n.pendingPeerIssuerKeys[i].IssuerID() == iid && n.pendingPeerIssuerKeys[i].Epoch == reg.Epoch {
			n.pendingPeerIssuerKeys[i] = reg
			return
		}
	}
	if len(n.pendingPeerIssuerKeys) >= maxMempool {
		n.logf(ports.LogDebug, "issuer-key mempool full: rejecting submission", "issuer", iid, "cap", maxMempool)
		return
	}
	n.pendingPeerIssuerKeys = append(n.pendingPeerIssuerKeys, reg)
}

// issuerKeysFoldable reports whether the next block this node would propose could carry at
// least one registration — own or peer — that is v5-mintable, in-window, uncommitted and
// admissible. The drain driver keys on THIS, never on queue length (S3(b)).
func (n *Node) issuerKeysFoldable() bool {
	if n.chain == nil {
		return false
	}
	_, next := n.chain.Head()
	if n.chain.MintVersion(next) < chain.BlockVersionWitnessable {
		return false
	}
	epoch := n.chain.BlockEpoch(next)
	foldable := func(r chain.IssuerKeyReg) bool {
		if r.Epoch < epoch || r.Epoch > epoch+chain.IssuerKeyPrePublish {
			return false
		}
		if _, committed := n.chain.IssuerKeyCommitment(r.IssuerID(), r.Epoch); committed {
			return false
		}
		return n.chain.IssuerKeyRegAdmissible(r.IssuerID()) && !n.chain.IsSlashed(r.IssuerID())
	}
	for _, r := range n.pendingIssuerKeys {
		if foldable(r) {
			return true
		}
	}
	for _, r := range n.pendingPeerIssuerKeys {
		if foldable(r) {
			return true
		}
	}
	return false
}

// SubmitIssuerKeyRegs sends each of this node's staged, still-uncommitted, in-window
// demand-issuer key registrations to peers, so a validator that never wins a proposal slot
// still gets its key committed by whoever proposes next. At most W+1 registrations per
// sweep (the pre-published band); a receiver that refuses on epoch skew is healed by the
// next sweep's resubmit, exactly as SubmitBondRenewal documents. No-op off the objective
// path or with nothing staged.
func (n *Node) SubmitIssuerKeyRegs(peers []ports.NodeID) {
	if n.chain == nil || !n.chain.Objective() || len(n.pendingIssuerKeys) == 0 {
		return
	}
	_, next := n.chain.Head()
	epoch := n.chain.BlockEpoch(next)
	sent := 0
	for _, r := range n.pendingIssuerKeys {
		if r.Epoch < epoch || r.Epoch > epoch+chain.IssuerKeyPrePublish {
			continue
		}
		if _, committed := n.chain.IssuerKeyCommitment(r.IssuerID(), r.Epoch); committed {
			continue
		}
		raw := issuerKeyRegEncode(r)
		for _, p := range peers {
			if p == n.id {
				continue
			}
			n.request(p, ports.Message{Kind: ports.MsgSubmitIssuerKeyReg, Data: raw}, func(ports.Message, error) {})
		}
		sent++
	}
	if sent > 0 {
		n.logf(ports.LogInfo, "issuer-key registrations submitted", "count", sent, "peers", len(peers), "next_epoch", epoch)
	}
}

// encSlash is the canonical CBOR a slash proof travels in.
func encSlash(e chain.Equivocation) ([]byte, error) {
	enc, err := cbor.CanonicalEncOptions().EncMode()
	if err != nil {
		return nil, err
	}
	return enc.Marshal(e)
}

// drainDistance is how many seats self sits after the round's designee in props. Without the
// beacon, props is the height-independent proposer list and the designee of (height, round) is
// props[(height+round) mod N]. With it, props is already the per-height designee order
// (chain.DesigneeOrder), whose round-r designee is props[r mod N], exactly as
// chain.DesignatedProposer reads it; offsetting it by the height again named a different node
// than the chain, so the real round-0 designee never proposed between sync sweeps and draws
// advanced only at the sweep's cadence.
func drainDistance(n, self int, height, round uint64, beacon bool) int {
	d := int((height + round) % uint64(n))
	if beacon {
		d = int(round % uint64(n))
	}
	return (self - d + n) % n
}

// startDrain marks a drain proposal for height in flight and returns its sequence number.
func (n *Node) startDrain(height uint64) uint64 {
	n.drainSeq++
	n.bondDrainInFlight, n.drainHeight = true, height
	return n.drainSeq
}

// endDrain clears the in-flight mark when the drain seq finishes, unless a later drain has
// taken it over since.
func (n *Node) endDrain(seq uint64) {
	if n.drainSeq == seq {
		n.bondDrainInFlight = false
	}
}

// releaseDrainAt clears the in-flight mark once the drained height has committed locally. The
// proposal's callback fires only after the commit has been sent to every validator, and a send to
// one that is offline runs its whole request budget (about 22 s on a daemon): holding the next
// proposal for that long kept a network with one validator down at one block per 22 s and made
// paced beacon offers find the drain busy. The broadcast still finishes in the background.
func (n *Node) releaseDrainAt(height uint64) {
	if n.bondDrainInFlight && height >= n.drainHeight {
		n.bondDrainInFlight = false
	}
}

// SetOnWeakSubjectivity installs the handler for a proven weak-subjectivity gap: the daemon prints
// the remedy and exits non-zero, because no amount of retrying can make an unanchored sync safe.
func (n *Node) SetOnWeakSubjectivity(fn func(error)) { n.onWeakSubjectivity = fn }

// weakSubjectivityFatal reports a proven weak-subjectivity gap once, loudly, and hands it to the
// installed handler. It is not a retry: the node has no recent block it trusts, and following the
// network from here would be trusting chain data a long-range attacker can forge.
func (n *Node) weakSubjectivityFatal(err error) {
	if n.wsFatal {
		return
	}
	n.wsFatal = true
	n.Stats.ChainSyncNeedCheckpoint++
	n.logf(ports.LogError, "cannot sync: weak-subjectivity period exceeded", "err", err)
	if n.onWeakSubjectivity != nil {
		n.onWeakSubjectivity(err)
	}
}

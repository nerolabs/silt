package chain

import (
	"bytes"
	"crypto/rsa"
	"errors"
	"fmt"
	"sync"

	"github.com/nerolabs/silt/core/advisory"
	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/publishtoken"
	"github.com/nerolabs/silt/ports"
)

// STRICT PAYLOADS (Config.StrictPayloads, genesis key 27).
//
// On a network where strangers can propose blocks, every field a stranger can fill must be
// verified structure with a cap, or AE Laboratories' validators would store whatever bytes a
// stranger chose, forever. This file holds the rules that apply only when the genesis turns them
// on; a network whose genesis predates them keeps validating its own history unchanged.

var (
	// ErrStrictSlashForm: on a strict network, slash evidence is either the compact vote form or a
	// false-repair proof. Evidence that embeds whole blocks carries every byte of those blocks,
	// which a culprit chooses.
	ErrStrictSlashForm = errors.New("chain: strict payloads: slash evidence must be the compact vote form or a false-repair proof")
	// ErrStrictSlashCulprit: the culprit was not a qualified validator at the evidence height.
	// Evidence against anyone else slashes nothing, and would let a throwaway key put bytes on
	// chain.
	ErrStrictSlashCulprit = errors.New("chain: strict payloads: slash evidence names a culprit that was not a qualified validator at the evidence height")
	// ErrVoteEvidence: the compact vote form does not prove a double vote.
	ErrVoteEvidence = errors.New("chain: vote evidence does not prove a double vote")
)

// strictRepairPathMax bounds a false-repair proof's Merkle path: 2^24 shards in one object is far
// beyond any object silt places.
const strictRepairPathMax = 24

// VoteEquivocation is compact slash evidence: two of the culprit's own consensus votes at the same
// height, round and step, over different block hashes. A vote signs its scope and the hash, so the
// two blocks themselves prove nothing more and are not carried. Its free bytes are the two hashes
// and the round, all signed by the culprit, who must be a qualified validator and is slashed.
type VoteEquivocation struct {
	Height uint64      `cbor:"1,keyasint"`
	HashA  ports.Hash  `cbor:"2,keyasint"`
	VoteA  Attestation `cbor:"3,keyasint"`
	HashB  ports.Hash  `cbor:"4,keyasint"`
	VoteB  Attestation `cbor:"5,keyasint"`
}

// checkVoteEquivocation verifies the compact form against the verifier's own chain id. Only the
// chain-bound (era-4) vote phases count: an older vote binds no chain id, so a leg harvested from
// another network would convict.
func checkVoteEquivocation(e *Equivocation, chainID ports.Hash) error {
	v := e.Votes
	if e.FalseRepair != nil || !bytes.Equal(Encode(&e.A), Encode(&Block{})) || !bytes.Equal(Encode(&e.B), Encode(&Block{})) {
		return fmt.Errorf("%w: the vote form carries no blocks", ErrVoteEvidence)
	}
	if v.HashA == v.HashB {
		return fmt.Errorf("%w: the same hash voted twice is not a conflict", ErrVoteEvidence)
	}
	a, b := v.VoteA, v.VoteB
	if !bytes.Equal(a.PubKey, e.Culprit) || !bytes.Equal(b.PubKey, e.Culprit) {
		return fmt.Errorf("%w: a vote is not the culprit's", ErrVoteEvidence)
	}
	chainBound := func(p uint8) bool { return p == PhasePrepareV5 || p == PhasePrecommitV5 }
	if !chainBound(a.Phase) || !chainBound(b.Phase) {
		return fmt.Errorf("%w: only chain-bound votes count", ErrVoteEvidence)
	}
	if a.Round != b.Round || canonicalStep(a.Phase) != canonicalStep(b.Phase) {
		return fmt.Errorf("%w: the votes are not in the same round and step", ErrVoteEvidence)
	}
	s := attScope{ChainID: chainID, Height: v.Height}
	if !verifyAtt(a, s, v.HashA) || !verifyAtt(b, s, v.HashB) {
		return fmt.Errorf("%w: a vote does not verify", ErrVoteEvidence)
	}
	return nil
}

// CompactEquivocation turns block-pair evidence into the compact vote form: the culprit's two
// conflicting chain-bound votes found in the two blocks. ok is false when the pair holds no such
// two votes (for instance, an era-1 proposer double-sign), in which case a strict network cannot
// record it.
func CompactEquivocation(e Equivocation, chainID ports.Hash) (Equivocation, bool) {
	if e.FalseRepair != nil || e.Votes != nil || e.A.Height != e.B.Height {
		return e, e.FalseRepair != nil || e.Votes != nil
	}
	ha, hb := e.A.bodyHash(), e.B.bodyHash()
	if ha == hb {
		return Equivocation{}, false
	}
	s := attScope{ChainID: chainID, Height: e.A.Height}
	votes := func(b *Block, h ports.Hash) []Attestation {
		var out []Attestation
		for _, set := range [][]Attestation{b.PrepareQC, b.Atts} {
			for _, a := range set {
				a = withCulpritKey(a, e.Culprit)
				if (a.Phase == PhasePrepareV5 || a.Phase == PhasePrecommitV5) && bytes.Equal(a.PubKey, e.Culprit) && verifyAtt(a, s, h) {
					out = append(out, a)
				}
			}
		}
		return out
	}
	for _, va := range votes(&e.A, ha) {
		for _, vb := range votes(&e.B, hb) {
			if va.Round == vb.Round && canonicalStep(va.Phase) == canonicalStep(vb.Phase) {
				return Equivocation{Culprit: e.Culprit, Votes: &VoteEquivocation{
					Height: e.A.Height, HashA: ha, VoteA: va, HashB: hb, VoteB: vb,
				}}, true
			}
		}
	}
	return Equivocation{}, false
}

// StrictPayloads reports whether this network's genesis turns on the strict-payload rules.
func (c *Chain) StrictPayloads() bool { return c.cfg.StrictPayloads }

// SlashAdmissible reports whether a block carrying e alone would pass this chain's slash rules
// at the current head: proposer POLICY, so a node never folds evidence its own pre-check refuses
// (which would fail every proposal it makes while the evidence stayed queued).
func (c *Chain) SlashAdmissible(e Equivocation) bool {
	return c.validateSlashes(&Block{Slashes: []Equivocation{e}}) == nil
}

// evidenceHeight is the height the evidence convicts at; false-repair evidence carries none.
func (e *Equivocation) evidenceHeight() (uint64, bool) {
	if e.Votes != nil {
		return e.Votes.Height, true
	}
	return 0, false
}

// strictSlashForm is the strict network's form rule for one proof, before the culprit's
// qualification (which the legacy and v5 paths each read their own way).
func strictSlashForm(e *Equivocation) error {
	switch {
	case e.Votes != nil:
		return nil
	case e.FalseRepair != nil:
		// The tree fixes the path's length from (index, total), so the total is the only size
		// the culprit chooses; bound it so the path is at most strictRepairPathMax hashes.
		if e.FalseRepair.Total < 1 || e.FalseRepair.Total > 1<<strictRepairPathMax {
			return fmt.Errorf("%w: false-repair total %d out of range", ErrStrictSlashForm, e.FalseRepair.Total)
		}
		return nil
	default:
		return ErrStrictSlashForm
	}
}

// strictBlockBytesMax is a strict network's ceiling on one block's encoded size. An honest block
// is bounded by the proposer budgets (2 MiB of registrations and 64 KiB of entries by default),
// its stacked-plot steps, its carrier and its attestations, so this leaves a wide margin; the cap
// sheet measures the largest honest block against it.
const strictBlockBytesMax = 16 << 20

// DefaultEntryBytesCap is the entry ceiling a strict network's genesis commits by default: 32 KiB of
// encoded entries per block. At a block every 45.9 s that is about 5,600 publishes a day carrying
// two issuer endorsements (8.6 KB each) or about 75,000 token-only ones (815 B), and it keeps the
// archival tier's 5-year history inside its budget (TestTrustPlaneGrowthFitsAVolunteerArchivalTier).
const DefaultEntryBytesCap = 32 << 10

// EntryBytes is one entry's size as the entry ceiling counts it: its canonical encoding.
func EntryBytes(e ports.Entry) int {
	raw, err := encMode.Marshal(e)
	if err != nil {
		return 0
	}
	return len(raw)
}

// EntryBytesCap is the ceiling on one block's entry bytes this chain enforces, 0 when it enforces
// none (a network without strict payloads).
func (c *Chain) EntryBytesCap() int { return c.cfg.entryBytesCap() }

func (cfg Config) entryBytesCap() int {
	switch {
	case !cfg.StrictPayloads:
		return 0
	case cfg.EntryBytesCap > 0:
		return cfg.EntryBytesCap
	default:
		return DefaultEntryBytesCap
	}
}

// strictRoundMax bounds a vote's round on a strict network. Rounds advance on timeouts, so an
// honest height reaches a handful; 65536 is far past any live round and leaves a signer at most
// two chosen bytes per vote.
const strictRoundMax = 1 << 16

// strictBondInitsMax and strictBondInitCommitsMax bound a strict block's stacked-plot steps. An
// honest proposer carries its own step and at most two peers' (one of them a commit), so these
// leave headroom; they bound the bytes a fresh key can choose at no cost to about 160 per block.
const (
	strictBondInitsMax       = 8
	strictBondInitCommitsMax = 4
)

// strictUncappedSigners bounds a strict network's attestation lists and per-block counts when its
// genesis sets no MaxBonded. It is sized so the signature lists fit well inside the block cap with
// hybrid signatures: an entry is a hybrid public key (1344 B) plus a hybrid signature (2484 B) plus
// its few scalar fields, about 3.85 KB, and a block carries three lists (the prepare QC, the
// attestations and the carrier). 3 × 640 × 3.85 KB ≈ 7.4 MB, leaving about 9 MB of the 16 MiB cap
// for registrations (a 2 MiB budget), stacked-plot steps and entries. At the Ed25519 widths it was
// 1024; 3 × 1024 × 3.85 KB ≈ 11.8 MB would leave too little.
const strictUncappedSigners = 640

// ErrStrictPayload: a strict network refused a block field a stranger could fill with unchecked
// bytes.
var ErrStrictPayload = errors.New("chain: strict payloads")

// strictSignerCap is the most distinct signers a block can legitimately carry in one attestation
// list: every non-anchor seat, every anchor, and the proposer.
func (cfg Config) strictSignerCap() int {
	if cfg.MaxBonded > 0 {
		return cfg.MaxBonded + len(cfg.Anchors) + 1
	}
	return strictUncappedSigners
}

// strictAnswer is the strict rule for one registration's possession answer. The block rule and the
// check on a submitted registration share it, so a queue never holds one that no block may carry.
func strictAnswer(r *BondReg) error {
	if len(r.Answer) == 0 {
		return nil
	}
	a, err := bond.DecodeAnswer(r.Answer)
	if err != nil {
		return fmt.Errorf("answer: %v", err)
	}
	if re, err := bond.EncodeAnswer(a); err != nil || !bytes.Equal(re, r.Answer) {
		return errors.New("the answer is not in its canonical encoding")
	}
	if len(a.PK) != 0 && !bytes.Equal(a.PK, r.Validator) {
		return errors.New("the answer names another key")
	}
	return nil
}

// strictPayload is a strict network's block-local rules: every field a stranger can fill is
// verified structure, nothing is silently skipped, and every list has a cap. It runs on both
// validation paths beside the other block-local rules.
func strictPayload(cfg Config, chainID ports.Hash, b *Block) error {
	if !cfg.StrictPayloads {
		return nil
	}
	if n := len(Encode(b)); n > strictBlockBytesMax {
		return fmt.Errorf("%w: block of %d bytes exceeds %d", ErrStrictPayload, n, strictBlockBytesMax)
	}
	// The entry ceiling: the archive's entry history grows by at most this much a block.
	if capBytes := cfg.entryBytesCap(); capBytes > 0 {
		sum := 0
		for _, e := range b.Entries {
			sum += EntryBytes(e)
		}
		if sum > capBytes {
			return fmt.Errorf("%w: %d entries of %d encoded bytes exceed the %d-byte entry ceiling", ErrStrictPayload, len(b.Entries), sum, capBytes)
		}
	}
	limit := cfg.strictSignerCap()
	// Attestation lists: every entry a distinct, well-formed signature over THIS block. A skipped
	// entry is not hash-covered, so it would be bytes anyone serving or committing the block chose.
	h := b.Hash()
	s := attScope{ChainID: chainID, Height: b.Height}
	for name, list := range map[string][]Attestation{"prepare QC": b.PrepareQC, "attestations": b.Atts} {
		if len(list) > limit {
			return fmt.Errorf("%w: %s carry %d entries, at most %d (with no MaxBonded the cap is %d: 3 lists × %d × ~3.85 KB hybrid entries ≈ 7.4 MB of the %d-byte block cap)",
				ErrStrictPayload, name, len(list), limit, strictUncappedSigners, strictUncappedSigners, strictBlockBytesMax)
		}
		seen := map[ports.NodeID]bool{}
		for _, a := range list {
			if len(a.PubKey) != hybridsig.PublicKeySize || len(a.Sig) != hybridsig.SignatureSize {
				return fmt.Errorf("%w: a malformed entry in the %s", ErrStrictPayload, name)
			}
			id := a.AttesterID()
			if seen[id] {
				return fmt.Errorf("%w: %s signs the %s twice", ErrStrictPayload, id, name)
			}
			seen[id] = true
			if !verifyAtt(a, s, h) {
				return fmt.Errorf("%w: an entry in the %s does not verify", ErrStrictPayload, name)
			}
		}
	}
	// The carrier: its entries already verify over the parent and are distinct; strict networks
	// also bound their number by the signer cap and their round (signed, but the signer's choice).
	if len(b.LastCommit) > limit {
		return fmt.Errorf("%w: the carrier holds %d entries, at most %d", ErrStrictPayload, len(b.LastCommit), limit)
	}
	for _, a := range b.LastCommit {
		if a.Round >= strictRoundMax {
			return fmt.Errorf("%w: a carried precommit at round %d", ErrStrictPayload, a.Round)
		}
	}
	for _, list := range [][]Attestation{b.PrepareQC, b.Atts} {
		for _, a := range list {
			if a.Round >= strictRoundMax {
				return fmt.Errorf("%w: a vote at round %d", ErrStrictPayload, a.Round)
			}
		}
	}
	// Registrations: the possession answer decodes to exactly the bytes it was sent as, and names
	// no key but the registrant's.
	for i := range b.BondRegs {
		if err := strictAnswer(&b.BondRegs[i]); err != nil {
			return fmt.Errorf("%w: registration %d: %v", ErrStrictPayload, i, err)
		}
	}
	// Stacked-plot steps: bounded in number; a commit carries no proof fields; a proof decodes to
	// exactly its bytes.
	if len(b.BondInits) > strictBondInitsMax {
		return fmt.Errorf("%w: %d stacked-plot steps, at most %d", ErrStrictPayload, len(b.BondInits), strictBondInitsMax)
	}
	commits := 0
	for i := range b.BondInits {
		e := &b.BondInits[i]
		if !e.IsProve() {
			// A commit's root is checked only when its proof arrives, and a fresh key can commit, so
			// its root and size are the one place a stranger chooses bytes at no cost; bound them.
			if commits++; commits > strictBondInitCommitsMax {
				return fmt.Errorf("%w: more than %d stacked-plot commits", ErrStrictPayload, strictBondInitCommitsMax)
			}
			continue
		}
		if len(e.Proof) == 0 {
			continue // shed below the horizon; the digest stands in for it
		}
		p, err := bond.DecodeLayerProof(e.Proof)
		if err != nil {
			return fmt.Errorf("%w: stacked-plot proof %d: %v", ErrStrictPayload, i, err)
		}
		if re, err := bond.EncodeLayerProof(p); err != nil || !bytes.Equal(re, e.Proof) {
			return fmt.Errorf("%w: stacked-plot proof %d is not in its canonical encoding", ErrStrictPayload, i)
		}
	}
	// Issuer keys: no repeated (epoch, issuer), and a bounded number.
	if max := limit * int(IssuerKeyPrePublish+1); len(b.IssuerKeys) > max {
		return fmt.Errorf("%w: %d issuer-key registrations, at most %d", ErrStrictPayload, len(b.IssuerKeys), max)
	}
	type epochIssuer struct {
		epoch uint64
		id    ports.NodeID
	}
	keys := map[epochIssuer]bool{}
	for i := range b.IssuerKeys {
		k := epochIssuer{b.IssuerKeys[i].Epoch, b.IssuerKeys[i].IssuerID()}
		if keys[k] {
			return fmt.Errorf("%w: issuer %s registers epoch %d twice", ErrStrictPayload, k.id, k.epoch)
		}
		keys[k] = true
	}
	// Advisory: only distinct, valid maintainer signatures.
	if b.Advisory != nil {
		if err := advisory.Strict(*b.Advisory, chainID, cfg.Maintainers); err != nil {
			return fmt.Errorf("%w: advisory: %v", ErrStrictPayload, err)
		}
	}
	return nil
}

// verifyToken is the token rule: Verify, or on a strict network VerifyStrict, which refuses the
// signatures Verify would skip. On a strict closed-publishing network with pinned keys, every
// signature is checked against its genesis-pinned key and none is skipped (pinnedTokenRule): the
// verdict then depends only on the chain, never on which keys a node has fetched.
//
// chainID is this network's identity: every token signature is over chainID ‖ serial, so a token
// signed for another network verifies nowhere here, whatever key it was signed under.
func (cfg Config) verifyToken(chainID ports.Hash, tok ports.PublishToken, k int, issuerKey func(ports.NodeID) *rsa.PublicKey, signers func(ports.NodeID) bool,
	h uint64, committed publishKeyView) error {
	if !cfg.StrictPayloads {
		return publishtoken.Verify(chainID, tok, k, issuerKey, signers)
	}
	if cfg.publishKeysOnChain() {
		// An open-publishing strict network: committed keys only, never a fetched one.
		return committedTokenRule(chainID, tok, k, cfg.strictSignerCap(), h, committed, signers)
	}
	if len(cfg.TokenIssuers) > 0 {
		// A strict closed-publishing network always checks tokens from its genesis. One that names
		// issuers but pins no keys can check none, so it accepts none: it never falls back to
		// keys a node fetched, whichever code built the chain.
		if len(cfg.TokenIssuerKeys) == 0 {
			return fmt.Errorf("%w: this network names token issuers but pins no publish keys", publishtoken.ErrBadSig)
		}
		return cfg.pinnedTokenRule(chainID, tok, k)
	}
	return publishtoken.VerifyStrict(chainID, tok, k, cfg.strictSignerCap(), issuerKey, signers)
}

// pinnedTokenRule checks a token entirely from the genesis: an exact serial, at least k and at
// most one signature per issuer, every signer a named issuer with a pinned key, and every
// signature valid under that key. Nothing is skipped and nothing is fetched.
func (cfg Config) pinnedTokenRule(chainID ports.Hash, tok ports.PublishToken, k int) error {
	if len(tok.Serial) != blindtoken.SerialSize {
		return fmt.Errorf("%w: serial of %d bytes", publishtoken.ErrBadSig, len(tok.Serial))
	}
	if len(tok.Sigs) > len(cfg.TokenIssuers) {
		return fmt.Errorf("%w: %d signatures, at most %d", publishtoken.ErrBadSig, len(tok.Sigs), len(cfg.TokenIssuers))
	}
	seen := map[ports.NodeID]bool{}
	for _, s := range tok.Sigs {
		if seen[s.Validator] {
			return fmt.Errorf("%w: validator %s signs twice", publishtoken.ErrBadSig, s.Validator)
		}
		seen[s.Validator] = true
		pub := pinnedIssuerKey(cfg.TokenIssuerKeys[s.Validator])
		if pub == nil || !cfg.IsTokenIssuer(s.Validator) {
			return fmt.Errorf("%w: %s has no publish key pinned in this network's genesis", publishtoken.ErrBadSig, s.Validator)
		}
		if !blindtoken.Verify(pub, chainID, tok.Serial, s.Sig) {
			return fmt.Errorf("%w: validator %s", publishtoken.ErrBadSig, s.Validator)
		}
	}
	if len(seen) < k {
		return fmt.Errorf("%w: %d of %d", publishtoken.ErrInsufficientSigs, len(seen), k)
	}
	return nil
}

// pinnedKeys caches parsed pinned keys by their bytes: a genesis names a handful.
var pinnedKeys sync.Map

func pinnedIssuerKey(raw []byte) *rsa.PublicKey {
	if len(raw) == 0 {
		return nil
	}
	if v, ok := pinnedKeys.Load(string(raw)); ok {
		return v.(*rsa.PublicKey)
	}
	pub, err := blindtoken.ParsePub(raw)
	if err != nil {
		return nil
	}
	pinnedKeys.Store(string(raw), pub)
	return pub
}

// DedupAttestations keeps the first attestation from each signer, in order. A proposer applies it
// to its own certificates before committing: a retried or late reply can repeat a signer, which a
// strict network refuses, and the first entry is the one any earlier check (the carried
// self-prepare) was satisfied by.
func DedupAttestations(list []Attestation) []Attestation {
	seen := make(map[ports.NodeID]bool, len(list))
	out := list[:0:0]
	for _, a := range list {
		id := a.AttesterID()
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, a)
	}
	return out
}

// reapHeight is the height whose block removes an unfinished record: the end of its cooldown. A
// finished record (Done) has none.
func (r BondInitRec) reapHeight() (uint64, bool) {
	if r.Done() {
		return 0, false
	}
	return r.deadline() + stackCooldown, true
}

// reindexInit moves id in initDue from the reap height of its old record to that of its new one.
func (c *Chain) reindexInit(id ports.NodeID, old BondInitRec, existed bool, next BondInitRec) {
	if existed {
		if h, ok := old.reapHeight(); ok {
			initDueRemove(c.initDue, id, h)
		}
	}
	if h, ok := next.reapHeight(); ok {
		if c.initDue[h] == nil {
			c.initDue[h] = map[ports.NodeID]struct{}{}
		}
		c.initDue[h][id] = struct{}{}
	}
}

func initDueRemove(m map[uint64]map[ports.NodeID]struct{}, id ports.NodeID, h uint64) {
	if b := m[h]; b != nil {
		delete(b, id)
		if len(b) == 0 {
			delete(m, h)
		}
	}
}

// sweepInits is a strict network's end-of-block reap: every record still indexed at this height
// has expired and its cooldown has ended, so it holds nothing a later step needs. A record that
// carries an earlier completed bond shrinks to that bond (finishedOnly); any other is deleted.
// Records this block touched were reindexed already, so none of them is reaped.
func (c *Chain) sweepInits(b Block) {
	ids := c.initDue[b.Height]
	for id := range ids {
		rec := c.bondInit[id]
		if rec.Final != (ports.Hash{}) {
			c.bondInit[id] = finishedOnly(rec)
		} else {
			delete(c.bondInit, id)
		}
	}
	delete(c.initDue, b.Height)
}

// finishedOnly is the record an identity keeps once an unfinished re-initialization is reaped: its
// last completed bond, as a finished record, so a v6 registration still finds its final root.
func finishedOnly(r BondInitRec) BondInitRec {
	return BondInitRec{Size: r.FinalSize, Layer: StackLayers - 1, Root: r.Final, Proved: true, Final: r.Final, FinalSize: r.FinalSize}
}

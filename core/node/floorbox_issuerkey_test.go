package node

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/publishtoken"
	"github.com/nerolabs/silt/ports"
)

// swarmTokens makes the witnessable swarm a network that requires publish tokens (quorum 1): every
// validator is a token issuer with its own RSA key, and every entry carries a token signed by one
// of them (signer). A nil *swarmTokens is a network without tokens, whose entries carry none.
type swarmTokens struct {
	keys    map[ports.NodeID]*rsa.PrivateKey
	signer  ports.NodeID
	chainID blindtoken.ChainID // the network's chain id, which every token is bound to
}

// issue gives each validator an issuer key; ids[1] signs the swarm's tokens.
func (tk *swarmTokens) issue(t *testing.T, ids []*identity.Identity) {
	t.Helper()
	tk.keys = map[ports.NodeID]*rsa.PrivateKey{}
	for _, id := range ids {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		tk.keys[id.NodeID()] = k
	}
	tk.signer = ids[1].NodeID()
}

// lookup is the validators' issuer-key lookup: they know every issuer's key from the start, so
// only the box ever has to fetch one.
func (tk *swarmTokens) lookup(v ports.NodeID) *rsa.PublicKey {
	if k, ok := tk.keys[v]; ok {
		return &k.PublicKey
	}
	return nil
}

// entry is mkEntry(label) carrying a valid token from the signer.
func (tk *swarmTokens) entry(t *testing.T, label string) ports.Entry {
	t.Helper()
	e := mkEntry(label)
	if tk == nil {
		return e
	}
	serial := sha256.Sum256([]byte("swarm-token/" + label))
	key := tk.keys[tk.signer]
	blinded, secret, err := blindtoken.Blind(rand.Reader, &key.PublicKey, tk.chainID, serial[:])
	if err != nil {
		t.Fatal(err)
	}
	blindSig, err := blindtoken.SignBlinded(rand.Reader, key, blinded)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := blindtoken.Unblind(&key.PublicKey, tk.chainID, serial[:], blindSig, secret)
	if err != nil {
		t.Fatal(err)
	}
	e.Token = &ports.PublishToken{Serial: serial[:], Sigs: []ports.TokenSig{{Validator: tk.signer, Sig: sig}}}
	return e
}

// signerNode is the validator whose key signs the swarm's tokens.
func (s witnessableSwarm) signerNode(t *testing.T) *Node {
	t.Helper()
	for _, nd := range []*Node{s.server, s.second} {
		if nd.ID() == s.tok.signer {
			return nd
		}
	}
	t.Fatal("FIXTURE: the token signer is neither the server nor the second provider")
	return nil
}

// TestAFloorBoxMissingAnIssuerKeyWaitsAndNeverRefuses: a token signature the box cannot check yet,
// because it does not hold the signer's issuer key, makes the block one it cannot judge yet, never
// an invalid one. The box reports a named not-yet (WAITING), then UNDECIDABLE once the key has not
// come within floorBoxIssuerKeyWait, and ACCEPTED as soon as the key arrives. It never reports
// REFUSED for the block the network committed. Before this rule the box refused it "0 of 1" and
// accepted it one pass later.
//
// Ablation: in judgeAbovePin, report the box's Reject as it stands; the first audit is REFUSED.
func TestAFloorBoxMissingAnIssuerKeyWaitsAndNeverRefuses(t *testing.T) {
	s := witnessableValidatorsWith(t, &swarmTokens{})
	peers := []ports.NodeID{s.server.ID()}
	pin := FloorBoxPin{Height: s.parent.Height, Hash: s.head, ChainID: s.server.Chain().ChainID()}
	s.commitOneMore(t, "above-the-pin")

	// The signer stops serving its issuer key, so the box cannot learn it.
	signer := s.signerNode(t)
	der := signer.issuerKeyDER
	signer.issuerKeyDER = nil
	if s.box.IssuerKeyOf(signer.ID()) != nil {
		t.Fatal("CONTROL: the box already holds the signer's issuer key, so nothing here is missing")
	}

	notRefused := func(step string, v FloorBoxVerdict) {
		t.Helper()
		if v.Outcome == chain.Reject {
			t.Fatalf("%s: the box REFUSED the block the network committed: %v", step, v.Err)
		}
	}
	v := s.audit(t, pin, peers)
	notRefused("key withheld", v)
	if !errors.Is(v.Err, ErrFloorBoxIssuerKeysPending) || len(v.MissingKeys) != 1 || v.MissingKeys[0] != signer.ID() {
		t.Fatalf("key withheld: want a pending verdict naming the signer; got %s / %v, missing %v", v.Outcome, v.Err, v.MissingKeys)
	}
	if v.Outcome == chain.Accept {
		t.Fatal("key withheld: ACCEPTED a token the box could not check")
	}

	// The wait is bounded: past it, the box says it cannot decide, by name, and still does not refuse.
	s.sched.RunUntil(s.sched.Now().Add(floorBoxIssuerKeyWait + ports.Second))
	v = s.audit(t, pin, peers)
	notRefused("past the wait", v)
	if !errors.Is(v.Err, ErrFloorBoxIssuerKeysUndecidable) || len(v.MissingKeys) != 1 {
		t.Fatalf("past the wait: want UNDECIDABLE naming the signer; got %s / %v, missing %v", v.Outcome, v.Err, v.MissingKeys)
	}

	// The signer serves its key again. The box's own fetch, not the node's backoff, picks it up,
	// and the box accepts.
	signer.issuerKeyDER = der
	for i := 0; ; i++ {
		v = s.audit(t, pin, peers)
		notRefused("key served", v)
		if v.Outcome == chain.Accept {
			break
		}
		if i == 2 {
			t.Fatalf("key served: three audits and no accept; last %s / %v", v.Outcome, v.Err)
		}
	}
	if s.box.floorBoxPending.hash != (ports.Hash{}) {
		t.Fatal("an accepted block left its pending mark behind")
	}
}

// TestAFloorBoxStillRefusesABadTokenWithEveryKeyHeld is the control: the not-yet covers only a key
// the box lacks. With every issuer key held, a token short of the quorum and a token with a forged
// signature are each REFUSED, as a tree-holding node refuses them.
func TestAFloorBoxStillRefusesABadTokenWithEveryKeyHeld(t *testing.T) {
	s := witnessableValidatorsWith(t, &swarmTokens{})
	for id, k := range s.tok.keys {
		s.box.peerIssuerKeys[id] = &k.PublicKey
	}
	peers := []ports.NodeID{s.server.ID()}
	good := s.tok.entry(t, "the-bad-candidate")
	for _, tc := range []struct {
		name   string
		tamper func(tok *ports.PublishToken)
		want   error
	}{
		{"no signature", func(tok *ports.PublishToken) { tok.Sigs = nil }, publishtoken.ErrInsufficientSigs},
		{"forged signature", func(tok *ports.PublishToken) {
			tok.Sigs[0].Sig = append([]byte(nil), tok.Sigs[0].Sig...)
			tok.Sigs[0].Sig[7] ^= 1
		}, publishtoken.ErrBadSig},
	} {
		e := good
		tok := *good.Token
		tok.Sigs = append([]ports.TokenSig(nil), good.Token.Sigs...)
		tc.tamper(&tok)
		e.Token = &tok
		b := mintUncheckedCandidate(t, s.server.Chain(), s.ids, e)
		judge := func() FloorBoxVerdict {
			var got FloorBoxVerdict
			fired := 0
			s.box.judgeAbovePin(s.mkBox(s.server.Chain().ChainID()), &b, peers, s.head, func(v FloorBoxVerdict) { fired++; got = v })
			s.sched.Run()
			if fired != 1 {
				t.Fatalf("%s: the verdict fired %d times", tc.name, fired)
			}
			return got
		}
		got := judge()
		if errors.Is(got.Err, ErrFloorBoxIssuerKeysPending) && errors.Is(tc.want, publishtoken.ErrBadSig) {
			// The box's keys are fetched ones, so a failed signature first re-asks the signer
			// (it may have replaced its key). The signer serves the same key: the forgery stands.
			got = judge()
		}
		if got.Outcome != chain.Reject || !errors.Is(got.Err, tc.want) {
			t.Fatalf("%s: with every key held the box must REFUSE for %v; got %s / %v", tc.name, tc.want, got.Outcome, got.Err)
		}
		// Judged again inside the re-check interval: the same refusal, and the signer is not
		// re-asked.
		asked := s.box.floorBoxKeyRechecked[s.tok.signer]
		if again := judge(); again.Outcome != chain.Reject || !errors.Is(again.Err, tc.want) {
			t.Fatalf("%s: judged again, want the same refusal; got %s / %v", tc.name, again.Outcome, again.Err)
		}
		if s.box.floorBoxKeyRechecked[s.tok.signer] != asked || s.box.floorBoxKeyFetching[s.tok.signer] {
			t.Fatalf("%s: the signer was re-asked inside the re-check interval", tc.name)
		}
	}
}

// TestAFloorBoxRechecksAReplacedIssuerKeyAndNeverRefuses: a validator that replaces its issuer key
// (a restored store, say) signs tokens the network accepts under its new key, while a box that
// fetched the old one sees the signature fail. The box re-asks the signer and reports the block as
// one it cannot judge yet (WAITING, naming the signer), never REFUSED, and accepts it once it holds
// the new key. CONTROL: TestAFloorBoxStillRefusesABadTokenWithEveryKeyHeld, where a forgery under
// the current key is refused after its one re-check.
//
// Ablation: drop the SigError arm in judgeAbovePin; the first audit is REFUSED.
func TestAFloorBoxRechecksAReplacedIssuerKeyAndNeverRefuses(t *testing.T) {
	s := witnessableValidatorsWith(t, &swarmTokens{})
	peers := []ports.NodeID{s.server.ID()}
	pin := FloorBoxPin{Height: s.parent.Height, Hash: s.head, ChainID: s.server.Chain().ChainID()}
	signer := s.signerNode(t)
	s.box.FetchIssuerKey(signer.ID(), func(error) {})
	s.sched.Run()
	if s.box.IssuerKeyOf(signer.ID()) == nil {
		t.Fatal("FIXTURE: the box did not learn the signer's key")
	}
	// The signer replaces its key; the network checks tokens against the new one.
	newKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer.EnableTokenIssuer(rand.Reader, newKey)
	s.tok.keys[signer.ID()] = newKey
	s.commitOneMore(t, "after-the-key-change")

	v := s.audit(t, pin, peers)
	if v.Outcome == chain.Reject {
		t.Fatalf("the box REFUSED the committed block for a signature under the signer's new key: %v", v.Err)
	}
	if !errors.Is(v.Err, ErrFloorBoxIssuerKeysPending) || len(v.MissingKeys) != 1 || v.MissingKeys[0] != signer.ID() {
		t.Fatalf("want a pending verdict naming the signer while its key is re-checked; got %s / %v, missing %v", v.Outcome, v.Err, v.MissingKeys)
	}
	if v = s.audit(t, pin, peers); v.Outcome != chain.Accept {
		t.Fatalf("after the re-check the box must accept; got %s / %v", v.Outcome, v.Err)
	}
}

// mintUncheckedCandidate is mintCandidate without the full-node oracle: the block is built and
// certified exactly as the propose path builds an honest one, but its entry may break a rule.
func mintUncheckedCandidate(t *testing.T, c *chain.Chain, ids []*identity.Identity, e ports.Entry) chain.Block {
	t.Helper()
	prev, h := c.Head()
	b := &chain.Block{Height: h, Prev: prev, Entries: []ports.Entry{e}}
	b.LastCommit = c.HeadCarrier()
	if err := c.PopulateEra4Roots(b); err != nil {
		t.Fatalf("populate the candidate's roots: %v", err)
	}
	chain.Sign(b, ids[0].Signer())
	for _, id := range ids {
		b.PrepareQC = append(b.PrepareQC, chain.AttestAt(b, id.Signer(), 0, chain.PhasePrepare, c.ChainID()))
		b.Atts = append(b.Atts, chain.AttestAt(b, id.Signer(), 0, chain.PhasePrecommit, c.ChainID()))
	}
	if err := c.ValidateCommit(b); err == nil {
		t.Fatal("CONTROL VACUOUS: the full node accepts this candidate, so its refusal proves nothing")
	}
	return *b
}

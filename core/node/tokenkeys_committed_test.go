package node

import (
	"crypto/rand"
	"errors"
	mrand "math/rand"
	"testing"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/publishtoken"
	"github.com/nerolabs/silt/ports"
)

// TestOnACommittedKeyNetworkTheCommittedKeyDecides: on a network that commits its publish keys on
// chain (strict, no genesis issuers), a token signature counts only under its signer's committed
// key, and no fetched or cached key can change that. So the node never asks a signer for its key
// (the submission and attester prefetch), never re-asks one after a signature fails (the stale-key
// refresh), and never reads a refusal as "not checked yet": a failure under the committed key is a
// refusal.
//
// Red before: the prefetch asked the signer for a key it had never committed, and a signature
// failure under a cached key started a re-ask and read as "not checked yet".
//
// CONTROLS: a token under the committed key is accepted on this network; on a network that fetches
// keys the refresh still re-learns a replaced key (TestAReplacedIssuerKeyIsRelearnedAfterOneRefresh,
// whose rig commits no keys).
func TestOnACommittedKeyNetworkTheCommittedKeyDecides(t *testing.T) {
	s := newPKSwarm(t)
	if !s.a.chain.PublishKeysOnChain() {
		t.Fatal("FIXTURE: the swarm must commit its publish keys on chain")
	}
	served := pkRSA(t)
	s.b.EnableTokenIssuer(rand.Reader, served) // b serves a key it has not committed
	rng := mrand.New(mrand.NewSource(11))
	serial, _ := blindtoken.NewSerial(rng)
	e := mkEntry("committed-key-decides")
	e.Token = &ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: s.b.id, Sig: []byte{1}}}}

	// No prefetch: a submission and an attester's judgement go ahead at once, asking no one.
	asked := s.net.Stats.Kinds[ports.MsgGetIssuerKey]
	sub, blk := false, false
	s.a.PrefetchTokenIssuerKeys(e, func() { sub = true })
	s.a.PrefetchBlockTokenIssuerKeys(&chain.Block{Entries: []ports.Entry{e}}, func() { blk = true })
	drainHeld(t, s.net, fifo)
	if !sub || !blk || s.net.Stats.Kinds[ports.MsgGetIssuerKey] != asked || s.a.IssuerKeyOf(s.b.id) != nil {
		t.Fatalf("a committed-key network asked a signer for its key (submission done %v, block done %v, %d asked)",
			sub, blk, s.net.Stats.Kinds[ports.MsgGetIssuerKey]-asked)
	}

	// No reclassification: the uncommitted signer's token is refused, not "not checked yet".
	if err := s.a.ValidateEntrySubmission(e); err == nil || errors.Is(err, ErrTokenSignerKeysUnavailable) {
		t.Fatalf("a token without a committed key must be refused outright; got %v", err)
	}

	// No refresh: even a cached key and a signature failure naming its signer start no re-ask.
	s.a.peerIssuerKeys[s.b.id] = &served.PublicKey
	sigErr := &publishtoken.SigError{Validator: s.b.id}
	if out := s.a.tokenCheckOutcome(sigErr, e.Token); out != error(sigErr) {
		t.Fatalf("a signature failure on a committed-key network must stand; got %v", out)
	}
	drainHeld(t, s.net, fifo)
	if s.net.Stats.Kinds[ports.MsgGetIssuerKey] != asked || s.a.issuerKeyRefreshing[s.b.id] {
		t.Fatal("a signature failure on a committed-key network re-asked the signer")
	}

	// CONTROL: b commits its key; a token under it is accepted, and a forgery under it refused.
	s.b.submitOwnPublishKey([]ports.NodeID{s.a.id})
	drainHeld(t, s.net, fifo)
	if err := s.proposeKeysOnly(t); err != nil {
		t.Fatalf("setup: committing b's key: %v", err)
	}
	iss := blindtoken.NewIssuer(rand.Reader, served)
	cid := blindtoken.ChainID(s.a.chain.ChainID())
	blinded, secret, _ := blindtoken.Blind(rng, iss.Public(), cid, serial)
	bs, _ := iss.Issue(cid, func() error { return nil }, blinded)
	sig, err := blindtoken.Unblind(iss.Public(), cid, serial, bs, secret)
	if err != nil {
		t.Fatal(err)
	}
	good := mkEntry("committed-key-accepted")
	good.Token = &ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: s.b.id, Sig: sig}}}
	if err := s.a.ValidateEntrySubmission(good); err != nil {
		t.Fatalf("CONTROL: a token under the committed key must be accepted: %v", err)
	}
	forged := good
	fs := append([]byte(nil), sig...)
	fs[len(fs)-1] ^= 1
	forged.Token = &ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: s.b.id, Sig: fs}}}
	if err := s.a.ValidateEntrySubmission(forged); err == nil || errors.Is(err, ErrTokenSignerKeysUnavailable) {
		t.Fatalf("CONTROL: a forgery under the committed key must be refused outright; got %v", err)
	}
}

package node

import (
	"crypto/rand"
	"crypto/rsa"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// TestAnUnknownTokenSignerTriggersAKeyFetch. A validator verifying a token signed by an
// issuer whose key it never fetched ignored the signature, and kept ignoring it: the
// takedown on a matured field network was refused "0 of 2" round after round. The chain's
// key lookup now fetches an unknown signer's key, once per backoff, so the next round can
// verify it.
func TestAnUnknownTokenSignerTriggersAKeyFetch(t *testing.T) {
	r := newNetgetRig(t)
	issuer, verifier := r.nodes[0], r.nodes[1]
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer.EnableTokenIssuer(rand.Reader, key)

	if verifier.IssuerKeyOf(issuer.ID()) != nil {
		t.Fatal("CONTROL: the verifier already knew the issuer's key, so nothing here is unknown")
	}
	if verifier.IssuerKeyOrFetch(issuer.ID()) != nil {
		t.Fatal("the lookup returned a key it could not have had yet")
	}
	if verifier.IssuerKeyOrFetch(issuer.ID()); len(verifier.issuerKeyAsked) != 1 {
		t.Fatalf("a second lookup inside the backoff must not ask again: %d outstanding", len(verifier.issuerKeyAsked))
	}
	r.sched.Run()
	pub := verifier.IssuerKeyOrFetch(issuer.ID())
	if pub == nil || pub.N.Cmp(key.PublicKey.N) != 0 {
		t.Fatal("after the fetch completed the verifier still did not hold the issuer's key")
	}
	if len(verifier.issuerKeyAsked) != 0 {
		t.Fatal("a fetched key left its backoff entry behind")
	}
}

// TestASubmissionWaitsForItsSignersKeys: a publish has one try, so its submission fetches the
// issuer key of every token signer this node has not learned before checking the token, instead of
// refusing it "1 of 2" while a fetch is in flight (the Try silt start-up failure). The fetches are
// bounded, since anyone can submit: only for a signer whose signature could count, and a signer
// whose fetch failed is not asked again within the retry window. CONTROLS: an entry without a
// token, and one whose signers are known, proceed at once; a non-signer ID gets no request; the
// failed signer is asked again once the window has passed.
func TestASubmissionWaitsForItsSignersKeys(t *testing.T) {
	r := newNetgetRig(t)
	issuer, verifier, keyless, outsider := r.nodes[0], r.nodes[1], r.nodes[2], r.nodes[5]
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer.EnableTokenIssuer(rand.Reader, key)
	// The verifier's chain: the issuer, the verifier and a keyless node are launch anchors, so their
	// signatures could count; the outsider is no one.
	vid := identity.FromSeed(3001)
	anchors := map[ports.NodeID]bool{issuer.ID(): true, verifier.ID(): true, keyless.ID(): true}
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("genesis-prefetch")}}
	chain.Sign(g, vid.Signer())
	ch := chain.New(chain.Config{Quorum: 1, MinBond: 1 << 20, Anchors: anchors, AnchorQuorum: 2, MatureValidators: 99, ByzantineQuorum: true},
		func(ports.NodeID) int64 { return 0 })
	verifier.EnableChain(ch, vid.Signer())
	verifier.EnableObjectiveChain()
	if err := ch.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	tokenBy := func(ids ...ports.NodeID) ports.Entry {
		tok := &ports.PublishToken{Serial: []byte("s")}
		for _, id := range ids {
			tok.Sigs = append(tok.Sigs, ports.TokenSig{Validator: id, Sig: []byte{1}})
		}
		return ports.Entry{Root: ports.HashBytes([]byte("e")), Token: tok}
	}
	prefetch := func(e ports.Entry) (proceededAtOnce bool, requests int) {
		sent, done := r.net.Stats.Sent, false
		verifier.PrefetchTokenIssuerKeys(e, func() { done = true })
		proceededAtOnce = done
		r.sched.Run()
		if !done {
			t.Fatal("the submission never proceeded")
		}
		return proceededAtOnce, r.net.Stats.Sent - sent
	}

	// A signer whose signature could count: the submission waits for its key.
	if atOnce, _ := prefetch(tokenBy(issuer.ID())); atOnce {
		t.Fatal("the submission proceeded before the signer's key was fetched")
	}
	if pub := verifier.IssuerKeyOf(issuer.ID()); pub == nil || pub.N.Cmp(key.PublicKey.N) != 0 {
		t.Fatal("the submission proceeded without the signer's key")
	}
	// Controls: no token, every signer known.
	for name, e := range map[string]ports.Entry{"no token": {Root: ports.HashBytes([]byte("n"))}, "every signer known": tokenBy(issuer.ID())} {
		if atOnce, req := prefetch(e); !atOnce || req != 0 {
			t.Fatalf("CONTROL FAILED (%s): at once %v, %d requests", name, atOnce, req)
		}
	}
	// The bound: an ID whose signature could not count is never fetched.
	if atOnce, req := prefetch(tokenBy(outsider.ID())); !atOnce || req != 0 {
		t.Fatalf("a token naming a non-signer made the node fetch its key: at once %v, %d requests", atOnce, req)
	}
	// A failed fetch is cached: the keyless anchor is asked once, not on every submission.
	if _, req := prefetch(tokenBy(keyless.ID())); req == 0 {
		t.Fatal("CONTROL FAILED: the keyless anchor was not asked at all")
	}
	if atOnce, req := prefetch(tokenBy(keyless.ID())); !atOnce || req != 0 {
		t.Fatalf("a signer whose fetch failed was asked again inside the retry window: %d requests", req)
	}
	r.sched.RunUntil(r.sched.Now().Add(issuerKeyRetry + ports.Second))
	if _, req := prefetch(tokenBy(keyless.ID())); req == 0 {
		t.Fatal("CONTROL FAILED: after the retry window the failed signer was not asked again")
	}
}

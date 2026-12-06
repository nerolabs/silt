package node

import (
	"crypto/rand"
	"crypto/rsa"
	"testing"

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
// refusing it "1 of 2" while a fetch is in flight (the Try silt start-up failure). CONTROL: an
// entry without a token, and one whose signers are all known, proceed at once without a request.
func TestASubmissionWaitsForItsSignersKeys(t *testing.T) {
	r := newNetgetRig(t)
	issuer, verifier := r.nodes[0], r.nodes[1]
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer.EnableTokenIssuer(rand.Reader, key)
	if verifier.IssuerKeyOf(issuer.ID()) != nil {
		t.Fatal("CONTROL: the verifier already knew the issuer's key")
	}
	e := ports.Entry{Root: ports.HashBytes([]byte("e")), Token: &ports.PublishToken{Serial: []byte("s"),
		Sigs: []ports.TokenSig{{Validator: issuer.ID(), Sig: []byte{1}}}}}
	done := false
	verifier.PrefetchTokenIssuerKeys(e, func() { done = true })
	if done {
		t.Fatal("the submission proceeded before the signer's key was fetched")
	}
	r.sched.Run()
	if !done {
		t.Fatal("the submission never proceeded after the fetch")
	}
	if pub := verifier.IssuerKeyOf(issuer.ID()); pub == nil || pub.N.Cmp(key.PublicKey.N) != 0 {
		t.Fatal("the submission proceeded without the signer's key")
	}

	for name, entry := range map[string]ports.Entry{
		"no token":           {Root: ports.HashBytes([]byte("n"))},
		"every signer known": e,
	} {
		sent := r.net.Stats.Sent
		proceeded := false
		verifier.PrefetchTokenIssuerKeys(entry, func() { proceeded = true })
		if !proceeded || r.net.Stats.Sent != sent {
			t.Fatalf("CONTROL FAILED (%s): proceeded=%v, requests sent %d", name, proceeded, r.net.Stats.Sent-sent)
		}
	}
}

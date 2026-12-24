package node

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/publishtoken"
	"github.com/nerolabs/silt/ports"
)

// THE TOKEN-KEY RULE, ACROSS THE NODE: a token signer's issuer key this node lacks, or holds stale,
// makes a token "not checked yet", never "invalid". These gates drive the witnessable swarm (four
// validators on their own consensus path) with publish tokens required (quorum 1), each validator
// a token issuer, and every key cache cold: no validator has fetched another's key.

type tokenRig struct {
	witnessableSwarm
	keys map[ports.NodeID]*rsa.PrivateKey
}

func newTokenRig(t *testing.T) *tokenRig {
	t.Helper()
	// The swarm's genesis commits a token quorum of 1 and makes every validator an issuer. Its
	// validators built their chain on known keys; from here each checks tokens as a daemon does,
	// through its own node, which holds no other validator's key yet.
	s := witnessableValidatorsWith(t, &swarmTokens{})
	for _, nd := range s.nodes {
		nd.Chain().SetIssuerKeyFetch(nd.IssuerKeyOrFetch)
	}
	return &tokenRig{witnessableSwarm: s, keys: s.tok.keys}
}

// entry is a publish entry carrying a token signed by signer under its current issuer key.
func (r *tokenRig) entry(t *testing.T, label string, signer ports.NodeID) ports.Entry {
	t.Helper()
	e := mkEntry(label)
	serial := sha256.Sum256([]byte("token-rig/" + label))
	key := r.keys[signer]
	cid := blindtoken.ChainID(r.server.Chain().ChainID())
	blinded, secret, err := blindtoken.Blind(rand.Reader, &key.PublicKey, cid, serial[:])
	if err != nil {
		t.Fatal(err)
	}
	blindSig, err := blindtoken.SignBlinded(rand.Reader, key, blinded)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := blindtoken.Unblind(&key.PublicKey, cid, serial[:], blindSig, secret)
	if err != nil {
		t.Fatal(err)
	}
	e.Token = &ports.PublishToken{Serial: serial[:], Sigs: []ports.TokenSig{{Validator: signer, Sig: sig}}}
	return e
}

// forge flips a byte of e's first token signature.
func forge(e ports.Entry) ports.Entry {
	tok := *e.Token
	tok.Sigs = append([]ports.TokenSig(nil), e.Token.Sigs...)
	tok.Sigs[0].Sig = append([]byte(nil), tok.Sigs[0].Sig...)
	tok.Sigs[0].Sig[7] ^= 1
	e.Token = &tok
	return e
}

// propose drives one round of nd's own propose/gather/commit path over b and reports its outcome.
func (r *tokenRig) propose(t *testing.T, nd *Node, b *chain.Block) error {
	t.Helper()
	var done bool
	var err error
	nd.proposeBlock(b, r.vals[1:], r.vals, 1, func(e error) { done, err = true, e })
	r.sched.Run()
	if !done {
		t.Fatal("the proposal never finished")
	}
	return err
}

func (r *tokenRig) nextBlock(nd *Node, entries ...ports.Entry) *chain.Block {
	prev, h := nd.Chain().Head()
	return &chain.Block{Height: h, Prev: prev, Entries: entries}
}

// TestAnAttesterFetchesANewTokenSignersKeyBeforeJudging: a proposal carrying a token from a signer
// no attester has met commits in its first round. Each attester fetches the signer's issuer key
// before it judges the block; before, each refused it "0 of 1" and the round was lost.
//
// Ablation: in the MsgProposeBlock arm, call judgeProposal without PrefetchBlockTokenIssuerKeys;
// the round fails to reach its quorum.
func TestAnAttesterFetchesANewTokenSignersKeyBeforeJudging(t *testing.T) {
	r := newTokenRig(t)
	prop := r.server
	for _, nd := range r.nodes[1:] {
		if nd.IssuerKeyOf(prop.ID()) != nil {
			t.Fatal("CONTROL: an attester already holds the signer's key, so nothing here is new")
		}
	}
	e := r.entry(t, "a-new-signer", prop.ID())
	if err := r.propose(t, prop, r.nextBlock(prop, e)); err != nil {
		t.Fatalf("the first round did not commit a block whose token signer was new to the attesters: %v", err)
	}
	if _, ok := prop.Chain().LookupRoot(e.Root); !ok {
		t.Fatal("the entry is not committed")
	}
	for _, nd := range r.nodes[1:] {
		if nd.IssuerKeyOf(prop.ID()) == nil {
			t.Fatalf("attester %s judged without fetching the signer's key", nd.ID())
		}
	}
}

// TestAMempoolEntryWaitsForItsSignersKeyAndCommits: an entry queued through the own-queue path
// (SubmitEntry queues without checking) whose token signer's key this node cannot fetch yet is held,
// not dropped, and commits once the key arrives. The hold is bounded, and a forged token is still
// dropped.
func TestAMempoolEntryWaitsForItsSignersKeyAndCommits(t *testing.T) {
	fold := func(r *tokenRig, nd *Node) *chain.Block {
		b := r.nextBlock(nd)
		nd.foldPendingEntries(b)
		return b
	}
	t.Run("a cold key: held, then committed", func(t *testing.T) {
		r := newTokenRig(t)
		prop, signer := r.server, r.second
		der := signer.issuerKeyDER
		signer.issuerKeyDER = nil // the signer cannot be asked for its key yet
		e := r.entry(t, "queued-cold", signer.ID())
		prop.queuePendingEntry(e)
		if b := fold(r, prop); len(b.Entries) != 0 {
			t.Fatal("folded a token this node could not check")
		}
		if len(prop.pendingEntries) != 1 || !prop.pendingEntries[0].KeyWait {
			t.Fatalf("the entry was dropped, not held for its key: %d queued", len(prop.pendingEntries))
		}
		r.sched.Run()
		signer.issuerKeyDER = der
		r.sched.RunUntil(r.sched.Now().Add(issuerKeyRetry + ports.Second)) // past the failed fetch's window
		fold(r, prop)                                                      // asks again
		r.sched.Run()
		b := fold(r, prop)
		if len(b.Entries) != 1 || b.Entries[0].Root != e.Root {
			t.Fatalf("with the key held, the entry did not fold: %d entries", len(b.Entries))
		}
		if err := r.propose(t, prop, b); err != nil {
			t.Fatalf("the block carrying it did not commit: %v", err)
		}
		if _, ok := prop.Chain().LookupRoot(e.Root); !ok {
			t.Fatal("the entry is not committed")
		}
	})
	t.Run("the hold is bounded", func(t *testing.T) {
		r := newTokenRig(t)
		prop, signer := r.server, r.second
		signer.issuerKeyDER = nil
		prop.queuePendingEntry(r.entry(t, "never-a-key", signer.ID()))
		fold(r, prop)
		r.sched.RunUntil(r.sched.Now().Add(mempoolKeyWait + ports.Second))
		fold(r, prop)
		if len(prop.pendingEntries) != 0 {
			t.Fatal("an entry whose key never came was held past mempoolKeyWait")
		}
	})
	t.Run("the hold is bounded for an entry its caller already put in the block", func(t *testing.T) {
		r := newTokenRig(t)
		prop, signer := r.server, r.second
		signer.issuerKeyDER = nil
		e := r.entry(t, "never-a-key-proposed-directly", signer.ID())
		prop.queuePendingEntry(e)
		direct := func() { prop.foldPendingEntries(r.nextBlock(prop, e)) }
		direct()
		if len(prop.pendingEntries) != 1 || !prop.pendingEntries[0].KeyWait {
			t.Fatalf("the entry is not waiting for its key under the bounds: %d queued", len(prop.pendingEntries))
		}
		// It counts: with the other places taken it is the one past the limit.
		waiting := prop.pendingEntries[0]
		full := make([]pendingEntry, 0, maxMempoolKeyWaiting+1)
		for i := 0; i < maxMempoolKeyWaiting; i++ {
			w := waiting
			w.E.Root = ports.HashBytes([]byte{byte(i), byte(i >> 8)})
			tok := *e.Token
			tok.Serial = append([]byte{byte(i), byte(i >> 8)}, tok.Serial...)
			w.E.Token = &tok
			full = append(full, w)
		}
		prop.pendingEntries = append(full, waiting)
		direct()
		if n := len(prop.pendingEntries); n > maxMempoolKeyWaiting {
			t.Fatalf("%d entries wait for keys, over the limit of %d", n, maxMempoolKeyWaiting)
		}
		prop.pendingEntries = []pendingEntry{waiting}
		r.sched.RunUntil(r.sched.Now().Add(mempoolKeyWait + ports.Second))
		direct()
		if len(prop.pendingEntries) != 0 {
			t.Fatal("an entry whose key never came was held past mempoolKeyWait")
		}
	})
	t.Run("CONTROL: a forged token is dropped", func(t *testing.T) {
		r := newTokenRig(t)
		prop, signer := r.server, r.second
		prop.peerIssuerKeys[signer.ID()] = &r.keys[signer.ID()].PublicKey // its current key, held
		prop.queuePendingEntry(forge(r.entry(t, "forged-queued", signer.ID())))
		fold(r, prop) // one re-check of the key the signature failed under
		r.sched.Run()
		if b := fold(r, prop); len(b.Entries) != 0 || len(prop.pendingEntries) != 0 {
			t.Fatalf("a forged token survived its key's re-check: %d folded, %d queued", len(b.Entries), len(prop.pendingEntries))
		}
	})
}

// TestASubmissionMissingASignersKeyIsToldToRetryNotRefused: a submission whose token signer's key
// this node cannot fetch is answered "signer keys unavailable" (retry), on the wire and to the
// registry, never "too few signatures". CONTROL: a token with no signature at all is still refused
// as short, and once the key can be fetched the same entry is accepted.
func TestASubmissionMissingASignersKeyIsToldToRetryNotRefused(t *testing.T) {
	r := newTokenRig(t)
	recv, signer, client := r.server, r.second, r.nodes[2]
	der := signer.issuerKeyDER
	signer.issuerKeyDER = nil
	e := r.entry(t, "submit-cold", signer.ID())

	var ack ports.Message
	client.request(recv.ID(), ports.Message{Kind: ports.MsgSubmitEntry, Data: entryEncode(e)}, func(m ports.Message, _ error) { ack = m })
	r.sched.Run()
	if ack.OK || !strings.HasPrefix(string(ack.Data), ErrTokenSignerKeysUnavailable.Error()) {
		t.Fatalf("the wire answer must be the retryable one; got OK=%v %q", ack.OK, ack.Data)
	}
	if err := recv.ValidateEntrySubmission(e); !errors.Is(err, ErrTokenSignerKeysUnavailable) {
		t.Fatalf("the registry's check must answer ErrTokenSignerKeysUnavailable; got %v", err)
	}

	short := e
	short.Token = &ports.PublishToken{Serial: e.Token.Serial}
	if err := recv.ValidateEntrySubmission(short); !errors.Is(err, publishtoken.ErrInsufficientSigs) || errors.Is(err, ErrTokenSignerKeysUnavailable) {
		t.Fatalf("CONTROL: a token with no signature must be refused as short; got %v", err)
	}

	signer.issuerKeyDER = der
	r.sched.RunUntil(r.sched.Now().Add(issuerKeyRetry + ports.Second))
	var fetched bool
	recv.PrefetchTokenIssuerKeys(e, func() { fetched = true })
	r.sched.Run()
	if err := recv.ValidateEntrySubmission(e); !fetched || err != nil {
		t.Fatalf("CONTROL: with the key served the entry must be accepted; fetched %v, got %v", fetched, err)
	}
}

// TestAReplacedIssuerKeyIsRelearnedAfterOneRefresh: a validator that replaces its issuer key (a
// restored store, say) would otherwise have every peer that cached the old key refuse its
// signatures forever. A signature that fails under a FETCHED key makes this node re-ask the signer
// once per issuerKeyRefreshEvery, and replace the key if the signer serves a different one; the
// failing check is answered "not checked yet" while it does. CONTROLS: a forged signature under the
// current key is refused after its one re-check, and not re-asked within the interval; a pinned
// network's refusal (not a SigError) is never re-checked.
func TestAReplacedIssuerKeyIsRelearnedAfterOneRefresh(t *testing.T) {
	r := newTokenRig(t)
	recv, signer, third := r.server, r.second, r.nodes[2]
	learn := func(v ports.NodeID) {
		recv.FetchIssuerKey(v, func(error) {})
		r.sched.Run()
		if recv.IssuerKeyOf(v) == nil {
			t.Fatalf("FIXTURE: could not learn %s's key", v)
		}
	}
	learn(signer.ID())
	newKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer.EnableTokenIssuer(rand.Reader, newKey)
	r.keys[signer.ID()] = newKey
	e := r.entry(t, "after-rotation", signer.ID())
	if err := recv.ValidateEntrySubmission(e); !errors.Is(err, ErrTokenSignerKeysUnavailable) {
		t.Fatalf("a signature under a replaced key must read as not checked yet; got %v", err)
	}
	r.sched.Run()
	if err := recv.ValidateEntrySubmission(e); err != nil {
		t.Fatalf("after one refresh the signer's signatures must count again; got %v", err)
	}

	learn(third.ID())
	forged := forge(r.entry(t, "forged-current-key", third.ID()))
	if err := recv.ValidateEntrySubmission(forged); !errors.Is(err, ErrTokenSignerKeysUnavailable) {
		t.Fatalf("CONTROL setup: the first failure must start one re-check; got %v", err)
	}
	r.sched.Run()
	sent := r.net.Stats.Sent
	if err := recv.ValidateEntrySubmission(forged); !errors.Is(err, publishtoken.ErrBadSig) || errors.Is(err, ErrTokenSignerKeysUnavailable) {
		t.Fatalf("CONTROL: a forged signature under the current key must be refused; got %v", err)
	}
	if r.net.Stats.Sent != sent {
		t.Fatal("CONTROL: a forged signature re-asked the signer inside the refresh interval")
	}

	pinned := fmt.Errorf("%w: %s has no publish key pinned in this network's genesis", publishtoken.ErrBadSig, third.ID())
	if out := recv.tokenCheckOutcome(pinned); out != pinned {
		t.Fatalf("CONTROL: a pinned network's refusal must stand unchanged; got %v", out)
	}
}

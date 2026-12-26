package node

import (
	"errors"
	"strconv"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// A FULL PUBLISH QUEUE SAYS SO. A submission nobody holds must not be answered as accepted, and one
// that is already queued must still be.
func TestAFullPublishQueueRefusesTheSubmission(t *testing.T) {
	designee, peers, _, sched := renewalNet(t)
	designee.cfg.ProposeDelay = 0
	for i := 0; len(designee.pendingEntries) < maxMempool; i++ {
		designee.pendingEntries = append(designee.pendingEntries, pendingEntry{E: mkEntry("full-" + strconv.Itoa(i))})
	}
	ask := func(e ports.Entry) (ok bool, why string) {
		t.Helper()
		answered := false
		peers[0].request(designee.id, ports.Message{Kind: ports.MsgSubmitEntry, Data: entryEncode(e)}, func(m ports.Message, err error) {
			if err != nil {
				t.Fatalf("no answer: %v", err)
			}
			answered, ok, why = true, m.OK, string(m.Data)
		})
		for i := 0; i < 50 && !answered; i++ {
			sched.RunUntil(sched.Now().Add(100 * ports.Millisecond))
		}
		if !answered {
			t.Fatal("the submission was never answered")
		}
		return ok, why
	}
	fresh, queued := mkEntry("one-too-many"), designee.pendingEntries[0].E
	if !designee.EntryQueueFull(fresh) || designee.EntryQueueFull(queued) {
		t.Fatal("the queue is full for a new entry, and not for one it already holds")
	}
	if ok, why := ask(fresh); ok || why == "" {
		t.Fatalf("a full queue answered ok=%v reason=%q for an entry it dropped", ok, why)
	}
	if ok, why := ask(queued); !ok {
		t.Fatalf("an entry already in the queue was refused: %q", why)
	}
}

// ONE REGISTRATION CANNOT TAKE THE OTHERS DOWN WITH ITS BLOCK. Two validators claim one plot root:
// each registration is valid alone and no block may carry both. The first rides, the second waits,
// and the one behind them is not held up.
func TestASharedRootWaitsForALaterBlock(t *testing.T) {
	designee, _, _, _ := renewalNet(t)
	designee.chain = objectiveAcceptAll(t)
	head, _ := designee.chain.Head()
	shared, own := ports.HashBytes([]byte("shared")), ports.HashBytes([]byte("own"))
	var regs []chain.BondReg
	for i, root := range []ports.Hash{shared, shared, own, shared} {
		reg := chain.NewBondReg(identity.FromSeed(int64(61000+i)).Signer(), root, 2<<20, []byte("stub"), head, 0)
		if err := designee.chain.ValidateBondRegErr(reg); err != nil {
			t.Fatalf("premise: registration %d must be valid alone: %v", i, err)
		}
		designee.queuePendingBondReg(reg)
		regs = append(regs, reg)
	}
	b := &chain.Block{Prev: head, Height: 1}
	designee.foldPeerBondRegs(b)
	if len(b.BondRegs) != 2 || b.BondRegs[0].ValidatorID() != regs[0].ValidatorID() || b.BondRegs[1].ValidatorID() != regs[2].ValidatorID() {
		t.Fatalf("the block carries %d registrations, want the first and the third", len(b.BondRegs))
	}
	if len(designee.pendingBondRegs) != 3 {
		t.Fatalf("%d registrations queued, want 3: one more claim than may wait for the root", len(designee.pendingBondRegs))
	}
	designee.dropCommitted(b)
	if len(designee.pendingBondRegs) != 1 || designee.pendingBondRegs[0].R.ValidatorID() != regs[1].ValidatorID() {
		t.Fatalf("%d registrations wait, want only the second claim on the root", len(designee.pendingBondRegs))
	}
}

// A SUBMITTED DIGEST IS NOT KEPT. The proposer writes that field, it is outside the signature, and a
// block below the version that carries it is refused whole.
func TestASubmittedAnswerDigestIsDropped(t *testing.T) {
	designee, peers, all, sched := renewalNet(t)
	peers[0].SubmitBondRenewal(all)
	peers[1].SubmitBondRenewal(all)
	sched.RunUntil(sched.Now().Add(5 * ports.Second))
	if len(designee.pendingBondRegs) != 2 {
		t.Fatalf("premise: the designee holds %d renewals, want 2", len(designee.pendingBondRegs))
	}
	reg := designee.pendingBondRegs[0].R
	reg.AnswerDigest = &ports.Hash{1}
	designee.queuePendingBondReg(reg)
	if err := proposeNow(designee, all, sched); err != nil {
		t.Fatalf("one submitter's digest field refused the block: %v", err)
	}
	if n := len(designee.pendingBondRegs); n != 0 {
		t.Fatalf("%d registrations still wait after their block committed", n)
	}
}

// THE COUNT CAP HOLDS AT THE FOLD, so a long queue drains over blocks instead of refusing each one.
func TestTheFoldStopsAtTheRegistrationCap(t *testing.T) {
	designee, _, _, _ := renewalNet(t)
	designee.chain = objectiveAcceptAll(t)
	designee.cfg.MaxBondRegBytesPerBlock = 0
	head, _ := designee.chain.Head()
	for i := 0; i < chain.RegCap+10; i++ {
		id := identity.FromSeed(int64(60000 + i))
		root := ports.HashBytes([]byte("cap-" + strconv.Itoa(i)))
		designee.queuePendingBondReg(chain.NewBondReg(id.Signer(), root, 2<<20, []byte("stub"), head, 0))
	}
	b := &chain.Block{Prev: head, Height: 1}
	designee.foldPeerBondRegs(b)
	if len(b.BondRegs) != chain.RegCap {
		t.Fatalf("the block carries %d registrations, want %d", len(b.BondRegs), chain.RegCap)
	}
	if len(designee.pendingBondRegs) != chain.RegCap+10 {
		t.Fatalf("%d registrations stay queued until a commit, want %d", len(designee.pendingBondRegs), chain.RegCap+10)
	}
}

func objectiveAcceptAll(t *testing.T) *chain.Chain {
	t.Helper()
	id := identity.FromSeed(8301)
	g := &chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{mkEntry("genesis-cap")}}
	chain.Sign(g, id.Signer())
	c := chain.New(chain.Config{Quorum: 1, MinBond: 1 << 20, MatureValidators: 99}, func(ports.NodeID) int64 { return 0 })
	c.SetBondVerifier(func([]byte, ports.Hash, int64, uint64, []byte) bool { return true })
	if err := c.AppendGenesis(*g); err != nil {
		t.Fatal(err)
	}
	return c
}

// Claims on one root cannot fill the queue, even when the byte budget keeps every one of them out of
// the block.
func TestClaimsOnARootTheBudgetLeftOutDoNotPileUp(t *testing.T) {
	designee, _, _, _ := renewalNet(t)
	designee.chain = objectiveAcceptAll(t)
	designee.cfg.MaxBondRegBytesPerBlock = 1 // room for the first registration and no other
	head, _ := designee.chain.Head()
	own, shared := ports.HashBytes([]byte("own")), ports.HashBytes([]byte("shared"))
	var regs []chain.BondReg
	for i, root := range []ports.Hash{own, shared, shared, shared} {
		reg := chain.NewBondReg(identity.FromSeed(int64(62000+i)).Signer(), root, 2<<20, []byte("stub"), head, 0)
		designee.queuePendingBondReg(reg)
		regs = append(regs, reg)
	}
	b := &chain.Block{Prev: head, Height: 1}
	designee.foldPeerBondRegs(b)
	if len(b.BondRegs) != 1 {
		t.Fatalf("premise: the block carries %d registrations, want 1", len(b.BondRegs))
	}
	if len(designee.pendingBondRegs) != 2 || designee.pendingBondRegs[1].R.ValidatorID() != regs[1].ValidatorID() {
		t.Fatalf("%d registrations queued, want the embedded one and the first claim on the shared root", len(designee.pendingBondRegs))
	}
}

// The bound on claims for one root holds as they arrive, before any proposal, and a refused claim
// is not acknowledged as held.
func TestARootHoldsTwoClaimsAtMostOnArrival(t *testing.T) {
	designee, _, _, _ := renewalNet(t)
	head, _ := designee.chain.Head()
	reg := func(i int, root string) chain.BondReg {
		return chain.NewBondReg(identity.FromSeed(int64(63000+i)).Signer(), ports.HashBytes([]byte(root)), 2<<20, []byte("stub"), head, 0)
	}
	for i, want := range []bool{true, true, false, false} {
		if got := designee.queuePendingBondReg(reg(i, "shared")); got != want {
			t.Fatalf("claim %d on the root: held = %t, want %t", i, got, want)
		}
	}
	if !designee.queuePendingBondReg(reg(9, "other")) {
		t.Fatal("an unrelated registration was refused")
	}
	if !designee.queuePendingBondReg(reg(0, "shared")) {
		t.Fatal("a renewal by a validator already queued for the root was refused")
	}
	if designee.queuePendingBondReg(reg(9, "shared")) {
		t.Fatal("a queued validator moved onto a root that already has its two claims")
	}
	if len(designee.pendingBondRegs) != 3 || designee.pendingBondRegs[2].R.Root != ports.HashBytes([]byte("other")) {
		t.Fatalf("%d registrations queued, want 3 with the unrelated one unchanged", len(designee.pendingBondRegs))
	}
}

// AN ENTRY THAT COULD NEVER COMMIT IS REFUSED WHEN IT ARRIVES. A block has a ceiling on entry bytes,
// so an entry over it is told so, not queued and dropped later. One just under it is not refused.
func TestAnEntryTooLargeForABlockIsRefused(t *testing.T) {
	designee, _, _, _ := renewalNet(t)
	designee.chain = chain.New(chain.Config{Quorum: 1, MinBond: 1, StrictPayloads: true}, func(ports.NodeID) int64 { return 0 })
	limit := designee.chain.EntryBytesCap()
	withChunks := func(n int) ports.Entry {
		e := mkEntry("large")
		e.ManifestChunks = make([]ports.ChunkID, n)
		return e
	}
	n := 1
	for chain.EntryBytes(withChunks(n+1)) <= limit {
		n++
	}
	if err := designee.ValidateEntrySubmission(withChunks(n + 1)); !errors.Is(err, ErrEntryTooLarge) {
		t.Fatalf("an entry over the block's ceiling was answered %v", err)
	}
	if err := designee.ValidateEntrySubmission(withChunks(n)); errors.Is(err, ErrEntryTooLarge) {
		t.Fatalf("an entry that fits was refused: %v", err)
	}
}

// ONE TOKEN HOLDS ONE PLACE IN THE QUEUE. A token pays for one entry, so a second root carrying it
// is refused while the first waits. The first may be sent again, and other tokens are unaffected.
func TestOneTokenHoldsOnePlaceInThePublishQueue(t *testing.T) {
	r := newTokenRig(t)
	nd := r.server
	first := r.entry(t, "first", nd.ID())
	if err := nd.ValidateEntrySubmission(first); err != nil {
		t.Fatalf("CONTROL: a valid entry was refused: %v", err)
	}
	nd.pendingEntries = append(nd.pendingEntries, pendingEntry{E: first})
	reuse := mkEntry("second")
	reuse.Token = first.Token
	if err := nd.ValidateEntrySubmission(reuse); !errors.Is(err, chain.ErrTokenSpent) {
		t.Fatalf("a second root on a waiting entry's token was answered %v", err)
	}
	if err := nd.ValidateEntrySubmission(first); err != nil {
		t.Fatalf("the waiting entry, sent again, was refused: %v", err)
	}
	if err := nd.ValidateEntrySubmission(r.entry(t, "other", nd.ID())); err != nil {
		t.Fatalf("an entry with its own token was refused: %v", err)
	}
}

package node

// A node's stacked (v6) bond (core/bond/stacked.go, core/chain/bondinit.go): sealing every layer,
// walking the chain's layer-by-layer initialization as a proposer, then registering and answering
// audits with possession proofs of the final layer.
//
// A validator that does not propose submits its steps for a proposer to carry (stackedsubmit.go).

import (
	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/ports"
)

// stackSealWindow is the in-memory window of the layer being sealed (as the v5 seal's).
const stackSealWindow = 256 << 20

// StackedVerifiers returns the chain's v6 verifiers (core/bond), for SetStackedVerifiers.
func StackedVerifiers() (
	chain.LayerVerifier,
	func(root ports.Hash, size int64, nonce uint64, answer []byte) bool,
) {
	layer := func(pk []byte, size int64, layers int, attempt uint64, layer int, root, below, chal ports.Hash, k int, proof []byte) bool {
		p, err := bond.DecodeLayerProof(proof)
		return err == nil && bond.VerifyLayer(pk, size, layers, attempt, layer, root, below, chal, k, p)
	}
	possession := func(root ports.Hash, size int64, nonce uint64, answer []byte) bool {
		a, err := bond.DecodeAnswer(answer)
		return err == nil && bond.VerifyPossession(root, size, nonce, a)
	}
	return layer, possession
}

// EnableStackedBond seals this node's stacked plot: every layer, into stores. All layers are kept
// until the chain binds the final root (each layer's proof needs it and the one below), then the
// lower layers are dropped. The final layer becomes the node's bond (n.bond).
func (n *Node) EnableStackedBond(signer *hybridsig.PrivateKey, size int64, stores bond.LayerStores) (reloaded bool, err error) {
	if n.signer == nil {
		n.signer = signer
	}
	pk := plotPubKey(signer)
	sp := bond.NewStackedPlot(pk, size, chain.StackLayers, n.stackedSealAttempt(size))
	// A restart after the chain bound this node's final root reloads that layer (re-verified from
	// its own bytes against the bound root) instead of re-sealing every layer.
	if ex, ok := stores.(interface {
		Existing(j int) (ports.PlotBlocks, bool)
	}); ok && n.chain != nil {
		if rec, bound := n.chain.BondInitOf(n.id); bound && rec.Final != (ports.Hash{}) && rec.FinalSize == size {
			if blocks, ok := ex.Existing(chain.StackLayers - 1); ok {
				if c, rerr := bond.ReconstructFrom(pk, size, blocks); rerr == nil && c.Root == rec.Final {
					sp.AdoptFinal(c)
					n.stacked, n.stackStores, n.bond = sp, stores, c
					return true, nil
				}
				n.logf(ports.LogWarn, "stacked bond: the final layer on disk is not the bound root; re-sealing")
			}
		}
	}
	for j := 0; j < chain.StackLayers; j++ {
		dst, err := stores.Layer(j)
		if err != nil {
			return false, err
		}
		if err := sp.SealLayerInto(j, dst, stackSealWindow); err != nil {
			return false, err
		}
		n.logf(ports.LogInfo, "stacked bond layer sealed", "layer", j, "of", chain.StackLayers, "root", sp.Roots[j])
	}
	n.stacked, n.stackStores = sp, stores
	n.bond = sp.Final()
	return false, nil
}

// stackedSealAttempt is the initialization attempt a plot sealed now should be sealed for, from
// this node's committed record (the plot seed folds it in, core/bond stackSeed):
//   - no record: 0;
//   - an unfinished, unexpired record: its own attempt, so a restart mid-initialization resumes it;
//   - a record whose final root is this size's bound plot: its attempt, which is the plot reloaded;
//   - otherwise (expired, or a new plot after a bound one): the next attempt.
//
// A node that seals before it has synced reads no record and seals attempt 0. If the chain then
// shows earlier attempts, bondInitStep reseals for the right one before committing (Must 1: every
// retry is a reseal).
func (n *Node) stackedSealAttempt(size int64) uint64 {
	if n.chain == nil {
		return 0
	}
	rec, ok := n.chain.BondInitOf(n.id)
	if !ok {
		return 0
	}
	if rec.Done() {
		if rec.Final != (ports.Hash{}) && rec.FinalSize == size {
			return rec.Attempt
		}
		return chain.NextAttempt(rec, ok)
	}
	_, next := n.chain.Head()
	if expired, _ := rec.Expired(next); expired {
		return chain.NextAttempt(rec, ok)
	}
	return rec.Attempt
}

// stackResealJob seals a fresh stacked plot for a new initialization attempt off the event loop.
type stackResealJob struct {
	attempt uint64
}

// startStackReseal begins resealing this node's stacked plot for attempt, in the background. A
// plot sealed for an earlier attempt cannot initialize again (its seed folds the attempt in), so a
// retry after an expired or failed initialization, or a first one by a node that sealed before it
// synced, needs a full reseal. Until it finishes the node advertises and answers for no plot: the
// layer files are being rewritten underneath the old one.
func (n *Node) startStackReseal(attempt uint64) {
	if n.stackReseal != nil || n.stacked == nil || n.signer == nil {
		return
	}
	job := &stackResealJob{attempt: attempt}
	n.stackReseal = job
	size, stores := n.stacked.Size, n.stackStores
	pk := plotPubKey(n.signer)
	n.stacked, n.bond = nil, nil
	n.logf(ports.LogInfo, "stacked bond: resealing for a new initialization attempt", "attempt", attempt, "size", size)
	go func() {
		sp := bond.NewStackedPlot(pk, size, chain.StackLayers, attempt)
		var err error
		for j := 0; j < chain.StackLayers && err == nil; j++ {
			var dst ports.PlotBlocks
			if dst, err = stores.Layer(j); err == nil {
				err = sp.SealLayerInto(j, dst, stackSealWindow)
			}
		}
		n.clock.AfterFunc(0, func() { n.finishStackReseal(job, sp, stores, err) })
	}()
}

// finishStackReseal installs a finished reseal on the event loop and offers its first step.
func (n *Node) finishStackReseal(job *stackResealJob, sp *bond.StackedPlot, stores bond.LayerStores, err error) {
	if n.stackReseal != job {
		return
	}
	n.stackReseal = nil
	if err != nil {
		n.logf(ports.LogWarn, "stacked bond: the reseal failed; this node holds no plot until it restarts", "attempt", job.attempt, "err", err)
		return
	}
	n.stacked, n.stackStores, n.bond = sp, stores, sp.Final()
	n.stackedBoundLogged = false
	n.logf(ports.LogInfo, "stacked bond: resealed", "attempt", job.attempt, "root", sp.Roots[chain.StackLayers-1])
	n.offerStackedStep()
}

// stackedFinal is this node's stacked final root, if it holds a stacked plot.
func (n *Node) stackedFinal() (ports.Hash, bool) {
	if n.stacked == nil {
		return ports.Hash{}, false
	}
	return n.stacked.Roots[chain.StackLayers-1], true
}

// stackedBound reports whether the chain has bound this node's stacked final root.
func (n *Node) stackedBound() bool {
	final, ok := n.stackedFinal()
	if !ok || n.chain == nil {
		return false
	}
	rec, ok := n.chain.BondInitOf(n.id)
	return ok && rec.Final == final && rec.FinalSize == n.stacked.Size
}

// ownBondInitStep is the initialization step this node should carry in a block at height h, if
// any. It reads only committed state, so a proposer recomputes it every block.
func (n *Node) ownBondInitStep(h uint64) (chain.BondInit, bool) { return n.bondInitStep(h, true) }

// ownBondInitDue reports whether a step is due at h without building it: the proposer's drain
// check runs often, and building a layer proof reads hundreds of labels from disk.
func (n *Node) ownBondInitDue(h uint64) bool {
	_, due := n.bondInitStep(h, false)
	return due
}

func (n *Node) bondInitStep(h uint64, build bool) (chain.BondInit, bool) {
	if n.stacked == nil || n.chain == nil || n.signer == nil || !n.chain.StackedActiveAt(h) || n.chain.IsSlashed(n.id) {
		return chain.BondInit{}, false
	}
	sp := n.stacked
	if n.stackedBound() {
		if build {
			if !n.stackedBoundLogged {
				n.stackedBoundLogged = true
				n.logf(ports.LogInfo, "stacked bond: initialization complete, final root bound on chain", "root", sp.Roots[chain.StackLayers-1], "size", sp.Size)
			}
			n.dropStackedLowerLayers()
		}
		return chain.BondInit{}, false
	}
	id := n.chain.ChainID()
	strict := n.chain.StrictPayloads()
	pub := n.signer.Public()
	// committed is what the chain records for layer j's root until its Prove lands: on a strict
	// network a commitment to it, revealed by the Prove.
	committed := func(j int) ports.Hash {
		if strict {
			return chain.StackRootCommitment(sp.Roots[j], pub)
		}
		return sp.Roots[j]
	}
	commit := func(j int) (chain.BondInit, bool) {
		return chain.NewBondInitCommit(n.signer, id, sp.Size, uint32(j), committed(j)), true
	}
	rec, ok := n.chain.BondInitOf(n.id)
	// A new initialization: the plot must be sealed for the attempt the chain will record, or its
	// layer proofs fail (the seed folds the attempt in). If it is not, reseal first.
	first := func() (chain.BondInit, bool) {
		if want := chain.NextAttempt(rec, ok); sp.Attempt != want {
			n.startStackReseal(want)
			return chain.BondInit{}, false
		}
		return commit(0)
	}
	if !ok || rec.Done() {
		return first() // first initialization, or a re-plot of a node whose old plot was bound
	}
	if expired, until := rec.Expired(h); expired {
		if h < until {
			return chain.BondInit{}, false // in cooldown
		}
		return first()
	}
	j := int(rec.Layer)
	want := sp.Roots[j]
	if !rec.Proved {
		want = committed(j) // revealed only by the Prove
	}
	if rec.Size != sp.Size || rec.Root != want {
		return chain.BondInit{}, false // a record for another plot: let it expire
	}
	if rec.Proved {
		if j+1 < chain.StackLayers {
			return commit(j + 1)
		}
		return chain.BondInit{}, false
	}
	// The challenge: the closing value of the beacon draw the Commit fixed (chain beacon.go).
	// Until that draw closes the step is not due; proposers move the beacon meanwhile.
	ms, closed := n.chain.DrawOf(rec.ChalDraw)
	if !closed {
		return chain.BondInit{}, false
	}
	if !build {
		return chain.BondInit{}, true
	}
	p, err := sp.ProveLayer(j, chain.InitChallenge(ms.R, n.id, rec.Attempt, rec.Layer, rec.Root), chain.StackInitK)
	if err != nil {
		n.logf(ports.LogWarn, "stacked bond: cannot prove layer", "layer", j, "err", err)
		return chain.BondInit{}, false
	}
	raw, err := bond.EncodeLayerProof(p)
	if err != nil {
		return chain.BondInit{}, false
	}
	if strict {
		return chain.NewBondInitProveRevealing(n.signer, id, sp.Size, uint32(j), sp.Roots[j], raw), true
	}
	return chain.NewBondInitProve(n.signer, id, sp.Size, uint32(j), raw), true
}

// dropStackedLowerLayers releases every layer below the final once the chain has bound it.
func (n *Node) dropStackedLowerLayers() {
	for j := 0; j < chain.StackLayers-1; j++ {
		if n.stacked.Layers[j] != nil {
			n.stacked.DropLayer(j)
			if err := n.stackStores.Drop(j); err != nil {
				n.logf(ports.LogWarn, "stacked bond: could not drop a lower layer", "layer", j, "err", err)
			}
		}
	}
}

// answerBond produces this node's space-time answer for nonce: a v6 possession proof for a stacked
// plot, else the v5 space-time answer.
func (n *Node) answerBond(nonce uint64) (bond.Answer, bool) {
	if n.stacked != nil {
		return n.bond.AnswerPossession(nonce)
	}
	return n.bond.AnswerSpaceTime(nonce, n.cfg.BondLabelSamples)
}

// verifyPeerBond checks a peer's audit answer. On a chain where stacked bonds are active every
// bond is a stacked plot, so the answer is a possession proof of the advertised final root, whether
// or not the chain has bound it yet: a validator still initializing holds that root's bytes as much
// as one already bound (verifying it as a v5 plot failed every initializing peer, sank its local
// standing, and stalled initialization when that peer dropped out of sync). Elsewhere, the v5
// space-time check.
func (n *Node) verifyPeerBond(id ports.NodeID, root ports.Hash, size int64, nonce uint64, ans bond.Answer) bool {
	if n.chain != nil {
		if _, next := n.chain.Head(); n.chain.StackedActiveAt(next) {
			return root != (ports.Hash{}) && bond.VerifyPossession(root, size, nonce, ans)
		}
	}
	return bond.VerifySpaceTime(ans.PK, root, size, nonce, ans, n.cfg.BondLabelSamples)
}

// stackedStepDelay is how soon after a commit a due initialization step is offered.
const stackedStepDelay = 100 * ports.Millisecond

// offerStackedStep runs after every commit: if this node has an initialization step due at the
// new height, it offers a proposal promptly instead of waiting for the next sync sweep (30 s on
// a daemon), so an initialization of nine steps takes seconds of chain time, not minutes. Only the
// height's designee proposes between sweeps (proposeDrain's early rule), so this adds no race.
func (n *Node) offerStackedStep() {
	n.prunePeerBondInits()
	n.offerBeaconWork()
	if n.stacked == nil || n.chain == nil {
		return
	}
	// The commit that binds this node's final root: say so, release the lower layers, and submit
	// the registration now rather than at the next sync sweep. A node that does not propose never
	// builds a step once bound, so this is the only place it learns it.
	if !n.stackedBoundLogged && n.stackedBound() {
		n.stackedBoundLogged = true
		n.logf(ports.LogInfo, "stacked bond: initialization complete, final root bound on chain", "root", n.stacked.Roots[chain.StackLayers-1], "size", n.stacked.Size)
		n.dropStackedLowerLayers()
		n.SubmitBondRenewal(n.syncTargets())
		return
	}
	if n.stackedStepArmed {
		return
	}
	if _, h := n.chain.Head(); !n.ownBondInitDue(h) {
		return
	}
	n.submitOwnBondInit(n.syncTargets()) // carried by a proposer if this node is not the designee
	n.stackedStepArmed = true
	n.clock.AfterFunc(stackedStepDelay, func() {
		n.stackedStepArmed = false
		n.proposeDrain(true)
	})
}

// beaconPace is how long after a commit the round-0 designee offers a beacon-only proposal. It is
// the ceiling on the rate of blocks the empty-block exception produces: at most one per 5 s,
// 17,280 a day, and then only while a layer this node counts as work (beaconWorkDue) is waiting.
// An honest initialization waits about two draws per layer, so at 37 equal validators (a draw
// closes after about 15 heights) its four layers take at most about 10 minutes of beacon-only
// blocks.
const beaconPace = 5 * ports.Second

// offerBeaconWork runs after every commit: while a committed layer waits for its challenge draw
// and beaconWorkDue counts it, the next height's round-0 designee offers a proposal beaconPace
// later instead of at the next sync sweep, so the draw closes in minutes rather than many sweeps.
// A proposer-loop rule of the same kind as offerPeerWork: policy, not validity (chain beacon.go).
// Later rounds' designees are reached by the round machinery as for any other work.
func (n *Node) offerBeaconWork() {
	if n.chain == nil || n.signer == nil || n.beaconArmed {
		return
	}
	_, h := n.chain.Head()
	if !n.beaconWorkDue(h) {
		n.logf(ports.LogDebug, "beacon: no work-free proposal due", "height", h, "awaiting", n.chain.BeaconAwaiting(h),
			"work_free_now", n.chain.BeaconWorkFreeAt(h, n.nowSeconds()), "counted_layer", n.countedLayerWaiting())
		n.armDrawBoundary(h)
		return
	}
	// The turn is the current round's designee, the same seat the proposer drain measures from
	// (drainDistance). Arming only the round-0 designee once the height's round had advanced left
	// the round's designee unarmed and the round-0 designee's own drain declining, so the height
	// waited for a sync sweep.
	round := n.roundsFor().Round
	if d, ok := n.chain.DesignatedProposer(h, round); !ok || d != n.id {
		n.logf(ports.LogDebug, "beacon: work-free proposal due, not this node's turn", "height", h, "round", round, "designee", d)
		return
	}
	n.logf(ports.LogDebug, "beacon: offering a work-free proposal", "height", h, "round", round, "in", beaconPace)
	n.beaconArmed = true
	n.clock.AfterFunc(beaconPace, func() {
		n.beaconArmed = false
		if n.bondDrainInFlight {
			// A drain is still in flight: offer again after another pace instead of dropping the
			// offer, which left the height to the next sync sweep.
			n.offerBeaconWork()
			return
		}
		if _, now := n.chain.Head(); now != h {
			// A block landed while the offer was armed, and that commit's own offer was absorbed
			// by the armed flag: offer again for the new height rather than wait for a sweep.
			n.offerBeaconWork()
			return
		}
		n.proposeDrain(true)
	})
}

// beaconWorkDue reports whether moving the beacon at h is work this node should propose for: the
// chain admits a work-free block while any committed layer awaits its draw (validity), but this
// node spends proposals on it only for a layer of its own, or of an identity whose plot its bond
// audit has proved at the committed size (the same gate admitPeerBondInit applies to a starting
// commit). A stranger's throwaway Layer-0 commit, backed by no audited plot, keeps no honest
// proposer making empty blocks (MFL Council confirmation read, 5 Dec 2026). Policy, not validity.
func (n *Node) beaconWorkDue(h uint64) bool {
	if n.chain == nil || !n.chain.BeaconWorkFreeAt(h, n.nowSeconds()) {
		return false
	}
	return n.countedLayerWaiting()
}

// countedLayerWaiting reports whether some waiting layer counts as this node's proposer work.
func (n *Node) countedLayerWaiting() bool {
	pb, audited := n.ledger.(provenBonds)
	if !audited {
		pb = nil
	}
	return beaconWorkFor(n.id, n.chain.AwaitingInits(), pb)
}

// beaconWorkFor is beaconWorkDue's rule over its inputs: some awaiting layer is self's, a
// governing launch anchor's (genesis vouches for it; no one has audited a launch anchor's first
// plot), or an identity's whose audited plot covers the committed size. A nil auditor audits
// nothing.
func beaconWorkFor(self ports.NodeID, awaiting []chain.AwaitingInit, audit provenBonds) bool {
	for _, w := range awaiting {
		if w.ID == self || w.Anchor || (audit != nil && audit.ProvenBondBytes(w.ID) >= w.Size) {
			return true
		}
	}
	return false
}

// armDrawBoundary wakes this node at the next draw-window boundary when a layer it counts is
// waiting for a draw that has not opened yet: on an idle chain nothing else makes a block at the
// boundary, and the boundary block is the one that opens the draw.
func (n *Node) armDrawBoundary(h uint64) {
	if n.drawBoundaryArmed {
		return
	}
	at, ok := n.chain.NextDrawOpensAt()
	if !ok || !n.chain.BeaconAwaiting(h) || !n.countedLayerWaiting() {
		return
	}
	wait := ports.Duration(0)
	if now := n.nowSeconds(); at > now {
		wait = ports.Duration(at-now) * ports.Second
	}
	n.drawBoundaryArmed = true
	n.logf(ports.LogDebug, "beacon: waking at the next draw-window boundary", "height", h, "opens_at", at, "wait", wait)
	n.clock.AfterFunc(wait+stackedStepDelay, func() {
		n.drawBoundaryArmed = false
		n.offerBeaconWork()
	})
}

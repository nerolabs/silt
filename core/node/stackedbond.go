package node

// A node's stacked (v6) bond (core/bond/stacked.go, core/chain/bondinit.go): sealing every layer,
// walking the chain's layer-by-layer initialization as a proposer, then registering and answering
// audits with possession proofs of the final layer.
//
// A validator that does not propose submits its steps for a proposer to carry (stackedsubmit.go).

import (
	"bytes"
	"sync"

	"github.com/nerolabs/silt/core/bond"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/hybridsig"
	"github.com/nerolabs/silt/core/vdf"
	"github.com/nerolabs/silt/ports"
)

// stackSealWindow is the in-memory window of the layer being sealed (as the v5 seal's).
const stackSealWindow = 256 << 20

// StackedVerifiers returns the chain's v6 verifiers (core/bond), for SetStackedVerifiers.
func StackedVerifiers(delay uint64) (
	func(pk []byte, size int64, layers, layer int, root, below ports.Hash, chalInput, vdfY, vdfPi []byte, delay uint64, k int, proof []byte) bool,
	func(root ports.Hash, size int64, nonce uint64, answer []byte) bool,
) {
	layer := func(pk []byte, size int64, layers, layer int, root, below ports.Hash, chalInput, vdfY, vdfPi []byte, delay uint64, k int, proof []byte) bool {
		p, err := bond.DecodeLayerProof(proof)
		return err == nil && bond.VerifyLayerWithVDF(pk, size, layers, layer, root, below, chalInput, vdfY, vdfPi, k, p, vdf.Default(), delay)
	}
	possession := func(root ports.Hash, size int64, nonce uint64, answer []byte) bool {
		a, err := bond.DecodeAnswer(answer)
		return err == nil && bond.VerifyPossession(root, size, nonce, a, vdf.Default(), delay)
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
	sp := bond.NewStackedPlot(pk, size, chain.StackLayers)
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
	if !ok || rec.Done() {
		return commit(0) // first initialization, or a re-plot of a node whose old plot was bound
	}
	if expired, until := rec.Expired(h); expired {
		if h < until {
			return chain.BondInit{}, false // in cooldown
		}
		return commit(0)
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
	// The challenge VDF: delay squarings over the committed input. A real network's delay is
	// about a minute, which must never run on the event loop (the node could neither attest nor
	// sync meanwhile), so it runs on a background worker and the step is due only once it is done.
	// A small delay (tests, sims) runs inline, which keeps them deterministic.
	vp := vdf.Default()
	in := chain.StackChallengeInput(rec.ChalSeed, n.id, rec.Layer, rec.Root)
	delay := n.chain.StackInitVDFDelay()
	var vo vdf.Proof
	if delay <= stackVDFInlineMax {
		if !build {
			return chain.BondInit{}, true
		}
		var err error
		if vo, err = vdf.Eval(vp, in, delay); err != nil {
			n.logf(ports.LogWarn, "stacked bond: challenge VDF failed", "layer", j, "err", err)
			return chain.BondInit{}, false
		}
	} else {
		var ready bool
		if vo, ready = n.stackVDFResult(in, delay); !ready {
			return chain.BondInit{}, false // the worker is still squaring; it wakes the loop when done
		}
		if !build {
			return chain.BondInit{}, true
		}
	}
	p, err := sp.ProveLayer(j, bond.LayerChallenge(vp, vo.Y), chain.StackInitK)
	if err != nil {
		n.logf(ports.LogWarn, "stacked bond: cannot prove layer", "layer", j, "err", err)
		return chain.BondInit{}, false
	}
	raw, err := bond.EncodeLayerProof(p)
	if err != nil {
		return chain.BondInit{}, false
	}
	if strict {
		return chain.NewBondInitProveRevealing(n.signer, id, sp.Size, uint32(j), sp.Roots[j], raw, vo.Y, vo.Pi), true
	}
	return chain.NewBondInitProve(n.signer, id, sp.Size, uint32(j), raw, vo.Y, vo.Pi), true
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
		return n.bond.AnswerPossession(nonce, vdf.Default(), n.cfg.BondVDFDelay)
	}
	return n.bond.AnswerSpaceTime(nonce, vdf.Default(), n.cfg.BondVDFDelay, n.cfg.BondLabelSamples)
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
			return root != (ports.Hash{}) && bond.VerifyPossession(root, size, nonce, ans, vdf.Default(), n.cfg.BondVDFDelay)
		}
	}
	return bond.VerifySpaceTime(ans.PK, root, size, nonce, ans, vdf.Default(), n.cfg.BondVDFDelay, n.cfg.BondLabelSamples)
}

// stackedStepDelay is how soon after a commit a due initialization step is offered.
const stackedStepDelay = 100 * ports.Millisecond

// offerStackedStep runs after every commit: if this node has an initialization step due at the
// new height, it offers a proposal promptly instead of waiting for the next sync sweep (30 s on
// a daemon), so an initialization of nine steps takes seconds of chain time, not minutes. Only the
// height's designee proposes between sweeps (proposeDrain's early rule), so this adds no race.
func (n *Node) offerStackedStep() {
	n.prunePeerBondInits()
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

// stackVDFInlineMax is the largest init VDF delay run inline on the event loop: milliseconds.
const stackVDFInlineMax = 1 << 16

// stackVDFJob is the background challenge VDF for one committed layer. The worker writes the
// result under mu; the loop reads it.
type stackVDFJob struct {
	mu    sync.Mutex
	input []byte
	delay uint64
	done  bool
	out   vdf.Proof
	err   error
}

// stackVDFResult returns the challenge VDF for (input, delay) if the background worker has
// finished it, starting the worker if this is a new input. When it finishes, the worker wakes the
// event loop (clock.AfterFunc, the same marshalling the relay authorizer uses) to offer the step.
func (n *Node) stackVDFResult(input []byte, delay uint64) (vdf.Proof, bool) {
	if j := n.stackVDF; j != nil && j.delay == delay && bytes.Equal(j.input, input) {
		j.mu.Lock()
		defer j.mu.Unlock()
		if !j.done {
			return vdf.Proof{}, false
		}
		if j.err != nil {
			n.stackVDF = nil // retried on the next check
			n.logf(ports.LogWarn, "stacked bond: challenge VDF failed", "err", j.err)
			return vdf.Proof{}, false
		}
		return j.out, true
	}
	j := &stackVDFJob{input: append([]byte(nil), input...), delay: delay}
	n.stackVDF = j
	n.logf(ports.LogInfo, "stacked bond: computing the layer challenge VDF in the background", "squarings", delay)
	go func() {
		out, err := vdf.Eval(vdf.Default(), j.input, j.delay)
		j.mu.Lock()
		j.out, j.err, j.done = out, err, true
		j.mu.Unlock()
		n.clock.AfterFunc(0, n.offerStackedStep)
	}()
	return vdf.Proof{}, false
}

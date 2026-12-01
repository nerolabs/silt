package node

// A durability bounty pays for a repair, and nothing was repaired unless the position was lost.
// The judge's prior-loss check (priorLoss) reads two facts, and one sweep in which the position's
// original holders are unreachable from the judge — a restart, dropped replies, a negative-cache
// skip — while another node already holds a copy defeats both:
//
//   - noteHolders overwrites the judge's record of the position's holders with what the latest
//     sweep confirmed. After the outage sweep that record names only the copy, so priorLoss skips
//     the originals ("a holder the judge never saw before") and asks nobody: loss.
//   - if the copy stayed quiet until that sweep, the sweep is also a complete replacement and is
//     recorded as a loss outright (lossSeen), which priorLoss accepts for an hour without asking.
//
// Nothing was lost: the originals keep the bytes throughout and answer again a moment later, and
// the copy kept the position served the whole time. The claimant is paid from the object's escrow
// for moving a live shard — the exact case prior loss exists to refuse — by every judge whose
// sweep landed in the gap.

import (
	"testing"

	"github.com/nerolabs/silt/ports"
)

// ADVERSARY-HOLDS: CopyDuringHolderBlip -- the copier is granted a real copy of a live shard
// (bytes and proof), a bonded claimant, and one judge sweep in which every original holder is
// unreachable from the judge; it may keep the copy quiet until that sweep or announce it openly.
// CAPABILITY-CONTROL: CopyDuringHolderBlip -- TestClaimWithNoLossIsDenied runs the same copy
// attack WITHOUT the blip (the originals answer every sweep) and is denied before and after this
// fix; only the blip made the attack pay on the old code (12 credits), so the blip is load-bearing.
func TestABriefOutageOfTheOriginalHoldersDoesNotPayForALiveCopy(t *testing.T) {
	// quiet: the copy is placed after the judge first records the holders, so the outage sweep
	// sees a complete replacement. open: the copy is confirmed beside the originals first, so
	// the outage sweep is only a shrink of the holder set.
	for _, quiet := range []bool{true, false} {
		name := "open copy"
		if quiet {
			name = "quiet copy"
		}
		t.Run(name, func(t *testing.T) { liveCopyAfterOutage(t, quiet) })
	}
}

func liveCopyAfterOutage(t *testing.T, quiet bool) {
	s := newRepairAdv(t, 4711)
	s.fundEscrow(5_000_000)
	judge := s.careJudge()
	claimant := s.nodes[2]
	pos, parityID, leafIdx := s.parityTarget()

	// The original holders, before any copy exists.
	originals := map[ports.NodeID]bool{}
	for _, nd := range s.nodes {
		if ok, _ := nd.Store().Has(bg(), parityID); ok {
			originals[nd.ID()] = true
		}
	}
	if quiet {
		s.judgeSawHolders(t, judge, parityID, pos) // the judge's sweep records the holders
	}

	// The copier fetches the live shard and holds it on a node of its own. It needs nothing
	// any reader lacks: the bytes from the column's providers, and a proof of the leaf.
	copier := s.nodes[9]
	if originals[copier.ID()] || copier.ID() == claimant.ID() || originals[claimant.ID()] {
		t.Fatal("fixture: the copier and claimant must not be original holders")
	}
	s.stageShardOn(claimant, copier, parityID, pos, leafIdx)
	claimant.dropHosted(parityID)
	if !quiet {
		s.judgeSawHolders(t, judge, parityID, pos) // originals and copy, side by side
	}

	// The original holders drop off the network for a moment (a restart), with their disks
	// intact. One judge sweep lands in that moment.
	for id := range originals {
		s.net.Kill(id)
	}
	s.judgeSawHolders(t, judge, parityID, pos) // confirms only the copier
	for id := range originals {
		s.net.Restart(id)
	}

	// PREMISE: the position was never lost. Every original still holds the bytes, and the swarm
	// answers for the shard from an original alone.
	for _, nd := range s.nodes {
		if !originals[nd.ID()] {
			continue
		}
		if ok, _ := nd.Store().Has(bg(), parityID); !ok {
			t.Fatalf("premise: original holder %s lost the bytes", nd.ID().String()[:8])
		}
	}
	served := false
	for id := range originals {
		s.nodes[3].request(id, ports.Message{Kind: ports.MsgHasChunk, ChunkID: parityID}, func(resp ports.Message, err error) {
			if err == nil && resp.Found {
				served = true
			}
		})
	}
	s.sched.Run()
	if !served {
		t.Fatal("premise: no original holder answers for the shard after the outage")
	}

	before := s.ledger.EscrowPaid(s.root)
	s.deliverClaim(judge, claimant.ID(), repairClaimFor(s.root, 0, pos, parityID, copier.ID()))
	after := s.ledger.EscrowPaid(s.root)
	t.Logf("originals %d, all still holding; copy on %s; EscrowPaid %d -> %d, BountiesReleased=%d, BountyNoPriorLoss=%d",
		len(originals), copier.ID().String()[:8], before, after, judge.Stats.BountiesReleased, judge.Stats.BountyNoPriorLoss)
	if after != before || judge.Stats.BountiesReleased != 0 {
		t.Fatalf("the judge paid %d credits for a copy of a shard its original holders never lost", after-before)
	}
}

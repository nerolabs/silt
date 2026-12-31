package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/ports"
)

// releaseDate is the date of this release's commit. It is a source constant, never the build time:
// building old source later must not extend the trust the release grants. The release commit sets
// it (see the release checklist in CONTRIBUTING.md).
var releaseDate = time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)

// launchTrustWindow is how long after releaseDate a light client of this release accepts heads
// certified by a network's launch validators. Blocks carry no time, so a network's retired launch
// validators can sign a forged history at any height; only the client's clock can end their trust.
// After it, the client continues only from a verified set or a checkpoint, and otherwise asks to be
// updated. About twice the release interval.
const launchTrustWindow = time.Duration(chain.WeakSubjectivityPeriodSeconds) * time.Second

// lightSetStaleAfter is how long a verified validator set, or a checkpoint, stays usable after the
// light client's walk last advanced from it. Its members can leave the bonded set, after which
// signing a forged walk costs them nothing.
const lightSetStaleAfter = time.Duration(chain.WeakSubjectivityPeriodSeconds) * time.Second

// releaseCheckpoints is this release's trusted boundary past the hand-off for each network it ships
// for, keyed by the network's full genesis hash. The first release after a network hands off adds
// its entry, and each later release moves it forward.
var releaseCheckpoints = map[ports.Hash]node.LightCheckpoint{}

// parseLightCheckpoint reads -light-checkpoint: HEIGHT:BLOCKHASH, a boundary past the hand-off.
func parseLightCheckpoint(s string) (*node.LightCheckpoint, error) {
	hs, bs, ok := strings.Cut(strings.TrimSpace(s), ":")
	if !ok {
		return nil, fmt.Errorf("-light-checkpoint %q: want HEIGHT:BLOCKHASH", s)
	}
	h, err := strconv.ParseUint(hs, 10, 64)
	if err != nil || h == 0 {
		return nil, fmt.Errorf("-light-checkpoint %q: the height must be a positive integer", s)
	}
	b, err := ports.ParseHash(bs)
	if err != nil {
		return nil, fmt.Errorf("-light-checkpoint %q: the block hash must be 64 hex characters: %w", s, err)
	}
	return &node.LightCheckpoint{Height: h, Block: b}, nil
}

// lightCheckpointFor is the checkpoint a light client of network id starts from: the release's, or
// the operator's when it is newer. An operator's checkpoint only narrows: one older than the
// release's, or a different block at the same height, is refused. The operator's is trusted from
// now; the release's from its release date.
func lightCheckpointFor(id ports.Hash, flagValue string, now time.Time) (*node.LightCheckpoint, error) {
	var rel *node.LightCheckpoint
	if cp, ok := releaseCheckpoints[id]; ok {
		cp.At = ports.Time(releaseDate.UnixNano())
		rel = &cp
	}
	if strings.TrimSpace(flagValue) == "" {
		return rel, nil
	}
	op, err := parseLightCheckpoint(flagValue)
	if err != nil {
		return nil, err
	}
	op.At = ports.Time(now.UnixNano())
	if rel != nil {
		switch {
		case op.Height < rel.Height:
			return nil, fmt.Errorf("-light-checkpoint at %d is older than this release's checkpoint at %d", op.Height, rel.Height)
		case op.Height == rel.Height && op.Block != rel.Block:
			return nil, fmt.Errorf("-light-checkpoint names block %s at %d; this release's checkpoint names %s", op.Block, op.Height, rel.Block)
		case op.Height == rel.Height:
			return rel, nil
		}
	}
	return op, nil
}

// fullNodeCheckpoint chooses a full node's weak-subjectivity checkpoint once the network's genesis
// is known: this release's checkpoint for the network while it is usable (one period from the
// release date, as for the light client), the operator's -ws-checkpoint, or the newer of the two.
// source names where it came from, for the log; note explains a release checkpoint that was not
// used. Two checkpoints at the same height naming different blocks are refused.
func fullNodeCheckpoint(genesis ports.Hash, flag chain.WSCheckpoint, now time.Time) (cp chain.WSCheckpoint, source, note string, err error) {
	var rel chain.WSCheckpoint
	if r, ok := releaseCheckpoints[genesis]; ok {
		until := releaseDate.Add(launchTrustWindow)
		if now.Before(until) {
			rel = chain.WSCheckpoint{Height: r.Height, Hash: r.Block}
		} else {
			note = fmt.Sprintf("this release's checkpoint for this network (%d:%s) expired on %s, one weak-subjectivity period after the release; pass a recent -ws-checkpoint or update silt",
				r.Height, r.Block, until.Format("2006-01-02"))
		}
	}
	switch {
	case flag.Height == 0 && rel.Height == 0:
		return chain.WSCheckpoint{}, "", note, nil
	case rel.Height == 0:
		return flag, "-ws-checkpoint", note, nil
	case flag.Height == 0:
		return rel, "this release (" + releaseDate.Format("2006-01-02") + ")", note, nil
	case flag.Height == rel.Height && flag.Hash != rel.Hash:
		return chain.WSCheckpoint{}, "", note, fmt.Errorf("-ws-checkpoint names block %s at %d; this release's checkpoint names %s at the same height", flag.Hash, flag.Height, rel.Hash)
	case flag.Height >= rel.Height:
		return flag, "-ws-checkpoint (newer than this release's)", note, nil
	default:
		return rel, "this release (" + releaseDate.Format("2006-01-02") + "; newer than -ws-checkpoint)", note, nil
	}
}

// applyFullNodeCheckpoint pins the checkpoint fullNodeCheckpoint chooses for ch's network and
// prints which one and where it came from.
func applyFullNodeCheckpoint(ch *chain.Chain, now time.Time) error {
	if ch.Len() == 0 {
		return nil
	}
	g := ch.BlockAt(0)
	cp, source, note, err := fullNodeCheckpoint(g.Hash(), ch.WSCheckpointPinned(), now)
	if note != "" {
		fmt.Printf("chain: %s\n", note)
	}
	if err != nil {
		return fmt.Errorf("weak-subjectivity checkpoint: %w", err)
	}
	if cp.Height == 0 {
		fmt.Println("chain: no weak-subjectivity checkpoint: trusting the genesis (fine on a network younger than 30 days; an older one refuses the sync and names the remedy)")
		return nil
	}
	if err := ch.SetWSCheckpoint(cp); err != nil {
		return fmt.Errorf("weak-subjectivity checkpoint from %s: %w", source, err)
	}
	fmt.Printf("chain: weak-subjectivity checkpoint %d:%s from %s — a reorg at or before it is refused, and the node syncs at most one 30-day period past it\n", cp.Height, cp.Hash, source)
	return nil
}

// floorBoxAnchor is the block a floor box anchors on: this release's checkpoint for its network, the
// operator's -ws-checkpoint, or the newer of the two, chosen exactly as a full node's
// (fullNodeCheckpoint, with the same clash refusal). It also pins it on the box's chain, so the box
// holds the same trust input a full node does. With neither, the box has nothing it chose to trust:
// the weak-subjectivity remedy, which the daemon turns into exit 3.
func floorBoxAnchor(ch *chain.Chain, chainID ports.Hash, flag string, now time.Time) (chain.WSCheckpoint, string, error) {
	var flagCP chain.WSCheckpoint
	if strings.TrimSpace(flag) != "" {
		h, hash, err := parseCheckpoint(flag)
		if err != nil {
			return chain.WSCheckpoint{}, "", fmt.Errorf("-floor-box -ws-checkpoint: %w", err)
		}
		flagCP = chain.WSCheckpoint{Height: h, Hash: hash}
	}
	cp, source, note, err := fullNodeCheckpoint(chainID, flagCP, now)
	if note != "" {
		fmt.Printf("floor box: %s\n", note)
	}
	if err != nil {
		return chain.WSCheckpoint{}, "", fmt.Errorf("floor box: weak-subjectivity checkpoint: %w", err)
	}
	if cp.Height == 0 {
		return chain.WSCheckpoint{}, "", fmt.Errorf("%w (a floor box anchors on a checkpoint, and this release ships none for this network)", chain.ErrWeakSubjectivityGap)
	}
	if err := ch.SetWSCheckpoint(cp); err != nil {
		return chain.WSCheckpoint{}, "", fmt.Errorf("floor box: %w", err)
	}
	return cp, source, nil
}

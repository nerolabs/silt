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
var releaseDate = time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)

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

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/ports"
)

// ONE-STEP JOIN (silt daemon -join). A silt network is its genesis: the block that commits its name
// and every consensus-critical rule (chain.ConsensusParams). Without -join, a node mints its own
// genesis from its own GENESIS CONFIG flags, so a joiner had to repeat the founder's flags exactly,
// and one wrong flag silently founded a different network.
//
// With -join, the node reads the network's genesis from a -bootstrap peer and sets every GENESIS
// CONFIG flag to the committed value, as if the operator had typed them. The daemon's ordinary path
// then mints the genesis from those flags, and joinedGenesisCheck refuses to start unless the
// minted block hashes to the network's identity. A mistake in the mapping below therefore cannot
// found a wrong network: it refuses, naming the fields.
//
// Trust: the first peer to answer defines the network, as a -bootstrap address always has.
// -expect-network pins it to a tag (the 12 hex characters every surface shows) or the full genesis
// hash, for an operator who got the tag from the network's founder.
//
// Restarts: the joined genesis is saved in the store, so a restart needs no peer and cannot be
// moved to another network by a different peer answering first.

// joinedGenesisFile is the joined network's genesis block, saved at the first join.
const joinedGenesisFile = "joined-genesis.cbor"

// genesisFlag maps one committed field onto the flag that sets it.
type genesisFlag struct {
	flag  string
	value func(p *chain.ConsensusParams) (string, bool) // false: leave the flag alone
	same  func(user, committed string) bool             // an operator-typed value that agrees
}

func sameString(a, b string) bool { return strings.TrimSpace(a) == b }

func sameSize(user, committed string) bool {
	if strings.TrimSpace(user) == committed {
		return true
	}
	u, err1 := parseSize(user)
	c, err2 := parseSize(committed)
	return err1 == nil && err2 == nil && u == c
}

func sameSet(user, committed string) bool {
	norm := func(s string) string {
		var xs []string
		for _, x := range strings.Split(s, ",") {
			if x = strings.ToLower(strings.TrimSpace(x)); x != "" {
				xs = append(xs, x)
			}
		}
		sort.Strings(xs)
		return strings.Join(xs, ",")
	}
	return norm(user) == norm(committed)
}

func gitoa[T int | int64 | uint64](v T) string { return strconv.FormatInt(int64(v), 10) }

var genesisFlags = []genesisFlag{
	{"network-name", func(p *chain.ConsensusParams) (string, bool) { return p.NetworkName, true }, sameString},
	{"quorum", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.Quorum), true }, sameString},
	{"byzantine-quorum", func(p *chain.ConsensusParams) (string, bool) { return strconv.FormatBool(p.ByzantineQuorum), true }, sameString},
	{"anchors", func(p *chain.ConsensusParams) (string, bool) {
		ids := make([]string, len(p.Anchors))
		for i, a := range p.Anchors {
			ids[i] = a.String()
		}
		return strings.Join(ids, ","), true
	}, sameSet},
	{"anchor-quorum", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.AnchorQuorum), true }, sameString},
	{"mature-validators", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.MatureValidators), true }, sameString},
	{"operator-margin", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.OperatorMargin), true }, sameString},
	// A network with a bond floor is an objective (bonded) network; one without is not, and its
	// -min-bond is never read.
	{"objective", func(p *chain.ConsensusParams) (string, bool) { return strconv.FormatBool(p.MinBond > 0), true }, sameString},
	{"min-bond", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.MinBond), p.MinBond > 0 }, sameSize},
	{"min-bond-floor", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.MinBondBytes), true }, sameSize},
	{"bond-ttl", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.BondTTLBlocks), true }, sameString},
	{"epoch-blocks", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.EpochBlocks), true }, sameString},
	{"era3-activation-height", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.Era3ActivationHeight), true }, sameString},
	{"era4-activation-height", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.Era4ActivationHeight), true }, sameString},
	{"allow-publisher", func(p *chain.ConsensusParams) (string, bool) { return strconv.FormatBool(p.AllowPublisher), true }, sameString},
	{"bond-label-k", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.BondLabelSamples), true }, sameString},
	{"maintainers", func(p *chain.ConsensusParams) (string, bool) {
		ks := make([]string, len(p.Maintainers))
		for i, k := range p.Maintainers {
			ks[i] = fmt.Sprintf("%x", k)
		}
		return strings.Join(ks, ","), true
	}, sameSet},
	{"maintainer-threshold", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.MaintainerThreshold), true }, sameString},
	{"mature-bonded", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.MatureBondedBytes), true }, sameSize},
	{"mature-window", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.MatureWindowBlocks), true }, sameString},
	{"token-issuers", func(p *chain.ConsensusParams) (string, bool) {
		ids := make([]string, len(p.TokenIssuers))
		for i, a := range p.TokenIssuers {
			ids[i] = a.String()
		}
		return strings.Join(ids, ","), true
	}, sameSet},
	{"max-bonded", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.MaxBonded), true }, sameString},
	{"token-issuer-keys", func(p *chain.ConsensusParams) (string, bool) {
		pairs := make([]string, len(p.TokenIssuerKeys))
		for i, k := range p.TokenIssuerKeys {
			pairs[i] = fmt.Sprintf("%s:%x", k.ID, k.Pub)
		}
		return strings.Join(pairs, ","), true
	}, sameSet},
	{"strict-payloads", func(p *chain.ConsensusParams) (string, bool) { return strconv.FormatBool(p.StrictPayloads), true }, sameString},
	{"draw-window", func(p *chain.ConsensusParams) (string, bool) {
		return strconv.FormatUint(p.DrawWindowSeconds, 10), true
	}, sameString},
	{"require-tokens", func(p *chain.ConsensusParams) (string, bool) { return gitoa(p.TokenQuorum), true }, sameString},
	// The publish-key windows: committed only by a genesis that takes registrations.
	{"publish-key-rotation-blocks", func(p *chain.ConsensusParams) (string, bool) {
		return gitoa(p.PublishKeyRotationBlocks), p.PublishKeyRotationBlocks > 0
	}, sameString},
	{"publish-key-overlap-blocks", func(p *chain.ConsensusParams) (string, bool) {
		return gitoa(p.PublishKeyOverlapBlocks), p.PublishKeyOverlapBlocks > 0
	}, sameString},
	// A trusted network's one validator: committed only by a trusted genesis.
	{"sole-proposer", func(p *chain.ConsensusParams) (string, bool) {
		if p.SoleProposer == nil {
			return "", false
		}
		return p.SoleProposer.String(), true
	}, sameString},
	{"entry-bytes-cap", func(p *chain.ConsensusParams) (string, bool) {
		// Only a strict genesis commits the ceiling; one without the field (no strict payloads)
		// leaves the flag alone, and the daemon commits nothing for it.
		return gitoa(p.EntryBytesCap), p.StrictPayloads
	}, sameString},
}

// joinNetwork reads the network's genesis (saved, else from a peer), checks it against
// -expect-network, and sets every GENESIS CONFIG flag to its committed value. It returns the
// network's identity, which joinedGenesisCheck later holds the minted genesis to.
func joinNetwork(fs *flag.FlagSet, storeDir, bootstrap, expect string) (ports.Hash, string, *chain.ConsensusParams, error) {
	var none ports.Hash
	saved := filepath.Join(storeDir, joinedGenesisFile)
	var g chain.Block
	if raw, err := os.ReadFile(saved); err == nil {
		bs, derr := chain.DecodeBlocks(raw)
		if derr != nil || len(bs) != 1 {
			return none, "", nil, fmt.Errorf("-join: %s is unreadable (%v); delete it to join again from a peer", saved, derr)
		}
		g = bs[0]
	} else if !errors.Is(err, os.ErrNotExist) {
		return none, "", nil, fmt.Errorf("-join: %w", err)
	} else {
		if strings.TrimSpace(bootstrap) == "" {
			return none, "", nil, fmt.Errorf("-join needs -bootstrap: the peer it reads the network's genesis from")
		}
		e, _, err := joinSwarm(bootstrap, 0)
		if err != nil {
			return none, "", nil, fmt.Errorf("-join: could not reach the -bootstrap peers: %w", err)
		}
		pn, ok := e.network, e.networkOK
		e.close()
		if !ok {
			return none, "", nil, fmt.Errorf("-join: no -bootstrap peer served the network's genesis block")
		}
		g = pn.Genesis
	}
	id, err := g.VerifiedHash()
	if err != nil {
		return none, "", nil, fmt.Errorf("-join: the genesis served cannot prove its identity (%v); join from a peer that serves it whole", err)
	}
	display := chain.NetworkIdentityOf(paramName(g.Params), id)
	if expect = strings.ToLower(strings.TrimSpace(expect)); expect != "" {
		if len(expect) < 12 || !strings.HasPrefix(id.String(), expect) {
			return none, "", nil, fmt.Errorf("-join: the peers serve %s, not the expected network [%s]", display, expect)
		}
	}
	if len(g.PublishKeys) > 0 {
		return none, "", nil, fmt.Errorf("-join: %s: %w", display, chain.ErrGenesisPublishKeys)
	}
	if g.Height != 0 || g.Params == nil {
		return none, "", nil, fmt.Errorf("-join: %s has a genesis that commits no rules (it predates committed parameters); join it with its founder's flags instead", display)
	}
	if chain.SingleLayerGenesis(g.Params) {
		return none, "", nil, fmt.Errorf("-join: %s: %w. This release joins networks whose bonds are stacked from height 1; "+
			"a network founded on single-layer bonds is joined with the release its operators name", display, chain.ErrSingleLayerBonds)
	}
	// A genesis that could hand off with epochs off is refused here as AppendGenesis refuses it,
	// before any flag is adopted from it.
	if err := g.Params.HandOffNeedsEpochs(); err != nil {
		return none, "", nil, fmt.Errorf("-join: refusing %s: %w", display, err)
	}
	// A trusted genesis must name its validator, and an objective one must not name one.
	if err := chain.TrustedGenesisNamesValidator(g.Params); err != nil {
		return none, "", nil, fmt.Errorf("-join: refusing %s: %w", display, err)
	}

	// An operator may still type a genesis flag, but only one that agrees with the network.
	typed := map[string]string{}
	fs.Visit(func(f *flag.Flag) { typed[f.Name] = f.Value.String() })
	var conflicts []string
	for _, gf := range genesisFlags {
		v, set := gf.value(g.Params)
		if !set {
			continue
		}
		if u, ok := typed[gf.flag]; ok && !gf.same(u, v) {
			conflicts = append(conflicts, fmt.Sprintf("-%s=%s (the network commits %q)", gf.flag, u, v))
		}
	}
	if len(conflicts) > 0 {
		return none, "", nil, fmt.Errorf("-join takes %s's rules from its genesis, and these flags disagree with them; drop them:\n  %s",
			display, strings.Join(conflicts, "\n  "))
	}
	for _, gf := range genesisFlags {
		if v, set := gf.value(g.Params); set {
			if err := fs.Set(gf.flag, v); err != nil {
				return none, "", nil, fmt.Errorf("-join: setting -%s=%q from the genesis: %w", gf.flag, v, err)
			}
		}
	}
	if _, err := os.Stat(saved); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(storeDir, 0o700); err != nil {
			return none, "", nil, fmt.Errorf("-join: %w", err)
		}
		if err := os.WriteFile(saved, chain.EncodeBlocks([]chain.Block{g}), 0o600); err != nil {
			return none, "", nil, fmt.Errorf("-join: saving the network's genesis: %w", err)
		}
	}
	fmt.Println("join: adopting the rules committed in the genesis of " + display)
	return id, display, g.Params, nil
}

func paramName(p *chain.ConsensusParams) string {
	if p == nil {
		return ""
	}
	return p.NetworkName
}

// joinedGenesisCheck refuses to start a joined node whose chain is not the network it joined: the
// genesis it minted from the adopted flags (a rule the flags cannot express, such as a compiled
// default this build differs on), or a store that already holds another network's chain.
func joinedGenesisCheck(ch *chain.Chain, want ports.Hash, display string, committed *chain.ConsensusParams, local chain.ConsensusParams) error {
	if ch.Len() == 0 {
		return fmt.Errorf("-join: no genesis could be built for %s", display)
	}
	got := ch.ChainID()
	if got == want {
		return nil
	}
	why := "the rules agree, so the genesis content differs: this build's founding manifesto or compiled defaults are not the network's"
	if committed != nil {
		if d := local.Diff(*committed); len(d) > 0 {
			why = "these rules differ from the network's, and no flag sets them on this build:\n  " + strings.Join(d, "\n  ")
		}
	}
	return fmt.Errorf("-join: this node's chain (genesis %s) is not %s: %s", got, display, why)
}

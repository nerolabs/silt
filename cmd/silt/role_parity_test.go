package main

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nerolabs/silt/adapters/identity"
	"github.com/nerolabs/silt/core/blindtoken"
	"github.com/nerolabs/silt/core/chain"
	"github.com/nerolabs/silt/core/node"
	"github.com/nerolabs/silt/core/publishtoken"
	"github.com/nerolabs/silt/ports"
)

// THE ROLE-PARITY HARNESS. A chain replica's verdict may depend only on the chain, its genesis and
// the build, never on the role this node plays. A daemon keeps a replica in three roles: a validator
// (-validator), a follower (-economy without -validator, which judges repair claims) and a floor
// box (-floor-box, which audits the network precisely when its majority may not be honest). A
// validity input given to one role and not another splits their verdicts: the token quorum was set
// only on validators, so followers and floor boxes accepted entries without a token that every
// validator refused.
//
// This harness finds the class, not the instance:
//  1. It derives the set of VALIDITY SETTERS from the code: every method on *chain.Chain named Set…
//     or Require… that assigns a field of the chain, and every core/node function that calls one
//     (to a fixed point), so a setter added later is covered without editing this file.
//  2. It walks cmdDaemon and, for each call of a validity setter, decides from the enclosing if/else
//     conditions which roles reach it. Conditions over -validator, -floor-box and follow decide a
//     role, and useObjective decides the network's mode; any other condition is treated as "may
//     hold" for every role. The harness's networks are objective (its probes build one young
//     objective network), so the walk runs with useObjective true; a trusted network (-min-rep 0)
//     is walked separately (TestTheTrustedNetworkSplitIsOnlyTheSoleProposer).
//  3. Every validity setter must reach every role, or none. A setter that reaches some roles and not
//     others is a split, reported by name with the roles it misses.
//
// RUNTIME GATE: TestRoleParityVerdicts (below) turns each split this walk reports into the verdict
// difference it causes, so a finding is a disagreement on a block's contents, not only on source.

type chainRole string

const (
	roleValidator chainRole = "validator"
	roleFollower  chainRole = "follower"
	roleFloorBox  chainRole = "floor box"
)

var chainRoles = []chainRole{roleValidator, roleFollower, roleFloorBox}

// roleFlags is how each role sets the daemon's three role inputs.
var roleFlags = map[chainRole]map[string]bool{
	roleValidator: {"validator": true, "floorBox": false, "follow": false},
	roleFollower:  {"validator": false, "floorBox": false, "follow": true},
	roleFloorBox:  {"validator": false, "floorBox": true, "follow": false},
}

// flagsOn is a role's inputs on a network of the given mode: useObjective is the daemon's own
// variable for an objective network (-objective with -min-rep > 0).
func flagsOn(r chainRole, objective bool) map[string]bool {
	f := map[string]bool{"useObjective": objective}
	for k, v := range roleFlags[r] {
		f[k] = v
	}
	return f
}

type tri int

const (
	triUnknown tri = iota
	triTrue
	triFalse
)

// evalRole decides cond for a role: true, false, or unknown when it reads anything but the three
// role inputs.
func evalRole(cond ast.Expr, flags map[string]bool) tri {
	switch e := cond.(type) {
	case *ast.ParenExpr:
		return evalRole(e.X, flags)
	case *ast.StarExpr:
		return evalRole(e.X, flags)
	case *ast.Ident:
		if v, ok := flags[e.Name]; ok {
			if v {
				return triTrue
			}
			return triFalse
		}
	case *ast.UnaryExpr:
		if e.Op == token.NOT {
			switch evalRole(e.X, flags) {
			case triTrue:
				return triFalse
			case triFalse:
				return triTrue
			}
		}
	case *ast.BinaryExpr:
		l, r := evalRole(e.X, flags), evalRole(e.Y, flags)
		switch e.Op {
		case token.LAND:
			if l == triFalse || r == triFalse {
				return triFalse
			}
			if l == triTrue && r == triTrue {
				return triTrue
			}
		case token.LOR:
			if l == triTrue || r == triTrue {
				return triTrue
			}
			if l == triFalse && r == triFalse {
				return triFalse
			}
		}
	}
	return triUnknown
}

// validitySetters derives the setters from core/chain and core/node: for each callable name, the
// base chain setters (methods on *chain.Chain) a call of it reaches. A core/node wrapper counts as
// the chain setters it calls, so two wrappers that set the same input are one input, not two.
func validitySetters(t *testing.T) map[string]map[string]bool {
	t.Helper()
	parse := func(dir string) []*ast.File {
		fset := token.NewFileSet()
		paths, _ := filepath.Glob(filepath.Join(dir, "*.go"))
		var out []*ast.File
		for _, p := range paths {
			if strings.HasSuffix(p, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, f)
		}
		if len(out) < 10 {
			t.Fatalf("HARNESS VACUOUS: parsed only %d files in %s", len(out), dir)
		}
		return out
	}
	base := map[string]bool{}
	for _, f := range parse(filepath.Join("..", "..", "core", "chain")) {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || fd.Body == nil || !(strings.HasPrefix(fd.Name.Name, "Set") || strings.HasPrefix(fd.Name.Name, "Require")) {
				continue
			}
			recv := fd.Recv.List[0]
			if len(recv.Names) == 0 {
				continue
			}
			// Only *Chain's own setters: a Set on another type (a persistent map, say) is no
			// validity input, and its name would match unrelated calls.
			if star, ok := recv.Type.(*ast.StarExpr); !ok || !isIdent(star.X, "Chain") {
				continue
			}
			rname := recv.Names[0].Name
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if as, ok := n.(*ast.AssignStmt); ok {
					for _, l := range as.Lhs {
						// c.field = … or c.cfg.Field = …: any selector chain rooted at the receiver.
						e := ast.Expr(l)
						for {
							sel, ok := e.(*ast.SelectorExpr)
							if !ok {
								break
							}
							e = sel.X
						}
						if _, isSel := l.(*ast.SelectorExpr); isSel && isIdent(e, rname) {
							base[fd.Name.Name] = true
						}
					}
				}
				return true
			})
		}
	}
	if !base["SetIssuerKeyFetch"] && !base["SetBondVerifier"] {
		t.Fatalf("HARNESS VACUOUS: no known validity setter was derived (%v)", base)
	}
	setters := map[string]map[string]bool{}
	for b := range base {
		setters[b] = map[string]bool{b: true}
	}
	// core/node functions and cmd/silt helpers that call a setter, to a fixed point: each maps to
	// the base setters it reaches (applyFullNodeCheckpoint, for one, sets the WS checkpoint).
	nodeFiles := append(parse(filepath.Join("..", "..", "core", "node")), parse(".")...)
	for changed := true; changed; {
		changed = false
		for _, f := range nodeFiles {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil || base[fd.Name.Name] {
					continue
				}
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok {
						return true
					}
					for b := range setters[calledName(call)] {
						if setters[fd.Name.Name] == nil {
							setters[fd.Name.Name] = map[string]bool{}
						}
						if !setters[fd.Name.Name][b] {
							setters[fd.Name.Name][b] = true
							changed = true
						}
					}
					return true
				})
			}
		}
	}
	return setters
}

func calledName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		return f.Sel.Name
	case *ast.Ident:
		return f.Name
	}
	return ""
}

// roleReach walks cmdDaemon on an objective network, the harness's own, and returns for each
// validity setter it calls the roles that reach a call of it.
func roleReach(t *testing.T, setters map[string]map[string]bool) map[string]map[chainRole]bool {
	t.Helper()
	return roleReachOn(t, setters, true)
}

// roleReachOn is roleReach on a network of the given mode.
func roleReachOn(t *testing.T, setters map[string]map[string]bool, objective bool) map[string]map[chainRole]bool {
	t.Helper()
	src, err := os.ReadFile("daemon.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "daemon.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var daemon *ast.FuncDecl
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == "cmdDaemon" {
			daemon = fd
		}
	}
	if daemon == nil {
		t.Fatal("HARNESS VACUOUS: cmdDaemon not found")
	}
	reach := map[string]map[chainRole]bool{}
	type guard struct {
		cond ast.Expr
		neg  bool
	}
	var walk func(n ast.Node, path []guard)
	visit := func(n ast.Node, path []guard) {
		ast.Inspect(n, func(m ast.Node) bool {
			switch x := m.(type) {
			case *ast.IfStmt:
				if x.Init != nil {
					walk(x.Init, path)
				}
				walk(x.Cond, path)
				walk(x.Body, append(append([]guard(nil), path...), guard{x.Cond, false}))
				if x.Else != nil {
					walk(x.Else, append(append([]guard(nil), path...), guard{x.Cond, true}))
				}
				return false
			case *ast.FuncLit:
				return true // a closure's calls count where it is defined
			case *ast.CallExpr:
				bases := setters[calledName(x)]
				if len(bases) == 0 {
					return true
				}
				for name := range bases {
					if reach[name] == nil {
						reach[name] = map[chainRole]bool{}
					}
				}
				for _, r := range chainRoles {
					ok := true
					for _, g := range path {
						v := evalRole(g.cond, flagsOn(r, objective))
						if (!g.neg && v == triFalse) || (g.neg && v == triTrue) {
							ok = false
							break
						}
					}
					if !ok {
						continue
					}
					for name := range bases {
						if reach[name] == nil {
							reach[name] = map[chainRole]bool{}
						}
						reach[name][r] = true
					}
				}
			}
			return true
		})
	}
	walk = func(n ast.Node, path []guard) { visit(n, path) }
	walk(daemon.Body, nil)
	return reach
}

// TestEveryChainRoleGetsTheSameValidityInputs: every validity setter cmdDaemon calls reaches all
// three chain roles. A setter reaching only some is a split: the roles it misses judge blocks by a
// different rule. SOURCE GATE: this reads daemon.go, core/chain and core/node source, so it sees
// call sites and the conditions around them, not values.
// RUNTIME GATE: TestRoleParityVerdicts.
func TestEveryChainRoleGetsTheSameValidityInputs(t *testing.T) {
	setters := validitySetters(t)
	reach := roleReach(t, setters)
	if len(reach) == 0 {
		t.Fatal("SOURCE GATE: HARNESS VACUOUS: cmdDaemon calls no validity setter")
	}
	var splits []string
	names := make([]string, 0, len(reach))
	for n := range reach {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		var missing []string
		for _, r := range chainRoles {
			if !reach[n][r] {
				missing = append(missing, string(r))
			}
		}
		t.Logf("validity setter %s reaches %d of 3 roles", n, 3-len(missing))
		if len(missing) > 0 && len(missing) < len(chainRoles) {
			splits = append(splits, n+" never reaches: "+strings.Join(missing, ", "))
		}
	}
	if len(splits) > 0 {
		t.Fatalf("SOURCE GATE: a validity input reaches some chain roles and not others; their verdicts split:\n  %s",
			strings.Join(splits, "\n  "))
	}
}

// probeChain is one role's replica of one young objective network: the genesis, then exactly the
// base validity setters cmdDaemon reaches for that role (roleReach), each invoked as the daemon does.
func probeChain(t *testing.T, role chainRole, reach map[string]map[chainRole]bool) *chain.Chain {
	return probeChainOn(t, role, reach, ruleFetched)
}

// probeChainOn is probeChain on the plain probe network, or (publishKeys) on a strict network that
// pins no issuer keys, where a1 commits its publish key at height 1. On that network the issuer-key
// fetch serves a1 a DIFFERENT key: a role whose cache held it must still judge by the committed one.
func probeChainOn(t *testing.T, role chainRole, reach map[string]map[chainRole]bool, rule tokenRule) *chain.Chain {
	t.Helper()
	a1, a2 := identity.FromSeed(51001), identity.FromSeed(51002)
	cfg := chain.Config{Quorum: 1, MinBond: 1 << 20, ByzantineQuorum: true, TokenQuorum: 1,
		Anchors: map[ports.NodeID]bool{a1.NodeID(): true, a2.NodeID(): true}, AnchorQuorum: 2, MatureValidators: 3}
	served := probeIssuer
	publishKeys := rule == ruleCommitted
	switch rule {
	case ruleCommitted:
		cfg.StrictPayloads, cfg.EpochBlocks = true, 8
		cfg.Era3ActivationHeight, cfg.Era4ActivationHeight = 1, 1
		served = probeStray
	case rulePinned:
		// Closed publishing (Aslan's shape): a1 is the one token issuer, its key pinned in the
		// genesis; the fetch serves a stray key, which the pinned rule never reads.
		cfg.StrictPayloads, cfg.EpochBlocks = true, 8
		cfg.TokenIssuers = []ports.NodeID{a1.NodeID()}
		cfg.TokenIssuerKeys = map[ports.NodeID][]byte{a1.NodeID(): blindtoken.MarshalPub(&probeIssuer.PublicKey)}
		served = probeStray
	}
	ch := chain.New(cfg, func(ports.NodeID) int64 { return 0 })
	ncfg := node.DefaultConfig()
	for name, roles := range reach {
		if !roles[role] {
			continue
		}
		switch name {
		case "SetIssuerKeyFetch":
			ch.SetIssuerKeyFetch(func(id ports.NodeID) *rsa.PublicKey {
				if id == a1.NodeID() {
					return &served.PublicKey
				}
				return nil
			})
		case "SetWSCheckpoint":
			// applyFullNodeCheckpoint pins the operator's -ws-checkpoint (or this release's); the
			// probe pins one far above the genesis, so it moves the replica's trusted anchor.
			defer func() {
				if err := ch.SetWSCheckpoint(chain.WSCheckpoint{Height: probeCheckpointHeight, Hash: ports.HashBytes([]byte("probe checkpoint"))}); err != nil {
					t.Fatal(err)
				}
			}()
		case "SetBondVerifier":
			ch.SetBondVerifier(node.SpaceTimeBondVerifier(ncfg.BondLabelSamples))
		case "SetStackedVerifiers":
			ch.SetStackedVerifiers(node.StackedVerifiers())
		case "SetStateNodeStore":
			// where the state tree's nodes are kept: storage, not a verdict
		default:
			t.Fatalf("RUNTIME GATE: cmdDaemon calls validity setter %s, which this harness has no probe for; add one, so a split on it shows as a verdict", name)
		}
	}
	g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g-510"))}}}
	chain.Sign(&g, a1.Signer())
	if err := ch.AppendGenesis(g); err != nil {
		t.Fatal(err)
	}
	if publishKeys {
		// Height 1: a1 registers probeIssuer as its publish key, committed by both anchors.
		reg, err := chain.SignPublishKeyReg(a1.Signer(), probeIssuer, ch.ChainID())
		if err != nil {
			t.Fatal(err)
		}
		b := chain.Block{Version: chain.BlockVersionWitnessable, Height: 1, Prev: g.Hash(), PublishKeys: []chain.PublishKeyReg{reg}}
		if err := ch.PopulateEra4Roots(&b); err != nil {
			t.Fatal(err)
		}
		chain.Sign(&b, a1.Signer())
		for _, k := range []*identity.Identity{a1, a2} {
			b.PrepareQC = append(b.PrepareQC, chain.AttestAt(&b, k.Signer(), 0, chain.PhasePrepare, ch.ChainID()))
			b.Atts = append(b.Atts, chain.AttestAt(&b, k.Signer(), 0, chain.PhasePrecommit, ch.ChainID()))
		}
		ch.CanonicalCertificate(&b)
		if err := ch.Append(b); err != nil {
			t.Fatalf("%s: the registration block must commit: %v", role, err)
		}
		if _, ok := ch.CommittedPublishKey(a1.NodeID()); !ok {
			t.Fatalf("%s: a1's key must be committed", role)
		}
	}
	return ch
}

// probeIssuer is the anchor a1's publish key, which only an issuer-key fetch supplies (the probe
// network pins none in its genesis), and probeCheckpointHeight a weak-subjectivity checkpoint.
var (
	probeIssuer           = mustRSA()
	probeStray            = mustRSA() // a key a1 never committed
	probeCheckpointHeight = chain.WeakSubjectivityBlocks
)

func mustRSA() *rsa.PrivateKey {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return k
}

// TestRoleParityVerdicts: the three roles' replicas, each wired as cmdDaemon wires it, give the same
// verdict on every probe: an entry without a publish token, an entry with one, and a bond
// registration whose possession answer is junk. Any probe two roles judge differently is a split.
func TestRoleParityVerdicts(t *testing.T) {
	reach := roleReach(t, validitySetters(t))
	chains := map[chainRole]*chain.Chain{}
	for _, r := range chainRoles {
		chains[r] = probeChain(t, r, reach)
	}
	verdict := func(err error) string {
		if err == nil {
			return "accept"
		}
		return "refuse"
	}
	man := []ports.ChunkID{ports.HashBytes([]byte("m"))}
	bondKey := identity.FromSeed(51003)
	head, _ := chains[roleValidator].Head()
	probes := []struct {
		name string
		run  func(c *chain.Chain) error
	}{
		{"an entry without a publish token", func(c *chain.Chain) error {
			return c.ValidateEntry(ports.Entry{Root: ports.HashBytes([]byte("no token")), ManifestChunks: man})
		}},
		{"an entry with a valid token from an issuer whose key is fetched", func(c *chain.Chain) error {
			return c.ValidateEntry(ports.Entry{Root: ports.HashBytes([]byte("tokened")), ManifestChunks: man, Token: probeToken(t, c.ChainID())})
		}},
		{"a fork reaching one period past the genesis (the weak-subjectivity anchor)", func(c *chain.Chain) error {
			if c.PastWeakSubjectivity(chain.WeakSubjectivityBlocks + 2) {
				return errors.New("past the period from this replica's anchor")
			}
			return nil
		}},
		{"a bond registration with a junk possession answer", func(c *chain.Chain) error {
			return c.ValidateBondRegErr(chain.NewBondReg(bondKey.Signer(), ports.HashBytes([]byte("plot")), 2<<20, []byte("junk"), head, 0))
		}},
	}
	var splits []string
	for _, p := range probes {
		seen := map[string][]string{}
		for _, r := range chainRoles {
			v := verdict(p.run(chains[r]))
			seen[v] = append(seen[v], string(r))
		}
		if len(seen) > 1 {
			splits = append(splits, p.name+": accepted by "+strings.Join(seen["accept"], ", ")+"; refused by "+strings.Join(seen["refuse"], ", "))
		}
		t.Logf("%s: %v", p.name, seen)
	}
	if len(splits) > 0 {
		t.Fatalf("the chain roles disagree on a block's contents:\n  %s", strings.Join(splits, "\n  "))
	}
}

// TestRoleParityOnCommittedPublishKeys: on a strict network that commits publish keys, the three
// roles, each wired as cmdDaemon wires it, agree that a token counts only under the signer's
// committed key: accepted under it, refused under the key a validator's fetch would serve.
func TestRoleParityOnCommittedPublishKeys(t *testing.T) {
	reach := roleReach(t, validitySetters(t))
	chains := map[chainRole]*chain.Chain{}
	for _, r := range chainRoles {
		chains[r] = probeChainOn(t, r, reach, ruleCommitted)
	}
	man := []ports.ChunkID{ports.HashBytes([]byte("m"))}
	want := map[string]string{
		"a token under the committed key":                   "accept",
		"a token under a key the fetch serves, uncommitted": "refuse",
	}
	keys := map[string]*rsa.PrivateKey{
		"a token under the committed key":                   probeIssuer,
		"a token under a key the fetch serves, uncommitted": probeStray,
	}
	for name, k := range keys {
		tok := probeTokenUnder(t, chains[roleValidator].ChainID(), k)
		for _, r := range chainRoles {
			err := chains[r].ValidateEntry(ports.Entry{Root: ports.HashBytes([]byte(name)), ManifestChunks: man, Token: tok})
			got := "accept"
			if err != nil {
				got = "refuse"
			}
			if got != want[name] {
				t.Errorf("%s: %s judges it %s, want %s (%v)", name, r, got, want[name], err)
			}
		}
	}
}

// tokenRule is which of the three token rules a probe network runs.
type tokenRule int

const (
	ruleFetched   tokenRule = iota // keys fetched from the signer
	ruleCommitted                  // keys committed on chain (a strict network that pins none)
	rulePinned                     // keys pinned in a closed genesis (closed publishing)
)

// TestRoleParityOnCrossNetworkTokens: every publish token is bound to its network. The three
// roles, each wired as cmdDaemon wires it, accept a1's token minted for their network and refuse
// a1's token minted for another network under the same key, under both rules a token meets:
//   - keys fetched from the signer (the plain probe network): the refusal is the typed
//     publishtoken.SigError naming a1, on every role;
//   - keys committed on chain (a strict network that pins no issuer keys);
//   - keys pinned in a closed genesis (closed publishing, Aslan's configuration).
func TestRoleParityOnCrossNetworkTokens(t *testing.T) {
	reach := roleReach(t, validitySetters(t))
	a1 := identity.FromSeed(51001).NodeID()
	foreignNet := ports.HashBytes([]byte("another network, same keys"))
	man := []ports.ChunkID{ports.HashBytes([]byte("m"))}
	for _, rule := range []struct {
		name string
		rule tokenRule
	}{{"keys fetched from the signer", ruleFetched}, {"keys committed on chain", ruleCommitted}, {"keys pinned in a closed genesis", rulePinned}} {
		chains := map[chainRole]*chain.Chain{}
		for _, r := range chainRoles {
			chains[r] = probeChainOn(t, r, reach, rule.rule)
		}
		own := chains[roleValidator].ChainID()
		for _, r := range chainRoles {
			if chains[r].ChainID() != own {
				t.Fatalf("%s: rig: the roles' replicas must share one genesis", rule.name)
			}
		}
		ownTok := probeTokenUnder(t, own, probeIssuer)
		foreignTok := probeTokenUnder(t, foreignNet, probeIssuer)
		// A closed network takes an entry only with its issuers' endorsements: a1 endorses both
		// entries for THIS network, so the token is the only thing that differs.
		entryWith := func(tag string, tok *ports.PublishToken) ports.Entry {
			e := ports.Entry{Root: ports.HashBytes([]byte(rule.name + tag)), ManifestChunks: man, Token: tok}
			if rule.rule == rulePinned {
				e.Endorsements = []ports.Endorsement{chain.Endorse(identity.FromSeed(51001).Signer(), own, e)}
			}
			return e
		}
		for _, r := range chainRoles {
			if err := chains[r].ValidateEntry(entryWith(" own", ownTok)); err != nil {
				t.Errorf("%s: %s must accept a token minted for its own network (control): %v", rule.name, r, err)
			}
			err := chains[r].ValidateEntry(entryWith(" foreign", foreignTok))
			if err == nil {
				t.Errorf("%s: %s accepted a token minted for another network under the same key", rule.name, r)
				continue
			}
			if rule.rule == ruleFetched {
				var se *publishtoken.SigError
				if !errors.As(err, &se) || se.Validator != a1 {
					t.Errorf("%s: %s must refuse with publishtoken.SigError naming a1, got %v", rule.name, r, err)
				}
			}
		}
	}
}

// probeToken is a one-signature publish token from the anchor a1 (a launch anchor is a qualified
// signer on a young network), its serial fresh for each call.
func probeToken(t *testing.T, net ports.Hash) *ports.PublishToken {
	t.Helper()
	return probeTokenUnder(t, net, probeIssuer)
}

// probeTokenUnder is a one-signature token from a1 signed under key k for network net.
func probeTokenUnder(t *testing.T, net ports.Hash, k *rsa.PrivateKey) *ports.PublishToken {
	t.Helper()
	serial, err := blindtoken.NewSerial(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	iss := blindtoken.NewIssuer(rand.Reader, k)
	blinded, secret, err := blindtoken.Blind(rand.Reader, iss.Public(), net, serial)
	if err != nil {
		t.Fatal(err)
	}
	bs, err := iss.Issue(net, func() error { return nil }, blinded)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := blindtoken.Unblind(iss.Public(), net, serial, bs, secret)
	if err != nil {
		t.Fatal(err)
	}
	return &ports.PublishToken{Serial: serial, Sigs: []ports.TokenSig{{Validator: identity.FromSeed(51001).NodeID(), Sig: sig}}}
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}

// TestTheTrustedNetworkSplitIsOnlyTheSoleProposer: on a trusted network (-min-rep 0) one validity
// input is role-local by design. SetSoleProposer makes a trusted validator's replica refuse every
// block another validator proposed (Append and Reconcile; chain/soleproposer.go), because a trusted
// network runs exactly one validator and its chain must stay its own; the node reports the other
// validator instead of adopting it. A follower or a floor box on that network keeps the network's
// rule, so the two verdicts differ on exactly one kind of block: one another validator proposed.
//
// The test pins that and nothing more:
//   - on an objective network SetSoleProposer reaches no role, so it can never split the
//     harness's own networks (moving the call out of its !useObjective guard reddens this);
//   - on a trusted network it reaches the validator alone, and no other validity setter splits;
//   - the verdicts: the validator refuses a block by another validator and the follower accepts
//     it, while a block by the validator itself is accepted by both (the control).
//
// RUNTIME GATE: the verdict half below drives real replicas.
func TestTheTrustedNetworkSplitIsOnlyTheSoleProposer(t *testing.T) {
	setters := validitySetters(t)
	if got := roleReach(t, setters)["SetSoleProposer"]; len(got) != 0 {
		t.Fatalf("SetSoleProposer reaches %v on an objective network; it must stay behind the daemon's !useObjective guard", got)
	}
	trusted := roleReachOn(t, setters, false)
	for name, roles := range trusted {
		n := 0
		for _, r := range chainRoles {
			if roles[r] {
				n++
			}
		}
		if n == 0 || n == len(chainRoles) {
			continue
		}
		if name == "SetSoleProposer" && n == 1 && roles[roleValidator] {
			continue
		}
		t.Fatalf("SOURCE GATE: on a trusted network, validity setter %s reaches %v and not every role; only SetSoleProposer (validator alone) is role-local by design", name, roles)
	}
	if !trusted["SetSoleProposer"][roleValidator] {
		t.Fatal("HARNESS VACUOUS: SetSoleProposer does not reach a trusted validator; the daemon's guard or this walk changed")
	}

	// The verdicts, on real replicas of one trusted network.
	a1, a2 := identity.FromSeed(51101), identity.FromSeed(51102)
	g := chain.Block{Version: 1, Height: 0, Entries: []ports.Entry{{Root: ports.HashBytes([]byte("g-trusted"))}}}
	chain.Sign(&g, a1.Signer())
	replica := func(sole bool) *chain.Chain {
		ch := chain.New(chain.Config{Quorum: 0}, func(ports.NodeID) int64 { return 0 })
		if err := ch.AppendGenesis(g); err != nil {
			t.Fatal(err)
		}
		if sole {
			ch.SetSoleProposer(a1.NodeID())
		}
		return ch
	}
	block := func(by *identity.Identity, tag string) chain.Block {
		b := chain.Block{Version: 1, Height: 1, Prev: g.Hash(), Entries: []ports.Entry{{Root: ports.HashBytes([]byte(tag)), ManifestChunks: []ports.ChunkID{ports.HashBytes([]byte("m"))}}}}
		chain.Sign(&b, by.Signer())
		return b
	}
	other, own := block(a2, "by-another-validator"), block(a1, "by-the-validator")
	if err := replica(true).Append(other); !errors.Is(err, chain.ErrForeignProposer) {
		t.Fatalf("the trusted validator must refuse another validator's block as ErrForeignProposer, got %v", err)
	}
	if err := replica(false).Append(other); err != nil {
		t.Fatalf("a follower keeps the network's rule and accepts the block: %v", err)
	}
	for _, sole := range []bool{true, false} {
		if err := replica(sole).Append(own); err != nil {
			t.Fatalf("CONTROL (sole=%v): the validator's own block must be accepted by every role: %v", sole, err)
		}
	}
	t.Log("trusted network: the validator refuses another validator's block, a follower accepts it; the validator's own block is accepted by both")
}

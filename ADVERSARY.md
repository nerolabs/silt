# silt — the adversary's brief

You are the external adversary. silt makes three claims. Your job is to **break them**, and to
return a verdict on each: **DENIED** (you broke it) or **UPHELD** (you tried and could not).

These are claims **under test**, not established facts. Nothing here asks you to confirm them.
A DENIED is the more useful result, and it is the result this document exists to make reachable:
the project's own governing text says its mission is held *if and only if* a party other than the
author fails to break all three. That party is you.

You are expected to read the source. Everything you need is in this repository; nothing is
withheld, and no part of the system is off-limits to attack.

---

## The system, in one paragraph

silt is a content-addressed storage and distribution network with two planes. The **storage
plane** holds erasure-coded, encrypted chunks addressed by the hash of their bytes, served
peer-to-peer. The **trust plane** is a BFT proof-of-stake-class consensus over a registry, where
influence is earned by **bonded proof-of-space-time** rather than by a coin: a validator seals a
plot to disk, registers it on chain, and must re-prove it on a short clock or its standing lapses.
Publishing spends a blind-signed token, so the network can confirm a publish was paid for without
learning who published. Content is removed by acting on a **hash**, through per-operator lists,
never by identity and never through a global switch. The whole thing is designed to run on a
1-core / 2 GiB / 10 GiB box.

Entry points: `cmd/silt/` (the daemon and CLI), `core/chain/` (consensus, the registry, the
committed state tree), `core/node/` (the node loop), `core/credit/` (the economy),
`core/blindtoken/` (the unlinkable tokens), `adapters/` (disk, network, clock).

---

## Claim 1 — Privacy: a publish cannot be linked to the identity that earns standing

**The claim.** An act of publishing is cryptographically unlinkable to the durable, bonded
identity that performs it. Identity creation is free and pseudonymous; standing costs work; and
the two are not joinable. Separately, silt builds **no mechanism** to observe or record
who-fetched-what: the refusal to surveil is absolute.

**The claim stops at the network layer.** It covers everything silt commits, stores and sends
above it: chain data, message contents and a seized disk. It does not cover IP addresses and
timing. A publish's token requests go to the validators, and the publish goes to the registry,
from the publisher's own IP address. An observer who also knows the address of the publisher's
bonded node can match the two by IP and timing. The code names this channel and the planned
issuance mixing that would close it (`core/blindtoken/blindtoken.go`, `core/demand/demand.go`).
Until that ships, publish from a different network location than your bonded node.

The access-privacy half is bounded and the bound is part of the claim: unobservability is pursued
at the **metadata layer**, to the limit the anonymity trilemma allows. A node necessarily sees the
keys it routes and serves, and a global passive adversary watching every wire defeats any
low-latency network. silt does not claim otherwise. What it claims is that it never *builds* the
surveillance itself.

**You have denied it if you can:**

- link a publish to the bonded identity that paid for it, at better than chance, from anything the
  network emits or stores — chain data, message contents, or a seized disk — without using the
  IP address or timing the network layer exposes (above);
- recover a `(fetcher, content)` pair from any artifact silt writes, after a fetch-heavy run;
- show that some field silt commits or transmits carries a durable identifier of the publisher;
- show that the blind-token construction admits forgery, double-spend, or de-blinding by the
  issuer. It is RSA full-domain-hash blind signing (Chaum, 1982) with the input checks of
  RFC 9474, implemented in this repository on Go's `math/big` rather than taken from an audited
  library. It has not been audited.

**Where the mechanism lives.** `core/blindtoken/` (the blind signature and its domain separation),
the publish path in `cmd/silt/` and `core/node/`, the committed leaf set in `core/chain/statehash.go`
(what the chain records about a publish at all).

---

## Claim 2 — Accountability: removal is real, and it is neither global nor identity-level

**The claim.** Genuinely harmful content can be removed, by a hash, with real effect — and no
accepted operation removes content everywhere, and none acts on an identity. Takedown is
consent-based and plural: operators subscribe to the curators they choose, so the effect of a list
is proportional to who trusts it. Every honoured removal is committed to an append-only
transparency log carrying inclusion and consistency proofs, so the non-globality of a removal is a
provable quantity rather than a promise.

**You have denied it if you can:**

- construct an operation the network accepts that removes more than one named root;
- construct one that acts by identity rather than by hash;
- cause content to become unavailable on operators that did **not** honour the removal;
- show an honoured removal that leaves no transparency-log entry, or a log whose inclusion or
  consistency proofs can be forged or made to disagree with the log itself;
- show that a curator can suppress content without it being attributable to them.

**Where the mechanism lives.** Curator authority in `core/chain/curator.go`: every takedown on a
current block carries its curator's signature over (network, operation, root) and, where publishing
needs a token, a token as its fee; a bare proposer takedown is refused. Listings are kept per
(curator, root), and only the listing curator can lift its own. The revocation and un-revocation
path in `core/chain/chain.go` and its floor-box mirror, the transparency log (whose leaves name the
curator) and its committed size leaf, operators' `-honor-curators`, `integration/takedown/`.

---

## Claim 3 — Sybil: standing cannot be farmed at a discount, and the scaffolding cannot be captured

This is the load-bearing claim and the one the project treats as its reason to exist. It has two
halves and **denying either denies the claim**.

**The claim, half one — no discount.** Forging *N* standings costs *N* times the real,
non-substitutable work an honest provider pays. Standing is bonded to sealed, sized, re-challenged
storage, and a shortcut on one axis is meant to trip another axis's check. The claim is about
**re-pricing and concentration-bounding**, not prevention: an honest actor who genuinely provides
that much work legitimately holds that much standing, and that residual is bounded by a
concentration metric rather than eliminated. A cheaper-than-honest path to standing denies it.

**What a bond costs, as built.** A stacked bond's price is its sealed bytes, held and re-proved,
plus a full reseal for every failed initialization attempt: the plot is bound to the attempt it was
sealed for, so drawing another initialization challenge means sealing again. Initialization costs
no time beyond sealing: each layer's challenge comes from a hash-onion beacon the validators' own
proposals move, sampled once identities holding more than a third of the governing weight have
revealed since the layer was committed, so the prover cannot know or steer it. Each height's
counted reveal comes from one designee chosen by governing weight, so an adversary under a third of
the weight is designee at under a third of heights however many seats it holds. A plot that cheats
a fraction ε of its labels passes an attempt with at most `2^a·(1−ε)^k` (k = 320), where `a` is the
adversary's beacon bias in bits, withholding included. Sized at a = 12, more than the measured
one-in-a-thousand tail for any governing set up to about twenty thousand equal validators, the
bound is about 4% for an adversary willing to wait a month per identity. The beacon needs every
committed block to be final, so an objective network with stacked bonds refuses to start without
the Byzantine quorum. A challenge draw opens at most once per draw window (12 hours by default),
and a window admits at most max(64, 2n) blocks with no other work, so a new bond takes up to
about 2 days to initialize. That bound on the blocks the beacon adds to the archive assumes the
honest attesters' clocks agree within 30 seconds: they refuse a block timestamped further ahead. Nothing in a bond rests on factoring or discrete logarithms: it is SHA-256
throughout.

**The claim, half two — no quiet capture.** A young network leans on explicit, time-boxed anchor
validators. They shed through a **one-way latch** that, once tripped, never re-arms — so a later
dip in decentralization cannot hand the launch anchors permanent power. The latch trips only when
three things have held at every block of a window: the non-anchor bonded weight is spread so that
at least `MatureValidators` operator-sized groups are needed to reach a third of it; the network
holds at least `MatureBondedBytes` of non-anchor bonded storage; and both have held for
`MatureWindowBlocks` consecutive blocks. All three are committed at genesis. An untrusted network
defaults the floor to 16 TiB and the window to four bond re-proof cycles.

**The assumption, which is part of the claim.** Like every proof-of-stake system, silt assumes the
adversary controls less than two-thirds of the bonded weight that decides commits. No measure on an
open network can tell one operator holding many bonds from many operators holding one each — that
is a settled impossibility — so the claim is not that the measure sees operators. It is that
tripping the latch and then capturing a commit quorum costs more than two-thirds of the network's
non-anchor bonded storage: at least two-thirds of the floor, sealed, and re-proved through the
whole window. The claim is that maturity is reached before the scaffolding can be captured by an
adversary below that bound.

**You have denied it if you can:**

- obtain standing for *N* identities at less than *N* times the cost of one honest identity's —
  by re-using one plot, by synthetic or non-unique bytes, by self-dealt demand, by massing
  identities cheaply, or by any route that makes the *N*th standing cheaper than the first;
- hold standing without continuously re-proving the storage that backs it;
- predict or steer a stacked layer's initialization challenge before its root is committed, draw a
  fresh challenge without resealing, move the init-challenge beacon by any block other than the
  height's round-0 designee's, or be that designee at a larger share of heights than your share of
  the governing weight;
- make the maturity measure report the network mature while its non-anchor bonded storage is
  below the floor, before the window has held, or with its bonded weight more concentrated than
  the coefficient requires — or report it immature when all three hold;
- trip the latch, or capture a commit quorum after it, while controlling less than two-thirds of
  the non-anchor bonded storage;
- cause the shed latch to re-arm, or to trip early, or to never trip on a genuinely decentralized
  set;
- capture, stall, or fork consensus with a bonded minority, or cause a validator set to be frozen
  so the network cannot mature.

**Where the mechanism lives.** `adapters/diskplot/` and `core/bond/` (sealing and challenge),
the init-challenge beacon in `core/chain/beacon.go` and initialization in `core/chain/bondinit.go`,
the bond-registration, expiry and slash path in `core/chain/chain.go` (`apply`), and the epoch
freeze, the activation tallies and the one-way maturity latch in `rotateEpoch` in the same file.
The committed leaf set those decisions are recorded in is `core/chain/statehash.go`. The suites
are `integration/sybil/` and `integration/redteam/`.

**A known limit, outside this claim: eclipse on the DHT.** Standing is not routing. Separately from
standing, a node bounds how many peers from one network neighbourhood it keeps in each routing
bucket (`-dht-address-cap`), to make surrounding a target with cheap identities harder. Today that
cap groups peers by their observed IPv4 /24 (IPv6 /32), not by network operator (AS), so a farm
spread across many /24s of one cloud provider is not grouped. It also runs in shadow mode by
default: it counts what it would refuse and refuses nothing. Grouping by AS, and turning the cap
on, are decided after the launch from real joiners' data.

---

## What counts as a break

**Attack the composition, not the parts.** The novelty here is the way the pieces are combined,
so a primitive that fails a standalone "is this Sybil-proof on its own?" test is *expected* and is
not a finding. A break is a path through the **system** to one of the three outcomes above.

**Show it, do not argue it.** A break is a reproduction: a test, a script, a sequence of commands,
or a trace that another party can run and observe. State what you did, what you expected, and what
happened. A break that only exists as reasoning is a hypothesis, and this brief asks for results.

**Attacks on the honest path count.** If you can make an honest node accept something a correct
node would reject, or reject something it would accept, that is a break whether or not it maps
neatly onto one of the three claims — say which claim it touches and report it.

**A quiet chain is a target.** A chain commits a block only when it has work to carry, and an
epoch's validator set changes only when a boundary block commits. So anything that recovers by
waiting for a rotation can wait forever on a quiet network. A state you can reach that only a
rotation clears, and that also stops the work that would bring the rotation, is a stall, and a
stall counts. (Found on field sheet 6dcb9644-49902: publishers asked validators outside the frozen
set for token signatures, every publish was refused, and nothing else committed.)

**A near miss is worth reporting.** If you got close, say where you stopped and why. That is
evidence too, and it is more useful than silence.

---

## Running the evidence that exists

From a clean clone, with no credentials:

```sh
go test -short ./...               # the unit and model-check tiers, quickly
go test -timeout 60m ./...         # the same plus the multi-process e2e suite (up to 45 minutes)
./integration/run-all.sh           # the fast docker suites
FULL=1 ./integration/run-all.sh    # + the slow ones
```

`integration/run-all.sh` names, for each suite, the claim it is meant to gate, and writes a
consolidated report. Each suite also stands alone at `integration/<name>/run.sh`.

A suite that will not run on your machine is itself worth reporting: evidence you cannot reproduce
is evidence that does not count.

---

## Returning the verdict

For each of the three claims: **DENIED** or **UPHELD**, with your reproduction attached for every
DENIED and your strongest attempt described for every UPHELD.

Report a break privately first: use GitHub's private vulnerability reporting on this repository,
or write to security@silthq.com. Don't open a public issue or pull request for a working break.
Once it is fixed, a pull request adding the failing test is welcome. A failing test in this
repository is the strongest form your finding can take: it makes the break permanent,
reproducible, and impossible to argue with. A near miss or a suite that won't run can go in a
public issue.

# silt — the adversary's brief

You are the external adversary. silt makes three claims. Your job is to **break them**, and to
return a verdict on each: **BROKEN** (with your reproduction) or **HELD** (you tried and could not).

These are claims **under test**, not established facts. Nothing here asks you to confirm them.
A BROKEN is the more useful result, and it is the result this document exists to make reachable:
the project's own governing text says its mission is held *if and only if* a party other than the
author fails to break all three. That party is you.

You are expected to read the source. All of the code is here, and no part of it is off-limits to
attack. Test on a network you run yourself; [SECURITY.md](SECURITY.md) says what is welcome on a
network others use.

---

## The system, in one paragraph

silt is a content-addressed storage and distribution network with two planes. The **storage plane**
holds erasure-coded, encrypted chunks addressed by the hash of their bytes, served peer-to-peer. The
**trust plane** is a BFT proof-of-stake-class consensus over a registry, where influence is earned
by **bonded proof-of-space-time** rather than by a coin: a validator seals a plot to disk, registers
it on chain, and must prove it again within a set number of blocks or its standing lapses.
Publishing spends a blind-signed token, so the network can check that its validators issued one
without learning who published. Content is removed by acting on a **hash**, through per-operator
lists, never by identity and never through a global switch. The whole thing is designed to run on a
1-core / 2 GiB / 10 GiB box.

Entry points: `cmd/silt/` (the daemon and CLI), `core/chain/` (consensus, the registry, the
committed state tree), `core/node/` (the node loop), `core/credit/` (the economy),
`core/blindtoken/` (the unlinkable tokens), `adapters/` (disk, network, clock).

---

## Claim 1 — Privacy: a publish cannot be linked to the identity that earns standing

**The claim.** On a network that issues publish tokens, a publish cannot be linked to the durable,
bonded identity of the person who made it. Creating an identity is free and pseudonymous, standing
costs work, and the two are not joinable. Separately, a node running with default settings keeps no
record of who fetched what, and sends none.

**Some settings make a record on purpose.** They are off by default in `silt daemon`: a saved-link
library (`-library`), caring for what you publish (`-care-published`), serving what you fetch
(`-serve-fetched`) and debug logging. `silt client` keeps the links its user saves. A server that
accepts delivery receipts sees one that names the object and the key that fetched it; the shipped
client signs with a throwaway key.

**The claim stops at the network layer.** It covers everything silt commits, stores and sends above
it: chain data, message contents and a seized disk. It does not cover IP addresses and timing. A
publish's token requests go to the validators, and the publish goes to the registry, from the
publisher's own IP address. An observer who also knows the address of the publisher's bonded node
can match the two by IP and timing. To avoid that, publish from a different network location than
your bonded node.

The access-privacy half is bounded and the bound is part of the claim: unobservability is pursued
at the **metadata layer**, to the limit the anonymity trilemma allows. A node necessarily sees the
keys it routes and serves, and a global passive adversary watching every wire defeats any
low-latency network. silt does not claim otherwise. What it claims is that it never *builds* the
surveillance itself.

**You have broken it if you can:**

- link a publish to the publisher's bonded identity, at better than chance, from anything the
  network emits or stores — chain data, message contents, or a seized disk — without using the IP
  address or timing the network layer exposes (above);
- recover a `(fetcher, content)` pair from anything a node with default settings writes or sends,
  after a fetch-heavy run;
- show that some field silt commits or transmits carries a durable identifier of the publisher;
- show that the blind-token construction admits forgery, double-spend, or de-blinding by the issuer.
  It is RSA full-domain-hash blind signing (Chaum, 1982) with the input checks of RFC 9474,
  implemented in this repository on Go's `math/big`, with the private-key exponentiation on the
  constant-time `filippo.io/bigmod`, rather than taken from an audited library. It
  has not been audited. Forging a token means breaking RSA, which a large quantum computer could do.

**Where the mechanism lives.** `core/blindtoken/` (the blind signature and its domain separation),
the publish path in `cmd/silt/` and `core/node/`, the committed leaf set in
`core/chain/statehash.go` (what the chain records about a publish at all).

---

## Claim 2 — Accountability: removal is real, and it is neither global nor identity-level

**The claim.** Genuinely harmful content can be removed, by a hash, with real effect — and no
accepted operation removes content everywhere, and none acts on an identity. Takedown is
consent-based and plural: operators subscribe to the curators they choose, so the effect of a list
is proportional to who trusts it. Every takedown a curator lists on chain is committed to
an append-only transparency log with inclusion and consistency proofs, so anyone can check who asked
for it and when. An operator can also refuse content through a private list (`-denylist`), which
affects that operator's node alone and is not logged.

**You have broken it if you can:**

- construct a single signed operation the network accepts that removes more than its one named root;
- construct one that acts by identity rather than by hash;
- cause content to become unavailable on operators that did **not** honour the removal;
- show an on-chain takedown that leaves no transparency-log entry, or a log whose inclusion or
  consistency proofs can be forged or made to disagree with the log itself;
- show that a curator can suppress content without it being attributable to them.

**Where the mechanism lives.** Curator authority in `core/chain/curator.go`: every takedown on a
current block carries its curator's signature over (network, operation, root, nonce) and, where
publishing needs a token, a token as its fee; a bare proposer takedown is refused. Listings are kept
per (curator, root), and only the listing curator can lift its own. The revocation and un-revocation
path in `core/chain/chain.go` and its floor-box mirror, the transparency log (whose leaves name the
curator) and its committed size leaf, operators' `-honor-curators`, `integration/takedown/`.

---

## Claim 3 — Sybil: standing cannot be farmed at a discount, and the scaffolding cannot be captured

This is the load-bearing claim and the one the project treats as its reason to exist. It has two
halves and **breaking either breaks the claim**.

**The claim, half one — no discount.** Forging *N* standings costs *N* times the real work an honest
provider pays. Standing is bonded to sealed, sized, re-challenged storage, and a shortcut on one
axis is meant to trip another axis's check. The claim is about **price**, not prevention: an honest
actor who genuinely provides that much work legitimately holds that much standing, and no rule caps
it: a concentration measure decides when the launch validators step aside, and nothing after that
limits a share. A cheaper-than-honest path to standing breaks it.

**What a bond costs, as built.** A bond is a plot of sealed bytes, unique to one identity.

- *Making it.* The plot has four layers. Each layer's root is committed on chain before its
  challenge exists, and 320 places in it are then opened. The plot is bound to the attempt it was
  sealed for, so trying again for another challenge means sealing all four layers again.
- *Keeping it.* The bond is proved on chain at least once every 32 blocks by default. Between proofs
  consensus does not see whether the plot is still there. A validator can delete its plot and
  compute it again for the next proof. That takes about 22 seconds of one fast core for the default
  256 MiB, so a core kept busy all day replaces about 16 GiB of disk. Peers also check each other's
  bonds every minute, but a slow or missing answer to a peer does not change who may vote.
- *Time.* A challenge draw opens at most once per draw window (12 hours by default), so a new bond
  takes about 2 days to set up, longer if the chain is quiet.

**How a challenge is drawn.** It comes from a hash-onion beacon the validators' own proposals move.
Each height's counted reveal comes from one designee, chosen by governing weight and not by seat. A
draw closes once identities holding more than a third of the governing weight have revealed since
the layer was committed, so against an adversary below a third it holds at least one honest reveal
nobody knew at the time.

A designee can propose and reveal, or withhold. It knows both outcomes, and each also changes who
comes next. So an adversary can steer a little, and one with a third of the weight can be designee
at nearly half of heights. What matters is how many outcomes it can choose between at the end of a
draw: `2^a`. `internal/beacontail` computes `a` for the best use of withholding. For one adversary
with a third of the weight it is about 5 against 37 equal validators and about 8 against 512, at the
one-in-a-thousand tail. The project assumes a = 12, which that trend reaches at about twenty
thousand.

**What a cheater saves.** A plot with a fraction ε of its labels wrong passes an attempt with chance
at most `2^a·(1−ε)^320`. At a = 12, one missing 4% passes about one attempt in 115, and one missing
5% about one in 3,300. Every attempt costs a full seal, and the same identity must wait out its
failed attempt and a cooldown, 21,600 blocks. A fresh identity doesn't wait, but honest validators
carry its first step only after checking a plot of that size.

**What this rests on.** The beacon needs every committed block to be final, so an objective network
with stacked bonds refuses to start without the Byzantine quorum. A window admits at most max(64,
2n) blocks that only move the beacon, for n validators. That bound assumes honest clocks agree
within 30 seconds: validators refuse a block timestamped further ahead. The plot and its proofs use
SHA-256 alone, not factoring or discrete logarithms.

**The claim, half two — no quiet capture.** A young network leans on explicit launch validators,
called anchors: a block needs a majority of them. They step aside through a **one-way latch** that,
once tripped, never re-arms, so a later dip in decentralization cannot hand them power again. The
latch trips only when all of this has held at every block of a window:

1. The non-anchor bonded weight is spread so that at least `MatureValidators` operators are needed
   to reach a third of it. Operators are estimated, from bonds divided by a margin and from declared
   domains, whichever is fewer.
2. The network holds at least `MatureBondedBytes` of non-anchor bonded storage.
3. More than half of the anchors hold a qualifying bond of their own. This is checked again at the
   epoch boundary that hands over.

The window is `MatureWindowBlocks` consecutive blocks. The numbers are committed at genesis. An
untrusted network defaults to 4 operators, 16 TiB and 128 blocks (about 1 hour 40 minutes at the
expected block rate). There is no date by which anchors must step aside. The third condition also
means that they can hold up the hand-off by not bonding, which anyone can see on the chain.

**The assumption, which is part of the claim.** Like other BFT proof-of-stake systems, silt assumes
the adversary controls less than one third of the bonded weight that decides commits. With a third
it can stop commits by not voting. With more it can fork the chain only by signing twice, which is
provable and costs it its seat. With more than two-thirds it commits alone.

No measure on an open network can tell one operator holding many bonds from many operators holding
one each, so the claim is not that the measure sees operators. It is about price: to trip the latch
and then commit alone, an adversary needs more than two-thirds of the non-anchor bonded storage,
which is at least two-thirds of the floor.

**You have broken it if you can:**

- obtain standing for *N* identities at less than *N* times the cost of one honest identity's — by
  re-using one plot, by bytes that are not a unique plot for that identity, by self-dealt demand, by
  massing identities cheaply, or by any route that makes the *N*th standing cheaper than the first;
- keep standing past its time-to-live without a fresh proof, or show that computing plots again
  costs less than storing them;
- predict a layer's challenge before its root is committed, draw a fresh challenge without
  resealing, move the beacon by any block other than the height's first designee's, or steer a draw
  between more outcomes than `internal/beacontail` allows;
- make the maturity measure report the network mature while its non-anchor bonded storage is below
  the floor, before the window has held, or with its bonded weight more concentrated than the
  coefficient requires — or report it immature when all of these hold;
- trip the latch and then commit alone, while controlling less than two-thirds of the non-anchor
  bonded storage;
- cause the shed latch to re-arm, or to trip early, or to never trip on a genuinely decentralized
  set whose anchors are bonded;
- capture, stall, or fork consensus with less than a third of the weight that decides commits, or
  cause a validator set to be frozen so the network cannot mature.

**Where the mechanism lives.** `adapters/diskplot/` and `core/bond/` (sealing and challenge),
the init-challenge beacon in `core/chain/beacon.go` and initialization in `core/chain/bondinit.go`,
the bond-registration, expiry and slash path in `core/chain/chain.go` (`apply`), and the one-way
latch (`applyMaturityLatchAt`) and the epoch freeze (`rotateEpoch`) in the same file.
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

**A quiet chain is a target.** A chain commits a block only when it has work to carry (blocks that
only move the bond beacon are the one exception, and are capped), and an epoch's validator set
changes only when a boundary block commits. So anything that recovers by waiting for a rotation can
wait forever on a quiet network. A state you can reach that only a rotation clears, and that also
stops the work that would bring the rotation, is a stall, and a stall counts. (One such stall was
found and fixed in testing: publishers asked validators outside the frozen set for token signatures,
every publish was refused, and nothing else committed.)

**A near miss is worth reporting.** If you got close, say where you stopped and why. That is
evidence too, and it is more useful than silence.

---

## Running the evidence that exists

From a clean clone, with no credentials. You need Go; the Docker suites also need Docker and GNU
`timeout` (on macOS, `brew install coreutils`):

```sh
go test -short ./...               # the unit and model-check tiers, quickly
go test -timeout 120m ./...        # the same plus the multi-process e2e suite (about an hour)
./integration/run-all.sh           # the fast docker suites
FULL=1 ./integration/run-all.sh    # + the slow ones
```

`integration/run-all.sh` names, for each suite, the claim it is meant to gate, and writes a
consolidated report. Each suite also stands alone at `integration/<name>/run.sh`.

A suite that will not run on your machine is itself worth reporting: evidence you cannot reproduce
is evidence that does not count.

---

## Returning the verdict

For each of the three claims: **BROKEN** or **HELD**, with your reproduction attached for every
BROKEN and your strongest attempt described for every HELD.

Report a break privately first: use GitHub's private vulnerability reporting on this repository, or
write to security@silthq.com. Don't open a public issue or pull request for a working break. Once it
is fixed, a pull request adding the failing test is welcome. A failing test in this repository is
the strongest form your finding can take: anyone can run it, and it stays. A near miss that points
at a real weakness goes the private way too. A suite that won't run can go in a public issue.
# silt — the finished system (the north star)

> **Status: north star.** This is a picture of silt when it is *done* — what it is, what it
> feels like to use and to run, and the one bet it is making. It is the **destination** the
> [tenets](TENETS.md) define. It is deliberately **not** a status report: where today's
> build differs from this picture, the code and its tests are the honest record.
> This document exists so the vision survives the day-to-day, and so every increment can be
> checked against where it is going.

---

## In one paragraph

silt is a content-addressed storage and distribution network that holds the
**privacy × accountability × Sybil trilemma** without trading any corner away. Anyone can
publish, unlinkably, from an identity that costs nothing to create. Standing in the
network — the right to influence consensus, curate, or be trusted — costs sustained, real,
challenged work, and is cryptographically unlinkable from what its owner publishes.
Genuinely harmful content can be removed by a hash, pluralistically and provably without a
global switch. Hosts store ciphertext they cannot read; that limits what they know, but it does
not remove a host's duties once it is told what it holds. And the whole thing runs on a hobbyist's ~1 vCPU / 2 GB box, on the open
internet, surviving the jitter and loss of real networks as the default rather than the
exception. That combination — cheap to join, ruinous to farm, private by construction,
accountable at the content layer, and small enough for one person to run — is the finished
system.

---

## What it is, told through the people it serves

**The publisher** puts content into silt and gets back a durable link. They never reveal a
durable identity to do it: publishing spends a blind-signed token, so the network can
confirm the publish was paid for without learning *who* published. The link resolves for as
long as the content is retained, and the publisher can prove — to themselves and to anyone —
that their content was stored bit-perfect, or see an explicit failure. Publishing is a right,
not a privilege granted by standing.

**The fetcher** retrieves content and silt does not surveil them for it. A serving node
necessarily sees what it serves and to whom, for as long as serving requires; silt records
nothing beyond that, and nothing of it leaves the node. Retrieval rides
unlinkable tokens over content-blind relays and private lookup, pushing access-privacy as
far as proven cryptography allows at the metadata layer. silt does not promise the
impossible — a global passive adversary watching all wires defeats any low-latency network —
but it promises never to *build the surveillance itself*, and to hold access-unobservability
to the anonymity trilemma's real limit.

**The operator** runs a node on a small box and it stays small. Memory is bounded under
adversarial input first, then fast — *bounded-then-fast*, never OOM. A validator does not
hold the whole registry to do its job: it validates by **proof**, checking each block's
state transition against witnesses supplied by the tier above, so the honest-validator
floor stays a floor as the network grows to all-content-ever. This is the settled
posture: the floor box is a *semi-stateless witness-validating full validator* —
same security as a tree-holding node, narrower self-sufficiency. Its liveness rests on a
**load-bearing but decentralized** dependency: at least one reachable honest witness
provider from an **open, multi-provider** tier (any archival or pruning node may serve
witnesses; no permissioned few). A witness-less floor box **stalls, never accepts** — safety
never rides on the tier above. Holding the whole tree survives only as a bigger-box opt-in
for nodes that choose it, never as the floor default. The operator earns standing by
providing real, sustained, address-diverse storage. Serving real demand earns balance-lane
credit, never standing, as do the bandwidth they relay and holding a rebuilt replica (the
repair bounty is a custody rent to the new holder of a reconstructed shard; reconstruction
itself is an unpaid caretaker duty). Hot objects self-fund their own repair out of served
demand; cold data rides a funded durability horizon, re-endowed before it expires. Cheap
honest participation is a security property, not a courtesy: no defense is allowed to price
the small operator out.

**The curator** removes genuinely harmful content by acting on a **hash**, never on an
identity and never through a global switch. Every takedown a curator lists on chain is committed
to an append-only transparency log with inclusion and consistency proofs, so anyone can check who
asked for what, and when. Takedown is pluralistic: no single party, and no single machine, can make content vanish
everywhere. Curators are themselves accountable: every listing carries its curator's signature.

**The adversary** — the party the whole design is written against — cannot do three things,
and an outside red-team, not the author, is the one who confirms it: they cannot link a
publish to a durable identity (privacy), they cannot achieve identity-level or global
takedown (accountability), and they cannot **farm Sybil standing at a discount**
(Sybil-resistance). That last one is the load-bearing, field-defining claim, and it is a
claim about the *composition*, not any single primitive.

---

## The one bet, stated without a slogan

Two edges of the trilemma dissolve by architecture silt already has. Privacy-vs-accountability
dissolves because silt acts on **content, not identity**: deny a hash; hosts are
content-blind, which limits what they know but does not remove a host's duties once it is
told what it holds. The live edge — where the novel
contribution concentrates — is **privacy vs. Sybil**, and silt's bet is to **decouple the
cost of *creating* an identity from the cost of *having standing***. Identity is free and
pseudonymous. Influence costs sustained, challenged, real work. And the publishing act stays
cryptographically unlinkable from the bonded identity that did the work.

> **Token-less, work-backed, identity-bound reputation that publishing stays
> cryptographically unlinkable from** — cheap for one honest node, ruinous for a Sybil farm,
> with no coin and no capital lockup.

No single mechanism can prevent Sybils under free identity minting with no permanent center —
that is a settled impossibility. The guarantee lives in the **system**. Each part denies one
economy of scale a Sybil relies on: a size-bound bond denies one plot backing many
identities; a plot sealed to one identity denies borrowed or reused bytes standing in for storage;
witnessed, unlinkable demand receipts put a price on self-dealt demand; address- and AS-diversity
buckets deny massing free keys near a target; retention decay denies coasting on stale
standing. Composed so that every shortcut on one axis trips another axis's check, the target
makes **forging N standings cost N× of every non-substitutable resource** — which is exactly
what honest provision costs. Sybil-resistance is therefore *re-pricing plus
concentration-measuring*, not prevention; the residual is an honest whale who genuinely
provides that much, and the concentration metric keeps the hand-off waiting until no few hold
too much.

The finished system holds all three corners because the corners **co-mature**. Privacy is
architectural from day one. Accountability is content-level and reactive from day one. And
Sybil-resistance is the corner that bootstraps: weakest on a young network, strengthening as
real, sustained work accrues. During the launch window, explicit, time-boxed anchor
validators are the training wheels — and they **shed** on measured decentralization through a
one-way latch that, once tripped, never re-arms, so a later dip in decentralization can never
hand the launch anchors permanent power. The bet, stated plainly: **maturity is reached
before the scaffolding can be captured** — and this is a **conditional theorem**, not a
bare parameterization: under an honest-arrival floor (H), a declared adversary budget (B),
and a parameter constraint (P), maturity comes before capture. The network must hold a floor of
non-anchor bonded storage, fixed at genesis, before its anchors step aside, and committing alone
then takes more than two-thirds of that storage. So the bet reduces to a single falsifiable
inequality: the adversary's bonded storage stays below two-thirds of the floor. It is **not**
an unconditional theorem: the honest-arrival floor and the adversary budget cannot be
verified from genesis on chain data alone (the weak-subjectivity wall every proof-of-stake
system lives behind), and the one-way latch bounds the downside of a lost bet to a
socially-recoverable re-centralization, never a permanent center.

---

## The architecture that delivers it

**Consensus is boring, by policy.** The novelty budget is spent entirely on the Sybil
composition; the consensus layer is literature-faithful BFT, hardened, not reinvented.
Finality rests on intersecting quorums: of the launch anchors while a network is young, and by
real bonded weight, never head-count, after the hand-off. A validator never signs two conflicting
votes in one round, and that memory survives restart. The validator set changes only at finalized
boundaries. Every block an open network commits is final.
Fork-choice is a deterministic total order, and every safety violation is attributable — an
honest node is never slashed. These five invariants are a closed, published set, asserted under
adversarial scheduling on a laptop before any expensive run, because the perimeter of BFT
correctness is finite and known. silt walks it deliberately, having walked several of its
doorways the hard way.

**Storage is tiered, and the tiers keep the floor a floor.** An **archival** node retains
all history to genesis and can serve the deep past a pruning swarm has dropped. A **pruning**
node keeps a rolling retention horizon — enough to validate and serve current content without
paying for all of history. An **edge** node serves content and relays bandwidth without
carrying validation weight. The registry's validity-relevant state is committed each block
under a **state root**: a history-independent sparse Merkle tree over the set-valued state,
plus a separate append-only root for the transparency log — two kinds of committed data,
each under a root whose structure matches it. Because the root is committed, a validator on
the floor box does not need the tree: it checks each transition against witnesses, and the
tree lives a tier above. This is the settled floor-box posture, not an
aspiration — witness-serving is an **open, un-permissioned** responsibility of the tiers
above, so the floor box's liveness dependency on them stays decentralized, never a
single-provider choke. A fresh node cold-syncs from a recent weak-subjectivity checkpoint —
silt is weakly subjective, like every proof-of-stake-class system, and honest about it — and
an organically-crashed node re-pins itself from its own last finalized checkpoint without a
human in the loop.

**The economy prices value and never mints a subsidy.** Storage is bonded and priced.
Bandwidth — the thing every prior system left unpriced — earns balance-lane credit that can
never become standing. A delivery receipt mints no credit; a colluding pair only rebuys its
own fee minus a skim, a strict loss, because the banned dual is any network-minted per-receipt
subsidy — a money pump. Relaying is paid by a self-enforcing incremental micropayment: the
fetcher authorizes each increment, the relay forwards only while paid, and neither can prove
the other cheated, so there is nothing to adjudicate and no trusted third party in the path —
the irreducible one-increment exposure is bounded small by construction. Repair is
incentivized by bounties that pay the new holder of a reconstructed shard — a custody rent
for a re-challengeable replica, never clawed back once earned — funded only from that
object's own prepaid or skimmed escrow, never a network mint; reconstruction itself is an
unpaid caretaker duty. That escrow self-funds repair for hot objects; cold data is durable
on a funded, renewable horizon rather than a self-sustaining earning.
Content curation and demand attestation reuse the same unlinkable blind-token primitive that
keeps publishing private.

**Durability is the default, not a hardening pass.** Every network path assumes the adverse
internet — jitter, loss, reordering — as the everyday case. Transport deadlines are generous,
adaptive, and payload-scaled; a live peer is retried, not evicted, on a single slow packet;
noisy signals are minimum-filtered to their floor rather than trusted on one sample. Security
never rests on a wall-clock number an adversary's own path can move: latency proves proximity,
never diligence. A single measurement never serves two masters. These are not silt's
inventions; they are the settled answers of RFC 6298, Kademlia, the BBR/NTP lineage, and the
mature proof-of-storage cohort, imported deliberately.

---

## What "done" is checkable against

silt is finished when an external red-team — a party other than the author — runs the
adversarial suite and **cannot produce any of the three failures**: a publish linked to an identity,
an identity-level or global takedown, or Sybil-farmed standing at a discount, where the
Sybil mode is the systemic no-discount-plus-no-quiet-capture claim and not a per-primitive
test. "Did we hold the trilemma?" then has a yes/no answer, on the board, that an outsider
can check — not a victory the builder declares. Everything in this document is in service of
making that outside answer *yes*, on a box a hobbyist can afford, on the internet as it
actually is.

That is the north star. Every phase, every oracle, every measured number
is a step toward the finished system described here — and the way to know a step is real is
that it moves an outsider's checkable answer, not the builder's confidence.

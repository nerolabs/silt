# Governance

Silt is infrastructure owned by none and run by its participants. This
document states the stance that shapes the architecture.

Silt is **use-agnostic**: it takes zero position on what the network is
used for. It is neutral, content-blind storage — the code cannot know or
attach meaning to what it carries. Any application built *on top* of Silt
that maps human meaning to opaque roots (a resolver: names, search,
catalogues) is a separate product in a separate codebase; Silt ships none of
it. We call such an application an [Aslan](docs/ASLAN.md); flixz.com is the first. The boundary is
immutable #6 in [docs/TENETS.md](docs/TENETS.md): core resolves hashes, never names.

## The project publishes software. It does not run the network.

AE Laboratories, the maintainer, writes and publishes source code. Andrew
Edmond leads the project for it. There are
no binary releases. For every network but one, that is all it does. It:

- **runs no nodes** on any network but its own test network (below),
- **maintains no denylist** for anyone else's nodes and holds no takedown authority,
- ships **no built-in list, no phone-home, no hidden override, no backdoor**,
- has, at most, a designated DMCA agent for the *project's own* website —
  not for the network, which it does not operate.

**The one exception is a test network.** AE Laboratories runs one
small test network to host the [flixz.com](https://flixz.com) demo. It
stores only the maintainer's own files. Anyone may join it to fetch and
serve those files, but only AE Laboratories publishes to it.

- **Today's network** is closed to outside validators as well: its nodes
  refuse to store a piece, mint a publish token or register a bond for
  anyone else.
- **The network that will replace it** lets anyone become a validator.
  Publishing stays closed. [`docs/FLIXZ-NETWORK.md`](docs/FLIXZ-NETWORK.md)
  has its rules.

Abuse reports about it go to abuse@silthq.com and follow the rules in the
[operator guide](docs/OPERATING.md#reporting-abuse).

This is deliberate and load-bearing. A pure software publisher stands on
the strongest legal footing — publishing code is expression — and there
is no central service to seize, subpoena, or coerce. Whoever runs the
network runs the policy.

## Policy is distributed and earned

A network's founders set its rules in its genesis. After that, everything
that governs it is decided by its participants
through the same mechanism, and it is all in the code, operated by no one
in particular:

- **Publishing** a file's identifier to the registry requires a quorum
  of validators. A validator's standing is its storage bond: sealed
  storage it proves on chain when it joins and keeps re-proving. It is
  not bought and not granted. The exception is launch: a network's genesis
  names its first validators, the anchors, and they decide what enters the
  chain until the hand-off. A network's genesis may also name the only
  identities that issue publish tokens; the planned flixz network will
  name AE Laboratories' alone (see [docs/FLIXZ-NETWORK.md](docs/FLIXZ-NETWORK.md)).
- **Takedown** of a published identifier is a *curator's* signed
  listing, paid for with the same token a publish costs and committed
  through the same quorum: an append-only record, naming its curator,
  that every replica applies and no single node can force. Anyone can be
  a curator; each operator chooses which curators to follow
  (`-honor-curators`), and a node following none honours no on-chain
  takedown. Removing content is exactly as governed as adding it, and
  just as auditable.
- **Operators additionally choose** which local denylists to honor —
  their jurisdiction's, a trusted third party's — the way every network
  operator chooses which blocklists to run. The project supplies none of
  these lists.

## Updates are operator-autonomous and security-gated

The software **never silently auto-updates**. An operator chooses if
and when to upgrade; the project pushes nothing to a running node. The one
concession is *security-gated*: a release that fixes a security-critical
flaw is labeled as such so operators can prioritize it — but the decision,
and the act, remain the operator's. There is no phone-home, and by default
the project has no channel to a node it does not run. One opt-in exists: a
network's genesis may name maintainers, who can together sign a
minimum-version notice. If they sign it at its enforcing level, validators
stop accepting consensus messages from older versions after a grace period.
It never installs anything, and storing, serving and fetching are untouched.

## Who steers silt

Andrew Edmond started silt, leads it, and has the final say on its direction.
silt is looking for a **core technical group** to steer it with them. The group has no
other members yet. The work is unpaid.

Access is earned by work anyone can see, in three steps:

1. **Contributor.** Anyone. Changes arrive as pull requests, and so do reviews of other
   people's.
2. **Reviewer.** Someone whose contributions or reviews have shown good judgment. A
   reviewer's approval counts. A reviewer cannot merge.
3. **Core group.** A reviewer invited by Andrew, and later by the group. Members merge
   pull requests, prepare releases, and decide the project's direction together. When they
   can't agree, Andrew decides.

Two rules protect the code. The repository's settings will enforce the first before
anyone else can merge:

- **No change reaches `main` on one person's word.** Someone other than its author approves it.
- **No release goes out on one person's word.** Two people in the group check the commit and approve the tag.

They bind every member from the day they join. They bind Andrew's own changes and releases once the group has
two members besides them, so that one absence can't stop a security fix. Until then, Andrew's changes go in
as they do today.

Members say what employer or client interest they have in silt. A member can step down at any time,
and loses their access after six months without activity; they can ask for it back. Andrew or a majority of
the group can remove a member, and says why in public unless that would harm someone.

The core group is not a company, partnership or association. Members aren't employees or agents of
AE Laboratories, can't make commitments for it, aren't paid and share in no revenue. Each decides
what to work on, and when.

AE Laboratories keeps the domain, the accounts and the demo network. None of this gives anyone power over
a network they don't run: the group steers the source code, and each operator decides
what to run.

## Contributing

Anyone may contribute. Nothing reaches `main` without a pull request and
green CI; the branch is protected to enforce both. Until the core group forms, the maintainer merges
every pull request, there is no second human reviewer, and the branch
rules do not require an approving review. See [CONTRIBUTING.md](CONTRIBUTING.md) for the flow.

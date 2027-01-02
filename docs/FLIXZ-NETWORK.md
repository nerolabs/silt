# The flixz network

[flixz.com](https://flixz.com) is a catalog of free films, and silt's
demonstration [Aslan](ASLAN.md). Its films are stored on a silt network that AE Laboratories runs. This page
is about that network, not about the catalog.

It started on 2 January 2027, and its tag is `d3aa079f5abc`. AE Laboratories runs four validators, three storage nodes and the
node behind flixz.com. To join it, see [OPERATING.md](OPERATING.md#joining-the-flixz-network). It replaces a smaller test network that took no outside
validators.

## What it is

- **AE Laboratories is the only publisher.** Its genesis names AE Laboratories' nodes as its
  only token issuers, so no one else can publish to it, whoever proposes the blocks. Its nodes
  hold only AE Laboratories' own files.
- **Anyone can join.** A joiner fetches and serves the films. With the published join command
  (it lists AE Laboratories' addresses in `-writers`), a joiner stores only pieces AE Laboratories
  places. A node run without that flag can be sent anyone's pieces; that is its operator's choice.
- **Anyone can become a validator.** Bond storage and your node takes part in consensus. The network
  seats at most 32 validators besides AE Laboratories' launch validators. When the seats are full,
  a bigger bond takes the smallest one's seat.
- **AE Laboratories' launch validators are required until the hand-off.** They stop being required
  once the network holds 2 TiB of bonded storage outside them, spread over enough separate bonds and
  declared domains, for the window its genesis sets. Those are the chain's estimate of separate
  operators; it can't tell who runs them. After that they stay, and the chain counts them at under a third of
  the validators' weight, however much they bond: they help keep the chain running but cannot
  commit or block alone. It can't see other identities anyone runs, AE Laboratories included; that
  AE Laboratories runs no others is a promise.
- **The hand-off also needs 3 of AE Laboratories' 4 launch validators bonded.** Until the hand-off,
  the founders' anchors decide what enters the chain; a network hands off when its founders let it.
  silt makes that visible on chain; it can't force it.

## What the hand-off bar does and does not buy

Don't expect the hand-off while this network is a demo. At most 32 outside validators share the 2 TiB bar, so
they need 64 GiB each on average. Sealing slows down a lot when the bond doesn't fit in memory, and
nobody has sealed one that big yet, so we don't know how long it takes. One well-funded person could
still reach the bar alone, for roughly €80–100 a month of disk and a machine to seal on. After the hand-off,
every safety figure here is in counted weight: each bond at its size, except AE Laboratories'
launch validators, counted together at under a third. Whoever holds a third of the
counted weight can stall the network, and whoever holds more than two-thirds can also censor it. Capping
AE Laboratories' count raises everyone else's share: if AE Laboratories bonds as much as all other
validators together, a group holding just over half of the other validators' bonds can stall
it, where it would otherwise need two-thirds of them. Censoring means leaving AE Laboratories'
publishes out of the blocks they commit: each publish is an entry carrying AE Laboratories' token
and issuer endorsements, and a group holding more than two-thirds can commit blocks without it.
There is no key registration to hold back: the genesis pins AE Laboratories' publish keys, and
they do not expire. They can't be replaced or revoked either. Whoever stole two of the four could sign publishes as AE Laboratories
for as long as this network lasts. Censors cannot publish, change a file, or change the network's rules: the genesis
fixes those.
Because a bigger bond takes the smallest seat, holding the validator set costs about 32 times
the largest honest bond, and at least the bar.

## What you can test on it

- Bonding, joining the validator set, and the cost of a seat.
- The hand-off from AE Laboratories' launch validators, and what it takes to capture the network
  after it (claim 3 in the [red-team table](../README.md#break-it)).
- Fetching, serving and the durability of the films.

This network has one publisher, so it cannot show that a publish can't be linked to who made it (claim 1):
every publish on it is AE Laboratories'. To test claim 1, or anything that needs strangers
publishing, run your own network: [Create a new silt network](NETWORKS.md). See
[SECURITY.md](../SECURITY.md) for what testing is welcome on it.

## Security updates

Its genesis names no maintainer keys, so the network can't carry a [version warning](OPERATING.md#updates). Watch the
[releases](https://github.com/nerolabs/silt/releases) instead.

## If AE Laboratories' nodes stop

- **Before the hand-off,** the network stops committing blocks, and nothing new is published.
- **After the hand-off,** the network keeps running if the other validators hold more than two-thirds of
  the counted weight, but nothing new is published: only AE Laboratories publishes.
- **The films last only as long as joiners hold enough pieces.** AE Laboratories' nodes are the
  films' caretakers, so nothing repairs lost pieces unless someone else has a film's care link.
- **Paid delivery from a client that holds no chain** keeps working for 30 days from the release
  date it was built from. After that the client asks to be updated.

## What a stranger can put on its chain

Its genesis turns on strict payloads: every block field a stranger can fill is a checked
structure with a size limit. What anyone can still choose is small and listed here:

- **Stacked-plot commitments.** A block carries at most four. AE Laboratories' nodes accept a
  starting commitment only from a peer that has passed their audit of a real plot of that size, and
  hold at most one at a time per address; a validator proposing its own block can include its own.
  Each is 32 bytes that should be a hash of a plot's root. It is checked only when the proof
  arrives, so someone willing to abandon the attempt can write any 32 bytes. Its state record is deleted when the initialization expires; the hash stays in the
  block history. Each carries a size in
  whole MiB up to 1 TiB: about 20 free bits.
- **Vote rounds.** A validator's vote carries its round: at most two chosen bytes.
- **A bond's domain.** Eight bytes per bond registration, each the price of a sealed bond.
- **Slash evidence.** Two 32-byte values the culprit signed: 64 chosen bytes per slash, at the
  cost of the culprit's validator seat and bond. The identity is barred from bonding again.

- **Beacon commitments.** A validator that proposes without a live beacon chain writes a 32-byte
  commitment to a new one. Nothing checks it until its first reveal.
- **Block times.** Each block carries its proposer's timestamp.

Everything else a stranger can put in a block is a signature, a public key, or a proof that must
verify. A stranger cannot publish
files or names to this network.

## Before you bond

Your bond registration, and any domain you declare, are public and permanent on the network's chain.
Domains are optional; don't declare a personal one.

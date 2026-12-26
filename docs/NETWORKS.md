# Create a new silt network

Silt is not one network. Anyone can create one with its own name and its own rules. This guide
covers founding a network, letting others join it, and checking that everyone is on the same one.

Silt is experimental and pre-V1. A network you create today is a test network: expect format
changes, and read the [threat model](../ADVERSARY.md) first.

## A network is its genesis

The first block of every network, its **genesis**, fixes three things for good:

- **Its name**, the label people see, such as *Aslan: The Silt Demo Network*.
- **Its rules**: the founding validators (the *anchors*), how many votes commit a block, the
  smallest storage bond a validator may hold, how bonds are proved, and more. Every flag marked
  `GENESIS CONFIG` in `silt daemon -h` is a rule.
- **Its identity**: the genesis block's hash. Nodes on different geneses refuse each other.

Two networks can use one name, but not one hash. So silt never shows a network's name alone: it adds
a **tag**, the first 12 hex characters of the genesis hash:

```
network: Example: The Harbour Archive [974c0f88ad62] (genesis 974c0f88ad62d405…)
```

The genesis cannot be edited. Changing a network's rules means creating a new network.

## What you need

- Silt built from source: run `go build -o silt ./cmd/silt` in the repository, then put `silt` on
  your PATH or use `./silt` in the commands below (see the [README](../README.md)).
- Two or more machines for the anchors, each with a public address, 2 GB of RAM and 2 GB of free
  disk. A validator's default storage bond is 256 MiB; while it initializes, its four layers take
  1 GiB of disk. A bigger bond (`-bond`) needs more memory to seal: about 1.5 GB plus twice the
  bond (a 1 GiB bond needs a 4 GB machine; on a 2 GB machine it never finishes sealing).
- An untrusted network refuses to start with fewer than two anchors, so no single anchor can
  commit blocks alone. With only the anchors running, a block needs n − ⌊(n−1)/3⌋ of n anchors:
  2 of 2, 3 of 3, 3 of 4, 4 of 5. So a network keeps running with one anchor
  down only from four anchors up; with two or three, every anchor must be up.
- Until the hand-off, the founders' anchors decide what enters the chain; a network hands off when its founders let it. silt makes that visible on chain; it can't force it. The hand-off happens at an epoch boundary once the network meets its maturity bar
  and a strict majority of its anchors (3 of 5) hold a bond at or above the network's minimum, so
  the set it hands to always includes most of the founders. Each validator prints `hand-off held: N of A anchors bonded` until then.
- After the hand-off, a small validator set is easy to stall. A validator holding a third of
  the counted weight stops the chain while it is away, and in a five-validator set, restarting one
  validator can pause commits until it is back. Size your set accordingly.

## Create the network

1. **Choose the name.** Pick one people will recognise. It is permanent.

2. **Get each anchor's node ID.** On each anchor machine:

   ```
   silt id -store /var/lib/silt
   ```

   This creates the node's identity in its store and prints its ID. Collect every anchor's ID and
   address.

3. **Start every anchor with the same rules.** On each anchor, with `ID_A`, `ID_B`, `ID_C` the
   three IDs and `HOST_A`, `HOST_B`, `HOST_C` the machines' public addresses. This is anchor A's
   command; on B and C, change `-attesters`, `-persistent-peers` and `-advertise` to match:

   ```
   silt daemon -store /var/lib/silt \
     -network-name "Example: The Harbour Archive" \
     -validator -anchors ID_A,ID_B,ID_C \
     -attesters ID_B,ID_C \
     -persistent-peers ID_B@HOST_B:4001,ID_C@HOST_C:4001 \
     -listen 0.0.0.0:4001 -advertise HOST_A:4001
   ```

   Add `-serve-registry 0.0.0.0:4100` on at least one anchor. Publishers use it as
   `ID_A@https://HOST_A:4100`.

   Every `GENESIS CONFIG` flag must be identical on every anchor, including `-network-name` and the
   order-independent `-anchors` list. An anchor with a different value creates a different network.

   A network with `-anchors` must run epochs: `-epoch-blocks 0` with anchors is refused when the
   network is created, when a genesis is adopted and on `-join`. After the hand-off the quorum is
   the frozen epoch set's counted weight, and with epochs off it would fall back to a head count
   the anchors' cap can't bound. Leave `-epoch-blocks` at its default (8) unless you have a reason.

4. **Check that they agree.** Each anchor prints its network on start-up:

   ```
   network: Example: The Harbour Archive [974c0f88ad62] (genesis 974c0f88ad62d405…)
   ```

   The tag must be the same on every anchor.

   With the default rules, each validator's storage bond is a **stacked bond**. It is what stops any
   identity claiming more storage than it holds by more than about 4%. On first start, each anchor
   seals its bond before blocks commit (about 11 minutes on a small shared-core cloud machine with
   2 GB and half a core), then proves it on chain in four layers. Each layer's challenge comes from
   the validators' own proposals in a draw that opens at most once per draw window (`-draw-window`,
   a genesis setting, 12 hours by default). A retry after a failed initialization reseals the plot.

   **Becoming a validator takes about 2 days. Storing, serving and fetching start immediately.**
   Publishing opens once enough anchors have put their publish keys on the chain, which they do in
   the first blocks. The anchors propose, attest and sign publish tokens from then on, before
   their own bonds complete (about a day and a half after genesis). The window bounds how much bond
   setup can add to the chain, however many validators are setting up at once, and every new
   validator holds its storage for that time before it counts.

5. **Publish the joining command and the tag.** Give people this, with your values filled in:

   ```
   silt daemon -join -bootstrap ID_A@HOST_A:4001 -expect-network 974c0f88ad62 \
     -store /var/lib/silt -capacity 50G -listen 0.0.0.0:4001 -advertise JOINER_IP:4001
   ```

   A validator adds `-validator`. Its bond defaults to the network's floor (256 MiB on a new
   network); a larger `-bond` needs more memory, as above.

   A joining validator's stacked bond is sealed and proved the same way as an anchor's. It does
   not propose blocks yet, so it hands each initialization step to the validators it syncs with,
   and whichever proposes next carries it. They accept its first step once their bond audit (every
   minute by default) has seen it hold a plot of that size. After that, each of the four layers
   waits for the next draw window's challenge draw: about 2 days in all at the default
   window, and longer if a step misses its draw.

## How joining works

`-join` reads the network's genesis from the `-bootstrap` peer and adopts every rule it commits,
the name included. The joiner types none of them. A node that keeps the chain then builds the
genesis itself and refuses to start unless the result hashes to the network's identity. A storage
node checks the hash of the genesis it was given.

- `-expect-network` pins the network by its tag or full genesis hash. Without it, the joiner trusts
  whichever network its bootstrap peer serves.
- A joiner that also types a genesis flag that disagrees with the network refuses to start, naming
  the flag and the committed value.
- The genesis is saved in the store, so restarts need no peer.

A validator or follower started with `-bootstrap` but without `-join` builds its genesis from its
own flags. If its peers serve a different genesis, it refuses to start and names both networks,
rather than run alone on a network of one. Use `-join`, or point `-bootstrap` at peers of its own
network. A peer that serves no genesis, such as a storage node, is not a mismatch.

As on every proof-of-stake chain, a node that keeps the chain needs a recent checkpoint from sources
you trust. That means a validator, a floor box, and a storage node that follows curators or pays for
repairs. A plain storage node keeps no chain and needs none. On a network older than the
weak-subjectivity period (30 days), run `silt chain-status` on several validators you trust, check
that they agree, and pass the checkpoint with `-ws-checkpoint`:

```sh
silt chain-status -store DIR      # on each trusted validator: prints  checkpoint:   HEIGHT:HASH
silt daemon -join -validator -bootstrap ID@HOST:4001 -ws-checkpoint HEIGHT:HASH
```

Such a node stops, prints this remedy and exits if it has no checkpoint on an older network, if its
checkpoint is older than the period, or if it was offline for longer than the period. It does not
retry.

## Use the network

Publish a file and fetch it back:

```
silt swarm add photo.jpg -peers ID_A@HOST_A:4001 -registry ID_A@https://HOST_A:4100
silt swarm get LINK -o photo-copy.jpg -peers ID_A@HOST_A:4001 -registry ID_A@https://HOST_A:4100
```

Every `silt swarm` command prints the network it reached. A file's link names its network in a last
segment, the tag (a care link carries none):

```
silt:v1:kFm_T2Xw…:3AuatMND…:974c0f88ad62
```

On another network, that link is refused, and the message names both networks. Links without a
tag, minted before tags existed, work on any network.

## Choosing your rules

The defaults suit an open network of strangers, and you can leave them alone. Run `silt daemon -h`
and look for `GENESIS CONFIG` to see every rule and its default.

Some settings are per node, not rules. For example, `-writers` limits who may write to one node,
which lets a closed group run registry nodes that only its members can publish through. See the
[operator guide](OPERATING.md).

A node that keeps the chain checks its rules against the chain's genesis at start-up. If its flags
no longer match, it refuses to start, rather than quietly applying different rules to the history it holds.

### Publish keys on an open network

On a network with `-strict-payloads` and no `-token-issuers`, any qualified validator may sign
publish tokens. Each validator registers its token-signing key on chain, and a token signature
counts only under a key its signer committed there. No node fetches a key to judge a token, so no
two nodes judge it by different keys. A publisher keeps no chain, so it asks validators for the list of
committed keys and needs two of them to agree; if it can reach only one, it uses that one's list. It
refuses a validator that serves a key the list doesn't have.

Two genesis rules set how keys change:

- `-publish-key-rotation-blocks` (default 1,882, about a day): the fewest blocks between two
  registrations by one validator.
- `-publish-key-overlap-blocks` (default one epoch, or 64 blocks with epochs off): how long a
  replaced key still counts.

A token's validity depends on the height of the block that includes it. After a validator rotates
its key, signatures under the old key stop counting once the overlap ends. Publish within an epoch
of collecting a token, or collect fresh signatures.

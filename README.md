# silt

**Share a file as a link. The computers storing it can't read it, and it survives losing 6 of every 16 pieces.**

silt is a peer-to-peer storage network. A file is encrypted on your machine, split into pieces
with redundancy, and spread across other people's nodes; the link you get is both its address and
its key. Nodes that store pieces cannot read them. Any 10 of every 16 pieces rebuild the file, and a
node that holds the file's care link repairs lost pieces as nodes come and go. Without a caretaker,
the file lasts until more than 6 of any 16 pieces are gone. There is **no coin, no tradeable
token and nothing to buy**: a small proof-of-storage chain keeps the shared registry honest. Nodes earn
credit by serving: an accounting unit each node keeps, which can't be bought, sold or taken out of
silt.

> **Experimental. Read before you rely on it.**
> - silt is 0.x and has not been audited. Don't keep your only copy of anything in it.
> - It does not hide your IP address from the nodes you talk to. Don't use it where being
>   identified could put you at risk.
> - If you run a node, you store encrypted pieces of other people's files. In many countries that
>   makes you a hosting provider; see the [operator guide](docs/OPERATING.md) before you run one
>   in public.
> - Claude, Anthropic's AI model, writes most of the code and the tests. AE Laboratories
>   maintains silt, and Andrew Edmond leads it.

## Try it

```sh
git clone https://github.com/nerolabs/silt && cd silt
./examples/try-a-local-network.sh
```

That starts a small silt network on your own machine — three validators and a storage node, on
loopback only — and prints the address of the web UI and the commands to publish and fetch. Ctrl-C
stops it. You need Go 1.27.5 or newer to build it from source; there are no binary releases.

Without Go, build and run the same network in Docker, then open the address it prints:

```sh
docker build -t silt https://github.com/nerolabs/silt.git
docker run --rm -it -p 127.0.0.1:8080:8080 silt
```

Keep the `127.0.0.1:` in that command: it keeps the web UI off your local network. (Docker Engine
before version 28 can still let a machine on the same network segment reach it.) Don't run the demo
with `--network host`, which would open the UI to your network. Other
containers on the same Docker network can still read it, so don't start the demo beside containers
you don't trust. If port 8080 is taken, use `-e SILT_TRY_UI=0.0.0.0:9000 -p 127.0.0.1:9000:9000`, so
that the address it prints, which carries the page's access token, opens this demo and not the
program on 8080. To run a node on a real network from the image, see [Running a node in Docker](docs/OPERATING.md#running-a-node-in-docker).

The [documentation](https://silthq.com/docs) goes on from there: publish from the command line, create a
network by hand, and join one.

If you use a command-line AI, it can do this for you. Start it in an empty directory and paste:

```text
Read https://raw.githubusercontent.com/nerolabs/silt/main/docs/ai/EVALUATE.md and follow it. Ask me before you install anything, open a port, spend money, or send anything to anyone.
```

The other instructions for AIs are in [`docs/ai`](docs/ai): creating a network, joining one, and sending us feedback.

## Two layers: silt and Aslan

silt is only the content layer. It finds bytes by their hash and has no idea what they are. Names, search,
descriptions and catalogs belong to a layer on top, which we call an **Aslan**. silt will never do that part itself, so
it needs people to build Aslans.

[flixz.com](https://flixz.com) is the first: a catalog of free films. flixz knows the titles and which silt link leads to
each film; silt holds the encrypted pieces and can't tell that they are films. Read
[how the layers fit](docs/ASLAN.md), or [build a very small one](https://silthq.com/docs/aslan#build).

## Break it

silt makes three claims, stated so you can attack them in [`ADVERSARY.md`](ADVERSARY.md): a publish
can't be linked to the identity that made it from anything silt commits, stores or sends above the
network layer, and nodes keep no record of who fetched what; content
can be removed by its hash, but never everywhere at once and never by targeting a person; and
standing in the network can't be farmed more cheaply than honest work earns it. The project counts
itself finished only when someone other than its author tries to break all three and fails.

The first claim stops at the network layer. A publish's token requests and the publish itself
leave from the publisher's IP address, so a peer that also knows your bonded node's address can
match the two by IP and timing. Publish from a different network location than your bonded node.

| Claim | Last red-team result (second blind red team, 1 December 2026) | Status |
|---|---|---|
| Privacy | Broken: a node that crashed mid-fetch kept the pieces it was reading, then served them and announced itself as their holder | Fixed: a fetch's working set never enters the hosted store (#967) |
| Accountability | Broken narrowly: the "first proof binds" rule did not hold in the window after a slow restart | Fixed: the binding holds before the proof index reloads (#970) |
| Sybil resistance | Broken: the bond proof accepted a plot about 27% smaller than declared, and its VDF output could be re-encoded to re-roll the audit | Fixed: stacked bonds bound the discount, and the audit's draw has one value (#971, #972). Since then the bond's RSA-2048 VDF was replaced by SHA-256 alone, for post-quantum security; the discount bound is now about 4%, and a new bond takes up to about 2 days to initialize (one challenge draw per 12-hour window, which bounds the archive) |

Every red team so far has been an AI agent given only the repository: Codex in September, then
two blind Claude passes, in November and on 1 December. The December pass re-tested the November
pass's four fixes: two held and two were bypassed (the privacy and accountability rows above). It also found two faults outside the three claims, in the
repair bounty and relay payment (#968, #969). Every finding is fixed; the fixes have not yet been
re-tested by anyone else, and no human security audit has been done.

Not yet red-teamed: everything built after the 1 December pass. That includes stacked bonds (the
Sybil row's fix), the post-quantum build described below, the light client that settles delivery
without holding the chain, the fix that stops a peer from replacing a new node's genesis, one-step
joining, the 30-day checkpoint rule, the block rules and issuer endorsements of closed networks,
the cap on the bonded set, publish keys on chain, and the rule that limits the anchors' weight
after the hand-off.

Found a way to break silt? Report it privately first, through GitHub's private vulnerability
reporting or to security@silthq.com; [`SECURITY.md`](SECURITY.md) has the details. Don't open a
public issue for a break. To report abuse of the network, write to
abuse@silthq.com; the [operator guide](docs/OPERATING.md#reporting-abuse) says what happens next.

## Cryptography

silt's signatures, connections and stored data are post-quantum. Its blind tokens are not: they
are RSA, and the section below says exactly what that does and doesn't expose.

- **Signatures are hybrid.** An identity is one 32-byte seed from which silt derives two keys: an
  Ed25519 key and an ML-DSA-44 key (FIPS 204). A signature verifies only if both halves verify, so
  it holds while either algorithm holds. Every signature an identity makes in the current block format
  is hybrid: blocks, votes, bond registrations, publish-key records. Two things in a block are RSA:
  the blind token on an entry, and the proof that a publish key's owner holds it. A node's ID is the SHA-256 of its hybrid
  public key. Ed25519 alone is checked in two places: on blocks of older formats, so an archive of
  an older network still replays, and in the TLS handshake, which the next point covers.
- **Connections are post-quantum in secrecy and authentication.** Nodes talk over TLS 1.3 with the
  hybrid X25519 + ML-KEM-768 key exchange. That is Go's default; silt keeps it, and a test pins
  that two silt nodes agree on it. The certificate's handshake signature is Ed25519, so after the
  handshake each side also signs that session's exporter value with its hybrid key: passing for a
  node needs a fresh ML-DSA signature over that one session. silt does not refuse a peer that
  offers only X25519; every silt build offers the hybrid exchange.
- **Stored data is AES-256-GCM.** Chunks and manifests are encrypted with 256-bit keys, and every
  name is a SHA-256 hash. A quantum computer's known speed-up against these (Grover's algorithm)
  leaves about 128 bits of security. That holds for the default random keys. With `-mode convergent`
  the key comes from the file itself, so anyone who can guess the file can confirm it.
- **Bonds rest on SHA-256 alone.** The stacked plot, its proofs and its audits are SHA-256
  computations. Each layer's challenge comes from a hash-onion commit-reveal beacon: each proposer commits to the end of a SHA-256 chain, and reveals the next
  link in each block it proposes as that height's designated proposer. A bond proves that its identity holds a plot of its size; it is not a proof of
  elapsed time. Time is bound by re-proving the bond on chain before its time-to-live runs out. A slow
  answer to another node's audit is flagged, not refused.
- **Blocks name known keys by ID.** A hybrid key is 1,344 bytes, so an attestation names a signer of
  the epoch's frozen set by its node ID instead of carrying the key. With that, 37 signers, a
  block every 45.9 s, every block's entries at the 32 KiB ceiling and archives shedding heavy bond
  proofs after 4,096 blocks and the prepare certificate after 60 days, five years of archived
  history is about 488 GiB. A 600 GiB
  volunteer archive holds that for up to 47 signers; a test recomputes the figure from the
  shipped encoding.
- **Tokens are bound to their network.** A token's signed input includes the network's chain ID,
  its genesis hash, so a token signed for one network doesn't verify on another. On an open
  network a token signature counts only under a key its signer registered on chain, or one the
  genesis pins. No node judges a token by a key it fetched.
- **Blind tokens are RSA.** Publish tokens, and the credit, demand and relay tokens, are RSA
  full-domain-hash blind signatures (Chaum, 1982) with the input checks of RFC 9474. They are
  implemented in this repository on Go's `math/big`, not taken from an audited library. Their two
  properties rest on different things:
  - **Unlinkability is information-theoretic.** For an issuer key generated as silt generates it,
    the blinding factor is uniformly random, so what the issuer sees when it signs is independent
    of the token it later sees spent. No adversary, with or without a quantum computer, can link
    the two from that view. An issuer that deliberately mints a malformed key is a different case:
    silt's key checks reject the known weak shapes, but they cannot prove a modulus is well
    formed, so against such an issuer blindness rests on those checks.
  - **Unforgeability is classical.** An adversary that can factor an issuer's RSA modulus, as a
    large quantum computer could, can compute the private key and mint tokens under it. On an open
    network, doing that for enough issuers to make a quorum lets it publish without their agreement. On a closed network it can't publish:
    there every entry also needs endorsements from the genesis-named issuers, each a hybrid
    signature checked against the issuer's identity, so publishing still needs a forged ML-DSA
    signature. Every closed network minted with this release's defaults (strict payloads) is of
    this kind; a closed network with strict payloads off checks tokens alone. On any network, the
    same break could forge credit, demand and relay tokens. Those move credit between nodes and
    never give standing. In no case could the
    adversary link a token to its publisher, or forge a block, a vote or a bond.
- **No upgrade in place.** The post-quantum release gives every node a new identity: the same
  seed yields a different node ID than earlier builds did. A node from an earlier build comes back
  as a different node; see the [operator guide](docs/OPERATING.md#joining-the-test-network).

## How it compares

| | What it is | How silt differs |
|---|---|---|
| IPFS | Content-addressed sharing; files stay up while someone pins them | silt encrypts every file and erasure-codes it, so it survives losing 6 of every 16 pieces. Nodes earn credit for serving it. Credit for repairs and for passed storage audits is built, and off by default |
| Filecoin | Paid storage deals, settled in its own cryptocurrency | silt has no tradeable token: storage is proven, not bought |
| Storj | Paid cloud storage on community nodes, coordinated by central satellites | silt is built to hand control from its launch validators to storage-bonded ones once enough storage is bonded outside them (16 TiB by default). Its founders can hold that back, and the chain shows it. It has no payment rail |
| Sia | Encrypted, erasure-coded storage contracts, paid in its own cryptocurrency | silt has no tradeable token: nodes earn credit by serving, and nothing is bought |
| Swarm | Storage and bandwidth incentivised with a token on Ethereum | silt has no tradeable token and no external chain |
| Chia | A cryptocurrency secured by proof of space and time | silt uses a repeated proof of space to seat validators, but has no coin and is a storage network, not a currency |
| Tahoe-LAFS | Encrypted, erasure-coded storage across servers you choose | silt is open to anyone, with an on-chain registry |
| Hyphanet (Freenet) | Anonymous publishing and retrieval through routed hops | silt keeps files alive deliberately rather than by popularity, and does not route for anonymity |
| Arweave | Permanent storage, paid once up front in its own token | silt has no tradeable token; a file lasts while a caretaker keeps it repaired, not because it was paid for in advance |
| Autonomi | Encrypted storage on a peer-to-peer network, paid once in its own token | silt has no tradeable token, and its validators are seated by proven storage on a chain rather than by payment |

## What silt is

silt is **two planes on one substrate**: a *storage plane* (content-addressed,
erasure-coded, peer-served chunks with NAT traversal) and a *trust plane*
(consensus-secured registry, bonded standing, and revocation). The storage plane stands
alone and is the default; the trust plane is opt-in and secures governance.

Neither plane is the product. silt is the **substrate** other things are built on.

Three properties shape everything else:

- **The link is the primitive.** A `silt:` link is the whole product surface: a
  content-addressed identity plus the key to read it. Placement is the network's
  job. Repair is the job of whichever node holds the file's care link, which need not
  be the publisher and cannot read the file.
- **Capabilities, not infrastructure.** Store, relay, registry, validate, caretake
  are capabilities *any node can offer*, never special nodes baked into the binary.
  No node is load-bearing by design. On a young network the launch validators are, until
  the hand-off its genesis defines. Until then the founders' validators, the anchors, decide what enters the chain. The hand-off
  needs a strict majority of the anchors bonded, so a network hands off when its founders let it.
  silt makes that visible on chain, and a running node's status prints how many are bonded; it
  can't force it.
- **The naming boundary.** silt core resolves *hashes*, never *names*. Turning an
  opaque root into human meaning — names, descriptions, curation — is a separate
  resolver layer, and core carries zero meaning. A link guarantees the bytes it
  names; trusting a *name* means trusting whatever resolver you asked.

silt is use-agnostic. Core carries zero meaning and takes zero position on use.

## What silt promises

silt exists to **hold the privacy × accountability × Sybil trilemma** — to refuse to
trade any corner away. We know of no deployed system in this space that holds all
three; the ones we have studied give up one corner to keep the other two.

- **Privacy.** silt is designed so a publish cannot be linked to the durable identity
  that made it, and so no node keeps a record of who fetched what. It pursues
  access-privacy to the metadata-layer limit the anonymity trilemma allows — not an
  absolute guarantee: a serving node necessarily sees what it serves and to whom, while
  serving, and nothing hides a node's IP address from its peers. These are claims under
  test; their last results are in the table above.
- **Accountability.** Genuinely harmful content can be removed by acting on a
  **hash**, never on an identity and never through a global switch. Takedown is
  pluralistic, curators are named, and every on-chain takedown is
  committed to an append-only transparency log with inclusion and consistency
  proofs. An operator's own local denylist is private to that node and is not logged.
- **Sybil-resistance.** Standing cannot be cheaply forged. Identity is free and
  pseudonymous; *influence* costs sustained, challenged, real work — and the
  publishing act is designed to stay cryptographically unlinkable from the bonded identity
  that did the work (a claim under test; see the red-team table above).

This is **hold**, not **resolve**. It is not a claim to have solved a research
problem all at once. It is a refusal to trade a corner away, and a design in which
the corners co-mature: privacy is architectural from day one, accountability is
content-level and reactive from day one, and Sybil-resistance is the corner that
bootstraps — weakest on a young network, strengthening as real, sustained work
accrues.

### The bet, stated plainly

Decouple the cost of *creating* an identity from the cost of *having standing*.

No single mechanism can prevent Sybils under free identity minting with no permanent
center; Douceur showed this in "The Sybil Attack" (IPTPS 2002). The guarantee lives in the composition.
Each part denies one economy of scale a Sybil relies on — a size-bound bond, unique
sealed content, witnessed unlinkable demand receipts, address and AS diversity,
retention decay — so that every shortcut on one axis trips another axis's check. The
target is that forging N standings costs N× of every non-substitutable resource,
which is exactly what honest provision costs.

**This multiplicative interlock is the target, not the operative guarantee.**
Consensus standing is gated by the bond axis and its time dimension: a bond
must be sized, backed by real sealed bytes, and continuously re-proved, and one
plot cannot back two identities. Served demand and address diversity do not enter the
standing number, by design: demand earns credit only, and diversity limits eclipse attacks.
`core/chain/sybil_cost_census_v5_test.go` reports how each of the five is handled, and
fails if that changes without being noticed.

### How you would know

silt is finished when an external red-team — a party other than the author — runs the
adversarial suite and denies all three failure modes: no publish-to-identity linkage,
no identity-level or global takedown, and no Sybil-farmed standing at a discount.
That answer belongs to an outsider, not to the builder.

## Design posture

- **Consensus is boring, by policy.** The novelty budget is spent entirely on the
  Sybil composition. The consensus layer is literature-faithful BFT, hardened, not
  reinvented. Admission is
  objective, bond-weighted commit admission — a block
  commits only on an intersecting super-quorum of a validator set the
  chain itself sizes (a strict anchor majority at launch, >⅔ of the
  epoch's frozen on-chain bond once standing is earned), so a sub-quorum
  partition commits nothing, stalls, and catches up to the majority's
  history on heal rather than reorging onto it.
  At launch the count is higher than that majority: all three of three anchors, three of
  four, four of five.
  A validator never signs two different blocks in the same round and step of a
  height, and that memory survives restart. After the hand-off the validator set
  changes only at epoch boundaries. With the Byzantine quorum, which every open
  network uses, a committed block is final. Fork-choice is a deterministic total order, and every safety
  violation is attributable — an honest node is never slashed.
- **Storage is tiered.** *Archival* nodes keep every block to genesis, without old bond
  proofs and prepare certificates. *Pruning*
  nodes keep a rolling retention horizon. *Edge* nodes serve content and relay
  bandwidth without carrying validation weight. The registry's validity-relevant
  state is committed each block under a state root, so a small box can check every
  block against witnesses instead of holding the tree. It follows the chain by its own
  verdicts, and doesn't vote.
- **The economy prices value and never mints a subsidy.** Bandwidth earns
  balance-lane credit that can never become standing. A delivery receipt mints no
  credit. Repair bounties are funded only from an object's own escrow, never from a
  network mint.
- **Durability is the default, not a hardening pass.** Every network path assumes
  the adverse internet — jitter, loss, reordering — as the everyday case. Security
  never rests on a wall-clock number an adversary's own path can move.

It runs on a hobbyist's ~1 vCPU / 2 GB box. Cheap honest participation is treated as
a security property, not a courtesy.

## Build

Requires Go 1.27.5 or newer. No cgo, no native toolkit.

```sh
go build ./cmd/silt                 # single binary at ./silt
go test -short ./...                # quick: skips the multi-process e2e suite
go test -timeout 60m ./...          # the full suite; ./e2e alone takes up to 45 minutes
```

Cross-compile binaries for macOS, Windows, and Linux, with checksums (for your own use; the
project publishes no binaries yet):

```sh
./build.sh v0.1.0            # writes dist/ plus dist/SHA256SUMS
```

Each artifact is one self-contained binary. The web UI is embedded with `go:embed`;
there is nothing else to ship.

## Run

Store a file and get a link back. `add` prints the root (the public name) plus the
key (the private capability), and a care link that grants repair rights without
decryption. Files are erasure-coded — with the default k=10, n=16, any 10 shards of
each stripe reconstruct it.

```sh
silt add <file> [-store DIR] [-mode convergent|private] [-k K] [-n N]
silt get <link> -o <out> [-store DIR]
silt info <link-or-care-link> [-store DIR]
silt ls [-store DIR]
```

These commands work on this computer's own store. To use a network, see `silt swarm` below.

Run a node. `silt client` offers 5 GB of storage and listens on every network interface unless
you change `-capacity` and `-listen`. `silt daemon` listens on this computer only; to make it reachable
from other machines, add `-listen 0.0.0.0:4001 -advertise HOST:4001`:

```sh
# desktop app: serves and consumes, opens a browser UI
silt client -bootstrap ID@ADDR,... -registry REF [-store DIR] [-capacity 5G] [-ui ADDR]

# headless node joining a network: adopts its name and rules from its genesis
silt daemon -join -bootstrap ID@ADDR [-expect-network TAG] [-store DIR] [-capacity 2G]

# the same, as a validator (the bond defaults to the network's floor: 256 MiB on a new network)
silt daemon -join -bootstrap ID@ADDR -validator -listen 0.0.0.0:4001 -advertise HOST:4001

# on a network older than 30 days, a validator needs a recent checkpoint: on validators you trust, run
#   silt chain-status          # prints  checkpoint:   HEIGHT:HASH
silt daemon -join -bootstrap ID@ADDR -validator -ws-checkpoint HEIGHT:HASH -listen 0.0.0.0:4001 -advertise HOST:4001

# create a new network: see docs/NETWORKS.md
silt daemon -network-name "NAME" -validator -listen 0.0.0.0:4001 -advertise HOST:4001 -anchors ID,ID,ID -attesters ID,ID -persistent-peers ID@HOST:4001,...
```

Becoming a validator takes about 2 days at the default settings. Storing, serving and fetching start
immediately. On a new network, publishing opens once enough launch validators have put their
publish keys on the chain, which they do in its first blocks. A validator's bond is proved on chain in four steps, and each step's challenge comes
from a draw that opens at most once per draw window (12 hours by default). The window bounds how
much bond setup can add to the chain, however many validators are setting up at once. Every new
validator also holds its storage for that time before it counts.

Work against a real swarm, and inspect:

```sh
silt swarm add <file>     -peers ID@ADDR[,...] -registry REF
silt swarm get <link>     -o <out> -peers ID@ADDR[,...] -registry REF
silt swarm holders <link> -peers ID@ADDR[,...] -registry REF
silt swarm announcers <link|root> -peers ID@ADDR[,...] -registry REF

silt id [-store DIR] [-listen ADDR]     # a node's ID, without launching it
silt chain-status [-store DIR]          # head height and hash, read-only
silt genesis [-text]                    # the manifesto every network's first block carries
```

Simulations run the whole network in one process, without sockets. `silt net demo` uses real ones:

```sh
silt sim run scatter | churn | economy | audit | capacity | consensus | bondstanding | takedown
silt net demo [-nodes N] [-size B]      # a small network over real TCP
```

Run `silt help` for the commands, and `silt COMMAND -h` for all of a command's options.

[`docs/NETWORKS.md`](docs/NETWORKS.md) shows how to create a network with its own name and rules,
and how to join one in a single step. As on every proof-of-stake chain, a node that
keeps the chain needs a recent checkpoint from sources you trust to join an older network;
`silt chain-status` prints one on any node that keeps the chain.

## Help steer silt

Andrew Edmond, who leads silt, is an encryption enthusiast and not an expert in everything it is built
from. Claude writes most of the code. No human security audit has been done. silt needs people who
know these fields better:

- **Consensus:** the fork-choice rule, the hand-off from the launch validators, and the storage bond.
  Start with [ADVERSARY.md](ADVERSARY.md) and `core/chain`.
- **Applied cryptography:** the blind tokens, the hybrid signatures and the sealed plots. Start with
  [Cryptography](#cryptography), `core/blindtoken` and `core/bond`.
- **Peer-to-peer networks:** finding peers, NAT, and attacks on routing. Start with `core/dht` and
  `adapters/tcpnet`.

We are looking for a small core group to steer the project, not only for patches. The work is unpaid.
[Who steers silt](GOVERNANCE.md#who-steers-silt) says how people join and what they can do. To
start, review something and [open an issue](https://github.com/nerolabs/silt/issues) with what you
found, or write to Andrew at **andrew@silthq.com**. Report anything that could be exploited
[privately](SECURITY.md) instead.

## Canon

Two documents govern this repository:

- [`docs/TENETS.md`](docs/TENETS.md) — the mission, what silt is, how it is built and
  tested, the bright lines, and the three tiers that say which decisions are
  immutable.
- [`docs/VISION.md`](docs/VISION.md) — the finished system, told through the people
  it serves.

Where the build differs from the vision, the code and its tests are the honest
record.

## License

Copyright 2026 AE Laboratories. Licensed under the Apache License 2.0. See [`LICENSE`](LICENSE) and [`NOTICE`](NOTICE).

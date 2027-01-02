# Running a silt node

This guide is for anyone who runs a silt node where other people can reach it. Read it before you
expose a node to the internet. It is not legal advice.

## What a node holds

A storage node keeps encrypted pieces of other people's files and serves them to anyone who asks.

- **You cannot read what you hold.** Each file is encrypted on its publisher's machine, and the key
  is in the file's `silt:` link. A piece on your disk is ciphertext to anyone without that link.
- **You do not choose what you hold.** Placement assigns pieces to nodes by hash. Any file
  published on the network can have pieces on your node.
- **Your node is visible.** Peers see your IP address, and you see theirs. silt does not hide
  addresses; it is not an anonymity network.

Run a public node on a separate machine or a server, not on your home connection or a computer
that holds anything you care about.

In many countries, storing and serving other people's data makes you a hosting provider, with
duties when you are told that something you host is unlawful. The rest of this guide covers the
tools silt gives you to meet those duties. Check what applies where you run the node.

## Starting a node

A storage node needs at least one peer to join through. Set where it keeps its data and how much
disk you pledge, too; the defaults are `.silt-daemon` and 5 GiB:

```sh
silt daemon -join -bootstrap ID@HOST:4001 -expect-network TAG \
  -store /var/lib/silt -capacity 50G \
  -listen 0.0.0.0:4001 -advertise PUBLIC_IP:4001
```

- `-capacity` is how much disk you pledge. It limits hosted chunk bytes. Allow extra space for metadata, chain state and any validator bond. Reducing the pledge keeps existing chunks and can leave the store over budget until enough space is freed.
- `-advertise` is the address other nodes dial, so open its port in your firewall or router. Without
  a public address, leave it out: the node hole-punches where it can and uses a relay where it
  can't, if the network has one. `-relay-via` names one.
- `silt id -store /var/lib/silt` prints the node's ID, which is what other operators use to name it.

To try silt without exposing anything, run `./examples/try-a-local-network.sh` instead. It runs a
whole network on loopback.

### Checking the chain on a small machine: the floor box

A floor box checks every new block for itself without keeping a copy of the chain. It doesn't
propose blocks or vote. It checks each block against proofs pulled from other nodes, so it is built
for a machine with 1 CPU, 2 GB of RAM and 10 GB of disk:

```sh
silt daemon -join -bootstrap ID@HOST:4001 -expect-network TAG \
  -floor-box -ws-checkpoint HEIGHT:HASH -witness-from ID1,ID2,ID3
```

The checkpoint is the block your box starts trusting from. Take it from a node you trust:
`silt chain-status` prints its head height and hash. On a network this release ships a checkpoint
for, the box uses that one unless you pass a newer one; on any other network it refuses to start
without one and names the remedy.

Name several witness providers. Your box's safety never depends on them: it checks every proof
against block roots it already trusts. Its liveness does, so a box with one unreachable provider
stalls until that provider returns. Providers keep the state of their last 8 blocks. A box that
falls further behind than that, or starts from an older checkpoint, needs a newer checkpoint.

## Taking content down

silt removes content by its hash, one file at a time, and only on the nodes whose operators choose
to remove it. No single operator, curator or maintainer can remove a file from the whole network,
and nothing acts on a person.

You have two tools. Use either or both.

### Your own denylist

A denylist is a file of root hashes, one per line in hex, that your node refuses to store or serve.
Add it to your daemon's command:

```sh
-denylist /etc/silt/denylist.txt
```

At startup the node deletes the pieces it holds of a listed file, and it refuses those pieces from
then on. It reads the file only at startup, so restart it after a change. Use this for a notice you
receive directly.

A line that is not a root hash stops the node from starting, and the message names the line. If you
paste a file's link, the message gives the root hash to write instead. The older build that today's flixz network needs
doesn't do this: it skips a bad line without stopping, so check your list by hand there.

### Following curators

A curator is anyone who maintains a takedown list on the chain: a hotline, a rights body, a
community moderator, or you. Each takedown names its curator and carries the curator's signature.
Where publishing costs a token, so does a takedown. Every takedown is recorded in an append-only log that anyone
can audit.

Your node honours the takedowns of the curators you follow, and no one else's. Add them to your
daemon's command:

```sh
-honor-curators CURATOR_ID,CURATOR_ID
```

A storage node started with this flag also keeps a copy of the chain, because that is where
takedowns are listed. A floor box keeps none and can't use it.

When a followed curator lists a file, your node deletes its pieces when the listing's block reaches
it, and logs the removal with a receipt:

```
takedown: honoured root=... curator=... purged=2 ... receipt=...
```

The receipt proves that the curator's listing is on the network's chain. Your log line is the
record that your node acted on it. Anyone holding a copy of the chain can check a receipt with
`silt takedown-verify -store DIR -receipt RECEIPT`.

A node that follows no curator honours no on-chain takedown. Following a curator means trusting
its judgment, so choose curators the way you would choose any blocklist.

### Becoming a curator

A validator lists a file under its own key with `-revoke ROOT`, or under a separate curator key
with `-revoke ROOT -curator-key FILE`. The key's ID is what operators put in `-honor-curators`.
Only that curator can lift a listing, and this release has no command to do it.

## Reporting abuse

Report a file to the operators and curators who can act on it, with its link or root hash.

To report abuse of silt to the project, write to **abuse@silthq.com** with the link or root hash.

The project provides software only. On every network but its own test network, it hosts no files,
runs no nodes, keeps no denylist and has no takedown authority, so it cannot remove a file from
anyone's node. It will point you to the operators and curators who can act.

The exception is one test network that AE Laboratories runs for the
[flixz.com](https://flixz.com) demo. Anyone may join it to fetch and serve its content; only AE
Laboratories publishes to it, so it holds only the maintainer's own files. Its nodes keep logs that
include peers' IP addresses for 30 days, then delete them. Reports about it follow three rules:

- Nobody at the project opens or downloads a reported link, and no automated tool fetches it.
- Reports of child sexual abuse material go to the NCMEC CyberTipline the same day.
- A reported file's root hash goes on the test network's own denylist.

Report child sexual abuse material to your national hotline as well, such as NCMEC in the US or the
IWF in the UK.

To report a security problem in the software itself, see [`SECURITY.md`](../SECURITY.md).

## Joining the test network

AE Laboratories' test network stores the films in the [flixz.com](https://flixz.com) catalog. Anyone may join it to
fetch and serve them. Only AE Laboratories publishes to it, and it takes no outside validators; the network that
replaces it [will](FLIXZ-NETWORK.md).

**What AE Laboratories records about you.** When your node talks to ours, our logs can record its IP address, its node
ID, the pieces it asks for or holds, and when. AE Laboratories (Andrew Edmond, sole proprietor) is
responsible for that record. We use it to run the network, find faults and stop abuse, which is our legitimate interest.
We keep the logs for 30 days and give them to nobody else unless the law requires it. They are in the United States, on
servers we rent from Google and Oracle. Both companies are certified under the
[EU-US Data Privacy Framework](https://www.dataprivacyframework.gov/list) and its UK extension. You can ask for a copy, a
correction, deletion or a limit on its use, or object: write to andrew@silthq.com. In the EU or the UK you can also complain to your data protection
authority. Other people's nodes see your IP address too, and we don't control what they keep.

Its genesis predates stacked bonds, so join it with silt built at commit
`2ae72212169570070fb1c93dad64a9e50f965303`, which is known to join it. Current releases use
stacked bonds from height 1 and can't. They also give every node a new
identity: from the post-quantum release on, a node's ID is derived from a hybrid (Ed25519 +
ML-DSA-44) key, so the same seed or stored key yields a different node ID than it did on earlier
builds. A node can't be upgraded in place from such a build; it comes back as a different node.

A trusted network (one validator, `-quorum 0 -min-rep 0`) minted before this release needs a new
genesis: this release refuses a trusted chain whose genesis doesn't name its validator.

```
git clone https://github.com/nerolabs/silt silt-flixz && cd silt-flixz
git checkout 2ae72212169570070fb1c93dad64a9e50f965303
go build -o silt ./cmd/silt
./silt daemon -join -expect-network 98ba145dca81 \
  -store ./flixz-node -capacity 2G -serve-daily 50G -listen 0.0.0.0:4001 \
  -writers 34.83.79.67,141.148.59.66 \
  -registry 0fd8d95e7af608af7f5885ec3b95c9c1c9a8a925d2be2816237d09c0770a0d38@https://34.83.79.67:4100 \
  -bootstrap 0fd8d95e7af608af7f5885ec3b95c9c1c9a8a925d2be2816237d09c0770a0d38@34.83.79.67:4001,8c40460b988f10ded0c3e99c32981d2cb8fc1b4bb4cea59f785b753a5f006951@34.83.79.67:4004
```

`-writers` names AE Laboratories' two addresses, the only ones that may store pieces on your node. Without it, this
build lets any peer store on your node.

`98ba145dca81` is this network's tag. `-join` reads the network's rules from the peer, and refuses a network with another
tag. To create a network of your own, see
[Create a new silt network](NETWORKS.md).

A storage node, as above, needs no checkpoint. A node that keeps the chain does:
see [How joining works](NETWORKS.md#how-joining-works).

Each of the test network's six nodes serves a peer at most 2 MB a second, and 3 GB of
stored pieces a day in all. They run an older build, whose daily limit doesn't count chain sync and witnesses; current
builds count both, except a bonded validator's sync. A node started with
`-serve-fetched` keeps the films it fetches and serves them to other viewers. It then announces
itself as a holder of those films, so other nodes can see which films it has fetched.

## Running a node in Docker

The image runs any silt command you give it. This one joins a network as a storage node, on Linux
with the host's network. Replace the capitals with the network's own values and your public address:

```
docker build -t silt https://github.com/nerolabs/silt.git
docker run -d --name silt --network host -v silt-data:/data silt \
  daemon -join -bootstrap ID@HOST:4001 -expect-network TAG \
  -store /data/node -capacity 2G -listen 0.0.0.0:4001 -advertise PUBLIC_IP:4001
```

- **`-advertise` tells other nodes where to reach yours.** A node listening on `0.0.0.0` puts no
  direct address in the messages it sends unless you set it. (It still announces itself on your
  local network; `-mdns=false` turns that off.) Use the IP address and port they can reach from outside, and open
  that port in your firewall or router. A peer dials back only the IP you connect from. Without a
  public address, leave `-advertise` out: your node still fetches, and if no peer can dial it back
  it looks for a relay. `-relay-via` names one.
- **Without `--network host`,** publish the port, and advertise the number published outside:
  `-p 5001:4001` goes with `-advertise PUBLIC_IP:5001`.
- **Keep the volume.** `/data` holds the node's identity and the pieces it stores, and a validator's
  bond. A node started without its volume comes back as a different node.
- **To run a validator,** read [How joining works](NETWORKS.md#how-joining-works) first: it needs
  more flags, and a recent checkpoint on a network older than 30 days.
- **To use the web UI,** add `-ui 127.0.0.1:8080` with `--network host`. By itself it shows this
  node's state. To publish and fetch in it, also add `-registry ID@https://HOST:PORT`, a registry of
  that network. `docker logs silt` then
  prints its address with the node's access token. Anyone who can read those logs can use that
  token, so treat them as private. The token is also in `/data/node/ui-token`.
- **Don't give the UI a wider address.** Reading most of it needs no token. The UI turns away
  requests not addressed to localhost, and requests made by web pages from anywhere but this computer, in
  any browser that marks them (current ones do). That doesn't
  stop a program that can reach the port.

**Don't rely on `-writers` or `-serve-ip-rate` where callers can share an address.** Both act on the
address a connection comes from. Docker Desktop, a proxy or a NAT in front of the node can make
many callers look like one gateway. A `-writers` list then refuses the writers you meant to allow,
and unrelated callers can share one rate. Never add that gateway to `-writers`: everyone behind it could
then write to your node, and none of the serving limits would apply to them.

The process runs as user 10001, not root. A directory mounted in place of the volume must be
writable by that user.

## Letting others read but not write

`-writers` lists the addresses (IPs or CIDRs) that may write to your node. Anyone else can
still join, look files up, fetch, sync the chain, check blocks as a floor box, and serve what
they hold. They cannot:

- store a piece on your node;
- get a publish token from it;
- submit an entry, or publish through its registry;
- register a bond or an issuer key with it, or take part in consensus through it.

The last one has an exception. On a network whose genesis names its token issuers, such as the
[next flixz network](FLIXZ-NETWORK.md), anyone may bond and take part in consensus, because a bond there gives no way to
publish.

Add the list to your daemon's command:

```sh
-writers 203.0.113.7,10.0.0.0/8
```

Set the same list on every node you run. A node that leaves it out lets anyone write to it.
A connection through a relay is never a writer, because its address is the relay's. The node's
status (`writers.refused`) counts what it turned away. With `-log info`, its log names a peer the first
time it refuses it.

## Limiting what you serve

**A node has no serving limit unless you set one.** Serving costs you bandwidth, and many cloud hosts bill for it. `silt daemon`
prints its limits when it starts. Three flags put a bound on
it. Each covers everything your node sends in bulk: pieces, chain sync and witnesses.

- `-serve-rate 2M` limits how many bytes a second one peer identity can be served, averaged over a
  few seconds.
- `-serve-ip-rate 4M` limits how many bytes a second all the peers connecting directly from one
  address can be served together: one IPv4 address, or one IPv6 /64. A new identity costs nothing
  to make, so this is the rate a stranger actually gets. It defaults to twice `-serve-rate`; `0`
  turns it off. A peer that reaches you through a relay has only its identity's limit, because
  its address is the relay's, which many joiners share.
- `-serve-daily 200G` caps the total your node serves in a UTC day. It can run over by one chain
  window at most. Chain sync and witnesses for a validator with a committed bond are outside this
  total, though not outside the two rates: a busy day for readers must not stop validators keeping
  up and renewing their bonds.

A peer past a limit is declined: a piece is answered "not found", and a chain-sync or witness
request is refused. Either way the peer asks another node. A chain sync larger than a peer's
allowance still finishes, a window at a time, as its allowance refills.

With `-writers` set, the limits apply only to peers outside your writer list. Your own nodes, such
as a website's gateway node, are never throttled. Without `-writers`, they apply to every peer.
The node's status counts refusals (`stats.ServeRefusedRate`, `stats.ServeRefusedDaily`).

`silt client` takes `-serve-rate`, `-serve-daily` and `-writers` too. It has no `-serve-ip-rate`.

## The log

`-log` writes to `debug.log` in the store. It names other people's nodes and their addresses, so only the account that
runs the node can read it. At 64 MiB the file becomes `debug.log.1` and a new one starts. silt keeps three older files and
deletes the rest. If you need a takedown's record for longer, copy its lines somewhere else.

## Updates

If a network's genesis names maintainers, they can publish a signed advisory that sets a minimum
version. A node that keeps the chain and is below it warns its operator on its console and in its
log. A storage node keeps no chain, so it gives no warning: watch the project's releases. At the advisory's enforce tier, after its grace
period, validators refuse consensus messages from nodes below the floor. An old node keeps
storing, serving and fetching, but its votes no longer reach the others.

To update, stop the daemon, replace the binary and start it again with the same flags. A
validator stopped in the middle of a vote usually rejoins consensus within about two minutes; in
field tests it has sometimes taken more than five. If the
network was waiting for its vote, blocks pause meanwhile: validators move to a new voting round
only after two quiet sync sweeps (30 seconds each), which keeps validators whose clocks drift
apart from starting new rounds out of step.

## When the chain stops

A chain commits a block only when enough of its validators sign it. When too many are gone, it
stops committing rather than splitting in two. Nodes keep storing, serving and fetching what is already
published; publishing and takedowns wait.

- **Before the hand-off** (launch): with n launch anchors, a block needs at least
  n − ⌊(n−1)/3⌋ qualified participants including the proposer. A strict majority of the
  anchors must participate. With five anchors, that means four participants in total,
  including at least three anchors.
- **After the hand-off** (mature): a block needs more than two thirds of the counted weight in the
  current epoch's frozen validator set. Each bond counts at its size, except the launch anchors,
  which together count for under a third. If validators holding at least a third of that weight
  stop, the chain stops until they return.

First try to bring the missing validators back: a stopped chain doesn't let their bonds lapse. If
they are not coming back, the chain cannot recover on its own. The
operators recover it together: they confirm out of band that the loss is a real outage and not a
partition or an attack, agree on one epoch-boundary height, and each restart with
`-liveness-recovery-height HEIGHT`. Every honest operator must set the same height, or their
replicas diverge. A floor box does not follow this recovery: it needs a fresh `-ws-checkpoint`
from its operator to continue. `silt daemon -help` describes both flags in full.

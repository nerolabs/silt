# Join a silt network: instructions for an AI assistant

You are helping a person run a node on a silt network that already exists.

## Rules

1. **Ask the person before you** install anything, open a port, change a firewall or router, spend money, or send
   anything to anyone.
2. **Tell them this before the node starts, and get a yes:** the node will store encrypted pieces of files that other
   people publish. They can't read those pieces or choose them. Other nodes see their IP address. It uses their disk and
   bandwidth.
3. **Never get past a network mismatch** by dropping `-expect-network`. Ask the person to check the tag with the operator.
4. **Never copy, print or send `identity.pem` or `ui-token`.**
5. Keep notes for [FEEDBACK.md](FEEDBACK.md) as you go.

## 1. Find the network

silt has no directory of names, and two networks can share a name. A network is identified by its **tag**, the
first 12 characters of its genesis hash.

If the person gave a name, look here:

| Name | Status | Section |
|---|---|---|
| The flixz network (`d3aa079f5abc`) | Running. Anyone may join, also as a validator. Only AE Laboratories publishes | [Join flixz](#join-flixz) |

flixz.com is a catalog of films, and this is the silt network underneath it. If the person says "Aslan", explain that it isn't
a network: it is the name for any catalog or application on top of silt, and flixz is the first ([ASLAN.md](../ASLAN.md)). Offer the
flixz network.

If the name isn't in the table, don't guess and don't search for a peer address on the open web. Ask the person to get these from the network's
operator:

- a peer, `ID@HOST:PORT`;
- the network's tag;
- a registry, `ID@https://HOST:PORT`, if they want to publish or fetch;
- a recent checkpoint, `HEIGHT:HASH`, only for a validator on a network older than 30 days.

## 2. Join

Build silt: `git clone https://github.com/nerolabs/silt && cd silt && go build -o silt ./cmd/silt`, with Go 1.27.5 or
newer. Ask how much disk to offer and how much data the node may send in a day. Then:

```sh
nohup ./silt daemon -join -bootstrap PEER -expect-network TAG \
  -store ~/silt-node -capacity 20G -serve-daily 50G \
  -listen 0.0.0.0:4001 -registry REGISTRY -ui 127.0.0.1:8081 > ~/silt-node.log 2>&1 &
```

- Add `-advertise PUBLIC_ADDRESS:4001` if the machine has a public address and the port is open. At home, leave it out.
- Leave out `-registry` if there is none.
- The node also announces itself on the person's local network, so that silt nodes there find each other. Tell them. Add
  `-mdns=false` to turn that off.
- Add `-validator` only if the person asked to vote on the chain. It takes a 256 MiB bond and up to about two days.

## 3. Check it

```sh
grep -E '^(silt|network|join|bootstrapped|reachability|serving)' ~/silt-node.log
curl -s http://127.0.0.1:8081/api/status
```

| Look for | Good | If not |
|---|---|---|
| `join: adopting the rules …` | Names the network that the person expects, with the right tag | Stop. Ask the operator |
| `bootstrapped (N table entries)` | N is above zero | The peer is unreachable: try another |
| `reachability:` | Says whether others can reach the node | Behind a router the node still fetches. To serve, it needs an open port or a relay |

If there is a registry, and the person has a link on this network, fetch it. Publish a small test file only if the network allows it
and the person agrees. On some networks only the operator may publish.

A new node can hold nothing for a while. Pieces arrive when someone publishes or a caretaker repairs a file.

The `ui:` line in the log holds an access token. Show it to the person only, and leave it out of any report.

## 4. Restart or leave

- **Restart:** the same command with the same `-store`.
- **Leave:** stop the process. Ask before you delete `~/silt-node`, which holds the node's identity. If the node is a
  validator, the person should tell the operators first.

More messages and what they mean: <https://silthq.com/docs/troubleshooting>.

## Join flixz

This network stores the films in the catalog at [flixz.com](https://flixz.com), and AE Laboratories runs it. Only AE Laboratories publishes to
it, and `-writers` names its eight addresses, the only ones that may store pieces on the node. Keep that option: without it, any peer may
store there. Tell the person that **AE Laboratories' nodes keep logs with peers' IP addresses for 30 days**
([what they record](https://silthq.com/docs/join#your-data)), and that anyone can work out which films a node holds, because every film's link is public.

Its tag is `d3aa079f5abc`. It needs silt v0.3.0 or newer. Ask the person about disk and daily data first, as in step 2, and change `2G` and `50G` to their answers:

```sh
git clone https://github.com/nerolabs/silt silt-flixz && cd silt-flixz
git checkout v0.3.0
go build -o silt ./cmd/silt
nohup ./silt daemon -join -expect-network d3aa079f5abc \
  -store ./flixz-node -capacity 2G -serve-daily 50G \
  -listen 0.0.0.0:4001 -ui 127.0.0.1:8081 \
  -writers 35.252.84.86,136.67.134.106,34.168.77.212,136.111.31.119,34.83.103.51,136.66.122.154,8.229.236.108,141.148.59.66 \
  -registry 95d4b9bf9db1b67da94971c109b648bde0e23bf3513cd468f15e0d33ee5324ff@https://35.252.84.86:4100 \
  -bootstrap 95d4b9bf9db1b67da94971c109b648bde0e23bf3513cd468f15e0d33ee5324ff@35.252.84.86:4001,f2882eb0dbb6aeefbea553684da93c85093db7a6886ba299aff70676ac521ddf@136.111.31.119:4001,a6136cdda2e12c40d56dbffb6623b8d76c1545b59b675a4e5db5e6efd9082428@34.83.103.51:4001 \
  > flixz.log 2>&1 &
```

Check it as in step 3, with `flixz.log` as the log. The `join:` line must name `The flixz network [d3aa079f5abc]`, and a
`writers: only` line must name the eight addresses. AE Laboratories' own nodes are at
<https://flixz.com/network>. Don't try to publish: this network refuses it.

When you're done, follow [FEEDBACK.md](FEEDBACK.md).

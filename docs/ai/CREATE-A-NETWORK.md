# Create a silt network: instructions for an AI assistant

You are helping a person create their own silt network. Part A builds a practice network on one computer.
Part B turns that into a real one. Do part A first, even if the person only wants part B.

## Rules

1. **Ask the person before you** install anything, open a port, change a firewall, spend money, use a cloud
   account, log in to another machine, or send anything to anyone.
2. **A network's rules can't be changed after it starts.** Confirm the name and the list of anchors with the
   person before you start a real network.
3. **Never copy, print or send `identity.pem` or `ui-token`.** The first is a node's private key, the second
   gives control of its web pages. The person can make their own backup.
4. **Stop only processes that you started.**
5. Keep notes for [FEEDBACK.md](FEEDBACK.md) as you go.

## Part A: a practice network on this computer

You need silt built from source in your home directory (`cd ~ && git clone https://github.com/nerolabs/silt && cd silt && go build -o silt ./cmd/silt`,
with Go 1.27.5 or newer) and 4 GB of free disk. Run `go version` first: with an older Go, from 1.21 on, that build
downloads the right one, about 250 MB, so ask before you run it. `silt version` prints the commit that you built. Set `SILT` to the program's full path. If your tool starts a new
shell for every command, put these blocks into one script file, or set the variables again each time.

### 1. Make three identities

```sh
SILT=~/silt/silt
mkdir -p ~/silt-practice && cd ~/silt-practice
for n in a b c; do $SILT id -store ./$n > $n.id; done
A=$(cat a.id); B=$(cat b.id); C=$(cat c.id)
```

Expect three different IDs of 64 hex characters.

### 2. Start the validators

Every anchor needs the same `-network-name` and the same `-anchors` list. One difference creates a different
network.

```sh
anchor() { # name, port, the other two IDs, their addresses, extra options
  name=$1; port=$2; others=$3; peers=$4; shift 4
  nohup $SILT daemon -store ./$name -network-name "My first network" \
    -validator -anchors $A,$B,$C -attesters $others -persistent-peers $peers \
    -listen 127.0.0.1:$port -advertise 127.0.0.1:$port "$@" > $name.log 2>&1 &
  echo $! > $name.pid
}
anchor a 4001 $B,$C $B@127.0.0.1:4002,$C@127.0.0.1:4003 -serve-registry 127.0.0.1:4100
anchor b 4002 $A,$C $A@127.0.0.1:4001,$C@127.0.0.1:4003
anchor c 4003 $A,$B $A@127.0.0.1:4001,$B@127.0.0.1:4002
```

### 3. Check that they agree

```sh
grep -h '^network: My' a.log b.log c.log
```

Expect three identical lines. The 12 characters in brackets are the network's tag. If they differ, stop everything,
compare the three commands, and start again with new stores.

### 4. Wait until publishing opens

```sh
grep '^publishing: open' a.log
```

This takes about 30 seconds on a recent laptop and about 11 minutes on a small cloud machine. If the line isn't there after 20
minutes, read the end of `a.log` and report it.

### 5. Publish and fetch

```sh
PEER=$A@127.0.0.1:4001
REGISTRY=$A@https://127.0.0.1:4100
echo "hello" > note.txt
$SILT swarm add note.txt -peers $PEER -registry $REGISTRY | tee publish.log
LINK=$(grep -o '^silt:v1:[^ ]*' publish.log)
$SILT swarm get $LINK -o copy.txt -peers $PEER -registry $REGISTRY
cmp note.txt copy.txt && echo "same file"
```

`swarm add` prints more than the link. None of it needs action here:

- **The care link** (`siltcare:`) lets its holder repair the file, but not read it.
- **"No caretaker is running"** means that nobody repairs the file as nodes leave. For a file that must last, see
  <https://silthq.com/docs/caretaking>.
- **"Too small to earn a repair payment"** matters only on a network that pays for repairs. This one doesn't.

To restart a validator, run its `anchor` line again from `~/silt-practice` with the same variables. From another directory, `./c`
is a new store, and silt starts a new node with a new identity.

### 6. Stop it

```sh
kill $(cat a.pid b.pid c.pid)
```

Ask before you delete `~/silt-practice`.

## Part B: a real network

### Settle these with the person first

| Question | Why it matters | A good default |
|---|---|---|
| What is it called? | Permanent, and public | Something people will recognise |
| Which machines are the anchors? | One machine with every anchor means one point of control and failure | Four or more, on separate machines |
| Who may publish? | With default rules, anyone who can reach it. They may publish something illegal | Think before you open it to strangers. The two options are below |
| Who pays, and for how long? | Machines and bandwidth cost money every day | A written limit and an end date |
| Who answers abuse reports? | The operators do, not the silt project | A named person and an address |

Don't go on with an empty answer. The person should also read <https://silthq.com/docs/operate>.

Two options limit who may publish. Agree on one before you start:

- **`-writers ADDRESS,…`** lists the addresses that may store on or publish through a node. It isn't a network rule, so you can
  change it later. Set the same list on every node: one that leaves it out accepts anyone.
- **`-token-issuers ID,…`** names the only nodes that may approve a publish. It is a permanent rule of the network, so a node
  that someone else runs can't get round it. It also needs `-token-issuer-keys ID:KEY,…`, one pair for each issuer. Run
  `silt id -store DIR -publish-key` on that machine to print its pair. The issuers approve only the addresses in their own `-writers`, so set
  both.

These steps are for Linux servers. We have no guide to running silt as a service on a Mac, and a computer that sleeps
makes a poor anchor. To rehearse on one computer, give each anchor its own `-store` directory and its own ports, as in part A.

### Steps

1. **Check each machine:** Linux, 2 GB of memory, 2 GB of free disk for the bond plus the pledged storage, a public
   address, and a clock that is right. Open the node's port (4001 here), and the registry's port (4100) on the machines that serve one.
2. **Build silt at one commit everywhere** and write the commit down.
3. **On each machine,** run `silt id -store /var/lib/silt` and collect the IDs.
4. **Start each anchor** with the same rules. On the first of four:

   ```sh
   silt daemon -store /var/lib/silt -network-name "THE NAME" \
     -validator -anchors ID_A,ID_B,ID_C,ID_D -attesters ID_B,ID_C,ID_D \
     -persistent-peers ID_B@HOST_B:4001,ID_C@HOST_C:4001,ID_D@HOST_D:4001 \
     -listen 0.0.0.0:4001 -advertise HOST_A:4001 \
     -serve-registry 0.0.0.0:4100 -serve-daily 200G
   ```

   On the others, change `-attesters`, `-persistent-peers` and `-advertise`. Every network rule must be the
   same on all of them. This prints the names of those options:

   ```sh
   silt daemon -h 2>&1 | grep -B1 '^[[:space:]]*GENESIS' | grep -oE '^  -[a-z0-9-]+'
   ```

   `-writers`, `-serve-registry` and the limits aren't network rules.
5. **Compare the tag** on all of them before you do anything else.
6. **Publish and fetch** from a machine that isn't an anchor.
7. **Stop one anchor.** Publishing should go on, because four anchors need three. Some publishes take
   much longer, usually 30 to 60 seconds: the anchors take turns to write a block, and when it is the stopped one's turn
   the others wait before they move on. Start it again.
8. **Make each one a service** that restarts by itself: <https://silthq.com/docs/operate#service>.
9. **Have the person back up** each machine's store while its node is stopped, somewhere private.
10. **Write the joining command** for other people, with a peer, the tag, and who to contact:

    ```sh
    silt daemon -join -bootstrap ID_A@HOST_A:4001 -expect-network TAG \
      -store ~/silt-node -capacity 20G -listen 0.0.0.0:4001 -advertise THEIR_ADDRESS:4001
    ```

Becoming a fully bonded validator takes up to about two days with the default rules. Storing, publishing and fetching don't
wait for it. The full guide is [NETWORKS.md](../NETWORKS.md).

When you're done, follow [FEEDBACK.md](FEEDBACK.md).

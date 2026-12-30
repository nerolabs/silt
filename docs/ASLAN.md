# Aslan: the layer above silt

**silt is the content layer. An Aslan is the human layer built on top of it.**

silt stores encrypted bytes and finds them again by their hash. It doesn't know what a file is called,
what it is about, or whether it is a film or a spreadsheet. People don't look for hashes. They look for a film, a photo or
a court record. Something has to connect the two, and silt leaves that job to others on purpose.

We call anything that does it an **Aslan**: any catalog, application or service that maps things people
care about to silt links. silt depends on Aslans for its use. Without one, all you can do is
pass links to each other by hand.

| | silt: the content layer | An Aslan: the human layer |
|---|---|---|
| Knows | Hashes, sizes, and which nodes hold the pieces | Names, descriptions, pictures, licences, who the audience is |
| Answers | "Is this data still here?" | "What is there, and which one do I want?" |
| Holds | Encrypted pieces | A list: this name, that silt link |
| Decides | Nothing about content | What to publish, what to show, and to whom |
| How many | One program, many networks | As many as people build, for any purpose |

## The example: flixz

[flixz.com](https://flixz.com) is the first Aslan, and the one we use to demonstrate silt. It is a catalog of films.

1. You choose *Nosferatu* from its shelves. The title, poster, description and licence are all flixz's.
2. flixz looks up *Nosferatu* in its own list and finds silt links, one for each quality.
3. flixz asks a silt node for the data behind a link. The node collects the encrypted pieces from the network,
   checks them, and decrypts the part you are watching.
4. flixz plays it in your browser.

Nothing in the pieces tells a node that they belong to a film. If flixz disappeared, its films would still be
on the network, and nobody could find or open them without the links. If the network disappeared, flixz would be a list of titles.

"flixz" can mean two things, so we keep them apart: **flixz** is the catalog, and **the flixz network** is the silt
network underneath it. See [FLIXZ-NETWORK.md](FLIXZ-NETWORK.md).

## The boundary

The two layers meet at one point, the **silt link**: `silt:v1:ROOT:KEY`, followed by the network's tag.

- **An Aslan depends only on links.** It needs no knowledge of chunks, pieces, blocks or validators.
- **silt knows nothing of Aslans.** They don't register with it, and it can't list them.
- **They don't belong to each other.** One network can carry many Aslans, and one Aslan can use several networks. Two Aslans can
  describe the same file differently.

This is a founding rule, number 6 in [TENETS.md](TENETS.md): the core carries zero meaning, forever. A change that
teaches silt what a file is will be refused.

## What makes something an Aslan

It does three things:

1. **Keeps the map.** It records which name, search or place leads to which silt links.
2. **Hands over the link.** A silt node does the fetching, checking and decrypting.
3. **Answers for the content.** What to publish, licences, credits, complaints and removals are its
   decisions. silt can't make them, because it can't tell what anything is. This doesn't lift the duties of
   people who run nodes: see [OPERATING.md](OPERATING.md).

Everything else is up to you: the data, the design, the language, whether it is a website or an app, open or private. A family
photo album, a library catalog, a dataset index and a music player would share no code, only links.

## Before you build one

- **An Aslan sees more than silt does.** It holds the links, so it can read every file it lists. If it fetches for its visitors, as
  flixz does, it can also see who asks for what. silt's privacy claims stop at the link.
- **A link can't be taken back.** To give someone a link is to give them the file.
- **A listing isn't storage.** A file lasts while enough of its pieces do.
  [Run a caretaker](https://silthq.com/docs/caretaking) for what you list.
- **You need a network that takes your files.** Only AE Laboratories publishes on the flixz network, so
  [create your own](NETWORKS.md).

The smallest possible one is a text file. [Build it in five minutes](https://silthq.com/docs/aslan#build).

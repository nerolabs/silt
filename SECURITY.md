# Security policy

silt is experimental, unaudited 0.x software. Its three central claims — that a publish cannot be
linked, above the network layer, to the identity that makes it, that removal is real but never global or by identity,
and that standing cannot be farmed at a discount — are claims under test, stated in
[`ADVERSARY.md`](ADVERSARY.md). Breaking one is the most useful thing you can do for this project.

## Reporting a vulnerability

Report privately first, in either of two ways:

- On this repository's **Security** tab, choose **Report a vulnerability** (GitHub private
  vulnerability reporting).
- Write to **security@silthq.com**.

Do not open a public issue or pull request for a vulnerability or a working break of a claim.

Include what you did, what you expected, what happened, and how to reproduce it. A failing Go test
is the best reproduction; the repository's own adversarial tests show the shape.

## What to expect

- An acknowledgement within 7 days.
- A fix, or a reasoned reply, as soon as the work allows. We aim to publish within 90 days of your
  report, and sooner once a fix ships. We will agree the timing with you.
- Credit in the fix and the release notes, unless you ask not to be named.

There is no bug bounty.

## Scope

- The three claims in `ADVERSARY.md`, attacked any way you can construct.
- The `silt` node, daemon, CLI and web UI in this repository.

Supported versions: the latest release, and `main`. The test network that stores the films of
flixz.com runs an older build; report a problem you find there too.

Out of scope: denial of service by volume alone, attacks that need control of the victim's
machine, and findings in third-party dependencies without a path through silt (report those
upstream).

## Safe harbour

If you act in good faith and follow this policy, we consider your research authorised, and we will not take or support legal
action against you for it. That covers your own nodes, a local test network, and AE Laboratories' test networks within
the rules below. It can't cover other people's nodes: only their operators can give you permission. If in doubt, ask first through the
private report.

A network you start yourself is the place to attack silt: you control every node, so you can
attack consensus, bonds and takedowns as hard as you like. See
[`docs/NETWORKS.md`](docs/NETWORKS.md).

AE Laboratories runs a public test network for flixz.com, and plans to replace it with the one in
[`docs/FLIXZ-NETWORK.md`](docs/FLIXZ-NETWORK.md). The same rules cover both. This testing is welcome:

- joining it, fetching from it and serving what you fetched;
- reading its chain and checking every claim you can from what it sends you;
- sending malformed or unexpected messages to AE Laboratories' nodes, at no more than 10 a second in all.

On these networks, do not:

- flood it or degrade it for other people (denial of service);
- try to store, publish or link illegal or harmful content;
- try to identify or track other people who join it;
- test a node that someone else runs.

These are off limits everywhere: the websites silthq.com and flixz.com, AE Laboratories' cloud, email and
GitHub accounts, logging in to its servers (SSH included), and tricking or pressuring people. If you come across a way in, stop
and report it.

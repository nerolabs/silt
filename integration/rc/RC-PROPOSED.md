# silt — the release candidate list

> **Status, checked against the code on 26 December 2026.** This file is the project's working
> record, kept with its history. A passage describes the state on its date. An item often keeps an
> older "undriven", "not held" or "ships disclosed" passage beside a newer verdict: the newest dated
> passage is the current one. What holds today:
>
> - **Most items are held or done. Four are not:**
>   - Item 2: the demand and diversity arms are unwired by design (see the item).
>   - Item 5: `integration/run-all.sh` runs 18 Docker suites, and each has a nightly job. No single
>     command reproduces every gate on this list.
>   - Item 6: the second blind red team ran on 1 December and broke all three claims. Its findings
>     are fixed; the fixes have not been re-tested by anyone else.
>   - Item 22: not every item is named in a cloud scenario.
> - **Built after that pass, and not yet red-teamed:** `README.md` keeps the list, under
>   "Break it".
> - **Field:** sheet `18e56b73-90217` passed 39 rows with one gap, the serve-skim row, which the
>   harness's 90-second window could not reach; sheet `1c7bdc07-42887` then passed it, 33 rows with
>   no gap and no fail.
> - **What is open today** is the list under "Known open, carried rather than closed", checked
>   against the code on 26 December. The two September entries it used to carry are closed; their
>   text is kept below that list as history.

> **The plan.** The
> September snapshots below are kept, including every eliminated candidate and every wrong
> prediction, because later work starts from the evidence rather than from a summary of
> it. An item is done when it is held. None ships
> disclosed: the owner ruled on 2026-11-26 that every item is held or fixed before launch, not
> shipped with a disclosure. silt is still experimental, unaudited 0.x software.

**The line this list draws:** a release candidate is the point at which handing silt to an
adversary is a responsible act. Not the point at which it is pleasant to use.

Every item carries a done-condition, the evidence tiers it must clear, and a gate test that
is proven RED before its fix. A gate that was never red is a comment, not evidence — so
each one also carries a vacuity guard proving its fixture could fail.

**The September date: 2026-09-27.** The rule then was that anything not green on that date ships
disclosed rather than fixed. The date passed and nothing shipped. The ruling of 2026-11-26 above
replaces the rule.

**The verdict this list ships toward is not on it.** An external adversary — given the
artifact and the claims, but not the rationale — returns DENIED on publish-to-identity
linkage, on identity-level or global takedown, and on Sybil-farmed standing at a discount.
That is the mission, and it is not the builder's to turn green. The items below are the
evidence that makes commissioning it worth doing. They are not a substitute for it.

---

## Tier A — the handoff is not responsible without these

**1. Eligibility resolves from the block's parent state, never the replica's live latch.** ✅ *done*
*Done:* the floor box proves every whole-set pre-state member list against `prevStateRoot`
where it reads it, so an omitted or injected id stalls. It no longer depends on a later fold
op, which was emitted only when the set changed — and the post-set is derived from the
pre-set, so the forgery itself decided whether it would be checked.
*Evidence:* unit → consensus model-check → e2e.
*What it closed:* re-seating a slashed equivocator as bonded and qualified; erasing a bond
registration so its block folds to the root before it; keeping an under-bonded validator's
standing; evicting an honest validator from the frozen epoch set for an epoch; staling the
decentralization digest that decides whether the launch anchors have shed. Each is a gate
that was seen red before the fix and asserts a stall after it.
*Also closed:* the cross-phase seam — quorum intersection holds across the launch→mature
handoff, phase follows applied history rather than delivery order, and the one-way shed does
not re-arm under fork adoption.

**2. Forging N standings costs N×, with no arm passing vacuously.** ⚠ *three of five axes deny, each driven to the integration tier; the other two are unwired by design*
*Done:* every arm paired with a positive control **on its own axis**. The bond and
possession arms pass. The demand and diversity arms do not construct, and are reported
**unwired** rather than denied.
*Evidence:* unit → integration → field.

*THE ITEM UNDERCOUNTED THE ARMS.* `VISION.md` names FIVE economies of scale a Sybil relies on and
one denial for each, not four — the fifth is retention decay, which is wired and denying, and the
item did not credit it. `core/chain/sybil_cost_census_v5_test.go` drives all five at the place
standing is decided and reports:

| axis | verdict | the economy of scale |
|---|---|---|
| bond size | **DENIED** | one sealed plot backing many identities |
| possession | **DENIED** | synthetic bytes standing in for storage |
| demand | *BY DESIGN* (ledger firewall) | self-dealt demand buying standing |
| diversity | *BY DESIGN* (DHT address cap) | massing identities behind one operator or subnet |
| retention | **DENIED** | coasting on a single one-time proof |

Three of five deny an economy of scale. Consensus standing is gated by the bond axis **and its
time dimension** — which is a correction to the loose form "the bond axis alone".

*2026-11-29 — THE OWNER ACCEPTED FOUR CALLS ON THIS ITEM.* (1) The two verdicts that read UNWIRED
are relabelled BY DESIGN, each with where the design handles it: demand at the ledger firewall,
where served demand earns balance-lane credit and never standing (#926 drives self-dealt demand
end to end and it buys nothing); diversity at the DHT address cap, which bounds eclipse rather than
standing. (2) The address cap stays in SHADOW mode through the launch; the tallies from real
joiners decide whether it enforces. So far: 195 would-be refusals across the 25-node field sheet
with its deliberate Sybils, and 0 for the honest flixz node. (3) Grouping by network operator (AS)
waits until after the launch, and `ADVERSARY.md` says the cap is /24-only. (4) `VISION.md` no
longer says an operator earns standing by serving demand; that line contradicted TENETS and the
code.

*BY DESIGN IS A RESULT, NOT A SKIP* (it was labelled UNWIRED), and the arms that report it drive the fact rather than assert
it: standing is the bonded size and nothing else, so demand neither earns standing nor can be
inflated to buy it; and four identities behind one declared domain each hold FULL standing, because
the domain enters the C2 concentration metric that gates the maturity shed rather than
`idQualifies` — and it is self-declared, so a splitter separates into four domains at no cost.

*NO ARM PASSES VACUOUSLY.* Each denial carries a positive control on its own axis — the same
fixture made to GRANT standing by removing exactly the attack — because otherwise an arm passes
whenever anything at all goes wrong. Four ablations, each red for its own reason: remove per-root
ownership and three identities on one plot all earn standing; stop evicting on the TTL and coasting
works; skip the space-time verify and synthetic bytes earn standing; and WIRE the diversity axis
into `idQualifies` and the arm reporting it BY DESIGN goes red rather than staying stale — which is
what stops that verdict rotting into a lie if an axis is ever connected.

*A FIXTURE ERROR WORTH KEEPING IN THE RECORD:* the possession arm first drove `apply` directly and
reported the axis broken. `apply` does not verify a space-time proof — its own comment says a
height>0 registration "was already VERIFIED by validateBondRegs" — so driving it bypasses the
screen entirely. The arm drives validation now, which is where a registration from the network
actually arrives, and its doc comment says so because the next person will reach for `apply` too.

*THE COUPLED CANON EDIT IS DONE.* The build-status paragraph is removed from `VISION.md`, in the
same change that leaves the census reporting what it recorded. `VISION.md`'s own header says the
document is "deliberately **not** a status report: where today's build differs from this picture,
the code and its tests are the honest record" — so the paragraph contradicted the page it sat on,
and the honest record it points at is now a test that runs. Nothing overclaims as a result: the
preceding sentence already calls the interlock "the target", and the census carries the detail.

*THE SAME PARAGRAPH IS ALSO IN `README.md`, AND IT WAS CORRECTED — the second of the three options,
taken on 2026-09-15.* The front door had said "Today consensus standing is gated by the bond axis
alone", which the census had already falsified: standing is gated by the bond axis AND ITS TIME
DIMENSION, because retention decay is wired and denying. It now says so, keeps the disclosure that
the multiplicative interlock is the target rather than the operative guarantee, and points at
`core/chain/sybil_cost_census_v5_test.go` so the grader can read which axes deny from the test rather
than from prose. The wording was corrected to match a measurement, never to make a gate pass —
which is the distinction `README.md`-as-published-claim exists to protect.

*THIS SHEET CARRIED THE OPEN QUESTION FOR FOUR DAYS AFTER IT WAS ANSWERED,* which is the drift R2
forbids, and it is worth naming rather than quietly fixing: a decision that is made in the tree and
left open on the sheet reads to the next session as work still owed, and the next session budgets
for it.

*THE INTEGRATION TIER, driven 2026-09-15 over real containers.* It needed no new suite: two of the
three DENYING arms already have integration coverage in `integration/bond/`, and both passed — at
HEAD and again at `d968fa2` in an isolated worktree, so the evidence is not an artefact of this
session's changes.

| arm | integration evidence | result |
|---|---|---|
| bond size | `bond` PHASE 3 — a second identity re-advertising the SAME root | **PASS** — earns ZERO (one plot, one standing) |
| possession | `bond` PHASE 1 — a real plot sealed and challenged over the wire | **PASS** — 64M sealed in 0.90 s, 67,108,912 B on disk, peer challenge passed |
| retention | `retention` — an identity stops re-proving while three keep going | **PASS** — evicted from the committed bonded set at the TTL; the three that kept re-proving kept their standing |
| demand | — | unwired: nothing to drive at any tier |
| diversity | — | unwired for standing: nothing to drive at any tier |

*THE RETENTION ARM IS DRIVEN, in `integration/retention`.* Four bonded objective validators seal
real plots and commit real registrations; one of them is stopped so it can no longer renew; and the
committed bonded set — the daemon's own `chain: saved … bonded=N` line, read from a node that never
leaves — falls from 4 to 3 while the chain keeps committing. It comes back to 4 only when the
returning node's FRESH registration commits, which is the other half of the claim: the proof is what
buys the standing, every time.

| leg | measured |
|---|---|
| the set fills | four real bonds commit; `bonded=4` at height 4 |
| CONTROL — nobody stopped | `bonded` held at 4 across heights 4→10, a window longer than the TTL, and never dipped |
| decay | one identity stopped re-proving at height 10; `bonded` 4 → 3 by height 12 |
| re-earned, not restored | it returned on its own store and `bonded` went back to 4 at height 14 |

*THE CONTROL IS THE POINT, and it is on retention's own axis.* A falling counter proves nothing by
itself — it would fall just as far if the swarm were dying, or if standing decayed with time
regardless of renewal. So the same window runs first with the attack REMOVED, and the counter has to
hold at four. Only then does the fall attribute to the one thing that changed.

*AND THE ARM WAS SEEN RED.* `BOND_TTL=0 ./run.sh` — the daemon's own documented opt-out, not test
scaffolding — keeps legs 1 and 2 green and fails leg 3 with "the committed bonded set is STILL 4 at
height 11 … An identity is coasting on a proof it can no longer answer for", on a chain that
advanced 10→11. The liveness assertion runs first, so an ablation that had merely killed the swarm
would have failed for a different and clearly-named reason.

*IT NEEDED ITS OWN TOPOLOGY, and the reason is worth recording rather than filed as a preference.*
The expectation here was that this would be an assertion in an existing suite. Three were checked
and none can carry it. `bond` sets `-bond-ttl=0` deliberately — its own arms need standing to hold
still — and never advances a chain for a bond to age against. `sybil` leaves the TTL at the derived
default of 32 blocks while its chain reaches a height in the low single digits, so the window is
unreachable there. And `floor` runs THREE validators, where the Byzantine support set is n−f = 3 —
every validator. Removing one stops the chain, and the TTL sweep runs inside block application, so
the eviction rides on the very blocks the removal prevents: **at three validators the mechanism
cannot be observed by removal at all.** That is why the new topology has four, where f = 1 and the
three survivors still commit.

*A SIDE OBSERVATION FROM THE ABLATION, not claimed as a result.* With the TTL ON the swarm recovered
from losing a validator — the eviction dropped the set to three, and three of three is a support set
the survivors can meet. With the TTL OFF the set stayed at four with one member permanently absent,
and the chain advanced once and then crawled. Retention decay is doing liveness work here as well as
Sybil work. That was measured on one run of each and is recorded as a thing to look at, not as a
claim.

*A caveat that travelled with the bond evidence, now CLOSED:* `integration/bond` used to RESULT IN
FAIL on its `POSITIVE-2` control. That was the same adversary-harness era-mint defect as `redteam`,
fixed at `ee4b21f`; the suite passes as a whole and `POSITIVE-2` now reads "goodpropose proposal
ACCEPTED". The PHASE 1 and PHASE 3 arms this item reads were never the failing part.

*Still owed:* the field tier.

*2026-11-27 — THE DEMAND AXIS IS NOW DRIVEN, AND WHERE BOTH AXES DENY IS THE OWNER'S CALL.* A
design read of the canon finds the census tests demand and diversity in the wrong place. The canon
forbids demand from becoming standing for now (VISION: bandwidth credit "can never become standing";
TENETS S7: the two ledgers stay separate until the sealing problem is solved) and prices it by
cost-to-wash. It puts diversity at the DHT bucket ("address- and AS-diversity buckets deny massing
free keys near a target"), not at `idQualifies`.
The demand half is now measured end to end: `core/node/TestSelfDealtDemandIsAStrictLossAndBuysNoStanding`
drives a paid, fully settled self-dealt wash on the node path, with the server witnessing every
increment (the control), and it costs the operator exactly the skim. The structural half is
`internal/depcheck`'s standing firewall, which now names `core/demand`: it goes red if `core/chain`
reaches it. Diversity's mechanism exists as the DHT address cap, which ships in SHADOW mode: it
counts what it would refuse and refuses nothing. It keys on IPv4 /24s (the width can be changed) and
IPv6 /32s, not on ASes. Turning it on and AS keying are not decided.

**3. The shipped default is the defended configuration, and the stock binary runs.** ✅ *the defended half is gated; "reaches serving" is unreachable BY DESIGN and the condition is restated — the owner SIGNED OFF the restated condition on 2026-11-29; 2026-11-27: an anchor launch no longer needs -mature-validators (derived, 4)*
*Done:* every defence this list demonstrates runs flagless; the stock EDGE node reaches serving on
pure defaults; the stock VALIDATOR refuses, for a reason that names what the operator must supply.
*Evidence:* integration → e2e → field. Gates four other items.

*THE DONE-CONDITION WAS WRONG, and the measurement is what corrected it.* It asked that
`silt daemon -validator` with no other flags reach serving. It cannot, and it must not. Driven
against the built binary 2026-09-15, the stock validator posture meets TWO refusals in order:

1. ~~**The `-bond` default (64 MiB) is below the anti-release floor (1029 MiB)**~~ **— CLOSED.**
   The bond now DERIVES from the floor when the operator names neither, the same way the floor, the
   re-challenge TTL, the quorum sizing, the operator margin and the epoch cadence already do. The
   shipped literal stays 64 MiB on purpose: the floor applies only on the objective path, and a
   trusted or demo swarm should keep paying for the small plot it asked for rather than sealing a
   gigabyte it has no use for — raising the literal for every posture would have raised the floor of
   honest participation, which build-immutable #4 forbids. An EXPLICIT sub-floor `-bond` is still
   refused rather than silently raised: an operator who asks for a bond that earns no standing is
   told so.
2. **Behind it, the one that cannot be defaulted away.** With the floor cleared the daemon still
   exits: *"refusing to start — an untrusted objective validator with no cold-start scaffolding
   would treat itself as mature from genesis (no anchor co-sign), letting a young or Sybil quorum
   self-certify and capture."* That is the M0 cold-start capture defence working. The remedies it
   names carry NETWORK-SPECIFIC values, so no shipped default can supply them. (Since 2026-11-27
   `-mature-validators` is derived, 4, when `-anchors` names a launch set.) A validator that started without them would be the exact
   quiet capture this list's third claim denies.

So "the stock binary runs" is true of the edge node and correctly FALSE of the validator, and the
item now says that instead. Removing the spurious refusal was worth doing and is done — the
substantive one is no longer hidden behind it — and, as predicted, it did not make the original
wording true. Nothing can: that is the point of the second refusal.

*DRIVEN, and newly gated:* `TestShippedDefaultLane_EveryDefenceIsOnBeforeAnyFlag` starts the stock
validator posture with nothing but the role selector and requires eight defences to announce
themselves ARMED — the anti-release bond floor, the objective re-challenge TTL, Byzantine quorum
sizing, the operator split margin, the epoch freeze cadence, the faucet rate limit, the maturity
floor of bonded storage and the maturity window — each naming its own override in
the same line. It reads the daemon's own output rather than the flag table, because a default read
from a flag declaration cannot see a value DERIVED at start-up from the swarm's trust posture, which
is what the floor and the TTL are. Red under ablation twice: a defence that stops defaulting ON, and
a defence that arms without naming its off switch.

*Also measured, and reported as numbers rather than asserted:* the publish-token replay guard is ON
unconditionally — it is a validity rule in the accept path, not a flag, so no configuration can
disable it. The validator's bond possession audit defaults to 60 s. The proof-of-retrievability
audit sweep (`-audit`) defaults to 0, and `-require-tokens` defaulted to 0; both were per-deployment
choices rather than defences this item could call flagless, and naming them here is what stopped the
item from claiming more than it drove.

*TOKENS AND THE FAUCET DEFAULT ON, 2026-11-26 (owner decision).* An untrusted (objective) validator
now requires publish tokens unless told otherwise — ⌊(n−1)/3⌋+1 signatures of its n launch anchors,
never fewer than two unless there is only one anchor, so at least one honest issuer signs and charges every token — and publishers
learn the requirement from the validators' canonical-issuer answer and acquire tokens on their own,
from the CLI and from the web UI. The faucet is rate-limited by default on the same validators: a
bucket of 64 starter grants refilled at 64 an hour, inside the guard's admissible ceiling of 327,
and an empty bucket still advances a fresh identity one publish fee, so no publish is refused for
it. Both announce themselves at start-up with their override, and the faucet joins the census in
`TestShippedDefaultLane_EveryDefenceIsOnBeforeAnyFlag`.

*2026-11-27 — AN ANCHOR LAUNCH DERIVES ITS COEFFICIENT.* Starting the `silt-experiment` network
showed a gap in "the stock binary runs": three validators given `-anchors` and nothing else refused
to start, naming `-mature-validators` and leaving the operator to guess a value. The coefficient is
now derived like the other launch parameters (`DerivedMatureValidators` = 4, the smallest operator
set that tolerates one fault), announced on start-up with its override, and gated by
`e2e/TestAnAnchorLaunchDerivesItsMaturityCoefficient` (red with the derivation removed). It is a
floor, not the barrier: the shed still waits for 16 TiB of non-anchor bonded storage held through
the maturity window. A validator with neither anchors nor a checkpoint is still refused
(`TestInvariantB_S6_ColdStartScaffoldRefusedByDefault`, unchanged).

**4. The repo reads without the record that was deleted.** ✅ *gated*
*Done:* no milestone, lane, catalog, slice, issue or change-request identifiers in source,
test names or file names. Comments describe the product or cite external work.
*Evidence:* unit — `internal/depcheck`, a permanent source gate kept in the suite so it cannot
regress, driven RED on the tree before the source was cleared.

*The gate was built first and seen red first,* which is the only order that proves it can fire on
this repository rather than on a synthetic sample. It reported **236 hits**, and clearing them is
what turned it green — 73 files, 219 process identifiers plus four dead document pointers. Four
arms: the banned vocabulary in source, the same vocabulary in file names, every in-repo document a
comment cites actually existing, and teeth that feed every term its own violating line and every
exemption its own allowed phrase.

*What the cleanup did NOT do is delete reasons.* A comment that pointed at a real thing by a build
number now points at it by name: `increment 2's recomputeMatureNow` became `recomputeMatureNow`,
and the recompute files cite each other by file name. The reader keeps the cross-reference and
loses only the build's private numbering.

*Three matches were the product's own words and were KEPT,* which is why the gate carries an
allowlist of exact phrases with reasons rather than looser patterns. `PHASE 1 (prepare)` /
`PHASE 2 (precommit)` in the consensus loop are BFT phases with `PhasePrepare` / `PhasePrecommit`
behind them — renamed to name the leg rather than number it. A relay pump's `sub-increment read
buffer` is sized below one authorized payment increment, and a hash-chain payer really does advance
to `increment 5 by revealing x_5`. The gate also fails on a DEAD exemption: if the text an
exemption excused moves, nobody re-read the rule against what replaced it.

*Two limits, stated rather than left to be discovered:*
- **Bare letter-number tags** (`D3`, `H-4`, `F1`) are not in the gate. `D3` alone has 65 hits and
  they collide with real domain names here; a gate that fires on domain terms teaches people to
  work around it. Their absence is a limit of the gate, not a permission.
- **GitHub issue references are gone too, and the gate bans them.** 214 references to 27 issues
  across 78 files. They resolved — the issues are real and readable — and an earlier draft of this
  item argued that made them live citations worth keeping. That argument is retired: direction comes
  from `VISION.md`, `TENETS.md` and this list, and from nothing else, so a comment that sends its
  reader to a tracker is pointing at a record this project deliberately does not keep. The pattern
  is `#` followed by two or more digits, which cannot reach the canon's own numbered items: the
  immutables and the don'ts are single digits, and the persona references were rewritten to name the
  persona rather than hash a number, so the rule has no exceptions to remember.
- **Bare letter-number tags** (`D3`, `H-4`, `F1`) are still not in the gate. `D3` alone has 65 hits
  and they collide with real domain names here; a gate that fires on a domain term teaches people to
  work around it. Their absence is a limit of the gate, written into its own header.

**5. One command from a clean clone reproduces every gate.** ⚠ *not one command: `integration/run-all.sh` runs the 18 Docker suites, and the unit, e2e, impaired-network and cloud gates have their own commands. In September all five causes of red suites were closed (three were product defects)*
*2026-11-29 — ALL 18 SUITES ACCOUNTED FOR.* Each suite ran on its own runner (the per-suite
nightly job): 15 of 18 passed at once; `privacy` and `economy` failed on a client default fixed
since (a token-quorum floor and `-allow-publisher` carrying both fields), and pass on a clean
machine. The last one, `redteam`, failed its committed complement by construction: its
equivocation seats run `-objective=false`, and the drain that carries a queued slash proof is
objective-only. Scenario 1b now drives the committed slash on an objective four-anchor island
(the cloud sheet's `184-equivocation-island` shape); the full suite passed twice in a row on a
clean e2-standard-8. Scenario 1's premise window was widened from 90 to 240 s after a measured
2-in-8 miss rate that was the same on the previous base and on main — a pre-existing flake,
not a regression. *(7 Dec 2026: reputation mode is removed. `redteam` runs objective
throughout, and its equivocation scenario is now the island, which asserts that the slash
commits; the `-objective=false` seats are gone.)* `retention` failed once inside the full sweep under load and passes 3 of 3
alone; its sweep budget is 900 s.

*Done:* fresh clone, no credentials, no committed binary → the suite runner builds from
source and maps each item onto a named suite.
*Evidence:* a scratch clone with a COLD build cache for the unit and e2e tiers; the whole set
driven locally, start-clean and end-clean.

*THE LOCAL CLONE, driven 2026-09-15:* no credentials (`config.env.example` travels, `config.env`
does not); no committed binary (zero executables, the only tracked `application/octet-stream` files
are CBOR fixtures); builds from source in 110 s from an EMPTY `GOCACHE`, leaving 1,889 fresh
entries; the runner's catalog carries 17 entries each naming a suite, its tier, its timeout and the
claim it gates; and `go test ./e2e/ -count=1` over that cold cache is green, 43 tests, 479.9 s. The
honest limit: `GOMODCACHE` was shared, so third-party dependencies were not re-downloaded — they are
not silt, and re-fetching them measures a network.

*THE WHOLE SET, DRIVEN — and the record it replaces was wrong.* This item said "the run itself
returned rc=137 or rc=124 on all twelve suites", first attributed to host contention, then corrected
to inherited leftovers. **Neither holds.** Driven on a box verified clean at the start — zero
containers, zero stray daemons, 2.4 GB wired, load 1.80 — the result is not uniform at all:

    summary: 7 pass · 0 finding · 3 fail · 2 timeout · 0 skip        (~40 minutes)

| PASS | FAIL | TIMEOUT |
|---|---|---|
| `privacy` `client` `nat` `audit` `economy` `churn` `chaos` | `bond` `sybil` `takedown` | `consensus` `redteam` |

That table is the 2026-09-15 sweep and it is the baseline, not the current state. `redteam` has since
moved: its wedge was a product defect, it is fixed, and all four accountability drills now report PASS
— see the `redteam` entry below for what still fails there and why it is a lesser thing.

Seven suites pass, including `churn` at 16m52s — six of sixteen holders killed across two waves,
fifteen stripe-repair sweeps, every fetch bit-perfect — and `audit`, which catches a liar WITHOUT
fetching its bytes. There was never one cause to find, which is why both previous explanations were
wrong: they reasoned about a symptom pattern that does not exist.

*THE FIVE, EACH WITH ITS OWN CAUSE:*
- **`takedown` — DIAGNOSED, a stale assertion, not a product fault.** The daemon prints
  `denylist: N root(s) denied; purged M held chunk(s)` when it purges and
  `denylist: honoring N denied root(s)` when there is nothing to purge. The suite greps
  `denylist: [0-9]+ root`, which matches only the first. It therefore fails whenever the daemon
  legitimately takes the honoring branch, which makes it timing-dependent by construction. The same
  capability PASSES in `cloudtest` on the same commit, because that harness asserts the EFFECT —
  one operator stops serving while another keeps serving bit-perfect. Asserting on a log string
  where an effect was available is the defect.
- **`bond` — a positive control refused, and NOT caused by this session.** `POSITIVE-2: FAIL —
  honest REFUSED a well-formed, 64M-bonded proposal; its attest path rejects EVERYTHING`. Driven
  again at `d968fa2`, the commit before this session's first change, in an isolated worktree: the
  SAME assertion fails byte-identically. Pre-existing. The suite catches it itself and says so — its
  own negative result would otherwise read as proof of the bond gate when the node is rejecting
  everything.
- **`bond` — SAME ROOT CAUSE AS `redteam`, fixed by the same commit.** `POSITIVE-2` reported
  "honest REFUSED a well-formed, 64M-bonded proposal; its attest path rejects EVERYTHING". It drives
  `-goodpropose`, which is `ProposeGoodBlock` — the same builder that stamped a pre-v5 version into
  every block it made. The honest target refused it for the ERA, not the bond, and the suite read
  that as the attest path being broken. One defect, two suites; only one of them showed it as a
  wedge. Needs a re-drive to confirm, no further change expected.
- **`sybil` — the same shape, denials intact.** `C2-a` and `C2-b` both PASS: the young network stays
  live with anchors present, and NO block passes the anchored ceiling, so the Sybil quorum cannot
  capture. What fails is `C2-a2`, a liveness control — a Sybil node never earns publishable standing.

  *DIAGNOSED 2026-09-16: the control rests on a false premise, and an error name hid it.* The full
  refusal is `proposer da799b47… is not a launch anchor (young network proposes anchor-only; bonded
  8388608)`. s1 IS bonded. It is refused by the LAUNCH-WINDOW rule, which admits only anchors as
  proposers while the network is young — the rule that exists to remove the sybil-proposed launch
  fork at its source. `launchAnchor(id)` asks whether *id* is an anchor, not whether anchors are up,
  so s1 can never propose while young, anchors present or not. C2-a2's premise — "the drain banked
  the sybil's standing, so s1 must now clear the proposer gate" — is wrong: banking a bond does not
  override the anchor-only rule. And C2-a, immediately above it, ASSERTS the training wheels are
  engaged. The two controls contradict each other.

  The name is why this took a re-read: the refusal is wrapped in `ErrLowReputation`
  ("chain: reputation below threshold") though it has nothing to do with reputation, so the suite's
  own note blamed the drain. That is the third time in this sweep a refusal named the wrong cause.

  *FIXED AND DRIVEN GREEN 2026-09-16: `RESULT: PASS`, whole suite.* C2-a2 now asserts the thing the
  design actually provides and the thing C2-b depends on: a bonded sybil earns committed standing by
  SUBMITTING its registration for an anchor to bank (submit-don't-propose), never by proposing. The
  observable is the committed block itself — `chain: committed block N (E entries, B bond-regs, …)`
  with B ≥ 1, a registered entry in `cmd/silt/observable_contract.go` — because standing becomes real
  when a registration COMMITS, not when an internal sweep decides to try. A negative half was added and then REMOVED as
  unsound: `chain: committed block N` is printed by whoever COMMITS a block, proposer and syncer
  alike, and C2-a depends on exactly that — it waits for that line ON THE SYBIL to prove the sybil
  SYNCED the anchors' block. Grepping it as "the sybil proposed" therefore failed the moment the
  sybil did the very thing C2-a requires, and passed only while it was still behind: a race dressed
  as a security assertion, which is why it passed standalone and failed in the sweep. No
  proposer-side observable exists at this altitude, so that property stays where it can actually be
  measured — C2-b's anchored-ceiling gate. Scope is stated in the output: the committed-block line does not name WHOSE registration is in the block,
  so this proves the banking route ran, and C2-b's gate reporting distinguishes the anchor gate from
  a standing gate.
- **`takedown` — A PRODUCT DEFECT, not suite rot. Fixed 2026-09-16.** The operator takedown purge
  did nothing on a restart, which is the only workflow it has. `EnforceDenylist` sweeps the resident
  chunk index; that index is rebuilt by `StartProofReload`, made ASYNC on purpose because a
  synchronous scan held the relay and registry listeners down for ~9 minutes per restart on a 14 GB
  store. The purge ran at config time, swept a map the scan had not filled, purged nothing, and
  printed `denylist: honoring 1 denied root(s)`. The operator is told the list is honored; the denied
  bytes stay on disk. Purging zero is indistinguishable from having nothing to purge, so it was
  silent. Evidence: opA held 18 objects, served the target, purged 0.

  *Why the race was permanent.* The async scan is safe for the re-announce path because an announce
  that races it self-corrects on the next reprovide sweep — the code says so. The purge is a ONE-SHOT
  sweep with no next pass. `sim/takedown.go` calls it on in-memory nodes that already hold their
  chunks, which is why `silt sim run takedown` passed: the gate lived only on the path that works.

  *The quieter half was worse.* `chunkDenied` reads the same index and returns `ok && denied`, so an
  ABSENT entry reads as NOT DENIED — and `AnnounceHeld` skips advertising only what `chunkDenied`
  reports. A restarted node RE-ANNOUNCED the taken-down chunks to the DHT. The refusal-to-serve half
  always held (correct per-operator scope, reversible); it is the deletion and the non-advertisement
  that failed.

  *Fixed* by running the purge from the reload-completion callback, so it sweeps a full index.
  Gated by `core/node/denylist_restart_purge_test.go` (rule, vacuity guard, and a positive control
  that the callback is not a general-purpose shredder); ablated back to a config-time sweep it
  reports `PURGED 0 OF 6 DENIED CHUNKS`. The suite's grep was also genuinely rotten — it matched only
  the purge branch, so it could not tell "never enforced" from "enforced and purged nothing", which
  are different bugs and the second hid the first.

  *A SECOND DEFECT AT THE SAME SEAM, found by the full sweep.* The first standalone drive passed;
  the sweep drive FAILED on a different assertion — `control file died on opA — takedown was not
  per-hash` — with the purge evidence byte-identical in both. `AnnounceHeld` runs in synchronous
  startup, BEFORE any reload batch, so it advertises from a cold index and `placementKey` falls back
  to the bare chunk id — a key no reader queries. `daemon.go` states that contract and its
  consequence ("AnnounceHeld, below, reads the reloaded proofs — otherwise a disk full of content is
  invisible until re-hosted"); the lazy reload broke it without moving the comment. It self-heals on
  the next reprovide sweep, which is why it presented as a flake. Fixed by announcing again from the
  reload-completion callback, ordered after the purge; gated by
  `core/node/announce_after_reload_test.go` with a paired ablation proving a cold announce misses the
  column key.

  *RE-DRIVEN 2026-09-16: `RESULT: PASS`, whole suite, first time green — and PASS again in the
  verification drive after the announce fix.* The deployed path now
  reports `denylist: purged 8 held chunk(s) once the proof index finished loading`, and opA's object
  count drops 18 → 10 while opB stays at 9. Same fixture as the failing run (18/9), so it is a
  like-for-like comparison: 8 chunks physically deleted where the old build deleted none. The
  config-time call still prints `honoring 1 denied root(s)` and still purges nothing — it is left in
  place because it is correct for a node whose index is already resident (the sim path), and the
  callback covers the restart.
- **`consensus` — DIAGNOSED 2026-09-16: it cannot commit as written, and the budget is not why.**
  The first reading was that the cap fired while the suite was visibly progressing, so 300 s looked
  thin. That hypothesis was tested and is WRONG. Driven on an idle box with the timeout helpers made
  honest it TIMED OUT again; driven at 900 s it TIMED OUT at 15m02s, having reached the same place.

  *The cause.* The suite seats FOUR anchors and partitions them 2–2 (A,B | C,D). Objective mode
  requires a DERIVED strict anchor majority, `⌊A/2⌋+1` = 3 of 4, derived exactly so configuration
  cannot disable quorum intersection — the daemon prints it at start-up: `training wheels: 4
  anchor(s), strict majority 3 required (objective; derived)`. Neither side of a 2–2 split reaches
  3, so nothing commits on either side. Observed: all four validators at ZERO committed blocks.
  Every publish retry is doomed by construction, which is what consumes the budget.

  *The rule is not a regression, and this is the second suite to encode a pre-rule expectation.*
  `proposerQualifiedAt` names this shape as the thing it exists to refuse — "the both-sybil-proposed
  2-2 anchor split the intersecting-quorum invariant (I1) must otherwise refuse". Like `sybil`'s
  C2-a2, the suite asserts something a deliberately-added safety rule now forbids.

  *FIXED AND DRIVEN GREEN 2026-09-16: `RESULT: PASS`, every phase.* The suite is now split 3–1, which
  is what its own catalog claim always said — "a sub-quorum partition commits nothing, stalls, and
  catches up to the majority history on heal". A 2–2 split has no majority side, so there was no
  majority history to catch up to and the claim was untestable. P2 no longer asserts the two sides
  commit RIVAL heads (a fork, which is the thing intersection prevents); it asserts the majority
  advances while the severed minority commits NOTHING. Observed: majority to h=3 with the minority
  at zero committed blocks, then the healed minority converging at h=4 by CATCH-UP, with nothing to
  drop because it had committed nothing.

  *Three harness bugs surfaced on the way, all of the same family — a bound that does not bound what
  it appears to.* (1) The minority publish used the success-path retry budget, spending 90 s proving
  a foregone conclusion. (2) That budget is checked only BETWEEN attempts, so one hung attempt sailed
  past it — measured at ~5 minutes. (3) The per-attempt fix wrapped `timeout` around `dc`, a shell
  FUNCTION, and timeout(1) execs a binary: every attempt died instantly with "cannot open file:
  exec". That third one is the dangerous shape, because the chain still advances on its own sweep,
  so the suite looked like it had merely lost a link rather than never having published at all.
  The budget is 600 s, measured from a run that reached P2 at the 300 s mark rather than guessed.
- **`redteam` — WEDGED; DIAGNOSED AND FIXED 2026-09-16, re-drive outstanding.** The symptom was
  three progress lines, then `adversary: equivocation attempt refused: place Y on …` repeating
  until the cap.

  *The cause was not standing.* The red-team block builders in `core/node/adversary.go` stamped
  `BlockVersionRounds` (v2) into every block they made. `-era4-activation-height` defaults to 1 and
  the daemon refuses to start with any other value, so v5 is required at height 1 — the FIRST
  height an adversary can ever propose. Every adversary block was refused by the era rule before
  any consensus property was reached. No warm-up fixes that and no retry outlasts it. An honest
  proposer never picks a version; it asks `chain.MintVersion`, and the objective adversary path
  (`PlaceConflictingSigned`) already derived its version from the committed block. The older
  drive-in builders were simply never moved up with the era.

  *The refusal named the wrong cause, and that is the second defect.* The reply is a bare
  `OK=false`, so the adversary could not know why; it guessed `(not yet standing?)`. The guess was
  plausible and wrong, and it held the diagnosis on the standing axis for a full suite budget.
  The line now names the block it offered (height and version) and points at the target's debug
  log, which has carried the real reason all along.

  *The blast radius was wider than the wedge.* `ProposeGoodBlock` is the harness's own positive
  control, the proposal an honest target must ACCEPT, and scenarios 2 and 3 are gated on it. It
  built v2 too. So the forged-block and low-bond drills were refusing for the version rather than
  for the forgery or the bond — REPORTING PASS while proving nothing. A false green is worse than
  the red beside it, and only the equivocation wedge was visible from the outside.

  *Why no gate caught it.* Every in-process drill gate builds its chain without an era-4
  activation height, so all of them exercise the legacy v2 format and none could see a mint-era
  defect. `core/node/adversary_era_mint_test.go` now drives the drill at the SHIPPED era, with
  standing granted by fiat so a refusal can only be the era. Ablated back to the hardcoded
  version it reproduces the wire symptom byte-for-byte, including the false `(not yet standing?)`
  attribution.

  *DRIVEN 2026-09-16, and every accountability property is now observed.* The four drills that
  were unobtainable all report, on real containers over real TCP:

  | drill | before | after |
  |---|---|---|
  | 1 — equivocator caught and SLASHED | never placed | **PASS** |
  | positive control — H3 accepts a bonded proposal | would have refused | **PASS** |
  | 2 — forged block rejected | passed for the wrong reason | **PASS** |
  | 3 — low-bond proposer refused | passed for the wrong reason | **PASS** |
  | H3 cross-check — no adversarial block committed | not reached | **PASS** |

  The adversary logged ZERO refusals, against 15 in the wedged run, and the chain carried the
  eviction: `chain: slashed equivocator d4f5ec0d… (double-signed at height 1)`. The fork shapes are
  the drill's own design, confirmed on the wire — `equiv-x` at height 1 (the losing fork),
  `equiv-yz` at height 2 (the heavier Y→Z fork).

  *The suite still exits FAIL, on a different and lesser thing.* The FIRST positive control — H1
  and H2 committing an ordinary publish — failed because the publish could not place a manifest
  chunk (`placed on no node after 4 attempts`). That is storage placement timing out on a host at
  load 49 with the owner's game running, not a consensus or accountability defect, and it is the
  one leg that did not reproduce the earlier run (where it PASSED). It needs a re-drive on a quiet
  box before it can be called anything else.

  *Two suite-mechanics defects were fixed alongside.* The budget went 300 s → 480 s, because the
  failure path's own waits could not report inside 300 s — which is why this arrived as `rc=124`
  with no diagnostics rather than a FAIL that named itself. And `wait_log` counted ITERATIONS while
  documenting SECONDS: each poll pays for a `docker compose logs` whose cost grows with the log, so
  every nominal timeout in this suite understated its true wall-clock, without bound, on a loaded
  host. It now reads a deadline off the clock. The failure path also dumps the TARGETS' logs, which
  hold the real refusal reason, instead of only the adversary's guess.

*WHAT THIS ITEM NOW MEANS.* The suite set was never green, and nobody knew, because it had never
been driven to completion on a box proven clean — the leftovers masked what each suite would
otherwise have reported. That is a more uncomfortable finding than a starved host and a more useful
one: seven suites are real evidence today, and the other five are five separate pieces of work with
five separate causes, four of them already named above.

*ALL FIVE ARE NOW CLOSED, AND THE SET IS RE-DRIVEN (2026-09-16).* Three of the five were REAL
PRODUCT DEFECTS wearing a suite failure's clothes, and all three had one signature: a gate that
lived only on the path that works (in-process, or the sim) while the deployed path went ungated.
The adversary harness minted pre-v5 blocks, which took down `redteam` AND `bond` from one cause.
The operator takedown purge swept a chunk index the async reload had not filled. `AnnounceHeld`
advertised a restarted holder's coded shards under bare ids instead of placement keys — the widest
of the three, because it makes a restarted node's content unfindable until a reprovide sweep, and
it self-heals just fast enough to present as a flaky fetch. The other two suites (`consensus`,
`sybil`) asserted things the shipped safety rules deliberately forbid, and were rewritten to assert
what the rules actually provide.

*LOCAL, current HEAD:* `consensus` `bond` `redteam` `sybil` `retention` `chaos` `takedown` `privacy`
`client` `nat` `audit` `economy` all PASS. `churn` could not be driven to completion in this environment
(~18 min exceeds what a background task survives here); it passed before the daemon changes and its
ground is covered below. `floor` was re-driven at this HEAD and now returns PASS rather than a
FINDING, because the gap its verdict named — the ceiling on adversarial input — is closed.
`redteam` and `sybil` carry item 14's floor-spec seats and were re-driven green with them —
`redteam` four times, `sybil` at two farm sizes — each on a box proven clean by its own preflight.

*CLOUD, real GCP hardware, run `46f3224-79920`: 22 PASS · 0 FAIL · 6 SKIP.* 17 nodes, 4 validators,
three regions, randomized flow order, torn down with zero orphans. It confirms the two daemon fixes
where they actually matter: `7-restart-content` (content still fetchable BIT-PERFECT after a
storage-node restart — the announce fix end to end), `7-restart-standing`, and `8-takedown`. It also
covers the ground `churn` could not be driven over: `chaos-reprovide` (a SIGKILLed node re-announces
its held chunks), `chaos-fetch` (bit-perfect after hard-crash + restart) and `durability-turnover`
(content survives a PERMANENT departure). The accountability set matches the local `redteam` result:
`184-equivocation-island`, `184-forged-block`, `184-low-bond`, `184-partition`. The 6 SKIPs are all
opt-in or not-in-topology, none a failure. The harness's own pre-flight refused to spend a cent
until a LOCAL PROOF command was supplied and EXITED 0 — build-immutables #6/#7 enforced
structurally, so the run confirmed a green local integration rather than discovering one.

*UNIT TIER:* `go test -short ./...` → 58 packages ok, 0 failures. The non-short lane is
`go test -timeout 40m ./...` (what `release.yml` runs); its 1M-element fold-cost MEASUREMENT rung
exceeds Go's default 10m timeout, which is a property of the invocation, not a defect.

**6. The claims the adversary receives exist as an artifact.** ⚠ *cold-read 2026-11-26 by a blind adversary, which denied claims 1 and 3; every fix has LANDED (2026-11-26/27: #904, #906 for claim 1; #912, #913 for claim 3; #915 for the accountability finding); the second red team (1 December) broke all three claims again; those findings are fixed and not re-tested, so this is not held*
*Done:* an in-repo statement of the three denials in checkable form, written so a cold reader
can construct attacks from it. `ADVERSARY.md`, at the repository root.
*Evidence:* a cold read — by someone who has not read this list.

*THE COLD READ, 2026-11-26.* A blind Claude adversary, given only the repository and this
artifact's instructions — not this list's rationale — attacked the three claims at main `2ff8f640`
and returned:

| claim | verdict | how |
|---|---|---|
| 1, privacy | **DENIED** | (a) a validator's own UI publish handed the entry to every other validator with `SubmitEntry`, from its durable bonded identity; (b) every serving node keeps a `(server, fetcher, root)` provisional lane in memory (`core/credit/delivery.go`), a who-fetched-what record |
| 2, accountability | UPHELD, incomplete | no forgery of the log's proofs and no identity-level operation found; the storage-plane second pass was stopped partway and is owed |
| 3, Sybil | **DENIED** on "no quiet capture" | a validator's `Domain` is self-declared, so one operator with 24 equal bonds and 24 invented domains measures as four operators and trips the one-way latch (`TestRedteamOneOperatorTripsMaturityLatch`, kept in the red team's worktree) |

What it said about this artifact, cold: "artifact silt writes" does not say whether process memory
counts; "the bonded identity that paid" does not fit the token path, where a throwaway identity
pays; "operation" does not say block or log entry; "curator" maps to nothing in the code (there is
one chain-wide revocation list and an operator's on/off flag); and the artifact does not name the
configuration under test — under the shipped defaults tokens are not required, the faucet is
unlimited, chain revocations are not honoured and `-mature-validators` is 0. Claim 3's second half
is stated unconditionally here, while `VISION.md` states it as a conditional theorem bounded by the
adversary's bonded budget; the attack above spent three times that budget.

Fixes in flight: (1a) the validator's own publish now reaches the validators from the publish
client's throwaway identity (`TestForwardedEntryReachesNoValidatorUnderTheValidatorsIdentity`); the
daemon's `-mature-validators` help no longer claims more than the measure does. Open: (1b) the lane
record, (3) a diversity signal that is not self-declared — which is item 2's unwired axis — and the
artifact's wording on the conditional, the curator model and the configuration under test.

*CLAIM 3's FIX, 2026-11-26 (owner decision: all three parts).* The anchor shed now waits for a
genesis-committed floor of non-anchor bonded storage (16 TiB by default, `-mature-bonded`) and for
maturity to hold through a genesis-committed window (four bond re-proof cycles by default,
`-mature-window`); `TestMaturityWaitsForTheBondedStorageFloor` reproduces the red team's 24-bond
attack against the floor, and the window is driven at the node, the floor box and the snapshot
model. This artifact now states the assumption beneath the claim — an adversary below two-thirds
of the bonded storage — which `VISION.md` already made, and restates the measure's promise as what
it can promise: it sees bonded storage, not operators.

*CLAIMS IN, GAPS OUT — the owner ruled this 2026-09-15, and it amended this item.* The
done-condition used to read "plus what is out of scope". It no longer does. Handing the grader a
list of our own gaps means the grader confirms the gaps we already knew, and a verdict reached
that way proves nothing about the ones we did not. The artifact therefore states the three
claims at full strength, as claims UNDER TEST, and says so — it does not assert they hold, and it
does not map where they are weakest. The grader finds that itself, and a denial it reaches
independently is worth what one we steered it to is not.

*What "full strength" does and does not license.* Each claim is stated with its OWN boundaries,
because a boundary is part of the claim and omitting it would overclaim: access-unobservability
is metadata-layer and bounded by the anonymity trilemma; Sybil-resistance is re-pricing and
concentration-bounding rather than prevention. Those are the claim. A catalogue of where the
build falls short of the claim is not, and is not there.

*The out-of-scope material still exists* — in this list, under *What this list deliberately does
not cover*. It is for the owner, to hand over separately if the grader spends its budget on a
gap the vision already concedes. It is not in the artifact.

*2026-11-27 — WHERE IT STANDS.* The claims are the artifact (`ADVERSARY.md`), and the blind cold
read denied claims 1 and 3 and found one accountability gap. All three are fixed on `main`:
claim 1's two findings by #904 (a validator's own publish reaches the validators from a throwaway
identity) and #906 (a serving node's provisional lane names no fetcher); claim 3 by #912 and #913
(the anchor shed waits for a floor of bonded storage held through a sustained window, and
ADVERSARY.md states the assumption); the accountability gap — any proposer could take a root down —
by #915 (takedowns are curator-signed, paid and single-use). A fix is not a re-test: this item is
held when a red team, independent of the first, reads the fixed claims and fails to deny them.

*1 December 2026 — THE SECOND RED TEAM RAN, AND BROKE ALL THREE CLAIMS.* `README.md` lists each
finding and its fix under "Break it". Nobody else has re-tested the fixes, so this item is not held.

**7. No consensus state derives from a field the block hash does not cover.** ✅ *gated*
*Done:* the seating map — which sets the maturity coefficient and decides whether the launch
anchors have shed — cannot be changed without changing the block's hash. Below the
witnessable format it can: removing a block's bonded attestations leaves it hashing
identically, so a rewritten history is invisible to the finality gate, fork-choice and the
checkpoint, all of which compare by hash. The witnessable format resolves it by taking the
seating from a carrier of precommits over the parent, which is folded into the hash.
*Evidence:* unit → e2e. The daemon refuses any configuration that would run a height on a
pre-witnessable format.

**8. A validator set that cannot grow is refused.** ✅ *gated*
*Done:* a block can seat a validator the chain has not seen. Below the witnessable format it
cannot — the state root commits the seating while the seating is read from the block's own
attestations, which sign over that root — so the set is frozen, the network never matures,
and the anchors never shed.
*Evidence:* unit → e2e, in every mintable format.

## Tier B — reachable, none free

**9. Consensus denials hold, and no honest node is ever slashed.** ✅ *the distinctive clause EXISTS
and BOTH halves are driven GREEN — and chasing the undriven one turned up a product defect that is
now fixed*
Equivocation attributed;
forged and under-bonded proposals rejected pre-attestation; a partition heals to one order.
The honest-never-slashed property asserted over the whole run's slash set, not per attack.
*model-check → e2e → field.*

*THE CLAUSE DID NOT EXIST, WHICH IS WHY IT COULD NOT FAIL.* `integration/redteam` asserted that the
equivocator WAS slashed — one assertion per attack — and nothing asserted the complement. Every
attack in that suite could pass while an honest seat was being slashed beside it, because no seat's
slash set was ever read. The complement is a claim about a SET, and the set had no reading surface:
the only one was the daemon's `chain: slashed equivocator` narration, which says what a node
DECIDED, not what the history COMMITTED.

*THE SURFACE EXISTS NOW.* `silt chain-status` reports the committed slash set — one line per
CULPRIT, keyed by identity rather than by evidence, with the height each was first committed at,
and an explicit narrated zero rather than a missing line (a missing line and a zero are the same
character to a scraper). Gated by `cmd/silt/chainstatus_slashset_test.go`, driven RED against the
reader without it and green after.

*IT IS ASSERTED OVER TWO SETS, BECAUSE THEY ANSWER DIFFERENT QUESTIONS.* The suite collects both
from every seat that ever held a chain, before each is torn down:

| set | what it answers | verdict |
|---|---|---|
| NARRATED — every identity any seat DECIDED to slash, from its own journal | item 9's clause at this suite's tier: a node that slashes an honest peer has violated it whether or not the proof reached a block | **PASS** — across 9 seats, exactly ONE identity was slashed and it is the equivocator's |
| COMMITTED — the identities the HISTORY carries | the replicated, objective eviction (F2) — every replica evicting in lockstep rather than one local ledger | **PASS**, on the equivocation island — see below |

*NEITHER CAN PASS VACUOUSLY.* The narrated complement is paired with scenario 1, which guarantees
the set is non-empty — an empty slash set satisfies "no honest node was slashed" perfectly and
proves nothing. The committed complement is paired with the culprit's own presence and, when the
set is empty, with whether the head ADVANCED after the detection: a chain that committed nothing had
no block to carry the proof, and calling that a dropped slash would be a verdict naming the wrong
cause. The rule asserted is stricter than the clause — exactly one identity may be slashed anywhere
in the run — because silt slashes PROVEN EQUIVOCATION and nothing else, so a slash landing on the
forger or the low-bond proposer would be an attributability failure too.

*THE COMMITTED HALF IS RED, AND IT IS A PREMISE FAILURE RATHER THAN A PRODUCT ONE — which took a
second drive to establish, because the first one could not tell the two apart.* Detection only
QUEUES the proof (`core/node` `pendingSlashes`) for on-chain recording, whose own comment says it
exists "so the OBJECTIVE set evicts the culprit in lockstep on every replica (F2), not just this
local ledger". An absent committed slash therefore means one of two very different things, and only
the head tells them apart. The gate now records it: **`the on-chain slash did not land within 90s on
equiv-yz; head 2 → 2, advanced=no`.**

The equivocation chain does not commit another block after the double-sign. So no block ever existed
to carry the proof, and the replicated eviction has never been exercised — not here, and, since this
is the only topology that produces an equivocation, not anywhere.

*THE FIRST ATTRIBUTION WAS WRONG, AND THE PROBE THAT CORRECTED IT FOUND A PRODUCT DEFECT.* This
sheet said the cause was the quorum floor: three anchors, the double-signer is one, evicting it
locally leaves two of three and the chain stops — "the eviction the chain would need to record is
what stops the chain that would record it." That reads well and it is FALSE. It was inferred from
the topology rather than measured, and the measurement says otherwise.

*WHAT THE JOURNALS ACTUALLY SHOW,* driven on the equivocation topology alone 2026-09-19: both
honest nodes committed their blocks, slashed the culprit, and then committed nothing for the rest of
a 180 s window — with NO `bond-reg drain blocked at own sign slot`, no `round-change: advancing`, and
no `stalled-at-boundary`. A chain short of quorum ladders rounds and says so. This one said nothing,
because it was not wedged and was not short of quorum. **It was QUIESCENT** — idle, by design, while
holding an eviction it had already proven.

*THE DEFECT: A QUEUED EQUIVOCATION PROOF WAS NOT WORK.* `slashEquivocators` queues the proof so the
objective set evicts the culprit in lockstep on every replica (F2) rather than in one local ledger.
But the proof rides only a block someone proposes, and nothing armed a proposal BECAUSE one was
held: the drain sweep's quiescence rule counted pending bond registrations, pending entries, an own
renewal due and foldable issuer keys, and the rank-walk takeover branch counted entries. Neither
counted a slash. On a busy chain unrelated traffic carried the proof along soon enough to hide it;
on an idle one it never landed — and idle is the case that matters, because an attacker equivocates
and then goes quiet. Fixed in both branches, each ablated separately because one test cannot see
both, and a slash-only block is not empty so this cannot arm a proposal with nothing to carry.

*THE COMMITTED HALF IS NOW DRIVEN, AND THE ISLAND IS WHERE IT BELONGS.* `integration/redteam`'s
equivocation seats run `-objective=false`, and the drain that carries a queued proof is gated on
`Objective()` in its first line — so there the proof can never ride, fix or no fix. That is a
property of the DRILL, not the product, and the right answer was not to convert a suite whose other
scenarios depend on the subjective posture. *(7 Dec 2026: superseded. Reputation mode is removed,
so the suite was converted: every redteam topology now runs objective launch anchors, and the
island is its equivocation scenario.)* The cloud sheet already runs a contained equivocation
ISLAND that is `-objective` with four anchors and its own genesis, and it already asserted the slash
FIRED. It now also asserts what the history COMMITTED.

*DRIVEN 2026-09-19, LOCAL, and the numbers are the claim:*

```
accountability FIRED AND COMMITTED: an island anchor double-signed, an honest anchor
slashed it (slashed equivocator 6c5f1115… (double-signed at height 2)), and the HISTORY
carries the eviction at head 6 with NOBODY else in the committed slash set
```

Read after the flow, every island replica agrees — **head 9, exactly 1 identity in the committed
slash set, on all four seats including the equivocator's own**. That is the lockstep the clause
asks for: not one local ledger's opinion but the same committed history everywhere. The chain also
kept committing past the permanent eviction (3 of 4 anchors clearing the ⌊A/2⌋+1 floor), which is
what makes the proof landable at all.

*IT IS ALSO THE FIRST END-TO-END CONFIRMATION OF THE QUIESCENCE FIX,* over real daemons rather than
the sim: the proof rides a block because a queued slash now arms the drain. The three verdicts the
assertion can return are deliberately distinct — an identity other than the equivocator is an
unconditional fail; the equivocator alone is the pass; an empty set names WHICH half to look at,
because a non-advancing head means the chain is quiescent and the proof is not arming a proposal
while an advancing one means blocks are being proposed and the proof is not riding them. That
distinction is exactly the one this sheet got wrong the first time.

*SO THE SUITE IS RED FOR A REASON WORTH BEING RED FOR.* "Skipped", "gap" and "not run" are all
failures here, and an undriven half of the accountability claim is exactly that. What is NOT claimed
is that the product drops a queued slash — this run cannot see that far, and the verdict says so in
those words rather than implying a defect it did not measure.

**10. A prover without the bytes fails the audit and is paid nothing.** ✅ *all three defeats, both
work bounds and the per-claimant COUNT bound are closed at unit and e2e; the claim path ran in the field
with item 17 (sheet 697dacb9-24055, ECONOMY=1)*
Three defeats: the
care link printed on every publish is the storage-proof verification key; a data-less
identity passes by relaying the challenge to a real holder; the inclusion proof is checked
against a root the prover supplies. Plus work bounds on the unsigned repair claim and the
challenge frame, neither of which is rate-limited.
*unit → integration → e2e under impairment → field.* Largest code item in scope.

*THE DIAGNOSIS WAS ALREADY DONE AND THE FIXES WERE NOT.* Every one of the five is carried by a
`_PINNED_DEFECT` gate that asserts the BROKEN behaviour — green while the defect is live, red when
it is fixed — with a vacuity guard proving each pin can see its own remediation. Nothing here had to
be discovered; what follows is three of them redeemed on 2026-09-18, each by the route the pins
prescribe: the fix reddens the pin, and the pin is replaced by the positive assertion of the rule
that reddened it, in the same change. No test was deleted.

| defect | gate | state |
|---|---|---|
| the inclusion proof is checked against a root the PROVER supplies | GATE 5a → `TestForeignRootedProofIsRefused` | **CLOSED** |
| the unsigned repair claim's fetch is not budgeted (arm b) | GATE 1 (b) → `rc1SurvivorBudget` | **CLOSED** |
| the challenge frame is not rate-limited | `TestPorChallengeRateLimitPerChallenger`, `TestRefusedPorChallengeSendsNoReply` | **CLOSED** |
| the unsigned repair claim is judged by a node that cannot pay (arm a, the shipped-default half) | `TestRepairClaimBuysNoWorkWithoutTheEconomy` | **CLOSED** — 4,719,978 B → 0 |
| the unsigned repair claim is unbounded PER SENDER (arm a, the count) | the per-sender pin (since 2026-11-26 the positive assertion `TestSurvivorFetchIsBoundedPerClaimant`) | **CLOSED** 2026-11-26; the first remedy was refuted |
| the care link IS the storage-proof verification key | `TestCareLinkHolderWithZeroBytesFailsTheAudit` | **CLOSED** — the key left the scheme |
| a data-less identity outsources the challenge to a real holder | `TestChallengeOutsourcingIsRefusedByTheProver` | **CLOSED** — Passed 1 → 0, mint 1000 → slashed |

*THE ROOT WAS NEVER MISSING, ONLY UNUSED — which is the first thing build-immutable #6 says to
check.* `verifyStorageProof` read `p.Root` from the RESPONSE, and with `{Index:0, Total:1, Path:nil}`
`manifest.VerifyProof` reduces to `leafHash(leaf)==root`, so anyone knowing a chunk id satisfied the
Merkle leg with zero knowledge. `auditEntry` already computed `root := m.Root()` and already passed
it to `colKey`; it simply never reached the verify. The two questions are now two functions, because
one name for both is what let them be conflated: `verifyStorageProofAgainst` (root supplied by the
VERIFIER — the audit and the repair-claim judge) and `storageProofSelfConsistent` (store-time
acceptance, where a receiver holds no independent root for content it was not asked to care for,
documented as NOT a binding check).

*AND IT DECOUPLED A SECOND PIN, WHICH IS THE PART WORTH KEEPING IN THE RECORD.* The care-link pin
went red on the root binding. Its own text predicted exactly that and gave the disambiguation — *"5a
red with isolation=false is the leg-1 fix; 5a still accepting the self-rooted proof in isolation
means the key distribution is what moved."* 5a refuses in isolation, so the red was the leg-1 fix
leaking across, not a key-distribution remediation. That pin's forger had been carrying a
SELF-ROOTED proof, so it was riding the tautology next door. It now carries the honest inclusion
proof — which any care-link holder can derive from the layout it is entitled to read — and is green
again on its own merits. The care-link break is untouched and still live: `Passed=1`, 1000 credit
minted to a prover holding zero bytes. Two pins that were coupled are now independent.

*THE JUDGE'S FETCH IS BUDGETED TO WHAT THE VERDICT READS.* `survivorRefs` is the complement of ONE
position over the stripe, so walking it to the end cost the judge n−1 = 15 shard fetches at the
shipped k=10/n=16 for a `VerifyByRecompute` that consumes 10 — and a repair claim is unsigned and
free to send, so every shard beyond what the verdict reads is pure amplification. Measured 15 → 10.
The exit is on SUCCESSFUL fetches, not a shorter ref list: trimming refs to k would turn "k of these
happen to be unreachable" into a failure the judge could have avoided by asking one more holder.
Repair passes a nil budget deliberately — its `usedDomains` is a census the re-seed reads, and a
partial one would place a rebuilt shard into a domain the walk never looked at.

*THE CHALLENGE-FRAME REFUSAL IS A DROP, AND THAT IS THE LOAD-BEARING HALF.* Answering `MsgChallenge`
reads the whole shard back and aggregates it — 8.3 ms and 8,643 field multiplications over a 256 KiB
shard, measured — on the single serialized loop, from an unsigned frame with no standing
requirement. Every other expensive inbound kind on the node already had a per-sender window budget;
this one had none. The budget is derived from the loop share it concedes (128 × 8.3 ms ≈ 3.5% of a
30 s window per challenger) and the honest auditor clears it because its sweep is SERIALIZED. But a
rate limit on an audit response is only safe if refusing cannot be mistaken for failing: the auditor
grades `Found=false` as a prover that could not produce a proof, the same verdict as a liar, so a
gate that REPLIED would hand any peer a way to SLASH AN HONEST HOLDER by first spending its budget.
`auditLeaf` counts an answer only when `err == nil`, so the refusal emits nothing and a dropped
challenge is not a failed audit — it is no audit. Both ablations are driven red, including that one.

*THE RULING (2026-09-19): ALL THREE WERE BUILT, NOT DISCLOSED — AND ALL THREE ARE NOW CLOSED.* The
prior reading — that this item reaches the date at three of five with the other two disclosed — was
optimising for what fits in the window rather than for what a release candidate is. The
done-condition is "a prover without the bytes fails the audit and is paid nothing", and an audit a
caretaker can forge does not survive an outside adversary whatever the sheet says about it. What
stays open is the per-sender COUNT bound on the repair claim, which is a work bound and not one of
the three defeats; it is named in its own paragraph below rather than folded into this one.

*THE MEASUREMENTS, TAKEN 2026-09-19 rather than recalled.* Each pin was driven and its own numbers
read off the run:

| defect | measured |
|---|---|
| care-link forgery (the pin, then `TestCareLinkHolderWithZeroBytesFailsTheAudit`) | 0 bytes read, 67 field mults against the honest prover's 8,643 — **129× less work, 17× faster** — graded `Passed:1`, mints 1000 credit — **CLOSED 2026-09-19**, now `Passed:0 Failed:1` and slashed |
| challenge proxy (`TestChallengeOutsourcingIsRefusedByTheProver`, then the pin) | a data-less identity has a real holder answer its own identity-bound challenge; graded `Passed:1`, mints 1000 credit — **CLOSED 2026-09-19**, now `Passed:0 Failed:1` and the proxy is slashed |
| unbounded claim, arm (a) (the per-sender pin (since 2026-11-26 the positive assertion `TestSurvivorFetchIsBoundedPerClaimant`)) | a **110-byte** claim costs the judge **4,719,978 B** over 10 distinct chunks — **~42,900×** — and the sender pays nothing; 8 claims cost 8× that, linearly |

*ARM (a) IS LIVE ON THE SHIPPED DEFAULT, which this sheet did not say and should have.*
`handleRepairClaim` runs the registry lookup, the manifest fetch and the survivor walk BEFORE any
economy check — `cfg.RepairEconomy` is tested only at settlement. So the amplification does not need
`-economy`; it applies to every node that is a caretaker of the root. That makes it the only one of
the three whose exposure is not behind a double opt-in, and the cheapest to narrow: the gate exists,
it is in the wrong place. The per-sender BOUND stays open — its remedy is refuted on its own
precondition, since claim emission binds an empty reply callback and a refused claim is lost forever
— and narrowing the work is not the same as bounding the count, which the fix must say plainly.

*THE SHIPPED-DEFAULT HALF IS CLOSED, 2026-09-19, and the fix is smaller than "narrow the work"
because the code already decided the question twice.* `announceRepairQuorum` and `emitRepairClaim`
are BOTH already gated on `cfg.RepairEconomy`. A node with the economy off never plants itself under
`careKey(root)`, so no honest paramedic can discover it as a caretaker-judge, and it never emits a
claim of its own. Its legitimate inbound claim traffic is therefore ZERO BY CONSTRUCTION, and the
whole 4,719,978 B was attacker-directed with no honest case underneath it. This was the missing
THIRD gate in a set of two, not a new policy — and the symmetry it rests on is asserted by its own
test (`TestRepairClaimEconomyGateIsWhereTheOtherTwoAre`), so a later change that ungates announce or
emit makes the argument's collapse visible rather than silent.

| arm | shards fetched | distinct chunks | bytes | vote |
|---|---|---|---|---|
| economy OFF — the shipped default | **0** | **0** | **0** | 1 |
| economy ON — positive control AND ablation | 9 | 10 | **4,719,978** | 1 |

*THE CONTROL IS ALSO THE ABLATION, deliberately.* The gate's only effect is to make OFF differ from
ON, so the economy-ON arm is simultaneously the proof that a participating node still judges and the
pre-gate behaviour the gate removed. The test FAILS when that arm is cheap, because a gate that is
never reached passes for free — the same shape every other gate on this list carries.

*THE PER-CLAIMANT BOUND, CLOSED 2026-11-26.* The refutation below rested on its precondition —
claim emission bound an empty reply callback, so a refused claim was lost forever. Both halves are
built now. The judge checks the claimant's committed bond and then a per-claimant window budget
(`repairClaimBurst`, two claims per `ChainSyncInterval`) BEFORE any registry lookup, manifest fetch or
survivor walk; a claim over the budget is refused with a retry-after and nothing else. The paramedic
re-sends a deferred claim after the delay the judge names, up to twelve sends. Measured: a burst of
eight unpunishable claims from one claimant cost the judge 1.8× one claim's survivor fetch, where it
cost 8.0×; an honest burst of four sent through the emit path was judged in full after re-sends.
Mutation-checked: without the budget both `TestSurvivorFetchIsBoundedPerClaimant` and
`TestDeferredRepairClaimsAreResentAndJudged` go red. N bonded identities buy N budgets; making an
identity expensive is M0's job, and item 17 made a false claim cost the claimant its bond.

*WHAT IT DID NOT CLOSE in September, and the fix said so in the code rather than reading as if it had.* The
per-sender bound. A node RUNNING the economy still pays the full cost per claim, from an unsigned
frame, without limit. the per-sender pin (since 2026-11-26 the positive assertion `TestSurvivorFetchIsBoundedPerClaimant`) is still GREEN at the
same 4,719,978 B, which is the correct outcome and not an oversight: it pins the count, and this
change moved the work.

*WHAT IT GIVES UP, named rather than discovered later.* An economy-off node no longer slashes a
claimant that names a shard id the manifest does not commit at that position. That punishment was a
reduction on a local ledger the node never pays out of, delivered by a judge nobody could discover,
and reported in a vote the emitting paramedic discards. The refusal is still ANSWERED rather than
dropped, so a caller can tell a refusing judge from an unreachable one.

*THE OUTSOURCING DEFEAT IS TWO RESIDUALS, AND THE SHEET HAD MERGED THEM.* "The literature closes it
with sealing or with latency" describes the WILLING COLLUDER — a holder running patched software
that computes under any seed it is handed. That one is a Douceur limit, stays disclosed, and is why
PoR grants no standing at all. The pinned defect is narrower and is not that: an honest holder is
used as an ORACLE because the challenge seed travels on the wire in `msg.PorSeed` and
`answerChallenge(msg)` copies it blindly, taking no prover parameter — while `answerBondChallenge`
already takes `from` and `Node.handle` already has it in scope. Sending the challenge BASE and having
the holder derive `porProverSeed(base, self)` leaves nothing to proxy. Structural, no latency gate,
and precedented in this tree.

*BUILT 2026-09-19, AND THE PRECEDENT THIS SHEET CITED WOULD HAVE BUILT THE WRONG THING.* The
paragraph above — and the pin's own fix-case — pointed at `answerBondChallenge` already taking
`from`. `from` is the FORWARDER. Binding the challenge to it would have authorised exactly the
attack, and the guidance was followed only as far as checking it. The identity that must reach the
prover is SELF. What shipped: the auditor sends the unbound base beside the derived seed, and the
prover folds in its OWN id and compares. It is a CHECK rather than a re-derivation, which is what
lets one new field serve both callers — the audit sweep binds under `porProverSeed`, the repair
claim's retrievability leg under `repairproof.RepairChallengeSeed`, and the prover tests its own
identity under both domains rather than being told which caller sent the frame.

| | before | after |
|---|---|---|
| the data-less proxy's grade | `Passed:1 Failed:0` | `Passed:0 Failed:1` |
| what it earned | **1000 credit minted** | slashed; the assertion is `minted <= 0` |
| the holder's own record | — | `ProxiedChallengesRefused=1`, so the refusal is attributed rather than inferred |

*IT IS ADDITIVE ON THE WIRE, AND THE LIMIT IS STATED.* `PorBase` is optional, on a fresh field
number — 31, not the retired 11, because reusing a retired slot lets an old peer's value decode as
the new one. The derived seed is unchanged, so an old prover behaves and grades exactly as before,
and a new prover facing an old auditor has no base to check and answers verbatim. All four
combinations are driven. The defeat therefore closes for every pair whose PROVER is current, which
is as far as a change on this side can reach: it cannot fix a peer's software.

*THE OVER-REJECTION ARM IS THE ONE THAT MATTERED, and catching it needed the fixture fixed first.*
Refusing every challenge would satisfy the pin's fix-case perfectly while failing every honest audit
on the network. The control that catches it is inside the converted gate — A answers its OWN
identity-bound challenge, genuinely computing, and B still fails — and it could not have caught
anything before: the old relay arm used a FABRICATED holder id unrelated to the node's own identity,
so it would have passed however the prover behaved. Three ablations are driven, and the sender's
half has its own arm because dropping `PorBase` at the auditor leaves every prover-side test green
while the defence does nothing.

*THE CARE-LINK BREAK IS CLOSED, 2026-09-19, BY REMOVING THE KEY RATHER THAN MOVING IT.* All three
audit legs were satisfiable by a party holding the layout key and no bytes: the inclusion proof is
derivable from the layout it is entitled to read, the block count is public, and the PoR equation is
solvable with the key. There was no fix inside the primitive, because the party that had to VERIFY
was the party that could FORGE — Shacham-Waters private verification assumes the key is unknown to
the prover, and here it was a published capability. What shipped is option B: the auditor names
sampled LEAVES, the prover returns their bytes with Merkle paths, and both are checked against a
per-shard root the publisher commits in the sealed layout. There is no key in the scheme, so there
is no party holding one.

| | before | after |
|---|---|---|
| the zero-byte care-link holder's grade | `Passed:1 Failed:0` | `Passed:0 Failed:1` |
| what it earned | **1000 credit minted** | slashed; the assertion is `minted <= 0` |
| what the forger is handed | the layout key | the layout key, the object root, the COMMITTED shard root, the chunk id, its honest inclusion proof and the exact geometry — a strictly stronger adversary |
| what it must produce | a solvable equation | a second preimage of a Merkle leaf |

*THIS PIN'S FIX-CASE WAS RIGHT, AND THE ONE NEXT DOOR WAS NOT — BOTH WERE CHECKED RATHER THAN
FOLLOWED.* The pin predicted two shapes — "the PoR key no longer rides the care link, or the grade no longer accepts a
proof the key holder can solve for" — and the first is what landed. It also warned that the pin was
COUPLED to leg 1 and gave the disambiguation; that coupling was already resolved when the root
binding landed and the forger was moved onto the honest inclusion proof, so this RED is the key
distribution and nothing else. That is the opposite outcome to D2's pin the same day, whose fix-case
named `from` where the answer was `self` and would have authorised the attack it pinned; the
practice that caught one and confirmed the other is the same practice. Its instruction to re-read a
research certification could not be followed: that document went with the written record deleted on 2026-09-13, so the option space was
re-derived from the mechanism instead, in `core/por/production_cost_floor_test.go`.

*THE GEOMETRY IS MEASURED, NOT PICKED, and it is the second half of what #8 asks.* The production
measurement chose the SCHEME; it left the scheme's two parameters open, and those are not free in
the way a tuning knob is free — the leaf size moves production cost and audit wire cost in OPPOSITE
directions. `core/por/spotcheck_geometry_test.go` sweeps it and two assertions hold the shipped
constants to the two properties that justified the choice.

| leaf | leaves/shard | path | bytes per sample | produce one commitment |
|---|---|---|---|---|
| 64 B | 4,097 | 13 | 480 B | 1.52 ms |
| **128 B (shipped)** | **2,049** | **12** | **512 B** | **653 µs** |
| 512 B | 513 | 10 | 832 B | 328 µs |
| 3,968 B | 67 | 7 | 4,192 B | 149 µs |

At the shipped leaf and 8 samples an audit moves **4,096 B per shard against the aggregate scheme's
4,128 B** — so the wire cost did not move — and the commitment costs **653 µs against 6.2 ms to
produce**, a 9.5x saving on the floor box. Detection: a holder that dropped the shard is caught with
certainty, half of it 99.61% of the time, a quarter 89.99%, a tenth 56.95%.

*THE SHEET'S OWN OBJECTION IS RETIRED, AND IT WAS ABOUT A NUMBER RATHER THAN A SCHEME.* "On the
measured 262,160 B shard a 67-sample challenge over 4 KiB blocks is the whole shard" was true and is
no longer the geometry: 67 was `porSampleCount` carried over from an aggregate scheme, where a large
sample was free because the response was size-independent. A spot check picks its sample count from
the detection it wants, and its leaf size from where the Merkle path stops dominating.

*WHAT IT COSTS, STATED RATHER THAN BURIED.* The audit's response is no longer independent of shard
size. It is bytes now, not arithmetic, and a much larger sample count would not stay under the
aggregate it replaced. Three costs moved the other way and are worth the same sentence.

| | aggregate scheme | hash-only spot check |
|---|---|---|
| producing one shard's commitment | 6.2 ms | **653 µs** |
| answering one challenge | 8.3 ms | **1.44 ms** |
| audit response per shard | 4,128 B | **4,096 B** |
| per-shard state on every host | ~2,144 B of authenticators | **0 B** |
| per-shard state in the object | 0 B | 32 B, in the sealed layout, once rather than per replica |

The host-side removal is the same one that shrank a full storage proof from ~5.4 KB to under 700 B.
The prover figure is measured with a PREPARED tree and the measurement asserts that it is the path
taken: drawing each sample's Merkle proof standalone costs 6.3 ms, because `manifest.Prove`
recomputes subtree hashes over half the leaves on every call. It matters beyond tidiness — the
per-challenger DoS budget in `bondaudit.go` was sized from the 8.3 ms figure, and at 1.44 ms the same
128-proof budget concedes ~0.6% of a 30 s window instead of ~3.5%. The number is left where it is
rather than raised, in the safe direction.

*A CHEATER MUST KEEP THE HASHES, AND THAT IS A FLOOR ON WHAT CHEATING SAVES.* The holder that simply
loses a leaf fails every challenge, because the sibling hash on every other leaf's path is computed
over the part it lost. The holder that PAYS keeps the 32-byte hash of each leaf it drops, so it can
still answer for everything it kept. At a 128-byte leaf that costs it a quarter of the shard: a
cheater that dropped every byte and kept the list still stores 25% of what it claims, and is caught
on the first sample with certainty. Both arms are driven deterministically in the gate — a dropped
leaf that IS sampled fails every round, one that is NOT sampled passes every round — rather than
waiting on a 1-in-2,049 draw.

*AND ONE THING IT DELIBERATELY DOES NOT CLOSE.* A shard is public: any node may fetch it and then
answer an audit over it. Retrievability proves possession NOW, never exclusive provision, and that
residual is unchanged — it is why a passing audit mints spendable credit and no consensus standing
at all. The identity binding that makes one prover's answer useless to another lives in the SEED and
is untouched by the scheme change.

*WHAT TIER THIS IS PROVEN AT, SAID PLAINLY RATHER THAN LEFT TO BE ASSUMED.* **UNIT AND E2E.** The
care-link close is driven at unit by the composed three-leg grade over the product's own derivations,
with a no-over-rejection control and a detection control at both ends. E2E is the tier that matters
here, because the scheme changes the publisher, the wire, the on-disk proof sidecar, repair and the
bounty judge, and a unit suite sees none of those seams: the full `./e2e` package passes uncached in
455 s, with `TestRepairBountyPaysOnTheWire` (78 s) driving publish → placement → proof sidecar →
repair claim → identity-bound retrievability challenge → bounty over real sockets, and
`TestPublishCommitFetchOverTCP`, `TestSwarmHoldersReportsPerColumnPlacement` and
`TestUIFetchAnnouncesOnlyWhenTheConsumerOptsIn` confirmed individually. `-short` was NOT used; it skips 39 of
the 41.

*AND THE TWO TIERS THAT ARE NOT DRIVEN, NAMED RATHER THAN IMPLIED.* E2E UNDER NETWORK IMPAIRMENT and
FIELD. Build-immutable #1 wants a skipped tier stated with a reason: the reason is sequencing, and
the next cloud run at HEAD is what converts this row from a local close into a held one.

*AND THE IMPAIRMENT RISK THIS SHEET REACHED FOR IS NOT THERE, WHICH IS ONLY KNOWN BECAUSE IT WAS
MEASURED.* The reading was that a sampled response is several openings the auditor must receive all
of, where the aggregate was one fixed-size value — so a lossy path would bite the new shape harder.
It does not. The openings ride in ONE `MsgChallengeReply`, and encoded through the real codec that
frame is **4,344 B against the aggregate shape's 4,591 B**: one frame either way, and the new one is
SMALLER. A frame arrives or it does not, exactly as before. What actually grew on the wire is the
MANIFEST, by 34 B per shard, which a fetcher pays once per object and not per audit. Stating a
mechanism this sheet had not measured would have been the guess-in-a-lab-coat build-immutable #7
names; the number above is what replaced it.

*ONE AMPLIFICATION THE NEW SHAPE INTRODUCES, FOUND AND CLOSED INSIDE THE CHANGE.* The aggregate
response was a fixed size whatever the challenge asked for; a sampled one is not. `PorCount` is
attacker-controlled, so an unclamped prover asked for every leaf would answer a 110-byte frame with
a ~1 MB reply and one Merkle proof per leaf. The prover now answers at most the protocol's own
sample count regardless of what the frame says — the honest auditor sends exactly that many, so
nothing legitimate narrows — and the LEAF WIDTH is read from the proof that arrived with the shard
rather than from the challenge, for the same reason: a challenger that could name a one-byte leaf
could make a small frame cost a tree over a quarter of a million leaves.

*AN OBJECT WITH NO COMMITMENT IS NOT AUDITABLE, AND THE SWEEP SAYS SO.* The auditor needs a number of
its own; taking the shard root from a response would be the tautology the root binding closed next
door. An object whose layout carries no shard roots is therefore counted as UNAUDITED and graded
neither way, in a field of its own beside the verdicts rather than folded into them — nobody lied and
nobody was checked, and a report that showed either as the other would be the dashboard that flatters
(S5). The repair-bounty judge runs the same rule and DENIES rather than paying an unchecked claim.

**11. Publishing is unlinkable and no surveillance artifact exists.** ✅ *held — e2e, netem (loss,
composed, every nightly arm) and the field sheet*
A matching score
against chance; seize every disk and emitted byte after a fetch-heavy run and find no
(fetcher, content) pair; published metadata no longer leaks the exact plaintext byte count,
which today makes the padding defence a no-op.
*integration → e2e → field.*

*WHAT EXISTS, AND WHAT IT IS NOT.* `integration/privacy` passes and `flow_publisher_unlinkability`
runs in the cloud, so there is evidence in the neighbourhood. Neither was driven against THIS item's
clauses: no matching score against chance has been computed, and no seize-every-disk-and-emitted-byte
sweep has been run. A passing suite nearby is not a verdict on the claim, and recording it as one is
the exact move this list refuses elsewhere.

*THE THIRD CLAUSE IS AN OPEN PRODUCT DEFECT STATED INSIDE A DONE-CONDITION,* which is a shape worth
naming: "published metadata no longer leaks the exact plaintext byte count, WHICH TODAY MAKES THE
PADDING DEFENCE A NO-OP". That is not a thing to test, it is a thing to fix, and nothing currently
drives it either way.

*VERDICT, 2026-11-24.* The size clause was a defect and is fixed. Driving the other two found three
more ways the shipped defaults named a user beside content, and those are fixed too, each by the
owner's decision.

| Finding | Before | After |
|---|---|---|
| Exact plaintext size | `Entry.FileSize` committed the exact length of every object, and a single-frame object was stored at it. | Every observable — published size, shard length, data-frame count — shows only the object's Padmé class; filler frames hide the content frame count (`pipeline.PaddedLength`, `FrameCount`, `PublishedSize`). |
| UI publish names the publisher | `-care-published` defaulted on: the daemon announced its durable identity as the root's caretaker seconds after the commit. | Off by default; the publish page says why and hands back the care link. |
| UI fetch names the reader | The fetched shards were retained and announced under the reader's durable identity at the root's placement keys, so anyone with the link could list who read it. | Plain fetch by default: nothing kept, nothing announced. `-serve-fetched` opts in. |
| Logs name a party beside content | `chunk stored` (debug) named the sender — for a fresh object, its publisher; `file retrieved` (INFO, on disk by default on a validator) named the root read. | Neither does. |

Not changed, and why: every shipped publish path pays from a throwaway identity
(`identity.Generate` per `joinSwarm`), never a bonded one, so splitting its legs or minting credits
ahead would only separate one throwaway from another on the same IP. The IP a node sees is the
disclosed trilemma wall.

| Clause | Result | Tier |
|---|---|---|
| Matching score against chance | Held. Fourteen objects by five publishers; the adversary holds every seized disk, every announcement the DHT answers for, and the chain. Three strategies scored separately against chance with a three-σ bar: `announce` 2.40, `own-disk` 1.45–2.73, `named` 0.20–1.80, against chance 2.40 (bar 6.56). Control: a publisher on `-care-published=true -economy` is singled out on both its objects (P = 1.00). Mutation: caretaking on by default scores 7.20. | e2e `TestPublishersAndFetchersCannotBeLinkedToTheirObjects` |
| No (fetcher, content) pair on any disk or announcement after a fetch-heavy run | Held. 56 UI reads by four fetchers, every daemon at `-debug`, ~790 files seized: no record outside a fetcher's own store names it beside an object, no announcement names it, and inside its own store only debug lines do. Control: a `-serve-fetched` fetcher is announced 39 times. Mutations: retain on by default and the root back at INFO are both reported. | same; `TestUIFetchAnnouncesOnlyWhenTheConsumerOptsIn` |
| Published metadata does not leak the exact byte count | Held. Positive gate replaces the defect pin; publishing `m.FileSize` again reddens it. | unit `TestEntryFileSizePublishesOnlyThePaddedGeometry` |

Under netem the privacy suite (`SUITE=privacy`, its own nightly job) passes at 2 % loss with
120 ± 40 ms and under the composed arm. A UI read there takes 40–60 s at loss and ~26 s composed,
against ~0.1 s clean: `fetchAll` resolves each key to convergence one after another. That is a
latency finding for item 21, not a privacy one.

What this does not claim: a node still sees who it exchanges bytes with, and a debug log, which the
operator turns on, still narrates what its own node read.

*FIELD, 2026-11-24.* On sheet `52b5a73f-37362` (default topology, t2d, three regions) row
`11-unlinkability` PASSES: store-1 published 3 MB through its UI on the default flags; fetch-1 read it
three times through its UI, all three crossing the network; fetch-1 was on 1 announcer line before the
reads and 1 after; no node's store named fetch-1 beside the root or a manifest chunk; and the control —
fetch-1 relaunched with `-serve-fetched=true` — was then seen on 12 lines. The SHEET IS NOT A GRADE: the
host restarted during its last row (`21-impaired-commit`), after 24 pass / 4 skip / 0 fail, so the
report was never written, so it does not count.

On the clean sheet `f3944ea9-14008` (same topology, uninterrupted) the report grades PASS, 27 pass /
0 gap / 0 fail, and row `11-unlinkability` PASSES again: three UI reads by fetch-1 all crossed the
network; fetch-1 was on 2 announcer lines before the reads and 2 after; no node's store named it
beside the root or a manifest chunk; the `-serve-fetched` control then put it on 11 lines. The six
rows the default topology does not run are opt-in topologies (`5-sybil-no-capture`,
`10-maturing-handoff`, `11-economy-repair`, `12-deep-heights`), the equivocation row graded on its
island, and `13b-delivery-settlement`, which belongs to item 17.

**12. Takedown bites, cannot go global, and is provable.** ✅ *held — e2e, netem (loss, composed,
and every nightly arm) and the field sheet*
Honouring operators stop serving
and others keep serving; no accepted operation removes more than one named root or works by
identity; every honoured removal carries inclusion and consistency proofs.
*integration → e2e → field.*

*2026-11-26: takedowns are curator-signed and paid (owner decision: curator lists, a fee per
takedown).* A current block's takedown carries its curator's signature and, where publishing needs
a token, a token as the fee; the bare proposer takedown the September red team named ("any proposer
revokes anything") is refused by the node and the floor box alike. Listings are per (curator, root);
operators honour only the curators they follow (`-honor-curators`), and the log leaf and receipt
name the curator. Evidence: `TestATakedownNeedsItsCuratorsSignature`, `TestListingsArePerCurator`,
`TestATakedownReceiptNamesItsCurator`, `TestATakedownPaysAFee` (each red under its mutation), and
`TestHonouredTakedownCarriesAReceiptAnAuditorVerifies`, where an unfollowed curator's listing of
the same root is skipped. The field flow `12-chain-takedown` follows val-d as a named curator; it has
not been re-run in the field since this change.

*TWO OF THE THREE CLAUSES HAVE REAL EVIDENCE, UNATTRIBUTED.* `integration/takedown` PASSES at HEAD —
after two product defects were found and fixed (a restart purge that swept a chunk index the async
reload had not filled, so denied bytes stayed on disk; and a cold `AnnounceHeld` that re-advertised
them to the DHT under bare ids). `8-takedown` in the cloud shows one operator stopping while another
keeps serving bit-perfect, which is the per-operator, non-global half.

*THE THIRD CLAUSE IS UNDRIVEN:* every honoured removal carrying INCLUSION AND CONSISTENCY PROOFS.
That is the half that makes non-globality PROVABLE rather than merely true on the day, and it is the
half `VISION.md` leans on ("silt can *prove* it never flipped a global switch"). Nothing reads those
proofs today.

*VERDICT, 2026-11-23, at main 2ea5b401 plus the change that records it.* The proofs existed in the
library (`RevocationInclusionProof`, `RevocationConsistencyProof`) and every v4/v5 block commits the
log root, but nothing produced a proof for a removal, nothing read one, and an honouring operator
dropped a revoked root's bytes only at its next restart.

| Clause | Result | Tier |
|---|---|---|
| Honouring operators stop serving | Held, and now at once: an honouring node drops the held bytes of each root a committed or caught-up block revokes (`takedown: honoured … purged=N`), not at its next restart. | e2e (`TestHonouredTakedownCarriesAReceiptAnAuditorVerifies`); docker `integration/takedown` PASS |
| Others keep serving | Held: the validator that did not subscribe serves the revoked root bit-perfect after both takedowns. | same |
| No operation removes more than one named root or works by identity | Held by the existing existence check; each receipt names exactly one root. | unit (`TestRevokeUnknownRoot_Denied`) |
| Every honoured removal carries inclusion and consistency proofs | Held. Each removal logs a `chain.RevocationReceipt`: the takedown's leaf, its inclusion proof against the anchoring block's committed LogRoot, and a consistency proof from the operator's previous receipt. An auditor holding a DIFFERENT validator's replica verifies both (`silt takedown-verify`), the second extending the first; derives the same receipt itself (`silt takedown-receipt`); and refuses the first receipt claimed for the second root. Unit: nine forgeries refused, and a replica with a takedown erased from its own history cannot prove its record. | e2e + unit; dropping the inclusion check or the honour hook reddens them |

What the receipt does not prove: who else still serves the root. That half of non-globality is
observed (the second operator serves it), not proven.

*HELD, 2026-11-23.* Under netem the drill passes at 2% loss with 120±40 ms delay, under the composed
arm, and in every arm of the nightly workflow (`SUITE=recovery`, dispatched green on the branch). On
the field sheet `8dc553d9-56375` (default topology, t2d, three regions) row `12-chain-takedown`
PASSES: val-d's takedown committed, val-c honoured it and purged 2 held chunks, its receipt verified
on val-b's own replica, val-b derived the identical receipt and refused a forged one, and fetch-1
still fetched the root bit-perfect. The sheet graded 26 pass / 0 gap / 0 fail.

**13. Bit-perfect or an explicit failure, and crash recovery needs no human.** ✅ *held — e2e, netem
(loss, composed, every nightly arm), and the field sheet for the crash clause; the unplaceable
clause has no field shape (below)*
An unplaceable
publish names what could not be placed, returns no link, leaves no registry entry, and still
succeeds on retry. A validator killed mid-consensus re-pins from its own last finalized
checkpoint and never contradicts a signature it made before the crash.
*e2e under impairment → field.*

*WHAT EXISTS:* `integration/chaos` PASSES (SIGKILL every holder, restart, re-announce, cold-fetch
bit-perfect), and the cloud's `7-restart-content` and `chaos-fetch` confirm bit-perfect retrieval
after a hard crash on real hardware.

*BOTH CLAUSES THIS ITEM ACTUALLY NAMES ARE UNDRIVEN.* Nobody has driven an unplaceable publish and
asserted the S3 shape — names what could not be placed, returns NO link, leaves NO registry entry,
and still succeeds on retry. And nobody has killed a validator mid-consensus and asserted it re-pins
from its own last finalized checkpoint without contradicting a signature it made before the crash.
The second is a consensus-safety property (a validator never signs twice at a height, and that memory
survives restart) and it is asserted nowhere at this tier.

*VERDICT, 2026-11-23, at main 2ea5b401 plus the change that records it.*

| Clause | Result | Tier |
|---|---|---|
| An unplaceable publish names what could not be placed, returns no link, leaves no registry entry, succeeds on retry | Held, two ways. Full swarm (one-byte pledges): `chunk … placed on no node after 4 attempts`, no link, committed entries unchanged; once roomy holders join, the same file publishes and fetches bit-perfect. Unreachable holders (SIGSTOP): fails in 10 s with the same naming, no link, no entry; resumed, the retry is bit-perfect. Registering on a failed scatter reddens it. | e2e (`TestUnplaceablePublishFailsExplicitlyThenSucceedsOnRetry`, `TestPublishToUnreachableHoldersFailsExplicitlyThenSucceedsOnRetry`) |
| A validator killed mid-consensus re-pins from its own disk with no human | Held. Killed by SIGKILL at its own proposal's prepare above its committed head, with a second validator stopped so the height waits for it; restarted with the identical command line, it restores at least the blocks it had saved and commits past the crash height. | e2e (`TestValidatorKilledMidConsensusRestartsWithoutContradictingItself`) |
| …and never contradicts a signature it made before the crash | Held. Every signature is now logged after its mark is durable (`sign: mark recorded`); across all lifetimes no slot carries two hashes. Deleting the mark before the restart reddens it: the restarted proposer signs h=3 r=0 prepare twice with different hashes. | same, mutation-checked |
| Impairment short of total loss | Held. All three drills pass at 2% loss with 120±40 ms delay and under the composed arm (delay, jitter, 1% loss, 25% reorder); the publish to unreachable holders fails in 16–23 s instead of 10. They now run in every nightly netem arm (`SUITE=recovery`, in `all`), dispatched green on the branch. | netem |
| Field: crash | Held. Row `13-validator-crash`, sheet `8dc553d9-56375`: with val-b and val-d stopped, val-a was SIGKILLed at its own takedown proposal's prepare twice (h=12 r=1, h=14 r=2), restarted with the same command line, restored its 12 and 14 saved blocks, re-signed and committed each crash height (154 s and 183 s after the kill); no slot signed twice in its audit trail; nobody slashed. The re-proposed block is identical after the restart, so this row cannot catch a forgotten mark; the e2e drill, which forces a different block, does. | field |
| Field: unplaceable publish | No field shape. Every field node pledges storage, validators included, so placement fails only if the whole network stops, and a publish then fails at token issuance before it reaches placement. The clause rests on e2e plus netem. | — |

Two observations from the drill, neither a failure of this item. Recovery is slow: with the proposer crashed at its own prepare and one other validator down, the chain resumed 1m53s–2m22s after the restart, inside the 430 s liveness envelope. And the double-sign the mutation produced was never slashed: equivocation is detected on a fork served during sync, so two conflicting prepares that never commit go unpunished.

**14. The floor box holds, and the chain prunes.** ✅ *done*
A validator on the declared floor spec — one core, 2 GiB, 10 GiB of disk — validates against
witnesses without holding the tree, stays under its memory ceiling on adversarial input, stalls
rather than accepts when no witness provider is reachable, and prunes at depth from persisted state.
*unit → e2e under impairment → field.*

*State:* the claim has four legs and all four are driven. The `floor` suite drives them; it enforces
the spec with a cgroup rather than a flag, because `-mem-limit` is a SOFT ceiling and a soft ceiling
cannot answer "does this survive on a 2 GiB box". The witness half runs as a SECOND box on the same
spec in the witness-validating posture (`silt daemon -floor-box -witness-from=...`), with a
no-provider control beside it. The memory ceiling is measured on four seats in three topologies: the
`floor` box under honest load at depth, and three honest seats inside the adversarial topologies.

- **Under its memory ceiling — DEMONSTRATED, on honest load at depth AND on adversarial input.** On
  every seat below, `memory.max` is 2 GiB with `memory.swap.max` 0 and `nproc` 1, asserted from
  inside that container before any number from it is believed, and the peak is the cgroup's own
  high-water mark rather than a sample.

  *Honest load, at depth — `floor`.* Peak 260.8 MiB, 12% of the ceiling, 1.75 GiB of headroom. The
  box committed to height 17 on the same head hash as two ordinary validators, so it was
  participating and not merely surviving, and it shed below the retention horizon on the way. This
  figure moves between runs like the adversarial ones do — 209.6 to 291.1 MiB, 10% to 14%, across
  the runs on this hardware — so it is the order that is the claim, not the digit.

  *Adversarial input — three more honest seats on the same spec, inside the topologies where the
  adversaries already live.*

  | seat | what was fed to it | peak | of 2 GiB |
  |---|---|---|---|
  | `redteam` `equiv-x` | a double-signer's two conflicting chains, synced, reconciled, equivocator slashed | 29.9 MiB | 1% |
  | `redteam` `h3` | a forged-proposer-signature block and an under-bonded proposal, both refused, head never moving | 42.5 MiB | 2% |
  | `sybil` `a1` | a bonded Sybil farm of 4 challenging it every second, 3 of whose registrations it verified and committed | 87.5 MiB | 4% |
  | `sybil` `a1` | the same, with the farm at 8 | 99.0 MiB | 4% |

  The pin is the same three lines the `floor` service uses — `cpuset`, and `mem_limit` equal to
  `memswap_limit` so there is no swap to escape into. The seats were not chosen for convenience:
  each is a seat the adversaries already point at AND that the suite already asserts from, so the
  attack lands where the assertions are watching.

  *THE NUMBERS ARE NOISY AT THIS SCALE, and the ranges belong next to them* — a single figure read
  as a fixed cost would make the next run look like a regression. Across four `redteam` runs
  `equiv-x` fell in 29.9–39.2 MiB and `h3` in 30.6–42.5 MiB; the table cites the last run of each.
  What is stable is the ORDER: every adversarial seat sits at 1–4% of the ceiling, an order of
  magnitude clear of it, and the whole spread is smaller than the gap to the honest-load figure.
  The one signal that IS a slope rather than noise is the farm size: doubling it moved the anchor's
  peak 11.5 MiB, which is the shape a real regression would show up in.

  *NO SEAT PASSES VACUOUSLY, and both controls are driven rather than asserted.* Two things could
  make a small peak worthless, and each has its own control in the same run:
  - *The limits might not have bound*, and then the peak measures an ordinary box. The same guard is
    pointed at an UNPINNED seat in the same run — `h2` in `redteam`, `a2` in `sybil` — and must
    report it UNBOUND. It does. If it did not, the guard would be reading something other than a
    seat's own limits and every BOUND verdict in the run would be free.
  - *The attack might not have landed*, and then the seat was idle. Each seat's ceiling verdict is
    gated on the drill that proves the adversary reached it and was denied: the slash line for
    `equiv-x`; both refusals plus the unchanged-head cross-check for `h3`; a committed block
    carrying bond registrations for `a1`. A peak from a seat whose drill failed prints NOT CREDITED
    and FAILS the suite, because an uncredited number and a measured one are not interchangeable.

  *WHAT THE ADVERSARIAL NUMBERS DO NOT COVER, said plainly.* Both adversarial topologies run SHALLOW
  chains — `equiv-x` judges at height 1, and `h3`'s head is asserted never to move at all. Those
  three seats therefore measure the ADVERSARIAL PATHS, not adversarial input at depth; the depth
  figure is `floor`'s 209.6 MiB at height 18, and that load is honest. No single run combines both,
  and the leg rests on the composition. It is worth naming which number a regression would move
  first: the closest to its ceiling is the honest-load one, at 12%.
- **Prunes at depth from persisted state — DEMONSTRATED.** Three blocks shed their heavy bond proofs
  at height 17, which is what the retention rule predicts: the node keeps
  `max(2·BondTTL, BondRegHeadWindow+4) = 12` full-proof blocks below its finalized head and then
  epoch-aligns down. A restart onto the same volume reloaded the already-pruned store, still
  reported the shed, and committed again to height 18 — so the prune is a property of persisted
  state and did not trade an OOM for a stall.
- **Stalls rather than accepts when no witness provider is reachable — DEMONSTRATED.** A box on the
  same genesis, anchored on an operator checkpoint and pointed at a provider that does not exist,
  reached the block above its anchor and stalled: one stall, zero verdicts, zero accepts. Safety does
  not rest on the tier above.
- **Validates against witnesses without holding the tree — DEMONSTRATED.** The box is on the same
  genesis as the validators (it derives the hash from its own configuration; the suite compares the
  two) and holds zero blocks of its own. It reached a VALIDATED verdict at three distinct committed
  heights and stalled on NONE. The control above is what keeps that reading honest: the same binary,
  denied its providers, validates nothing.

*What closed the last leg:* the box could not reproduce a block touching two committed-state classes
at once. The recompute composed slashes, bond registrations and TTL expiry by APPENDING each class's
reconstruction, and each derived its post-set from the anchored pre-state alone — so a block touching
two emitted two fold operations for one committed key. The classes now run once over ONE running
post-state, in the order `apply` runs them (registrations → expiry → slashes), and each digest,
per-member leaf and due-bucket leaf is emitted once from the state the last class leaves. The order
is load-bearing rather than cosmetic: `apply` resets `bondRegHeight` inside the registration loop and
the sweep reads that map afterwards, so a validator renewing on the very height its bond falls due
keeps its standing and its bucket leaf moves once. On this topology that is most blocks.

*What the fix also closed, and it was sharper than a stall.* Measured against the HONEST committed
root the compound block mismatched and the box stalled — safe, and what every shipped ablation
observed. But a real proposer commits the root ITS OWN fold produced, and against that root the box
returned no objection: the duplicate operations carried a byte-identical pre-state value and proof,
so every one of them verified, the fold took whichever was appended last, and the terminal equality
passed by construction. That is box-accept with node-reject, reached with no forgery at all, and the
accepted state contradicted itself — the per-member leaf recorded an eviction the whole-set digest
covering it still counted. It was contained only by the door's accept downgrade. The pins that
recorded it are retired and replaced by the straight assertion that a compound block folds to the
root `apply` commits, with one fold operation per committed key.

*The two risks the adversarial half was expected to run into, and what actually happened.* Neither
bit. Pinning a seat to one core changes the CADENCE of a suite whose budgets were sized without it,
and a floor-spec seat competes for the same two-CPU docker VM as the attackers — so a first run
could time out for a host reason rather than a product one. In the event NO budget was raised:
`redteam` cleared its existing 90 s and 60 s windows on three consecutive runs and `sybil` cleared
its existing drain sweeps, on a 2-CPU / 3.8 GiB guest, with the attackers running beside the pinned
seat. The peaks make the reason plain — the seats that carry the attack run at 1–4% of the ceiling,
so one core is not the constraint at this scale.

*One correction the measurement forced, and it was the harness rather than the product.* The first
version of `sybil`'s load line reported the C2 `nakamoto N bonds` metric as the size of what the
anchor was carrying. That metric is printed on a sweep that can predate the drain block entirely,
so it read 0 identities on a run where a registration demonstrably committed — a number that would
have travelled next to the peak and made it look like a measurement of an idle anchor. The line now
sums the `bond-regs` field of the daemon's own committed-block line, which is what the seat actually
verified and committed.

*And if a pinned seat ever OOMs, that is the finding, not a tuning problem.* Build-immutable 8 says
an unbounded system on a small box is unsafe rather than slow. Both suites read `.State.OOMKilled`
and report the kill as a FINDING to instrument and reduce to a local repro, rather than raising a
limit around it.

*What is not claimed:* that the box PARTICIPATES. Its door maps Accept to a downgrade by design, so
it audits and reports, adopts nothing, and advances no head. Taking that downgrade is **item 20**,
with its own preconditions, and is the owner's call.

**15. The floor box can post the bond its disk allows.** ✅ *done*
*Done:* the plot is sealed to disk block by block and answered by sparse reads, so residency
is the leaves and their tree rather than the plot's size. A 5 GiB plot needs ~247 MiB
against a 1 GiB budget, where it previously needed 6,219 MiB.
*Why it is on this list:* standing is proportional to bonded size. When the largest plot a
node can hold was set by its memory, the biggest bond a small operator could post was a
sixth of the disk they bought, and consensus weight concentrated on larger machines for no
reason anyone chose.
*Evidence:* unit → e2e. A byte-identical-plot test proves the streamed and resident seals
commit the same bond and that a disk-backed plot answers a live challenge that verifies.

**16. Full history fits a volunteer.** ✅ *done*
*Done:* the archival tier keeps every block to genesis and keeps heavy possession proofs for
a bounded window rather than forever. The model gated today is five years of full history with 37
signers (Aslan's cap of 32 bonded validators plus five anchors), inside a 600 GiB budget
(`core/chain/trustplane_growth_budget_test.go`). It replaces an earlier estimate of ~104 GiB at 100
validators, made for smaller proofs.
*Why it is on this list:* a validator republishes a multi-megabyte possession proof every few
minutes to hold its standing, so retained proof volume grows with the number of independent
operators — making a more decentralized network one that fewer parties can archive, and the
deep past the property of whoever can afford terabytes.
*Evidence:* unit → integration.

**17. The economy mints nothing, and the core squeeze is measured.** ✅ *held — unit and e2e on all
four clauses, the repair flow on local docker and on an ECONOMY=1 field sheet, and the measurement*
Balance-lane credit
never becomes consensus standing; a colluding pair strictly loses; repair is funded from the
object's own escrow; a false claim is slashed. Plus core-node net margin at two edge
populations against held-constant demand, reported as a signed number.
*unit → integration → e2e.*

*THE NO-MINTING HALF HAS COVER, UNATTRIBUTED:* `integration/economy` passes, `flow_economy_repair`
and `flow_delivery_lane` run in the cloud, and the γ→1/N firewall — credit never becoming standing —
is asserted directly in `core/credit`'s invariant gate, which is the load-bearing one.

*THE CORE SQUEEZE HAS NOT BEEN MEASURED.* "Core-node net margin at two edge populations against
held-constant demand, REPORTED AS A SIGNED NUMBER" is the T-AR measurement — whether the edge tier
that does most of the work stays a net-positive place to do it. A signed number is the entire point
of the clause, and no run produces one. Note the tension the sheet should not hide: the vision
already accepts witness pricing as the fix for the unpriced core-node externality, so this
measurement is the one that would say whether the acceptance was warranted.

*VERDICT, 2026-11-25.* Driving the clauses found two of them false in the shipped code, and both
are fixed by the owner's decisions.

| Clause | Before | Now | Evidence |
|---|---|---|---|
| Balance-lane credit never becomes standing | True, unguarded: consensus could have imported the ledger. | Guarded. Consensus on the objective (default) path reads committed bonds only. | unit Invariant A; `TestConsensusNeverReadsTheCreditLedger`; e2e single-process settlements leave `Reputation` unmoved |
| A colluding pair strictly loses | False twice: a copy of a never-lost shard drew the escrow; a relay wash broke even. | A bounty needs prior loss (the judge's sweep saw it, or nobody but the claimed holder serves it) and a bonded claimant; a relay settlement burns 1/8, so every wash loses. | `TestClaimWithNoLossIsDenied`, `TestUnbondedClaimantIsDenied`, `TestRelayWashLoopIsAStrictLoss`, `TestRelayBurnIsAtLeastOneCreditOnEverySettlement`, e2e `TestPaidRelaySessionEndToEnd` (ledger total strictly falls) |
| Repair is funded from the object's own escrow | True. | Unchanged, now on an objective bonded network: four anchors, a bonded validator caretaker that claims, a non-voting follower judge that pays. | unit escrow tests; e2e `TestRepairBountyPaysOnTheWire` (the follower pays) |
| A false claim is slashed | False in production: the "slash" lowered a local number consensus never read. | Claims are signed and name their leaf; a judge turns a claim its manifest refutes into a `chain.FalseRepairProof` and sends it to validators; the chain evicts the claimant on every replica. | `TestFalseRepairProofConvictsOnlyASignedFalseClaim`, `TestFalseClaimBecomesSlashEvidence`, `TestFalseRepairClaimIsSlashedOnChain` (in-process network), e2e `TestFalseRepairClaimIsSlashedOverTCP` (a `-forge-repair-claim` caretaker's bond is evicted; the honest run's claimant keeps its bond) |

*THE MEASUREMENT* (`TestCoreMarginAtTwoEdgePopulations`): four anchor validators, the same demand
(four 768 KiB objects, each fetched three times), a 120 s window at the shipped 60 s bond-audit
cadence, every byte a validator moves priced at the serve-mint denomination (393,216 B per credit).

| Storage nodes | Mean margin per validator | Range | Earned | Validator bytes by role (all four) |
|---|---|---|---|---|
| 3 | **−22.9 credits** | −21.3 to −24.9 | 0–3 | consensus 8.2 MB, bond audit 3.7 MB, routing 3.5 MB, storage 24.2 MB |
| 9 | **−15.1 credits** | −9.1 to −19.4 | 0 | consensus 8.2 MB, bond audit 3.7 MB, routing 2.7 MB, storage 9.2 MB |

The core is a net-negative place to work at both populations. Edge growth at held-constant demand
does not squeeze it; it relieves it (+7.8 credits), because storage nodes take storage traffic off the
validators. The deficit is the unpriced core work itself — consensus and bond audits, constant across
both populations — which is the externality witness pricing is accepted to pay for.

*INTEGRATION AND FIELD, 2026-11-25.* `flow_economy_repair` (a bonded validator as paramedic, the judge
relaunched as a non-voting follower with the topology's `follow_args`) passes on local docker
(`LOCAL=1 ECONOMY=1`, 5 pass / 0 gap / 0 fail: paid 12 credits over 2 repairs) and on the cloud sheet
`697dacb9-24055` (default topology plus the ECONOMY stores, t2d, three regions; 30 pass / 0 gap / 0
fail): rows 11-economy-repair (paid 31 credits over 5 repairs), 11b-economy-skim and
11c-economy-horizon. Those tiers carry the repair path — clauses 2 and 3 on the honest side. The
false-claim slash (clause 4) is held at unit, in-process network and multi-process e2e; the firewall
(clause 1) at unit and as a source guard. The
`13b-delivery-settlement` skip is now attributed correctly: the receipt client holds no chain, and the
settlement needs a chain-holding parent.

**18. Core carries nothing.** ✅ *seizure drill with its key-holder control driven to e2e, mutation-checked; naming half gated structurally*
Seize a holder and fail to recover known plaintext, with a
key-holder succeeding on the same objects in the same run; core resolves hashes, never names.
*unit → e2e.*

*THE NAMING HALF IS STRUCTURAL AND THE SEIZURE HALF IS UNDRIVEN.* "Core resolves hashes, never
names" is the Aslan boundary, and it is a property of what the core does not contain rather than
something a run observes. The other half is a drill nobody has built: seize a holder and fail to
recover known plaintext.

*THE PAIRED CONTROL IS WHAT WOULD MAKE IT MEAN ANYTHING,* and the done-condition already names it —
A KEY-HOLDER SUCCEEDING ON THE SAME OBJECTS IN THE SAME RUN. Without that arm, a seizure that
recovers nothing proves only that the seizure was performed badly, which is the vacuity shape this
list rejects everywhere else. Cheap to build, and it is the drill that answers the content-blind
immutable for an outsider.

*VERDICT, 2026-11-23, at main 2ea5b401 plus the change that records it.*
`TestSeizedNetworkYieldsNoPlaintextWhileTheKeyHolderReadsIt` publishes a known plaintext, stops every
process, and reads every byte of all four stores, the validator's included (145 files, 71 MB). The
seizer holds the disks, the plaintext, the file's name and its care link.

| Arm | Result |
|---|---|
| Search every seized byte for the canary, the file name, and a 32-byte window of the plaintext every 997 bytes | Nothing found. Storing private-mode frames unencrypted reddens it at the first `objects/` file. |
| Confirmation attack: encrypt the known plaintext's first chunk as a convergent publish would, look for it | Misses the private publish; FINDS a convergent publish of a second file in the same run, the disclosed cost of `-mode convergent`. The hit is the control that the attack reaches the data. |
| Fetch with the care link | Refused by the client. The cryptographic guarantee is the sealed manifest: the care link carries the layout key only, and the file key is boxed under the content key. |
| Key-holder, same disks restarted | Bit-perfect; a link with one key character changed does not read it. |

The naming half: `TestStoredAndCommittedStructuresCarryNoNames` walks every field reachable from
`chain.Block`, `manifest.Manifest` and `ports.Entry`; the only text is the network's label and the
mode enum. Adding `Name string` to `Entry` reddens it. A name smuggled into a byte field is ungated.

**19. An un-upgraded node stalls, and the network never updates itself.** ✅ *held — all four clauses
driven to e2e; the version-floor advisory built and confirmed in the field (sheet 332bffa5-59810)*
A node that cannot
validate a shipped format stops rather than accepting it and says so while staying alive. A
node whose consensus-reaching configuration diverges from what the chain committed refuses to
start. No version-floor advisory below the signing threshold changes anything, and no node
ever replaces its own binary.
*integration → e2e.*

*THE SUITE EXISTS AND WAS NOT RUN.* `integration/upgrade` is catalogued `slow`, so it is opt-in
behind `FULL=1` and was not among the twelve gate suites in the sweep that produced this list's
current local result. Its own catalog line says it reproduces the format-migration FINDING, so it is
not a formality.

*WHY THIS ONE IS SHARPER THAN ITS PLACE ON THE LIST SUGGESTS.* The stall behaviour is what the
frozen-format immutable RESTS ON: "an un-upgraded node **stalls** at the era boundary rather than
accept a format it cannot validate; that stall is the correct safety-first behaviour." Item 20 ships
disclosed because closing its blocker needs a new era. An era boundary whose stall behaviour has
never been driven is a gap directly under the mechanism the release leans on.

*VERDICT, 2026-11-23, at main 2ea5b401 plus the change that records it.*

| Clause | Result | Tier |
|---|---|---|
| Stops on a format it cannot validate, says so, stays alive | Held. A running validator handed a block one format past its own over real TCP refuses it, keeps its head, logs `foreign-format:` at warn with the remedy, and answers head probes. Before this change the refusal was silent: debug-level on two paths and unlogged on the commit path. | e2e (`TestRunningValidatorStallsLoudlyOnALaterEraBlock`), node, mutation-checked |
| Refuses to start on a chain it cannot read | Held. `integration/upgrade` from v0.1.1: HEAD refuses, names the loss, leaves `chain.cbor` byte-identical, and under `-accept-chain-loss` keeps it as `.rejected-<unix>`. The names registered in that chain go with it. | docker |
| Refuses to start when its consensus config diverges | Held. | e2e (`e2e/consensus_config_bind_test.go`) |
| Upgrades cleanly within the versioned formats | Held. ce6e4316 (main before the disk state tree and the append-only chain log) to HEAD, whole-swarm and rolling: the chain reloads at the head V1 itself reported, content bit-perfect. | docker |
| No node replaces its own binary | Held, structurally: no shipped code locates or execs its own binary. | source gate (`TestNoShippedCodeReplacesItsOwnBinary`) |
| No version-floor advisory below the signing threshold changes anything | Held. Genesis commits the maintainer keys and threshold (at least 2). An advisory carrying fewer distinct maintainer signatures, or signed for another network, is refused by the daemon and by block validity on both the full-node and floor-box paths, and nothing is in force. The threshold's advisory commits on every replica; the grace period counts in blocks from its committed height; a recall lifts it; a replay is refused as stale. | unit (`TestOnlyAThresholdOfDistinctMaintainersDeclaresAFloor`, `TestAdvisoryBlockVerdictFollowsTheGenesisMaintainers`), model-check (leave-one-out `versionFloorProbe`, the floor-box differential), node (`TestVersionFloorWarnsThenRefusesConsensusFromOldReleases`), e2e (`TestVersionFloorOverTCP`), mutation-checked, field (sheet `332bffa5-59810`, VERSION_FLOOR=1, row `19-version-floor` PASS, 29/0/0) |

*THE VERSION-FLOOR ADVISORY, 2026-11-26.* Owner decisions 2026-11-25: a genesis-committed maintainer
key set at a k-of-n threshold; the advisory rides a block and its grace is counted in blocks; the
enforce tier makes patched validators refuse proposals, votes and validator submissions from nodes
advertising a release below the floor, while content, chain sync and publishing are untouched.
Notice and urgent only warn, on the daemon's console, its log and `/api/status`. `silt advisory`
makes maintainer keys and signs, shows and submits an advisory. Over TCP, four validators with one
on the old release: the advisory commits on all four, the old node warns, after the grace the three
upgraded validators refuse its consensus messages, the chain stays live and the old node follows it
and still serves content, and a recall lifts the floor. In the field (sheet `332bffa5-59810`, four
validators across three regions, val-d on the old release): one maintainer's advisory was refused
with nothing in force; the threshold's committed, val-d warned, val-a reported one validator below
the floor and then refused four of val-d's consensus messages while the chain advanced and val-d
followed; the recall lifted it, and the rest of the sheet ran after it at 29 pass, 0 gap, 0 fail.

*THE HAZARD THE FIRST RUN FOUND.* With three equal validators and one old, enforcement HALTED the
chain: an enforced floor removes the old releases' weight from a quorum that needs more than
two-thirds of it. That is the halt R4 names, and it is why no single key may declare a floor. The
maintainers' instrument against it is the adoption readout every node now reports under
`chain.versionFloor` (validators below the floor, unheard, and the bonded share below, in
permille), driven at node and e2e. It is advisory: nothing stops a threshold of maintainers from
enforcing a floor that halts the chain.

The release number a node advertises is its own claim. A floor asks honest operators to upgrade; it
does not authenticate builds.

**20. The floor box's verdict counts, or it is disclosed that it does not.** ✅ *held — FLIPPED: every precondition closed, the differential exact; unit, model-check, e2e, the floor integration suite and the field row*
*Done:* a validator on the floor spec returns the SAME verdict set as a tree-holding node —
Accept for a block a full node accepts, Reject for one it refuses, a stall only where it
genuinely cannot see — established from committed roots and witnesses alone.
*Why it is on this list:* `VISION.md` calls the witness-validating posture **settled** and claims
"**same security as a tree-holding node**, narrower self-sufficiency". A box that audits and
adopts nothing is not that validator. Leaving the verdict withheld is the deviation from canon;
the flip is the alignment. So this ships either green or **disclosed** — it does not ship silent.
*Evidence:* unit → consensus model-check → e2e → field.

*Before the flip of 2026-11-25* (below), `(*Box).Validate` (`core/chain/floorbox_box_v5.go`) ran the
composition and threw its Accept away. The change was one line, so that it was reviewed on its own.
The function ended:

```go
out, err := ValidateCommitV5(v, &b)
if out == Accept {
    return IndeterminateTrustlessly, ErrRecomputeGated // the flip is not this round
}
```

*It was not a missing accept path.* `ValidateCommitV5` is THE ONE accept composition: the full node
runs it over `liveView` at both write entries and accepts on Accept; the box ran the same function
over `provenView` and threw the Accept away. `StateView` is sealed, so there is no third door. A
VALIDATED verdict in the field suite meant the composition had reached accept and this line
suppressed it.

*It is the owner's call, not a builder's,* under the frozen-format immutable: it changes which
nodes may say yes to a block, so the fleet would hold two classes of validator whose accept sets
must be provably identical. That is a validity-rule claim at the "deliberate, reviewed consensus"
bar, not a refactor.

*Preconditions — the flip is not sound until each is closed:*

1. ~~**A bound on committed-set membership.**~~ **— CLOSED for bonded and qualified; named for
   slashed.** The bound needed no new mechanism: two shipped validity rules compose into one.
   `RegCap` caps registrations per block after the same-id fold, fresh and renewal together, and
   the TTL sweep evicts every id whose latest registration is older than `BondTTLBlocks`. A bonded
   id must therefore have registered inside the last `ttl` blocks, each admitting at most `RegCap`
   distinct ids, so `|bonded| <= RegCap * (BondTTLBlocks + 1)`, and `qualified` is a subset that
   inherits it. Driven in `core/chain/membership_bound_v5_test.go`: 480 fresh registrations across
   12 blocks at TTL 2 collapse to exactly the ceiling; ablate the sweep and the gate reddens. At
   the shipped objective defaults (`RegCap` 256, TTL 32) the ceiling is **8,448**, against the ~100
   bonded validators the finished system describes, and the filed size measurement puts the member
   list at ~0.27 MB there — the O(registry) term is real and bounded two orders of magnitude below
   where it bites (at 1,000,000 members the prover's build costs 1,222 MB of live heap).
   TWO RESIDUALS, gated rather than rounded away: the bound is CONDITIONAL on the TTL, and a swarm
   that disables it has none; and `slashed` is MONOTONIC — apply never evicts a slashed id, so that
   keyspace grows with every attributable equivocation for the life of the chain and has no
   ceiling to assert. The test asserts its monotonicity instead, so if slashing ever became
   reversible both the defence and this cost argument re-open.
2. ~~**A bound on per-block verification cost.**~~ **— CLOSED.** `validateCarrier` verified an
   ed25519 signature for every `LastCommit` entry with no count checked first, so the work one
   block could demand was bounded only by the transport frame: ~1.3M entries, ~68 s of single-core
   verification, from any peer that can send a block. It now checks the COUNT before any signature,
   against a ceiling derived from the chain's own committed configuration — `carrierCap` returns
   `RegCap * (BondTTLBlocks + 1)`, which is precondition 1's membership bound restated as a count,
   because a carrier holds at most one precommit per qualified validator and the duplicate-id
   refusal enforces the "at most one". At the shipped defaults that is 8,448 entries, ~0.44 s.
   NO NEW SECURITY PARAMETER: the rule refuses only carriers no honest proposer could have built,
   which makes it a strict narrowing. ZERO MEANS UNCAPPED, honestly — a chain with no re-challenge
   cadence has no bounded qualified set to derive a ceiling from, and that is the trusted posture
   where the threat does not apply. `BondTTLBlocks` is consensus-critical and genesis-bound, so
   every replica derives the same ceiling. The ordering is the rule and is gated directly: entries
   whose signatures cannot verify are refused for SIZE, proving the count ran first.
3. **The anchor — DECIDED, and it lands with the flip.** The rule is that an ACCEPTING box must be
   anchored on an operator checkpoint. Without `-ws-checkpoint` a box pins on a provider's reported
   head — trust-on-first-use, disclosed on the line it prints — which is acceptable for an auditor
   and not for a validator, because an accepting box anchored that way inherits its provider's
   choice of history. It is not implemented separately ON PURPOSE: there is no accepting posture to
   attach the requirement to, so a flag added now would gate nothing and could not be driven red.
   It is a daemon refusal in the same idiom as the cold-start one, in the same commit as the flip.
4. ~~**A pruned block's body is not bound to its hash.**~~ **— CLOSED for v5 (era 4), which is every
   block after genesis at the shipped `-era4-activation-height` of 1.** A v5 block's hash preimage
   folds each heavy payload by digest (`BondReg.AnswerDigest`, `Block.SlashesDigest`), validity
   requires each digest to equal its content (`validateBlockDigests`), and `Prune` therefore sets no
   `Pruned` token on a v5 block: the pruned body recomputes its own hash, so rewriting its carrier,
   state root or entries moves the hash (`TestPrunedV5BlockIsSelfCovering`). The box additionally
   refuses to judge any block whose heavy proofs are shed (`ErrPrunedBlockUnreproducible`). The hole
   remains for PRE-v5 history only — a network that activated era 4 late — and the box never judges
   such a block. The original statement, kept for the record: **— THE BLOCKER, and the owner ruled it
   must be closed first (2026-09-15).** For a pruned block the hash is a stored linkage token rather than a
   content commitment, so an adversary can keep the token and the real signatures while rewriting
   the body — including the carrier that seats validators. Closing it means the block must carry a
   commitment that SURVIVES pruning, which is a FORMAT change and therefore a new era, not a
   validity tightening. That does not happen before 2026-09-27.

*THE CONSEQUENCE IN SEPTEMBER, since replaced by the flip below.* This item was to ship **disclosed
rather than fixed**, which is what the September date's rule asked of anything not green. The floor box audits and reports; it adopts
nothing and advances no head; and the release says so rather than letting "validated" be read as
"participating". `VISION.md` calls the witness-validating posture settled with "same security as a
tree-holding node" — that is the destination, and at this release the box does not reach it. The
gap is recorded here, in item 14, and in the daemon's own verdict line.

*A NOTE ON WHY THE BAR IS THE OWNER'S, since the builder argued the other way.* The case for
accepting the pruned-body residual was that it is not specific to an accepting box: a full node
replaying a rewritten pruned ancestor has the same exposure today, so the box would inherit a
chain-wide residual rather than create one. The owner's call is that a box whose verdict COUNTS
must not be flipped on while a block's body can be rewritten under its hash, whoever else shares
the exposure. That is the conservative direction, and it is the one the frozen-format immutable
points at.

*And one gate this item must add rather than inherit:* a differential that drives the SAME
composition over `liveView` and `provenView` across a block corpus and requires the two verdict
sets to be identical. Flipping without it asserts "same security" rather than demonstrating it.
**— BUILT, 2026-11-25:** `TestFloorBoxAndFullNodeReturnTheSameVerdicts` drives eighteen blocks —
honest entries, revocations, un-revocations, bond registrations, false-repair slashes and
issuer-key registrations, and blocks broken in one rule each — through the full node's `liveView`
and through the box's own door over the production `WitnessProvider`. Every verdict matches EXCEPT
ONE, pinned: the box STALLS on an honest issuer-key registration, which the node accepts. Applying
one prunes whole epoch buckets of `issuerKeyCommit`, and the state tree carries no completeness
digest for a bucket (unlike the TTL sweep's `dueBucket`), so the box cannot prove what the delete
removed. Closing it is a state-format change. Disabling the box's state-root recompute reddens the
forged-root case and the pin.
**— CLOSED, 2026-11-25 (no new era: there is no live chain, so v5 changed in place, by the
owner's call).** The keyspace is now one leaf per epoch bucket plus an index of the epochs present,
so every write a registration makes is a point the box derives and proves (class I,
`floorbox_recompute_stateroot_issuerkey_v5.go`). The differential matches on all eighteen blocks.

*THE FLIP, 2026-11-25.* `(*Box).Validate` returns the composition's verdict. Landed with it: the
anchor rule (precondition 3) — the daemon refuses `-floor-box` without a checkpoint, from
`-ws-checkpoint` or from the release itself, and the trust-on-first-use path is gone — and the box asking its providers to hold the pinned head while it
waits (a provider keeps snapshots only for heads it was asked about, so without it the block above a
checkpoint found no provider able to witness its pre-state). Evidence: unit (the differential, the
cold auditor accepting what its witness covers and never a forged root); e2e
`TestFloorBoxAcceptsTheNetworksNextBlockOverTCP` (a checkpointed box ACCEPTS the block committed
above it; an unanchored box refuses to start; removing the pin hold makes it stall); the floor
integration suite on local docker (`integration/floor/run.sh`, PASS: under a kernel-enforced
2 GiB, the witness box accepted heights 25, 27 and 28 at fresh checkpoints, refused and stalled
nothing; the no-provider control stalled and never accepted). Field: sheet `ab2fd4bd-23660` (default
topology, t2d, three regions) grades PASS, 28 pass / 0 gap / 0 fail; row `20-floor-box` — fetch-1
relaunched as a floor box with no replica, anchored on val-a's checkpoint 13, ACCEPTED height 14
against witnesses from the validators.

*What the flip does NOT deliver on its own, stated so it is not read as more:* participation.
The daemon moves the box's pin to each block it accepts, so the box follows the chain from its own
verdicts (`startFloorBox` in `cmd/silt/daemon.go`). It holds no state tree, appends no block, and
signs and proposes nothing. The flip buys a true verdict, not a participating validator.

## Tier C — field

**21. Publish and fetch work on the internet as it is.** ✅ *held — two consecutive full-topology field sheets, 2026-11-27: `21-impaired-commit` (the chain kept committing under delay 80 ms ± 20 ms, 1% loss and 25% reordering on every validator's egress, with publishing continuous) and `21-cross-region-cold-fetch` (bit-perfect from a NATed us-west1 publisher to a cold europe-west1 seat) PASS on both; sheets `b1f1de29-30885` (26/1/1) and `65c6182b-98679` (28/0/0). The September record below is kept in full as the history of the wedge.*
A NATed publisher in one region, a cold fetcher in another, bit-perfect bytes inside a bound
derived from the deployed configuration. The chain keeps committing under sustained load with
injected latency, jitter, loss and reordering.
*field.* Run it early: a failure needs time to reduce to a local reproduction.

*BOTH HALVES WERE UNBUILT, and the sheet read as though they were not.* `9-cross-nat` fetches on
`nat-2` — the other side of the SAME NAT subnet in the SAME region, because `topology.py` pins every
natted node to a single NAT subnet in the default region by construction. That proves the relay
path and it is not this claim. And no impairment existed anywhere on the cloud sheet: the four
conditions build-immutable #5 names are certified nightly on an impaired LOOPBACK
(`integration/adversarial`), over real daemons and real TCP, which is the e2e tier and not the
field one. Two flows now carry the two halves.

*THE BOUND IS READ FROM THE CLIENT, because the harness was deriving it from the wrong process.*
`FETCH_SLO_S` is documented as `-request-timeout 8s` × the daemon's retries ≈ 34 s/leg. The
publish/fetch client is a SEPARATE process and takes none of the daemon's flags — its per-attempt
deadline is its own — so that arithmetic describes a process that performs no fetch. The client now
narrates the posture it holds (per-RPC worst case with retries and backoff, holder-dial deadline,
sweep schedule, provider count, and the ceiling it enforces on itself) and
`21-cross-region-cold-fetch` builds its bound out of those numbers. A deployment that widens its
deadlines for a worse path widens the bound with them. The stale note stays where it is, corrected
in place, because older flows still grade against it.

*THE COLD FETCHER IS CHOSEN, NOT NAMED, AND ITS COLDNESS IS ASSERTED.* The flow reads the regions
off the deployed node map, takes the first eligible seat outside the publisher's region, and then
disqualifies any candidate that appears in the object's committed holder set — a fetch from a holder
measures a local disk read with a cross-region label on it. On the shipped topology that selects the
europe-west1 seat against a us-west1 publisher.

*ONE PRODUCT DEFECT, FOUND BEFORE ANY SPEND: the publish/fetch client ran with RPC retries OFF.*
A single dropped or slow packet evicted the peer it was talking to and negative-cached it. The
client's whole routing table at start-up is the bootstrap peers named on its command line, so on a
one-peer `-peers` that is its entire route into the network: one lost packet and the operation has
nobody left to ask. The daemon flag that sets this says what the value means — "0 = evict on the
first miss (fast/trusted LAN only)" — and the client, the only silt process an ordinary user runs,
was holding it. The comment above the client's configuration asserted the opposite ("it inherits the
retry"); it did not. Gated by `core/node/swarmclient_test.go`, which loses exactly one packet and
delivers every packet after it, with a vacuity arm and a retry-removed ablation.

*A SECOND PRODUCT DEFECT, and this one hid a diagnosis.* A publish waits for its entry to COMMIT on
a 360 s budget derived from the synchronizer's escape bound, whose own comment says "a client window
below the chain's in-spec height cost manufactures failure verdicts for healthy commits". The CLI's
whole-operation cap was a bare 5-minute literal — BELOW it — so the inner budget was unreachable
from the command line, every time, on exactly the slow paths it exists to tolerate, and the caller
heard `swarm operation timed out` instead of `accepted but not committed within 6m0s — the consensus
gather did not finish; see the validators' -log debug`. The cap is now derived from the budget it
wraps plus the legs the client runs first, 6m39s at shipped values, gated in
`cmd/silt/clientceiling_test.go` and driven red on the literal. Confirmed on the wire: the impaired
run below now prints the registry's own sentence where it used to print the generic one.

*THE IMPAIRMENT IS SHAPED NARROWLY, AND CANNOT PASS VACUOUSLY.* netem on the root qdisc would
degrade the IAP channel the sheet polls over, and a lost verdict is indistinguishable from a lost
block. So the interface takes a `prio` root and the impairment hangs off one band, with `u32`
filters steering only the swarm's own subnets — derived from the addresses the run deployed — into
it. Two controls run every time: the qdisc is read back on every seat, and a seat that will not take
the shaping aborts the flow rather than contributing a clean number; and netem's OWN counters must
show swarm packets crossing the impaired band, so shaping that steered nothing reports NOT CREDITED
and fails instead of grading a clean network with an adverse label on it.

*DRIVEN LOCALLY, 2026-09-18, one condition at a time against a no-op control.* Same box, same
cohort, minutes apart. Every arm credited on all four validator seats by netem's own counters.

| profile | max inter-commit gap | heights | publishes landed |
|---|---|---|---|
| CONTROL — shaping present, `delay 0ms` | 4 s | 3 | 1/1 |
| latency + jitter — `delay 80ms 20ms distribution normal` | 44 s | 1 | 1/1 |
| loss — `loss 1%` (24/9/11/9 packets dropped) | 32 s | 2 | 1/1 |
| reordering — `delay 20ms reorder 25% 50%` | 26 s | 1 | 1/1 |
| **all four at once** | **802 s — 3.6× the bound** | **0** | **0/2** |

*THE CONTROL IS WHAT MAKES THAT TABLE MEAN ANYTHING.* At `delay 0ms` the shaping machinery is
present and credited and the chain commits three heights with a 4 s worst gap, so neither the qdisc
nor the box nor the harness is the cost. Each condition ALONE then sits inside the 220 s escape
bound with room to spare. The composition does not: the chain went 802 s without committing, no
publish landed, and the registry reported that the consensus gather did not finish. The conditions
compose super-additively — 44 + 32 + 26 individually against >802 s together.

*WHAT THAT IS AND IS NOT EVIDENCE OF.* It is a reproduced, controlled observation that the four
conditions cost far more together than apart on this hardware. It is NOT yet a product verdict: the
box is a 2-CPU docker VM carrying thirteen containers, and this project's own record has that VM's
per-height cadence swinging threefold between runs of an unchanged suite. The absolute seconds are
the box's. The SHAPE — four arms inside the bound, the composition far outside it, with a 4 s
control between them — is what the field tier has to confirm or refute on real hardware with one
node per machine. That is the question only the cloud can answer, and it is the question this item
exists to ask.

*THREE HARNESS DEFECTS WERE FOUND BY DRIVING THE FLOWS, all of the "a bound that does not bound what
it appears to" family this sheet has paid for before.* The teardown check read its answer through a
pipeline, and this file runs under `pipefail`, so it took its status from a remote `grep -c` whose
count was zero rather than from the comparison — it reported "the impairment did NOT come off" about
four interfaces that were already clean, which is a verdict naming the wrong cause standing in front
of the result it was guarding. The wall was priced at a clean network's block time while the flow
graded against the escape bound, so it could report ZERO heights for a reason that was the wall's.
And the publish was run through a 90 s transport timeout while the client's own ceiling is minutes,
so the landed-publish count was the harness's number rather than the product's. All three are fixed
and the reasons are written where they bit.

*THE FIELD TIER IS DRIVEN, run `5adb538-9631` — 17 nodes, 4 validators, three regions, torn down
with zero orphans.* **22 pass · 1 gap · 1 fail · 6 skip.** Every flow that passed before still
passes with both client fixes in the shipped binary, so neither is a regression. The gap and the
fail are the two new flows, and they say opposite things.

*THE FIRST HALF IS GREEN, AND THE BOUND IS THE CLIENT'S OWN.* A NATed publisher in **us-west1**
scattered an object it could only reach the network through the relay to publish; the coldest
out-of-region seat, **us-east1**, held 3 of the object's 16 columns and pulled the rest across the
region boundary; the bytes came back **BIT-PERFECT in 13 s against a 133 s bound** the client's
posture derives over 4 chunks, inside its own 399 s operation ceiling. Every term in that bound came
off the line the client printed.

*AND IT IS STRONGER AT HEAD, on the FIRST drive of the sheet rather than a re-drive.* Run
`d531fbf-90914` grades this row **PASS** where `5adb538-9631`'s sheet recorded a gap: the chosen
out-of-region seat `val-b` (us-east1) held **0 of the object's 16 columns** — not 3 — and pulled
every one of them across the region boundary over the relay from a NATed publisher in us-west1,
bit-perfect in **10 s against the same 133 s derived bound** and the same 399 s ceiling. A seat
holding none of the object is the strongest form of the claim and the form the flow originally asked
for and could not find; the scoring rewrite is what let the sheet select it. This half of item 21 is
now green at the field tier without a re-drive standing behind it.

*"COLD" HAD TO BECOME A QUANTITY, and the first drive is what taught it.* The flow originally
required a seat holding NONE of the object, and on a seventeen-node swarm at the shipped replication
no such seat exists — an eight-chunk publish scatters twenty-odd placements over a dozen eligible
holders, so every candidate was disqualified and the flow reported itself untestable. What the claim
actually needs is a fetcher that cannot assemble the object without crossing the wire, so the flow
now scores each out-of-region candidate by how many columns it already holds, takes the coldest,
disqualifies only one holding every column, and carries the count into the verdict. A verdict that
hid how cold the seat was would be claiming more than it measured.

*THE SECOND HALF FAILS IN THE FIELD, and it is the composition that fails.* Same shape as the local
reduction, on real hardware, one node per machine, across three regions. Every arm credited on all
four validator seats by netem's own counters; interfaces verified clean after every arm.

| profile | max inter-commit gap | heights | publishes landed |
|---|---|---|---|
| CONTROL — shaping present, `delay 0ms` | 62 s | 1 | 1/1 |
| latency + jitter — `delay 80ms 20ms distribution normal` | 55 s | 1 | 1/1 |
| loss — `loss 1%` (340/574/737/351 packets dropped) | 165 s | 1 | 1/1 |
| reordering — `delay 20ms reorder 25% 50%` | 47 s | 1 | 1/1 |
| **all four at once** | **843 s — 3.8× the bound** | **0** | **0/2** |

*No single condition breaks it.* Loss is the costliest alone — 165 s against a 62 s control, 2.7× —
and still lands inside the 220 s escape bound. Latency and reordering are indistinguishable from the
control at this scale. Put together, the chain went **843 s without committing**, no publish landed,
and the registry reported `accepted but not committed within 6m0s — the consensus gather did not
finish`. The local box gave 802 s for the same profile. Two very different machines, the same shape
and the same order.

*SO THIS ITEM'S SECOND CLAIM IS NOT HELD, and the finding is specific.* "The chain keeps committing
under sustained load with injected latency, jitter, loss and reordering" is false as stated: it keeps
committing under each of them and stops under all of them. That is a composition failure, not a
threshold one, and it is the shape build-immutable #5 is least equipped to catch — the nightly netem
gate drives one arm per run, by design, so the interaction has never been exercised anywhere.

*THE MECHANISM IS NAMED, from the validators' own `-log debug` journals across an impaired window
rather than from another run.* Driven locally 2026-09-18, reproducing the field shape a third time:
749 s without a commit, zero heights, 0 of 2 publishes landed, impairment credited by netem's own
counters on all four validator seats.

**The failure is that the chain stops committing under all four conditions at once BECAUSE every
consensus proposal carries the full ~1.5 MB space-time bond proof (`BondReg.Answer`) on the critical
path, and its per-attempt transport deadline is sized from an ASSUMED 256 KiB/s floor
(`RequestSizeFloorBytesPerSec`) that the four-condition wire does not deliver.** Measured on the
impaired validator links: 53–181 KB/s, 0.2×–0.7× the assumed floor, because reordering and loss
TOGETHER keep cubic permanently in recovery in a way neither does alone. The attester does receive
the block and does prepare it — and its signed reply lands after the proposer has already declared
the attempt timed out and re-sent the whole 1.5 MB on the same shared, ordered per-peer TLS
connection. Each retry adds another 1.5 MB to a queue draining at ~110 KB/s, which lowers the
delivered rate further, so no attempt in the ladder ever fits.

*THE ARITHMETIC CLOSES, which is what makes this an attribution rather than a story.*

| quantity | value |
|---|---|
| proposal size | `bytes=1575208`, `regs=1` — one space-time proof, on EVERY block h1–h5 |
| per-attempt deadline | 8 s base + 1,575,208 B / 262,144 B/s = **14.009 s** |
| first copy finishes arriving at val-c | `gather/prepare: PREPARED` at **t+14.004 s** |
| whole ladder (4 attempts + 1.75 s backoff) | predicted 57.8 s, observed **57.43 s**, `NO PREPARE QUORUM … gathered=0 needed=2` |
| the same 1.5 MB gather, unimpaired, minutes earlier | **19 ms** |

The block finishes crossing at the instant the sender stops waiting for it, leaving 5 ms for a reply
that needs a full round trip. That is the whole failure in one line.

*THE RETRY LADDER FEEDS THE CONGESTION IT IS RECOVERING FROM, and the attesters' journals prove it.*
All three attesters logged `gather/prepare: PREPARED` for val-a's h5 r1 block FOUR times each — once
per retry — the last copies landing 86 s AFTER the gather that sent them had already terminated. Four
attempts × three attesters × 1.5 MB is 18 MB pushed onto links delivering ~110 KB/s, for one round of
one height that was already declared failed. Sampled `ss -tin` on val-a → val-d through the window:

| t+ | Send-Q | cwnd | rtt | `dsack_dups` | delivery_rate |
|---|---|---|---|---|---|
| 91 s | 1.93 MB | 16 | 158 ms | 309 | 181 KB/s |
| 112 s | 2.43 MB | 4 | 139 ms | 395 | 76 KB/s |
| 132 s | 1.63 MB | 9 | 163 ms | 468 | **53 KB/s** |
| 152 s | 1.28 MB | 11 | 155 ms | 564 | 79 KB/s |
| 172 s | 2.33 MB | 10 | 140 ms | 649 | 63 KB/s |

A standing 1.3–2.4 MB backlog that never drains, with spurious-retransmit counts climbing
monotonically. Any consensus frame written into it — a 200-byte round-change included — waits
8–40 s before its first byte reaches the wire.

*AND THE BACKLOG IS ONLY ON THE LINKS CARRYING THE PROOF.* Under the identical shaping, val-a's links
to store-1, store-2, relay and fetch-1 sat at `sendq=0` the whole window. The bulk traffic starving
consensus is CONSENSUS'S OWN payload, not the storage plane — which is the opposite of the obvious
guess and is why this had to be measured rather than reasoned about.

*CLIMBING THE ROUND LADDER CANNOT ESCAPE IT.* At h5 r2 val-c proposed and its attesters prepared at
+25 s and +33 s against the same fixed 14.0 s deadline; val-c had already advanced to r3. The
synchronizer's escape is an INCREASING ROUND DURATION (`sweepsForRound`: 2, 3, 5, 8 … sweeps × 30 s
`ChainSyncInterval`). The thing that fails is a FIXED per-attempt transport deadline against a link
the previous round's undrained copies have already slowed. The escape is orthogonal to the failure,
so each additional round adds backlog and makes the next one worse. That is why this is a wedge
rather than a slowdown, and why the 220 s escape bound was never going to cover it.

*THIS PROMOTES A RESIDUAL THIS SHEET ALREADY CARRIES.* "The bonded set is capped by bandwidth", under
*Known open*, says each validator republishes a multi-megabyte possession proof every few minutes and
every other validator must receive and verify all of it. That residual is worse than carried: at
FOUR validators, on the everyday impaired internet build-immutable #5 names as the default case, the
renewal traffic does not merely cap the practical set size — it stops the chain.

*A SECOND FAILURE THE INSTRUMENTATION TURNED UP, and it is a build-immutable #8 hit.* Under the same
profile every shaped validator's resident set grows MONOTONICALLY with no plateau, and one was
OOM-killed. RSS sampled every ~34 s through one 12-minute window:

| node | shaped? | t+0 | t+374 | t+748 | cgroup `memory.events` |
|---|---|---|---|---|---|
| val-d | yes | 48 MB | 436 MB | **1054 MB** | **`oom_kill 1`**, peak 1075 MiB (1.05 GiB) |
| val-b | yes | 58 MB | 359 MB | 906 MB | peak 1.010 GiB |
| val-a | yes | 47 MB | 316 MB | 749 MB | peak 0.937 GiB |
| val-c | yes | 64 MB | 221 MB | 463 MB | peak 0.674 GiB |
| `adversary` — a bonded chain-holder, egress **NOT** shaped | no | 45 MB | 83 MB | 73 MB | flat all window |

The unshaped control is what makes that column a measurement: same run, same box, same blocks, flat
at 70–95 MB while every shaped seat climbs an order of magnitude.

*IT REPRODUCED ON A SECOND RUN, on a freshly provisioned fleet.* Same profile, same seat role,
`oom_kill 1` again, and a higher peak: 1223 MiB against the first run's 1075 MiB, with the other
three seats at 642–815 MiB. The chain verdict reproduced with it — 747 s without a commit against
the first run's 749 s. Two runs, two OOM kills, the same order on both.

*ITS CAUSE IS AT THE SOURCE, not inferred.* `tcpnet.(*Transport).Send` marshals each frame and hands
it to `go t.deliver(…)` — one unbounded goroutine per frame — and each goroutine RETAINS its whole
marshalled frame while it waits on the per-peer write mutex `peerConn.wmu` and then on a socket whose
send buffer already holds megabytes. The inbound path has a 256 MB gate with per-peer fairness
(`adapters/tcpnet/inbound.go`); there is no outbound equivalent. Profiled on a second run with
`DEBUG_PROFILE=1`:

| goroutines, total | clean | t+0 | t+130 | t+260 | t+390 | t+520 | t+650 |
|---|---|---|---|---|---|---|---|
| val-d | 26 | 26 | 160 | 451 | 761 | 1101 | **1449** |
| val-a | 30 | 30 | 87 | 172 | 339 | 445 | **708** |

No plateau in eleven minutes. Where they are, at the two sampled depths:

| | t+130 s | t+260 s |
|---|---|---|
| val-d in `deliver` → `peerConn.write` | **134 of 160 (84%)**, 130 parked on `wmu` | **425 of 451 (94%)**, 421 parked |
| val-a in `deliver` → `peerConn.write` | **56 of 87 (64%)**, 54 parked on `wmu` | **141 of 172 (82%)**, 138 parked |

Nothing else grows. The whole goroutine population IS the outbound backlog, and the fraction parked
on one peer's write mutex rises with it — 84% to 94% on val-d across two minutes. Each of those
goroutines holds its own marshalled frame, so the count IS the memory curve, counted.

The heap agrees from the other side: at t+130 s `cbor.(*encMode).Marshal` — which is `Send`'s own
frame encode — held **70.4% of val-d's live heap (65.0 MB of 92 MB)** and 43.9% of val-a's. The live
heap IS the retained outbound frames.

*WHAT THAT SECOND FINDING DOES NOT CLAIM.* These containers carry no cgroup ceiling — the LOCAL
provisioner sets no `mem_limit` — so val-d's kill came from VM-wide pressure, not from a 2 GiB limit
being crossed. What is measured is the SLOPE and its attribution: monotone growth to 1075 MiB with
no plateau, in a structure that has no bound at all. Item 14's memory-ceiling leg measured honest
load at depth (12% of the ceiling) and three adversarial seats (1–4%); none of them is a validator
under the composed impairment, and item 14 already says how to read this — "*if a pinned seat ever
OOMs, that is the finding, not a tuning problem.*" Whether a cgroup-pinned floor seat OOMs under this
profile is a drill nobody has run.

*THE TWO FINDINGS SHARE AN UPSTREAM AND ARE STILL TWO FINDINGS.* The 1.5 MB payload is what makes the
unbounded outbound queue expensive rather than merely unbounded: each retry re-marshals and re-parks
another 1.5 MB. Taking the proof off the critical path shrinks the second finding by three orders of
magnitude but does not BOUND it — the outbound path would still have no cap, and #8 and S3 want a
bound, not a small number.

*THE SECOND FINDING IS NOW CLOSED: THE OUTBOUND PATH HAS A BOUND.* `Send` charges every frame —
and the delivery goroutine that will carry it — against a budget before starting that goroutine,
with a per-peer share so one backed-up link cannot consume what every other peer is owed. It is the
dual of the inbound gate that already sits on the read path, and it is deliberately written to read
like it (`adapters/tcpnet/outbound.go` beside `inbound.go`), with one difference that is forced
rather than chosen: **it REFUSES where the inbound gate BLOCKS.** The inbound gate blocks a
per-connection reader, which is safe — that stops draining one socket and TCP flow-control pushes
back on the sender. `Send` runs on the node's single serialized loop (B2), so blocking there would
stall every peer, every timer and every API call behind one slow socket: a bounded memory failure
traded for a whole-node liveness failure. A frame that does not fit is therefore DROPPED, which is
the transport's already-documented loss semantics — "a failed write or dial just drops the message
and the core's timeout machinery owns recovery" — and it is returned to the caller and narrated in
the debug log rather than swallowed.

*THE GOROUTINE IS CHARGED WITH ITS FRAME, so the bound is on memory rather than on bytes.* A
byte-only budget would let a flood of small frames sit comfortably inside it while the goroutine
stacks carrying them — the larger cost at that size — grew without limit, which is the same
unboundedness in a different allocation. Each admitted frame costs its own length plus a fixed
charge for the goroutine that owns it, so one number bounds the whole outbound footprint and there
is no second knob to size.

*THE GATE IS DRIVEN AGAINST ITS OWN CONTROL, in the same test, on a peer that completes the TLS
handshake and then never reads — the field condition reduced to a fixture that runs in a tenth of a
second.* Forty-eight 1 MiB frames at that peer:

| arm | peak in-flight outbound | frames refused |
|---|---|---|
| UNBOUNDED — the documented `0` sentinel, which is the pre-bound behaviour | **50,727,984 B** (everything the sender offered) | 0 |
| BOUNDED — an 8 MiB budget, 2 MiB per-peer share | **1,056,833 B** | 47 |

The control is what makes the second row mean anything: a bound that is never reached passes for
free, so the unbounded arm has to blow past the cap the bounded arm asserts, and the test says so in
those words when it does not. The bounded arm also fails if NOTHING was refused — a flood that
fizzled would otherwise read as a bound that held.

*AND THE POSITIVE CONTROL IS ON THE GATE'S OWN AXIS, because a bound that drops frames on a healthy
link is a liveness regression wearing a memory fix's clothes — and it would pass the table above
perfectly.* At the shipped budget a draining peer receives all 200 of 200 back-to-back 64 KiB frames
and the budget returns to zero. That control is what SIZED the default rather than taste: driven at
8 MiB instead, the same honest burst starts losing frames at number 28. The shipped value is
`DefaultOutboundCap`, and the daemon's flag default is derived from that constant rather than
restating it, so the number the tests exercise and the number an operator gets cannot drift apart.

*THE SCOPE IS THE DAEMON, and that is a boundary rather than an oversight.* The transport ships
unbounded and the DAEMON sets the cap, exactly as it already does for the inbound gate. The
short-lived client processes — publish, fetch, the ephemeral issuer dial — keep the unbounded
default, because the measurement is a long-running validator under sustained impairment and there
is none for a client. Capping them on the strength of the validator's number would be a guess with
a cost attached: the publish path's placement leg is the first thing a contended box loses, and
this list has paid for that reading twice. Named here rather than left to be discovered.

*WHAT THIS DOES NOT CLAIM.* It does not close the chain wedge. The wedge is the FIRST finding — the
1.5 MB proof on the consensus critical path against a deadline sized off a link rate the impaired
wire does not deliver — and a bound on the sender's queue does not make a block arrive inside its
deadline. What it closes is the build-immutable #8 hit found beside it: the outbound path now has a
ceiling instead of none, which is what #8 asks for ("a bound, not a small number"). The two findings
share an upstream and remain two findings.

*WHY NOTHING BELOW THE FIELD COULD HAVE CAUGHT EITHER.* `adapters/simnet.Config` is
`{LatencyMin, LatencyMax, Loss}`, and a message is delivered atomically after a latency draw — no
bandwidth, no serialization delay, no send queue. A failure whose entire mechanism is "payload bytes
÷ link rate exceeds the deadline" cannot exist in the sim tier however many scenarios are enumerated,
and neither can a queue that grows because the wire is slower than the producer. That is a gap in the
evidence pipeline, not in the code under test, and it is the reason V1's sim-first tier saw nothing.

*WHAT THE FIX IS NOT.* A knob. `-request-timeout`, `RequestSizeFloorBytesPerSec` and the retry count
are transport numbers whose only effect is to move where the cliff sits; #5 names "payload-scaled,
never a magic constant" and #3 forbids resting anything on a number the adversary's own path can
move. Raising the floor would also widen `maxChainReplyBytes`, which is derived from it. The
structural close is the one #5 already names — **keep large payloads off the critical path (succinct
proofs > FEC > QUIC)** — and v5 already has the hook: `BondReg.AnswerDigest` exists so a block can
COMMIT to the heavy proof without CARRYING it.

*OWED ITEM (1) IS DONE: THE REPRO EXISTS BELOW THE FIELD TIER.* `simnet.Config` now carries
`RateBytesPerSec`, so a link has finite capacity — a message costs serialization time and messages
behind it WAIT. Opt-in: with no rate configured a 64 MiB message still arrives at t=0, which is what
leaves every scenario written against atomic delivery unchanged. On top of it, `core/node` drives
the same 1.5 MiB request on either side of the assumed floor — it times out at a quarter of the
floor (24 s of wire against a 14 s deadline) and succeeds at the floor.

*AND WORKING OUT WHAT "BELOW THE FLOOR" MEANS WAS THE EXERCISE.* The first cut used HALF the floor
and PASSED, because the 8 s base absorbs it. A request fits whenever the wire beats
`payload / deadline` = 112 KiB/s, itself below the floor. The tolerance is
`base / (base + extension)`, so it SHRINKS as the payload grows: at 1.5 MiB the wire may run 43%
slow; at 15 MiB the extension caps at 30 s and the tolerance collapses. The under-budgeting is worst
exactly where the payload is largest, which is the consensus critical path.

*OWED ITEM (2) WAS DRIVEN, AND THE RESULT REFRAMES IT.* The composed profile — all four conditions
at once — was run against the full P0 gate on an impaired LOOPBACK, and the drills PASS:
`TestBondEarnedStandingCommitsOverTCP` 27 s, `TestObjectiveConsensusCommitsOverTCP` 50 s,
`TestPublishCommitFetchOverTCP` 48 s, `TestEquivocatorSlashedOverTCP` 42 s. (The first drill was
retired on 7 December 2026.) **The field wedge does
not reproduce on loopback.** The bond-standing drill carries the same ~1.5 MB registration that
stopped the chain in the field, and it finished in 27 s.

*THAT IS A FINDING ABOUT THE TIER, NOT A CLEAN BILL.* The mechanism is the DELIVERED RATE falling
below the deadline's assumed floor. Loopback's capacity is not the constraint, so the four
conditions degrade timing there without ever starving the wire — the same structural blindness the
sim had, one tier up. The sim could not express rate because it had none; loopback cannot express it
because it has too much. A composed arm is therefore cheap to add and will not destabilise the
nightly, but it must NOT be sold as covering this item's failure: it closes a COVERAGE gap (the four
conditions had never been exercised together anywhere) and buys no early warning of the wedge.

*AND THE COMPOSED ARM DOES NOT REPRODUCE GREEN ON A DEVELOPER BOX, which is worth writing down
before someone re-drives it and thinks they broke it.* Driven locally 2026-09-19 on a 2-CPU docker
VM at host load 6–12: six of the seven P0 drills PASS, and
`TestObjectiveConsensusCommitsOverTCP` FAILS at 371.9 s with `accepted but not committed within
6m0s — the consensus gather did not finish`. The same arm at the SAME commit as the recorded green
dispatch, driven on the same box, same path, same impairment minutes later, fails the SAME drill
with the SAME sentence at 377.5 s — so the red is a property of this hardware, not of any change
after that dispatch, and the control is what says so rather than an inference from the timing.

| arm | bond-standing | objective-consensus | the other five |
|---|---|---|---|
| local, current HEAD | PASS 26.9 s | **FAIL 371.9 s** | PASS |
| local, the dispatched-green commit | PASS 37.95 s | **FAIL 377.5 s** | PASS |
| the dispatched CI run | PASS 27 s | PASS 50 s | PASS |

*THAT IS A SECOND READING OF THE TIER, and it cuts against the line above.* The argument for the
composed arm was that loopback has too much capacity for the four conditions to starve the wire, so
the arm degrades timing without reproducing the field mechanism. On a contended two-core box the
same profile takes one drill from 50 s to over 370 s and past a six-minute commit budget — which is
either the arm being marginal on capacity after all, or a cadence effect this list has measured
before (a threefold per-height swing on this VM between runs of an unchanged suite). WHICH ONE IS
NOT ATTRIBUTED HERE: that needs the validators' debug journals across the failing window, and it is
its own piece of work. What IS established is that the arm is green on CI hardware, red on this box
at the same commit, and that a local red on it is not evidence about whatever change is in the tree.

*A RATE ARM WAS TRIED AND IS NOT ADDED, AND THE REASON IS WORTH THE LINES.* `tc netem rate` caps
bandwidth directly and is the loopback analogue of the `RateBytesPerSec` term now in simnet, so it
looked like the arm that would see this class. Driven at `rate 1mbit` (128 KiB/s, half the assumed
floor) it DOES break the gate — and it breaks it in the wrong place:

```
TestBondEarnedStandingCommitsOverTCP FAIL (31.8s)
  silt: manifest chunk 93678b1f… placed on no node after 4 attempts (network full or unreachable)
```

That is the PUBLISH/PLACEMENT leg timing out, not a consensus deadline being missed. The publish
path gives up placing chunks long before consensus notices anything, so the red names a cause that
is not the mechanism — and an arm whose failure points at the wrong subsystem is worse in the
nightly than no arm, because the next reader spends their time there.

*SO THE RATE ARM IS OWED A CALIBRATION, not a decision.* It needs a rate low enough to squeeze the
consensus payload against its size-extended deadline but high enough that placement still completes
— or it needs to drive the consensus drills alone rather than the full gate. Until that number is
measured the arm stays out; what ships is the composed arm, which is green and closes the coverage
gap honestly. The unit-tier repro above already covers the arithmetic deterministically, so nothing
is UNTESTED here — what is missing is the loopback early-warning, and it is missing on purpose
rather than by omission.

*THE ERA QUESTION IS NOT SETTLED, AND THE PREMISE IS THE PART TO TEST (2026-09-19).* The owed item
below asks whether the structural close is a new era. Read carefully, it may be answering the wrong
question, and the difference decides whether this item can close before the date.

Moving the proof out of the COMMITTED BLOCK is a widening — registrations that are invalid today
become valid — and a widening splits, so that is an era. But two facts in the tree point elsewhere.
First, `Prune()` already drops `BondReg.Answer` from a finalized v5 block and the block STILL
reproduces its own hash, because `v5PreimageBondRegs` folds `AnswerDigest` in place of `Answer` — the
format already expresses a proof-less body. Second, and more to the point:
**every attester already receives and verifies the registration before the block carrying it is
proposed.** `SubmitBondRenewal(peers)` broadcasts the full ~1.5 MB reg to the same validator set the
node reconciles against; each receiver runs `ValidateBondRegErr` — which pays the full
`VerifySpaceTime` — and queues it. The proposer then folds that same registration into a block and
re-ships the same 1.5 MB to the same attesters, who verify it a second time.

So what the PROPOSAL MESSAGE carries may be separable from what the BLOCK COMMITS. If an attester
reconstructs the full block from its own pending queue by digest, the committed bytes are identical,
validity is identical, the signed hash is identical, and nothing forks — which is compact-block relay,
settled prior art that was not a hard fork where it was first deployed. That is a transport change,
not a format change, and it needs no era.

*THIS IS A READING OF THE CODE, NOT A MEASUREMENT, and #7 says the next action is to gather the
evidence rather than to act on it.* Three things must be measured before any of it is built: whether
retry de-duplication alone (not re-shipping the payload on a retry of the same height and round) moves
the wedge, since the journals show four copies per attester for one already-failed round; whether the
attester's pending queue actually holds the registration at the moment the block arrives, given that a
proposer's own F6 reg is minted fresh over `b.Prev` and at bootstrap is new to everyone; and what the
fallback costs when it does not. The deterministic repro for all three now exists below the field tier
— `simnet.RateBytesPerSec` with the same 1.5 MiB request on either side of the assumed floor — so this
is answerable without a cloud spend.

*WHAT IS OWED.* (3) The structural close on the payload. The measurement it had to start with is
DONE (2026-09-19, `core/node/bondproof_criticalpath_measure_test.go`) and it names the route:
pre-deliver EVERY registration including the proposer's own — the one source an attester's queue
never holds — then relay the block by digest, so the bytes are off the per-attempt deadline and out
of the retry ladder. The bound on the outbound path is DONE (above).

(4) ~~A decision about what it means for the date — and the structural close is plausibly a NEW ERA
rather than a validity tightening, which by the frozen-format rule does not happen before it.~~
**DECIDED: it is NOT an era, so the date does not rule it out.** The committed bytes, the validity
rule and the signed hash are all unchanged under pre-delivery plus digest relay; only what the
PROPOSAL MESSAGE carries moves. `Prune()` already drops `Answer` from a finalized v5 block and the
hash still reproduces via `AnswerDigest`, so the format already expresses a proof-less body. That
makes the close reachable before 2026-09-27 rather than blocked behind a hard fork. It stays
sequenced after item 10's last defeat, which is the piece an outside adversary reaches first.

*THE RELAY IS DRIVEN UNDER IMPAIRMENT AND IT DOES NOT CLOSE THE WEDGE — run `5af09a9-88230`,
2026-09-19.* Seventeen nodes, four validators, three regions, every seat on-demand so none could be
preempted; 31 resources destroyed with zero orphans. **23 pass · 0 gap · 1 fail · 6 skip**, and the
one fail is this row. Under the composed profile the chain went **796 s without a commit** — h33→h33,
zero heights, 0 of 2 publishes landed, impairment credited by netem's own counters on all four seats,
interfaces verified clean afterwards. That is the FOURTH reproduction of the same shape: 802 s local,
843 s field, 749 s local, and now 796 s in the field **at HEAD, with the relay built and firing**.

*THE RELAY WAS NOT DARK, WHICH IS WHAT MAKES THIS A RESULT RATHER THAN A MISSED SETUP.* It engaged on
the fleet from the first heights, and every other flow on the sheet passed, so the change is not a
regression and the row is not a setup failure. What it is, is a coverage measurement — and the
coverage is the finding.

| prepare legs on the wedged heights (h33–h34) | count | bytes each |
|---|---|---|
| digest-relayed | **6** | 1,092–2,651 B |
| carried | **30** | ~1,575,000 B |

*THE SHED LEGS ARE ALWAYS ONE PEER PER PROPOSAL, AND THE REASON IS STRUCTURAL.*
`peerCanReconstruct` needs evidence for EVERY registration in the block, and it has exactly two:
the peer AUTHORED the registration, or the peer ACKNOWLEDGED this node's OWN. On a live chain
renewals are staggered, so a block carries ONE OTHER validator's registration — and only its author
qualifies. Every other attester is sent the full proof, which is the payload the wedge is made of.
Coverage is therefore **1 of n−1 attesters by construction**, not by accident, and the relay leaves
the critical path substantially as it found it.

*THE ONE PATH THAT LIFTS THAT IS DESTROYED EVERY 30 s, AND THE JOURNALS SHOW IT WORKING FIRST.* At
h1–h4 each proposer shed to ALL THREE peers — the acknowledgement path, full coverage, exactly as
designed. It never happens again on the whole run. `SubmitBondRenewal` clears `ownRegAcks` on every
sweep on the stated grounds that "a fresh registration means every prior ack is about different
bytes". On a wedged chain the head does not move, and a registration is a deterministic function of
its prev (`TestBondRegIsADeterministicFunctionOfItsPrev`) — so **the bytes are IDENTICAL and the
receipts are discarded anyway**, every 30 s, faster than a stalled round can ever use them. val-a's
h34 blocks carried val-a's own registration, its peers had acknowledged those exact bytes fifteen
times over, and it shed to nobody.

*AND THE STALLED RENEWAL STARVES CONSENSUS OF THE BUDGET THAT WAS ADDED TO SAVE IT.*
`BondRenewalDue` stays true until a block COMMITS the renewal, so a wedged chain re-broadcasts the
full ~1.5 MB to every peer on every sweep — **29 times on val-a inside this window, one per 30 s
`ChainSyncInterval`, exactly**. That saturates the per-peer outbound budget, which then drops the
consensus frames that would have ended the wedge:

```
gather: prepare request FAILED to=3247042e… height=34
  err="tcpnet: outbound budget full: 67066043 bytes already in flight
       against a 67108864-byte share; dropped a frame of 1575203 bytes"
```

All four of val-a's h34 r3 prepare legs died that way, on all four peers, within the same
millisecond. The wedge STARTS on the original mechanism — carried bytes against a deadline sized off
a floor the wire does not deliver — and then SUSTAINS ITSELF: the stall keeps the renewal due, the
renewal storm fills the budget, and the budget drops the frames that would clear the stall.

*THE BOUND IS NOT THE DEFECT, AND THE DISTINCTION MATTERS.* Worst RSS across the cohort was
**0.92 GiB with no OOM kill**, against `oom_kill 1` at 1075 MiB and 1223 MiB on the two runs before
the outbound gate existed. The gate did exactly what it was built to do. What it also did was
convert an unbounded MEMORY failure into a bounded LIVENESS one — the trade its own design note
predicted in writing ("a frame that does not fit is therefore DROPPED … and the core's timeout
machinery owns recovery"). The measurement here is that the timeout machinery cannot own the
recovery when the budget it needs is being consumed by the stall's own retransmissions.

*SO ALL THREE FINDINGS HAVE ONE ROOT, AND IT IS NOT THE RELAY.* `SubmitBondRenewal` cannot tell
"renewal due and not yet broadcast" from "renewal due, already broadcast, still waiting to commit".
The first costs a re-broadcast every sweep; the second wipes the receipts that are the relay's only
evidence; the third is the first one's traffic landing on a finite budget. The relay is correct and
its four properties hold — what is measured is that its coverage is thinnest exactly when the chain
needs it most.

*THAT ROOT IS NOW FIXED, AND WHAT THE FIX DOES NOT DO IS THE PART TO READ.* A renewal is broadcast
ONCE and remembered until it commits: the copy stands while the head it was minted over is still
the head, only peers WITHOUT a receipt are sent anything, and the acknowledgement now means the
bytes are HELD rather than that the message arrived — `MsgSubmitBondRegAck` replied `OK=true` after
every refusal, including the validity refusals, so a receipt the relay reads as "this peer holds the
proof" was being written for peers that had queued nothing. Per sweep with the chain committing
nothing: **[3 3 3 3 3 3] before, [3 0 0 0 0 0] after**.

| the rule | why it is not the obvious one |
|---|---|
| keep while the HEAD has not moved | `ValidateBondReg` alone accepts a copy over the last `BondRegHeadWindow` heads — a bound on the NONCE's freshness, not on whether committing it still renews standing. With a TTL tighter than that window a copy stays window-valid after the standing it defends has decayed, and the node broadcasts nothing while it drops out of the bonded set |
| re-send only where there is no receipt | a peer whose submit was lost must still be retried, or a single dropped packet lapses a validator — the positive control a traffic fix would otherwise pass by simply sending less |
| the ack reports HELD, not RECEIVED | the relay's whole evidence rule rests on this bit, and an unconditional OK sheds a proposal to a peer that cannot rebuild it |

The wrong version of the first rule was written first and
`sim.TestObjectiveBondRenewalSustainsAttestOnlyValidator` — TTL 3 against the default window of 8 —
stalled at round 5 with `0 prepares of 2 gathered`. The sim tier caught a liveness regression that
every unit assertion had passed, which is V1 working exactly as written.

*AND IT IS NOT A CLOSE.* The relay's coverage is STILL 1 of n−1 attesters by construction: a block
carries one OTHER validator's registration and only its author can be proven to hold the proof, so
blocks still push ~1.5 MB to n−2 attesters against a deadline sized off a floor the impaired wire
does not deliver. What is removed is the amplifier that made the stall self-sustaining and the
receipt churn that collapsed the relay's coverage where it had any. Whether that is enough is a
question only a drive under impairment answers, and **it has not been driven** — timing the bond
drill on loopback shows no difference (7.4/7.0/7.4 s against 8.7/7.1/7.0 s), which is expected,
because loopback has too much capacity to express a cost that is about a wire. Lifting the
structural 1-of-n−1 is a separate piece: it needs a proposer to learn that a peer holds a THIRD
party's registration, and nothing on the wire carries that today.

*RE-DRIVEN AFTER THE RENEWAL FIX — run `7eaf3bd-75421`, 2026-09-20. THE AMPLIFIER IS GONE, THE WEDGE
IS NOT, AND THE RUN FOUND SOMETHING SHARPER THAN EITHER.* Same fleet shape, every seat on-demand,
31 resources destroyed with zero orphans. **23 pass · 0 gap · 1 fail · 6 skip** — the one fail is
this row again, **814 s without a commit**, h46→h46, zero heights, 0 of 2 publishes landed,
impairment credited on all four seats. A fifth reproduction of the same shape.

*WHAT THE FIX DID, MEASURED RATHER THAN ARGUED.* The three findings the previous run attributed were
all downstream of one root, and that root is closed:

| | run `5af09a9` (before) | run `7eaf3bd` (after) |
|---|---|---|
| `bond renewal submitted` inside the impaired window | **29** on one seat | **1** across all four |
| relay coverage of registration-bearing prepare legs | 6 of 36 — **17%** | 9 of 24 — **37.5%** |
| a height shed to EVERY peer | none after h4 | **h45, 4 of 4** |
| `outbound budget full` | yes | **still yes — 23 frames dropped** |

The storm is gone in the field, not only in a unit test. Coverage more than doubled, and a height
shed to every peer for the first time since bootstrap — the receipt churn really was what collapsed
it. Worst RSS 0.87 GiB with no OOM, so the outbound bound still holds.

*AND THE WEDGE STILL REPRODUCES, WITH THE CAUSE NOW ISOLATED.* **Fifteen prepare legs still carried
~1,574,000 B each.** That is the 1-of-n−1 coverage limit and nothing else: a block carrying one
OTHER validator's registration can be shed only to its author, so the remaining attesters are sent
the proof by value against a deadline the impaired wire does not meet. Removing the amplifier did
not move the wedge, which is the cleanest possible statement of where the remaining work is.

*THE NEW FINDING IS THAT THE BOUND HAS NO FRAME-KIND FAIRNESS, AND IT IS ARGUABLY SHARPER THAN THE
COVERAGE LIMIT.* Of the 23 frames the outbound budget dropped, **20 were 121 bytes** — chain-sync
window requests and head probes, not proposals. The per-peer share is fair between PEERS and blind
between FRAME KINDS, so 1.57 MB of proposal retries sit in front of the small control frames that
recovery depends on. Every seat, simultaneously:

```
chain sync sweep made NO progress while behind our-next=47 max-peer-head=0
  peers=4 probe-fails=4
  last-err="window@46 from f9008cef: tcpnet: outbound budget full ..."
```

`max-peer-head=0` and `probe-fails=4` on **all four validators at once** — the entire set went blind
to each other's heads, attributed by the nodes' own error string to the budget rather than to the
shaping. A node that cannot send a 121-byte probe cannot discover that it is behind, cannot fetch
the window that would catch it up, and cannot fail fast either: a refusal reply is 121 bytes too.
This is head-of-line blocking INSIDE the bound that closed the OOM, and it would bite on any
congested link even if the coverage limit were closed tomorrow.

*SO THE ITEM NOW CARRIES TWO SEPARATE PIECES OF WORK, AND THEY ARE INDEPENDENT.* Lifting coverage
to every attester takes the heavy bytes off the critical path; reserving a share of the outbound
budget for small control frames keeps a congested link from blinding the node that is trying to
recover on it. Neither subsumes the other, and this run is what separated them — which is what the
previous sheet could not do, because the renewal storm was masking both.

*THE SECOND OF THOSE IS BUILT, 2026-09-20.* An eighth of every share, and of the global cap, is
reserved for frames of 64 KiB or less; bulk is admitted only up to the remainder. It is a SIZE rule
and deliberately not a message-kind rule — the transport is an adapter (B1), and teaching it which
of the core's kinds matter would put a consensus concern in the wire layer and leave every new kind
silently in the wrong class. The two populations are four orders of magnitude apart (121 B probes, a
shed proposal at ~511 B, against carried proofs at ~1,575,000 B and a 256 KiB chunk), so the
threshold is not delicate. **The reserve comes out of the share, never on top of it**, so the
ceiling an operator sets stays the ceiling.

| the arm | before | after |
|---|---|---|
| bulk fills a 16 MiB share, then a 121 B probe | **refused** — bulk reached within 1 B of the share | **admitted** |
| a peer's total in flight against its share | — | never exceeds it (the reserve is subtractive) |
| a draining peer at the shipped budget, 200 back-to-back frames | all delivered | all delivered |
| the unbounded control against the bounded arm | 50,727,984 B vs 1,056,833 B, 47 refused | unchanged |

*AND THE FILL IS WHAT MAKES THAT A TEST RATHER THAN A COINCIDENCE.* Admitting uniform 1 MiB frames
until one is refused stops an average of half a frame short — hundreds of kilobytes of slack, which
a 121-byte frame fits into comfortably, so the assertion would have passed on the very behaviour it
exists to catch. The field had 5,560 bytes of slack in a 67,108,864-byte share. The top-up frame is
therefore sized to the headroom actually left, bulk fills to within ONE BYTE, and the probe behind
it is refused before the fix.

A refused CONTROL frame now narrates itself at WARN with the count attached, instead of reading
identically to a bulk frame being held back: bulk refused is the gate working, a small frame refused
is the backlog consuming even the reserve. The original diagnosis took a journal cross-read over
four nodes; it is one grep now. **It is UNDRIVEN under impairment** — the next reading would say
whether the seats still go blind, and it does not close the wedge, which is the other piece.

*ALL THREE CAUSES CLOSED AND DRIVEN TOGETHER — run `1b0b933-52703`, 2026-09-20. TWO HOLD, THE THIRD
CANNOT, AND THE REASON IS THE MOST USEFUL THING THIS ITEM HAS LEARNED.* Same fleet, every seat
on-demand, 31 resources destroyed with zero orphans. **23 pass · 0 gap · 1 fail · 6 skip**, and the
one fail is this row at **796 s**, h54→h54 — a sixth reproduction.

| inside the impaired window | `5af09a9` | `7eaf3bd` | `1b0b933` |
|---|---|---|---|
| `bond renewal submitted` | 29 on one seat | 1 | **0** |
| `CONTROL frame dropped` (121 B probes) | 20 of 23 drops | 20 of 23 drops | **0** |
| `outbound budget full` | yes | yes | 7, all BULK — the gate working |
| relay coverage, registration-bearing legs | 6 of 36 | 9 of 24 | 9 of 28 |
| heavy legs still carried | — | 15 | **19** |

*TWO OF THE THREE FIXES HOLD UNDER IMPAIRMENT AND ARE NOW FIELD-CONFIRMED.* The renewal is
broadcast once and never re-broadcast on a stalled chain. No control frame was dropped at all, where
the previous run dropped twenty; the seven refusals left are bulk being held back, which is the
budget doing its job.

*THE THIRD CANNOT WORK WHERE IT IS NEEDED, AND THE DEPENDENCY IS CIRCULAR.* Coverage was **42 shed
against 25 carried at h54**, immediately before the shaping went on — the inventory works. Inside the
window it collapses to one peer per proposal, which is the author case and nothing else. The reason
is in the sweep log, on every seat, every 30 s, for the whole wedge:

```
chain sync sweep made NO progress while behind our-next=55 max-peer-head=0
  peers=4 probe-fails=4 head-matches=0 windows=0 suffix-appends=0 reconciles=0 last-err=
```

The inventory rides the head REPLY. The head reply is exactly what cannot arrive during the wedge.
**The evidence channel is starved by the same congestion the evidence exists to relieve**, so the
mechanism is strongest on a healthy chain and absent on a stalled one. That is a design fault in the
route, found by driving it, and no amount of local testing would have shown it: every tier below the
field delivers the reply.

*AND THE PROBE FAILURE HAS MOVED ONE LAYER DOWN, WHICH IS THE OTHER HALF OF THE READING.* Last run
`last-err` named `outbound budget full` and 20 of 23 dropped frames were 121-byte probes. This run
**no control frame was dropped and `last-err` is empty** — `probe-fails` now counts a TIMEOUT, not a
refusal. The frames are admitted by the gate, written to the socket, and then wait behind megabytes
in the **shared, ordered, per-peer TLS stream**. An application-level budget can decide what to hand
the socket; it cannot reorder what the socket has already accepted.

*SO THE RESERVE FIXED A REAL DEFECT AT THE WRONG LAYER FOR THIS PURPOSE.* It is still correct and
still wanted — dropping a control frame is strictly worse than delaying one, and the drops are gone.
But head-of-line blocking on a single ordered connection is below where any admission control
reaches, and that is what now starves the sweep. The remedies are structural and the list already
names them under build-immutable #5's settled prior art: **succinct proofs > FEC > QUIC** — either
stop putting megabytes on that connection, or stop making control traffic share one ordered stream
with them.

*WHAT THIS LEAVES ITEM 21 WITH, stated plainly.* The second claim is NOT held, and the remaining
cause is now a single sentence: **the consensus critical path shares one ordered per-peer connection
with the payload that congests it.** Every mechanism that tries to fix this above the transport —
retry de-duplication, alignment, digest relay, an evidence inventory — has been built and measured,
and each one moved the number without moving the wedge, because each one still needs a round trip on
the connection the payload owns. That is a coherent finding, it is six reproductions deep, and it
points at transport work rather than consensus work.

*THE REMAINING CAUSE IS NOW REPRODUCED BELOW THE FIELD TIER, 2026-09-20.*
`adapters/tcpnet/headofline_measure_test.go`. A reader draining at a FIXED RATE is the one property
of the impaired link that matters — bytes leave the socket slower than the sender offers them — and
it is what neither tier below could express: simnet delivers a message atomically after a latency
draw, so there is no stream to be behind, and loopback could not show it while it had unlimited
capacity.

| a 121-byte control frame, connection draining at 8 MiB/s | |
|---|---|
| with nothing ahead of it | **1 ms** |
| behind a 16,777,216-byte bulk frame (2 s of wire) | **1.927 s — 2488x** |
| the same frame on a SEPARATE connection, same bulk in flight | **1 ms** |

Three billable runs bought that attribution; it now costs 2.5 seconds on a laptop, and any remedy
can be graded against it without spending another.

*THE FIXTURE'S FIRST CUT DID NOT REPRODUCE IT, and that is worth carrying.* `Send` hands every frame
to its own goroutine, so the order two frames reach the wire in is decided by whichever wins the
per-peer write mutex. A 512 KiB payload vanishes into a loopback socket buffer instantly, releasing
the mutex before the control frame queues — the control frame then arrived FIRST, 64 ms either way,
measuring nothing. The assertion caught it rather than passing quietly. The payload is now sized past
the buffers and the control frame is offered only once the bulk write is parked.

*AND THE THREE REMEDIES ARE PRICED. NONE OF THEM FITS THE DATE, which is the finding.*

| remedy | what it buys | what it costs | before 2026-09-27? |
|---|---|---|---|
| **A separate control connection** | measured: 1.927 s → 1 ms | a connection ROLE negotiated at setup — without one the peer's `adopt()` replaces its general conversation with the control conn and sends bulk back down it, which is worse than nothing. Reaches ten non-test lifecycle call sites plus `viaRelay`, the hole-punch upgrade, the relay splice and NATed reply routing; the NAT suites run in docker | **no** — days, and it wants a field drive after |
| **QUIC** | independent streams as a protocol property, without hand-rolling them | a new transport adapter, handshake, NAT/relay story re-derived, a UDP ops surface | **no** |
| **Succinct proofs** | removes the bulk entirely — nothing to queue behind | changes what a block commits, so a NEW ERA behind a height-gated hard fork | **no**, by the frozen-format immutable |

*B8 POINTS AT QUIC AND THE DATE POINTS AWAY FROM ALL THREE.* The separate connection is the
HTTP/1.1 parallel-connections workaround — proven and boring, but it is multiplexing hand-rolled out
of connections, and QUIC exists precisely because TCP head-of-line blocking could not be fixed
inside TCP. "We never reinvent a primitive… novel-and-unproven is worse than me-too" argues for the
real thing rather than the workaround, and the real thing is not a week's work.

*A CHEAPER HALF-MEASURE WAS CONSIDERED AND DOES NOT CLOSE IT.* A per-peer priority queue would let
control frames jump ahead of QUEUED bulk without any new connection. It cannot preempt the bulk
frame already mid-write, so the worst case is still one whole payload's wire time — ~28 s at the
field's measured 53 KB/s, against an 8 s probe deadline. It would improve the average and leave the
failure reachable, which is the shape build-immutable #3 warns about: a number moved, a property not
held.

*SO ITEM 21'S SECOND CLAIM CANNOT CLOSE BEFORE THE DATE, and that is now evidenced rather than
feared.* It ships disclosed with: the mechanism named to one sentence, six field reproductions, four
candidate fixes built and eliminated by measurement, a local repro that costs seconds, and three
remedies priced with their blast radius. The transport work is real, it is scoped, and it is the
next thing — it is simply not a week's work, and starting it hurriedly against a hard date is how a
NAT-traversing transport acquires the kind of defect this list has paid for before.

*AND THE CONTROL LANE IS BUILT, 2026-09-21 — the first remedy taken, against the owner's ruling to
build regardless of the date.* A second TLS connection per peer that bulk payload never rides.

| bulk and control to the SAME peer, 2 s of bulk in flight | |
|---|---|
| before | **2.404 s**, on the `silt/1` lane |
| after | **instant**, on the `silt-ctrl/1` lane |

*THE ROLE IS NEGOTIATED IN THE HANDSHAKE, VIA ALPN, AND THAT IS FORCED RATHER THAN CHOSEN.* A conn
is adopted as the live conversation with a peer the moment its handshake completes — before any
frame is read — so nothing a frame could carry is available in time. TLS already solves exactly
this, and using it keeps the role a property of the CONNECTION rather than of a convention about
its first message. It costs no new dependency, which is the other half of why this was preferred
over QUIC for the first cut: B8 still points at QUIC as the destination, and this does not close
that question, it defers it behind a measurement.

*THE SPLIT IS BY SIZE, NOT BY MESSAGE KIND* — the same `smallFrameBytes` the outbound reserve uses.
The transport is an adapter (B1) and must not learn the core's message taxonomy to route correctly.
The two populations are four orders of magnitude apart, so the threshold is not delicate, and the
two mechanisms are the same judgement made twice rather than two knobs to keep in step.

*THREE DEFECTS THE CHANGE INTRODUCED, EACH CAUGHT BY A GATE THAT ALREADY EXISTED.* They are the
honest cost of a second connection and they are recorded because the next person to touch this will
meet them again:

| what broke | how it was caught |
|---|---|
| every reply to a NATed peer was refused before it was sent — `Send`'s guard admits a peer with no address only when a live BULK conn exists, and a peer whose first contact is small now has only a CONTROL one | `natted_test.go` |
| a peer reached only over small frames became invisible to the DHT eclipse cap — `observeConn` was skipped on the lane to keep the bulk slot's relay and hole-punch state untouched | `class_test.go` |
| a pre-lane peer paid a fresh TCP connect and TLS handshake on EVERY small frame, which is a per-message toll on exactly the mixed-version case that must stay cheap | the fixture hung |

The class is a fact about the peer's ADDRESS and not about which lane carried a frame, so both lanes
observe now and only the bulk slot is left alone. A pre-lane peer is remembered and re-probed when
its bulk conversation drops, so upgrading is not punished by a written-off flag. And a failed lane
write FALLS BACK to the shared conn rather than dropping the frame — retry, don't evict: a second
connection must never become a way to lose messages one connection delivered.

The `wanguard` ledger caught the `dialPeer` → `dialPeerLane` rename as two stale entries and two
unregistered deadline sites. The deadlines are unchanged; the entries are renamed. That gate is
doing exactly what it was built for.

*WHAT IS NOT CLAIMED.* It does not make a carried proof arrive sooner — that is the proof's own
size, which is succinct-proof work and a new era. It stops the payload deciding when everything else
arrives. **It is UNDRIVEN under impairment**, and the field chain it is expected to unlock — lane →
sweeps complete → the held-registration inventory propagates → coverage rises → proposals shed small
→ the shed proposal itself rides the lane — is a plausible composition and not a measured one. Six
reproductions say what this item's hypotheses are worth before they are driven.

*THE SECOND CLAIM PASSED ONCE. Run `5654432-46734`, 2026-09-21 — **24 pass · 0 gap · 0 fail · 6 skip**,
the first clean sheet this list recorded. It did not survive a second drive; see below.*

```
21-impaired-commit: PASS — the chain KEPT COMMITTING under
[delay 80ms 20ms distribution normal loss 1% reorder 25% 50%]:
4 heights h77->h81 under continuous publish (3/3 landed),
max inter-commit gap 68s within the computed 220s escape bound,
impairment credited by netem's own counters on 4 of 4 seats —
val-a:85359326B/505drop  val-b:114417850B/720drop
val-c:89219492B/623drop  val-d:98531949B/562drop
```

*IT CANNOT HAVE PASSED VACUOUSLY, which is what the flow's two controls are for.* The shaping was
read back on every seat before the drive, and netem's OWN counters show 85–114 MB crossing the
impaired band per seat with 505–720 drops each — so the wire really was adverse, and the interfaces
were verified clean afterwards. A profile that steered nothing would have reported UNCREDITED and
failed.

| the same row, run by run | gap | heights | publishes |
|---|---|---|---|
| `5adb538-9631` — the original field red | 843 s | 0 | 0/2 |
| `5af09a9-88230` — the relay alone | 796 s | 0 | 0/2 |
| `7eaf3bd-75421` — + renewal fix, + control-frame reserve | 814 s | 0 | 0/2 |
| `1b0b933-52703` — + held-registration inventory | 796 s | 0 | 0/2 |
| `f34745d-56790` — + control lane | 418 s | 3 | 2/3 |
| `4c147a2-45568` — + last-resort delivery (lane carrying bulk) | 395 s | 1 | 0/2 |
| **`5654432-46734` — + lane supplementary to the bulk conversation** | **68 s** | **4** | **3/3** |
| `e1c3edc-53073` — the SAME binary, driven a second time | **404 s** | 3 | 2/3 |

*WHAT CLOSED IT WAS THE COMPOSITION, and no single piece of it.* Five mechanisms had to hold at
once, and each was measured moving its own number without moving the wedge before the last one
landed: a renewal broadcast ONCE and remembered until it commits; an acknowledgement that means the
bytes are HELD rather than that a message arrived; an eighth of every outbound share reserved for
frames under 64 KiB; a holder-reported inventory of the registrations it can rebuild; and a control
lane the payload never rides. Six reproductions were spent learning that the first four were each
necessary and none was sufficient.

*AND THE LAST TWO DEFECTS WERE THE LANE'S OWN, both found by driving it.* The lane could BE a peer's
first contact, so a NATed fetcher — small requests, chunk-sized replies — never opened a bulk conn
and every large reply to it was dropped: four flows fetched the sha256 of the empty string. The
last-resort delivery fixed the loss and then became the routine path, putting 65,677-byte frames on
the connection whose purpose is carrying small ones past exactly those. Making the lane SUPPLEMENTARY
— never a first contact — closed both, and `lanefail` went from 98/79/109 to **zero on every seat**.

*WHAT THIS IS AND IS NOT.* It is one PASS against seven reproductions of the failure, on one fleet
shape, at one profile. The failure was robust and this result is not yet: a second clean drive is
what turns a held claim into a durable one, and the honest reading until then is that the composition
held ONCE under the conditions the claim names. The residual the ladder still shows — a registration's
FIRST round carries, because the inventory is not fresh until the holder's next sweep — is unchanged
and is now the difference between 68 s and something smaller, rather than between committing and not.

*AND IT DID NOT REPRODUCE. Run `e1c3edc-53073`, 2026-09-21 — 23 pass · 0 gap · 1 fail · 6 skip, and the
fail is this row.* The product source is IDENTICAL to `5654432` (`git diff 5654432..HEAD -- '*.go'` is
empty; the two commits between them are this list and the harness line that reports the lane), so this
is the same binary driven twice and not a regression.

```
21-impaired-commit: FAIL — a height went 404 s without a commit, past the
computed 220 s escape bound, network live: 3 heights h57->h60,
2/3 publishes landed, impairment credited on 4 of 4 seats.
```

| the same row, same binary | gap | heights | publishes |
|---|---|---|---|
| `5654432-46734` | **68 s** | 4 | 3/3 |
| `e1c3edc-53073` | **404 s** | 3 | 2/3 |

*SO THE SECOND CLAIM IS NOT HELD.* One pass and one fail against a failure that reproduced seven times
is "sometimes", and sometimes is not held. The previous entry's own reading was the right one — the
failure was robust and the result was not — and this is what it looks like when that caution was
warranted. The row above is restored to its pre-`5654432` state: item 21's second claim ships
DISCLOSED.

*AND THE COMPOSITION IS NOT WHAT FAILED, which is the part worth carrying.* The impaired flow now
reads four counters off each shaped seat at both ends of the drive and reports the difference, so a
verdict carries its own attribution instead of losing it to teardown. Every mechanism did its job:

```
val-a:lane+0(19)/fail+0/lastresort+0/ctrldrop+0
val-b:lane+0(20)/fail+0/lastresort+0/ctrldrop+0
val-c:lane+0(23)/fail+0/lastresort+0/ctrldrop+0
val-d:lane+0(18)/fail+0/lastresort+0/ctrldrop+0
```

18-23 control lanes live per seat, zero lane failures, zero last-resort deliveries, and **zero control
frames starved** — the blinding shape the reserve exists to prevent did not occur once. The four
counters are defined on the wire rather than by convention, because the previous entry's `lanefail`
was a shorthand that could not be reconstructed from the artifacts it was quoted beside: `lane` counts
`control lane established` and carries its running total beside the window's delta, because a lane is
a STATE and a bare zero would read the same for "live throughout" and "never came up"; `fail` counts a
lane dial or write that fell back to the shared conn; `lastresort` counts `for want of any other path`;
`ctrldrop` counts a frame under 64 KiB refused by the outbound budget. The last three are EVENTS and
are reported as deltas, because one that happened before the drive says nothing about the drive. The renewal
storm did not return either: 16 re-sends across the whole window against the 29-per-sweep the original
wedge showed.

*WHAT THE WINDOW ACTUALLY SHOWS, counted strictly between the shaping going on and the verdict landing:*

| in the 11-minute drive window | |
|---|---|
| gather legs relayed BY DIGEST | **19** — payload 755-1,835 B |
| gather legs that CARRIED the proof | **21** — payload ~1,574,000 B |
| reconstruction misses (`NeedBody`) | **2** — the fallback is not the problem |
| CONTROL frames dropped | **0** |
| bulk frames dropped for want of budget | **780**, every one ≥ 1 MB, **1.49 GB** total |
| `BondChallenge` request timeouts | **266** |

*THE COVERAGE IS THE NUMBER, AND IT IS 47%.* When the shed fires a gather leg costs about a kilobyte;
when it does not it costs 1.57 MB. Twenty-one legs carried inside one drive. The holder-reported
inventory lifted coverage off the 1-of-n−1 floor, and it did not lift it to 1 — so roughly half the
critical path still moves multi-megabyte payloads across a wire the deadline assumes is faster. That
is the same residual this item has named since the inventory landed, now measured on a run that
FAILED rather than one that passed, which is the more useful side of it to have the number from.

*AND ONE QUANTITY IS OBSERVED AND UNEXPLAINED, recorded as a lead rather than a finding.* 185 of the
780 dropped frames are 3,153,981 B or 3,154,556 B — almost exactly TWICE a carried proof. No committed
block in the run carried two registrations (187 blocks at 1 bond-reg, 36 at 0), so a two-registration
block is not the explanation. The suggestive neighbour is chain-sync: `val-c` logged 179 `GetChain`
retries and 54 `GetChain` timeouts, and a window response carrying two blocks would be about this size.
That is a hypothesis with a neighbour, not a measurement — nothing printed correlated a frame size with
its message kind, and the cheap next step was to make the drop line say which kind it dropped. That is
done, so the next impaired run answers it; one candidate is eliminated below.

*THE COVERAGE NUMBER LEAVES THE CLOUD, 2026-09-21, AND IT SPLITS IN TWO.*
`core/node/bondreg_relay_coverage_measure_test.go` drives four bonded validators on the REAL daemon
wiring — each on its own chain-sync sweep, minting real space-time proofs, broadcasting real renewals,
proposing real blocks — over two wires, and reads the coverage off the proposers themselves. Every
gather leg now records whether it shed and, when it did not, WHICH evidence was missing, so the ratio
arrives with its attribution instead of leaving a reader to guess at it.

| at the shipped TTL of 32 | a fast wire | 64 KiB/s — a quarter of the assumed floor |
|---|---|---|
| heights committed | 11 | **1** |
| registration-bearing gather legs | 60 | 30 |
| shed | **57 (95%)** | **10 (33%)** |
| carried, for want of evidence about a THIRD PARTY's registration | 3 | 0 |
| carried, for want of evidence about the proposer's OWN | **0** | **20** |

The field's 47% sits between the two arms. The fast arm now carries a floor at 80% and a second
assertion that a proposer never carries its own registration on a wire that delivers; ablating the
holder-reported inventory takes it to 73% and fails both, so the gate has teeth and it is catchable on
a developer's machine in twenty seconds rather than on a billable run.

*AND THE FIELD READS IT DIRECTLY NOW, rather than by arithmetic over frame sizes.* Every gather leg
names its carry reason on the daemon's own log line, the node counts the four quantities
(`GatherLegsShed`, `GatherLegsCarried` and the two attributions) so they ride the status block, and
`21-impaired-commit` baselines them before the wire is shaped and reports the DELTA in its verdict
whichever way that verdict goes. All three previous readings of this number were taken by hand off
dropped-frame sizes after the fact, on a fleet that was destroyed under them. A window with no
registration-bearing leg reports that it had none rather than printing a ratio with no denominator.

*THE TWO ARMS CARRY FOR OPPOSITE REASONS, AND ONLY ONE OF THEM IS A GAP IN THE MECHANISM.* On a wire
that delivers, every miss is a peer that had not yet reported holding a third party's registration —
evidence arriving late, which more evidence would close. On a wire that does not, every single miss is
the proposer's OWN registration, and the peer has not reported holding it because it does not hold it:
the ~1.5 MB `MsgSubmitBondReg` that would have given it the bytes has not completed on the same
congested connection. **The relay cannot shed bytes a peer has never received.** Coverage on a
congested link is therefore gated on exactly the quantity it exists to avoid sending, and the
remaining 53% is not an evidence gap to be closed but the first crossing itself. That is a ceiling on
this mechanism, measured rather than argued, and it is the correction to "the work is coverage".

*AND THE GATHER LEGS ARE NOT WHAT SATURATES THE LINK.* The same run prices every message kind the wire
was asked to carry, which nothing had done before:

| bytes offered to the wire | a fast wire | 64 KiB/s |
|---|---|---|
| `MsgSubmitBondReg` (renewal) | 45,395,784 | 1,327,117,662 |
| `MsgProposeBlock` + `MsgPrepareQC` (the legs the relay covers) | 9,144,597 | 30,316,674 |
| renewal as a multiple of the gather legs | **5.0x** | **43.8x** |

On the congested arm the link's ENTIRE capacity over the run, across all twelve ordered pairs, is
1,698,693,120 B, and the renewal submits alone ask for 0.8x of it. The digest relay took the gather
legs from ~90 MB to 9.1 MB on the fast arm and that work holds; what it does not touch is the term
five to forty times larger beside it. The payload in "the consensus critical path shares one ordered
per-peer connection with the payload that congests it" now has a name and a number, and it is the
renewal submit rather than the proposal. That is the same traffic the bonded-set bandwidth residual
below describes, priced against the thing the relay covers for the first time.

*ONE COVERAGE DEFECT WAS FOUND BY THE ATTRIBUTION AND IS FIXED.* The two gather legs did not use the
same rule. The proposal leg sheds on any of the three evidences; the prepare-QC leg shed only for a
peer NAMED IN THE QC. The QC names the quorum whose replies arrived first, not the peers holding the
block — at four validators a quorum of two leaves a third attester out for being one reply late — so
an attester that had just been shed to on the proposal leg was sent the whole proof again on the
precommit leg of the same round, for as long as it kept missing the quorum. Both legs now consult the
same evidences. Measured over eleven heights on a fast wire, across the identical number of sends:

| the prepare-QC leg carried | |
|---|---|
| on QC membership alone | 19,726,159 B |
| on every evidence | **4,578,693 B — 4.3x** |

*AND ONE ROUTE WAS BUILT ON A READING AND THE MEASUREMENT REFUSED IT.* The submit rate suggested
copies stacking: a sweep fires every 30 s, a 1.5 MB submit needs 24 s at this rate, so a second
identical copy should be queuing behind the first on the same ordered connection — which would also
have explained the dropped frames at twice a proof. A one-in-flight-per-peer rule was built to
suppress exactly that, and it fired **zero** times. The submits do not stack: 876 sends across 72
sweeps, four nodes and three peers is **1.01 per peer per sweep**, which is the design's cadence and
not an amplifier. The rule was removed rather than shipped — a mechanism that never fires is not a
saving — and the rate it would have been justified by is reported by the measurement instead.
**The 2x-a-proof dropped frames are not two copies of one registration queued on one connection from
this path**, so the lead stands open with one candidate eliminated.

In September the publish/fetch half was done and was not affected by any of it. The chain half was
NOT held, and none of the above holds it: if the close does not land by the date, this item ships disclosed
with the mechanism named, the repro in the tree and the route measured.

*2026-11-27 — HELD, AND WHAT CHANGED SINCE THE WEDGE.* The September runs went one pass, one
fail. Since then the renewal resend storm is gone (876 submits to 12 on the congested arm of
`core/node/bondreg_relay_coverage_measure_test.go`, which now commits where it wedged at height 1),
a bond submit is ~64 KB rather than ~1.5 MB, the control lane carries consensus frames on their own
connection, and the nightly composed netem arm has been green four nights running on `main`. The
field confirms it twice in a row on the full topology. Two harness defects surfaced first and are
fixed in #925 (a hard-coded `-token-quorum 1` that the derived quorum refuses, and a publish of a
missing source file). Still intermittent and NOT counted here: `13-validator-crash` failed on the
first sheet (the restarted validator signed h=14 but did not commit it in 300 s) and passed on the
second; it belongs to item 13 and is tracked there.

**22. Every item has a cloud-harness run.** ⚠ *not held: the source gates, the archive size and several other items have no cloud scenario, and no list maps item to scenario* Each item above named in a cloud scenario, with
the gaps written down as decisions rather than left as silence.
*field.*

*2026-11-29 — BOTH SHEETS ON MAIN AFTER TEN CORE MERGES.* Ranged reads, streaming publish,
provider-record findability and pacing, the proof metadata index, `-writers` and the manifest
cache all touched the fetch, publish and announce paths, so both sheets were rerun on main
`1071596d`:

- *Default sheet* `1071596d-…`: **28 pass / 0 gap / 1 fail**. The fail is `13-validator-crash`,
  which could not aim its kill this time (the row's own premise; intermittent since September).
- *Opt-in sheet* (`MATURING SYBILS ECONOMY DEEP VERSION_FLOOR`) `1071596d-67689`: **35 pass /
  2 gap / 2 fail**. `11-unlinkability` now passes (the follower's UI publish carries a token).
  `12-chain-takedown` still fails, for a new reason: the token gather now succeeds (the unknown
  signer's key is fetched), but the chain stalls at the height after val-d is relaunched with
  `-revoke` — rounds 0–4 view-change and no proposal gathers its two prepares — so the takedown
  never commits within 600 s. The chain recovers later (the handoff drive reached h82). This is
  an OPEN finding on the maturing topology, recorded rather than closed. `13-validator-crash` is
  the same intermittent row. The two gaps are unchanged from 27 Nov: the floor box reached no
  witness provider in 240 s, and the repair economy paid no bounty in 900 s.

*2026-11-30 — THE TAKEDOWN STALL WAS A PROPOSER ASKING TOO FEW, AND IT IS FIXED.* Once a mature
epoch governs, a commit needs more than two-thirds of its frozen weight. The daemon's `-revoke`
handed `ProposeRevocation` the `-attesters` flag (3 of a 14-member epoch), and a restarted validator
learned the other members only from bond gossip, which reached it inside forwarded certificates
that carry no bond. Both now ask the governed epoch (#954: `Chain.GovernedEpochMembers`, used by
`syncTargets` and by `ProposeRevocation`). A first version fixed only `syncTargets` and the field run
still failed both rows — recorded because the field caught what the unit test did not. On the
maturing sheet `60813287-9472`: **36 pass / 2 gap / 0 fail**, `12-chain-takedown` and
`13-validator-crash` both PASS. The two gaps: `20-floor-box` stalls on a mature-epoch entry block
("the read set did not close in 32 passes"; diagnosed under #956), and `11-economy-repair` missed
its premise (the judge relay had not followed the chain). On main after the merge (`762639d7`, with only a
diagnostic log on top), sheet `102eb1dd-16935`: **39 pass / 1 gap / 0 fail** — the repair economy
paid this time, and the floor box on a mature-epoch entry block is the one open row. Its cause, from a
per-pass log: the box discovers one dependent read per pass (a validator's leaf, then the
validatorsSeen members), and a mature epoch needs more than the 32-pass belt allowed. With 512
passes (#956), sheet `e2efbfa6-11340` on the fix: `20-floor-box` **PASS** — ACCEPTED height 61 on a mature
epoch, by proof. That sheet: 38 pass / 2 gap / 0 fail; the gaps (`11b-economy-skim`, and
`10b-capture-drill`'s clincher, flagged as possible spot preemption) passed on the sheet before.

*2026-11-27 — THE OPT-IN ROWS RAN, ALL OF THEM.* Sheet `c71e06b1-30404`, with
`MATURING=1 SYBILS=8 ECONOMY=1 DEEP=1 VERSION_FLOOR=1` on a 29-node, three-region topology: **34 pass
/ 2 gap / 3 fail**. Every opt-in row passed: the young→mature handoff (10), the stall and capture
drills (10a, 10b), weak-subjectivity cold sync under the latch (10c), the deep drive to h130 with
pruning engaged and convergence on the pruned chain (12, 12b, 12c), and the version floor (19). The
first attempt (`65c6182b-93179`) graded nothing: every core node crash-looped on `-mature-bonded 0`,
fixed in #931.

The three failures are findings, not drill tuning:
- `11-unlinkability`: a follower (`-economy`) node's web UI published with no token, because its
  replica reports quorum 0. Fixed in #932, with an e2e test that reproduces the field error.
- `12-chain-takedown`: validators held no issuer key for the heavier bonded signers of val-d's fee
  token and refused it "0 of 2" for 600 s. Fixed in #934 (fetch an unknown signer's key); the field
  row going green needs another MATURING sheet.
- `13-validator-crash`: the known intermittent restart-commit row (passed on `65c6182b-98679`).

The gaps: `20-floor-box` reached no witness provider within 240 s, and `11-economy-repair` paid no
bounty within 900 s after three columns were killed.

*FIRST FIELD READ OF THE ADDRESS CAP'S SHADOW (item 2, #930):* across 25 nodes the cap would have
refused 195 routing-table entries (direct 54, relayed 19, unverified 122), most on `sybil-2` (19).
This topology carries Sybils on purpose, so these numbers are an upper bound for an honest network,
not its rate.

*It does NOT carry item 5's whole-suite run,* and an earlier revision of this list said it did.
`cloudtest` drives its own scenario set against a cloud topology of 17 machines by default and more with opt-in sheets; item 5 is about the
suites under `integration/*/run.sh`, which run sequentially on a developer box. The two are
different artifacts and the mistake would have left item 5 assigned to something that cannot close
it. `integration/cloudtest/` is the functional harness (23 real runs behind it);
`integration/twocloud/` is the cross-cloud scaffold this list defers.

*THE FREE TIER IS DRIVEN, 2026-09-15:* `LOCAL=1 ./cloudtest.sh all` over a 4-node local topology —
**21 pass / 0 gap / 0 fail**, swept clean. Among them: an equivocator slashed on the wire with zero
blast radius to the main sheet; a minority partition that STALLED and then CAUGHT UP rather than
reorging; takedown biting on one operator while another kept serving bit-perfect; the default chain
refusing a durable file→publisher link; bit-perfect fetch after a SIGKILL; and a worst-case RSS of
0.22 GiB across the whole cohort. That run is also the local proof the billable pre-flight gate
demands before any spend — it refuses to `apply` until a mechanism, a reproduction and a local
proof (or a stated `n/a: <reason>`) are recorded, which is build-immutables #6 and #7 wired into the money path.

*Every `apply` is still billable:* no spend, then a small smoke run, then the full topology only
once smoke is green. Two things to know before the full tier — with `TTL_MINUTES=180` each VM
deletes itself after three hours, but the network and the storage bucket stay, and `BUDGET_AMOUNT_USD` is 0 with no billing account,
so NO budget alarm is configured and the TTL is the only backstop. Verify teardown explicitly
rather than trusting the exit trap.

---

## What "held" currently rests on, and where it does not reach

Asked and checked 2026-09-19: is every item marked held backed by BOTH local and cloud evidence? It
is not, in three different ways, and the three are worth keeping apart because only one of them is a
problem with the claims themselves.

**1 — Most held items never claimed a cloud tier, and are right not to.** Items 1, 4, 7, 8, 15 and 16
declare ladders that stop at unit, integration or e2e. Item 4 is a source gate over the tree; a cloud
run could not say anything about it. Items 7 and 8 are validity rules driven by injecting a forgery
and asserting a stall, which is a thing a unit and an e2e tier do precisely and a seventeen-node fleet
does not do at all. A missing cloud row there is a correct scope, not a gap — but it does mean "held"
means "held at the tiers it declares", never "held everywhere".

**2 — Two held items declare a FIELD tier they have not reached.** Item 9 (*model-check → e2e →
field*) and item 14 (*unit → e2e under impairment → field*) are both marked held with the field rung
undriven. By this list's own rule — "skipped", "gap" and "not run" are all failures — that is not
what held should mean. Item 9's committed-slash half is the sharper case: it was driven with `LOCAL=1`
over a four-node docker topology, which is the CLOUD HARNESS ON A LOCAL BOX and not the field. The
distinction matters exactly where item 9 lives, because the property is that every replica evicts in
lockstep, and a lockstep across four containers on one kernel is the cheapest possible version of
that claim.

**3 — ~~AND NO CLOUD RUN EXISTS AT THE CURRENT HEAD~~ — CLOSED 2026-09-19 by run `d531fbf-90914`.**
It was the sharpest of the three: the last full cloud run was `46f3224-79920` (2026-09-16) and the
field run `5adb538-9631` (2026-09-18), leaving the tree **28 commits past the first and 20 past the
second** — three product fixes on the audit path (the foreign-rooted proof refusal, the judge's
budgeted survivor fetch, the challenge rate limit), a consensus fix (a queued equivocation proof now
arms a proposal), and a transport change that bounds every outbound frame. Every one touches a path
the cloud run exercises, so several rows rested on evidence about a binary that no longer existed.
The re-validation below is what closes it, and nothing was built on top of the twenty-eight first.

*THE RUN.* 19 nodes, 4 validators, three regions, `ECONOMY=1`, torn down to zero VMs and verified
rather than trusted to the exit trap. **23 pass · 2 gap · 1 fail · 5 skip**, against `46f3224`'s
22/0/0/6 and `5adb538`'s 22/1/1/6. A SMOKE rung was driven first on the same commit
(`d531fbf-67723`, 11 pass, torn down) to price the cloud path before paying for the sheet.

**NOTHING REGRESSED, AND ONE ROW MOVED FORWARD.** `21-cross-region-cold-fetch` was a gap on
`5adb538` — no out-of-region candidate was cold enough to test — and is now a **PASS** in 14 s: a
NATed publisher in us-west1 to `val-b` in us-east1 holding **zero** of the object's columns,
bit-perfect. `184-equivocation-island` passes with the slash COMMITTED, which is the first full-sheet
field exercise of the consensus quiescence fix. `8-takedown`, `7-restart-content` and
`7-restart-standing` — the rows `46f3224` was run to confirm — still pass with the changed audit path
underneath them.

**THE MEMORY NUMBER, AND WHAT IT IS NOT.** Worst peak across the cohort 0.71 GiB; `val-d` 730.6 MiB,
`val-a` 680.6, `val-b` 662.7, with the composed-impairment arm running on the same sheet, and
`infra-node-liveness` PASS — no OOM-kill or crash-loop anywhere. The two pre-bound runs had `val-d`
at 1075 MiB and 1223 MiB and OOM-killed both times. That is CONSISTENT with the outbound bound
holding and is NOT a controlled measurement of it: different substrate (a cloud e2-small against a
local docker VM with no cgroup ceiling), and no unbounded arm ran here. The controlled evidence for
the bound stays the paired arms in `adapters/tcpnet`; this is corroboration at the field tier.

**THE FAIL IS THE KNOWN WEDGE, REPRODUCED A THIRD TIME.** `21-impaired-commit`: 794 s without a
commit against the computed 220 s escape bound, 0 of 2 publishes landed, impairment credited on all
four validator seats. 802 s local, 843 s field, 794 s field at HEAD — three machines, same shape,
same order. It reproduces WITH the outbound bound in the binary, which is the field confirmation of
that fix's own stated non-claim: a bound on the sender's queue does not make a block arrive inside
its deadline. Item 21's second claim is unchanged and still not held.

**THE TWO GAPS ARE BOTH ON THE ECONOMY ROWS, AND BOTH SAY "UNTESTED", NOT "BROKEN".** `ECONOMY=1`
was set deliberately — three of the five product commits live on the repair/audit path and
`11-economy-repair` is the only field row that exercises it, having skipped on BOTH prior runs, so a
default sheet would have re-confirmed every row except the ones the changed code is in. It converted
two silent skips into two named gaps. `11-economy-repair`: only 2 of 3 needed columns had
all-killable holders — shards landed on validators and caretakers the flow must not kill — so it
could not force a reconstruction without touching consensus; the row names its own remedy (dedicated
storage nodes, or a lower `-replication` to concentrate shards). `11b-economy-skim`: no skim grew
either armed observer's reserve above its prepay baseline, which needs the serve-accounting journals
attributed before a re-run rather than another drive.

*A DISCIPLINE FAILURE ON THIS RUN, RECORDED BECAUSE IT IS THE KIND THAT GOES UNNOTICED.*
`scenarios.sh` was edited at 13:01:20 and the first flow graded at 13:07:27, so the sheet was graded
by a harness that changed after the run started. It is harmless here — the edit adds a `require_nodes`
guard that is a no-op on a topology carrying `store-2`, and `8-takedown` passed on the same assertion
as before — but "it happened to be harmless" is the reasoning this list has twice paid for. It also
exposed a real defect: `gen_report.sh` resolved both provenance fields from live HEAD at report time,
so this run's report header named `a0ff08a` for a fleet built at `d531fbf`, with the run id the only
honest field on the page. Both stamps are now written when the input is consumed, and the report
carries a banner when the grading files change under a live sheet.

---

## The order of work, and why this order

Set 2026-09-19, after the owner ruled that every open defect on this list is BUILT, MEASURED AND
VALIDATED rather than disclosed. The ordering rule is how directly a piece converts into evidence,
not how large it is.

**0 — ~~A cloud run at HEAD, before any of the four below.~~ DONE 2026-09-19, run `d531fbf-90914`.**
Twenty-eight commits, three of them product fixes on the audit path and one on consensus, had landed
since the last full cloud run, so the held rows that lean on it leaned on a binary that no longer
existed. It was not a fifth fix; it was the precondition that keeps the next four attributable, and
it was driven before any of them. **23 pass · 2 gap · 1 fail · 5 skip** — nothing regressed,
`21-cross-region-cold-fetch` moved gap→pass, the one fail is the known impairment wedge and the two
gaps are newly-visible economy rows that `ECONOMY=1` turned from skips into findings. The evidence
is under *What "held" currently rests on* above. (Billable runs were pre-authorised for this work only. The harness
refuses to spend until a local proof command has exited zero, or an explicit `n/a: <reason>` is
given — it ran the e2e repair-bounty,
publish/fetch and equivocation drills plus the transport suite before releasing the spend.)

**1 — ~~The repair judge's work is gated before it happens.~~ DONE 2026-09-19.** `handleRepairClaim`
did the registry lookup, the manifest fetch and the survivor walk before `cfg.RepairEconomy` was
ever tested, so a 110-byte unsigned claim cost a judge 4.7 MB on the SHIPPED DEFAULT. The gate
existed and was in the wrong place. Driven red at the measured figure, then green: **4,719,978 B →
0** with the economy-ON control unchanged at 9 shards. It turned out smaller than "narrow the work"
— `announceRepairQuorum` and `emitRepairClaim` are already gated on the same switch, so this was the
missing third gate in a set of two and an economy-off node has no honest claim traffic to protect.
The per-sender bound stays open and the change says so; the pin over it is still green at the same
number. Detail under item 10.

**2 — ~~The prover identity reaches the answering side.~~ DONE 2026-09-19.** Send the challenge BASE,
derive `porProverSeed(base, self)` at the holder, and an honest holder can no longer be used as an
oracle. Driven: the proxy went from `Passed:1` and 1000 credit minted to `Passed:0 Failed:1` and
slashed, with the refusal attributed on the holder's own counter. Item 10 is now FOUR of five.
Second because it is a real fix with a named shape, an in-tree precedent (`answerBondChallenge`
already takes `from`), and it takes item 10 to four of five. It touches an audit wire field, so it
carries a mixed-version story and a control that honest holders are not over-rejected — over-rejection
would pass the pin's fix-case while breaking every honest audit.

**3 — ~~Whether the bond proof has to ride the consensus critical path at all.~~ MEASURED
2026-09-19; the answer is below and it is not the one the reading predicted.** Driven on the
deterministic rate repro rather than in the field, in
`core/node/bondproof_criticalpath_measure_test.go`.

| question | measured |
|---|---|
| does retry de-duplication alone move the wedge? | **no.** One 1,572,864 B proposal to ONE peer at a quarter of the assumed floor offers **6,291,456 B** under the shipped `-request-retries 3` against 1 send with retries off — **4.0x**, and 18,874,368 B across the field's three attesters for one height and round. But the FIRST attempt already misses, so de-duplication changes what the ladder COSTS and not whether anything FITS |
| does the attester's queue hold the registration? | **split.** A peer's reg arrives by `MsgSubmitBondReg` and is queued: 1 of 1. The PROPOSER'S OWN is minted over `b.Prev` at propose time with no submit: **0 queued, 0 submits**, guarded on `minted=true` so the zeros are a missing submit and not a missing plot |
| what does the fallback cost? | **more than carrying.** Carrying is 24.000 s of wire against a 14.000 s deadline and MISSES; a digest-only proposal fits; but a reconstruction MISS costs the digest round trip PLUS the same 24.000 s, arming the same 14.000 s deadline that already missed, later in the round |

*SO COMPACT-BLOCK RELAY ALONE IS NOT THE WAY IN, and that is the correction to the reading.* The
sheet suspected the proposal bytes were separable from the committed bytes because every attester
already receives and verifies a peer's registration before the block carrying it is proposed. True —
for a PEER's registration. The one source the queue never holds is the proposer's OWN, and that is
the case a scheme built on the queue would stall on at every self-renewal and at bootstrap, where a
fresh reg is new to everyone.

*THE ROUTE THE NUMBERS POINT AT.* Pre-deliver EVERY registration including the proposer's own, so
the queue covers 100% of sources and the fallback is never taken; the digest then replaces bytes
that have already crossed, off the per-attempt deadline and out of the retry ladder — which is
exactly what build-immutable #5 asks for, large payloads off the critical path. The committed bytes
are unchanged, the signed hash is unchanged, nothing forks. **It is a transport change and needs no
era**, so the frozen-format rule does not push it past the date. Retry de-duplication is a separate,
additive 4x saving that fixes nothing by itself.

*AND THE PREMISE OF THAT ROUTE IS HALF WRONG, MEASURED 2026-09-19 BEFORE ANY OF IT WAS BUILT.*
`core/node/bondproof_predelivery_measure_test.go`. The reading above says the proposer's own
registration reaches no attester, so pre-delivery has to be BUILT. That is true of `RegisterBondReg`
read in isolation — which is what question 2 measured — and **false of the path**. `chainSyncTick`
calls `SubmitBondRenewal` on every sweep with no proposer exemption, so a bonded validator with a due
renewal broadcasts its own registration to every peer before it proposes. Driven rather than read:
**3 of 3 peers**, which is the whole peer set.

| measured | |
|---|---|
| is a registration a deterministic function of its prev? | **yes** — two mints over one prev are byte-identical at 1,514,986 B, and a different prev gives different bytes, so the nonce binds |
| does a bonded validator broadcast its OWN registration before proposing? | **yes — 3 of 3 peers**, with `BondRenewalDue` true |
| can an attester reconstruct the PROPOSAL's registration from what it was handed? | **only if the head held still.** Same prev: yes. One head later, the ordinary case: **no** |

*SO THE GAP IS ALIGNMENT, NOT DELIVERY, AND THAT MAKES THE FIX SMALLER AND DIFFERENTLY SHAPED.*
`SubmitBondRenewal` signs over the head at SWEEP time; the proposal is built after the reconcile
settles, on whatever head that leaves. The two coincide exactly when the head does not move in
between, and a live chain moves its head constantly — so today's pre-delivery hands every attester a
registration that is real, verified, queued, and **the wrong bytes for the block that follows it**.
Nothing has to be built to make the queue cover 100% of sources; it already does. What has to change
is that the proposer mint ONCE, over the prev it will actually build on, and deliver THAT — an
ordering change inside the propose path rather than a new delivery mechanism.

*THE ALIGNMENT HALF IS BUILT, 2026-09-19.* A proposer now embeds the registration it BROADCAST when
the chain still accepts it, and mints fresh only when it does not. Both are valid and both commit;
the difference is who else holds the bytes. The head window exists precisely so a registration
survives the head advancing under it — `TestBondRegStaleAfterOneHead_factorII` already proves a
one-head-stale reg validates AND commits — so nothing about validity had to change, only which copy
the proposer reaches for.

| | before | after |
|---|---|---|
| can an attester reconstruct the proposal's registration? | **no** | **yes** — the committed bytes are the queued bytes, 1,514,986 B, identical |
| propose-path cost of the node's own registration | 17.27 ms (a fresh space-time answer) | **187 µs** |

The second row is a floor-box saving nobody asked for and it is worth naming: a fresh registration
is not a lookup — in September it read the seed block out of the plot, proved that leaf, evaluated
a VDF (gone since stacked bonds) and signed the result, on the single serialized loop, inside the propose path. Re-minting when a valid
registration was already in hand spent that twice for one claim. The gate is `ValidateBondReg`, the
same check the block itself faces, so a kept copy can never outlive the window: the control drives a
stale one and asserts the proposer mints fresh rather than burning its turn on a block its own
validity rule would reject. Ablated red before the fix and green after.

*AND THE RELAY HALF IS BUILT ON TOP OF IT, 2026-09-19.* A proposer now sends the digest form to
peers it has evidence hold the proof, and the full form to everyone else. The block is UNCHANGED:
`Prune` drops `Answer` and keeps the `AnswerDigest` the v5 preimage folds in its place, so the shed
form HASHES IDENTICALLY — every attester signs the same hash whichever form reached it, the
committed bytes are the same bytes, nothing forks. **Transport, no era.**

*THE PROOF CROSSED TWICE PER ROUND, WHICH THE READING MISSED AND THE CODE SAID.* The proposal is not
the only message carrying the block: `prepareQCEnv.Raw` is the same `chain.Encode(b)`, so the
prepare-QC that opens the precommit leg ships the whole thing again. Shedding only the proposal
would have halved a cost paid twice — and reported half the saving as the whole of it.

| ONE attester, ONE round, ONE registration | carried | shed |
|---|---|---|
| the proposal | 1,515,272 B | **511 B** |
| the prepare-QC | 1,515,381 B | **620 B** |
| **round total** | **3,030,653 B** | **1,131 B — 2,680x** |

The precommit leg is also where the evidence is STRONGEST, and it is free exactly when the second
copy would otherwise be sent: a peer named in the prepare-QC PREPARED on this block — it received
it, reconstructed it, validated it and signed its hash. It cannot have done that without holding the
proof. That is a stronger claim than an acknowledgement.

*FOUR PROPERTIES, EACH WITH A CONTROL.* (1) Shedding does not move the block hash — asserted here
rather than inherited, because this is the use that depends on it. (2) A receiver rebuilds the
COMMITTED proof and refuses any other candidate: the digest is covered by the proposer's signature,
so only bytes whose sha256 matches it are substituted, and the negative arm drives a poisoned
pending queue. (3) A proposer sheds only on EVIDENCE — an acknowledgement for those exact bytes, or
the peer authored them — and a receipt dies with the bytes it is about, so a fresh broadcast clears
every prior one. (4) **The relay stops at the GATHER legs.** A shed block offered at COMMIT is not
stored, because a stored Answer-less registration can never be re-verified and trusting one is the
no-discount break the trust floor refuses. That last one guards a hazard nobody would hit today but
that a later "natural generalization" of a change saving 3 MB a round would walk straight into.

*A MISS IS A RECOVERY AND NEVER THE PLAN.* Question 3 priced the naive fallback ABOVE carrying, so a
receiver that cannot reconstruct answers `NeedBody` — a refusal that names its own remedy — and the
proposer re-sends to that ONE peer with the proofs carried, dropping its stale receipt. `NeedBody` is
deliberately distinct from a bare `OK=false`: reading a transport gap as a validity refusal is the
attribution failure that hid this wedge for three billable runs. Both sides count their misses and
both should read zero.

*WHAT TIER, SAID PLAINLY.* Unit and e2e. NOT driven under network impairment and NOT in the field —
and that is the tier that matters most here, because the wedge only appears on a link slower than
the deadline assumes. The relay is not in the SMOKE fleet either; that was built at the alignment
commit, before this existed.

*AND THE PREDICTION THAT WAS WRONG IS WORTH AS MUCH AS THE RESULT.* This is the second time in two
days that a route's stated premise did not survive being driven, and both times the reading was of a
FUNCTION where the behaviour lives in a PATH. A build that had started from the sheet would have
added a pre-delivery broadcast the sweep was already doing, left the alignment defect untouched, and
measured no improvement at all.

**4 — A zero-byte prover fails the audit.** *Built since; see item 10. On 19 September the
measurement #8 demands had picked the entry and the protocol was not built.* The largest piece and the one an outside adversary reaches first.
It started with a floor-box measurement of the candidate schemes' PRODUCTION cost rather than a
library choice, because build-immutable #8 disqualifies a mechanism on production cost however good
its output — `core/por/production_cost_floor_test.go`, 2026-09-19, detail under item 10. Hash-only
spot-checking is ~14-42x CHEAPER to produce than the scheme now shipping and a pairing scheme is
~170-500x dearer, so the entry is decided and what remains is the audit protocol itself.

**Then: what item 21's unheld second claim means for the date. (3) has reported, so this is now
decidable, and the answer is that the structural close is REACHABLE before 2026-09-27.**

The blocker everyone expected was the frozen-format immutable: if taking the proof off the critical
path were a widening of what a block may contain, it would be a NEW ERA and would not happen before
the date. The measurement says it is not. The committed bytes, the validity rule and the signed hash
are all unchanged under pre-delivery plus digest relay — only what the PROPOSAL MESSAGE carries
moves, which is transport. `Prune()` already drops `Answer` from a finalized v5 block and the hash
still reproduces, because `v5PreimageBondRegs` folds `AnswerDigest` in its place, so the format
already expresses a proof-less body.

What remains is ordinary engineering with a named shape and a deterministic repro beneath it, which
is the position every other closed item on this list reached before it closed. It is sequenced AFTER
item 10's last defeat, because that one is the piece an outside adversary reaches first and this one
is a liveness bound on an adverse network rather than a claim the red team returns a verdict on.

*WHAT DOES NOT CHANGE — AND THE PART THAT DID, 2026-09-19.* Item 21's second claim is NOT held
today. The route was BUILT rather than measured: the proof rides by digest to peers with a receipt,
3,030,653 B -> 1,131 B per attester per round, hash unchanged, no era. What was missing was the only
tier that can hold the claim, a DRIVE UNDER IMPAIRMENT — the wedge exists on a link slower than the
deadline assumes, and unit and e2e do not run on such a link.

*THE SEATS WERE MADE NON-PREEMPTIBLE, AND THEN THE READING WAS TAKEN.* `21-impaired-commit` shapes
every validator seat and holds it for the whole 660 s drive. On run `5ad8344-49291` it returned no
reading at all: GCP PREEMPTED a shaped seat mid-drive, and because that sheet ran SPOT with
`instanceTerminationAction=DELETE` the instance was removed rather than stopped. The harness now
attributes a vanished seat as a GAP naming the lost measurement instead of declaring the sheet
untrustworthy, and the core (validator + registry) now goes on-demand whenever the impaired grade
will be driven — including under SMOKE, which is the sheet that lost it. Run `5af09a9-88230` then
drove it on four non-preemptible validator seats across three regions, and nothing vanished.

*AND THE READING REFUTES THE ROUTE RATHER THAN CLOSING IT.* **796 s without a commit at HEAD with
the relay firing** — the fourth reproduction of the same shape, and the detail is under item 21. The
relay's coverage is **1 of n−1 attesters by construction**, because a block carries another
validator's registration and only its author can be proven to hold the proof; the acknowledgement
path that would lift it is cleared every 30 s by a re-broadcast of bytes that did not change; and
that same re-broadcast — 29 of them in the window — saturates the per-peer outbound budget until it
drops the consensus frames that would clear the stall. Three findings, one root:
`SubmitBondRenewal` cannot tell a renewal that has not been broadcast from one that has been
broadcast and is still waiting to commit.

*AND THE ROOT IS BUILT, 2026-09-20.* A renewal is broadcast ONCE and remembered until it commits:
the copy stands while the head it was minted over is still the head, only peers without a receipt
are sent anything, and `MsgSubmitBondRegAck` reports that the bytes are HELD rather than that the
message arrived. Per sweep with the chain committing nothing, **[3 3 3 3 3 3] before, [3 0 0 0 0 0]
after**, with five unit properties red-before-green-after and each carrying its own control — the
first sweep must still reach every peer, and a peer whose submit was dropped must still be retried,
because a traffic fix that simply sends less would pass a no-traffic assertion while lapsing the
validator. The first version of the keep-rule gated on `ValidateBondReg` alone and
`sim.TestObjectiveBondRenewalSustainsAttestOnlyValidator` stalled at round 5; the sim tier caught a
liveness regression every unit assertion had passed.

*AND THE RE-DRIVE HAS REPORTED, 2026-09-20, run `7eaf3bd-75421`.* The renewal fix holds in the field:
**29 submits inside the impaired window became 1**, relay coverage went **17% → 37.5%**, and a height
shed to every peer for the first time since bootstrap. The chain still wedged, at **814 s**, on the
**15 prepare legs that still carry ~1,574,000 B** — which is the 1-of-n−1 coverage limit with the
amplifier removed from in front of it, and therefore the cleanest statement of the remaining work
this item has ever had.

The re-drive also turned up a defect neither previous run could see, because the renewal storm was
masking it: **the outbound bound is fair between peers and blind between frame kinds.** 20 of the 23
dropped frames were 121-byte chain-sync probes and window requests, and all four validators reported
`max-peer-head=0 probe-fails=4` simultaneously — blind to each other, by their own attribution, while
1.57 MB proposal retries held the budget. A node that cannot send a 121-byte probe cannot discover it
is behind, cannot fetch the window that would catch it up, and cannot refuse fast either.

So the item ships DISCLOSED, and TWO independent pieces of work are named rather than one. Lifting
coverage to every attester takes the heavy bytes off the critical path. Reserving a share of the
outbound budget for small control frames keeps a congested link from blinding the node trying to
recover on it. Neither subsumes the other; the second would bite on any congested link even if the
first landed tomorrow. Both are ordinary engineering with field evidence behind them, and neither is
an era.

*BOTH WERE BUILT, DRIVEN AND HELD — AND THE WEDGE DID NOT MOVE (run `1b0b933-52703`).* The renewal
storm is gone (29 submits → 0) and no control frame is dropped at all (20 → 0). The chain still
wedged at 796 s, and the cause reduced to one sentence: **the consensus critical path shares one
ordered per-peer connection with the payload that congests it.** That is now reproduced locally at
2488x in 2.5 seconds, and the three remedies are priced above. **NONE of them fits 2026-09-27** — a
separate control connection needs a role negotiated at connection setup and reaches the relay
splice, the hole-punch upgrade and NATed reply routing; QUIC is a new transport adapter; succinct
proofs are a new era by the frozen-format rule. The date question for this item is therefore settled
in the negative, with evidence rather than by fear, and the disclosure it ships with is the
strongest this list carries.

*THE CONTROL CONNECTION WAS BUILT ANYWAY, AND IT PASSED ONCE AND THEN FAILED — 2026-09-21.* The lane
that "does not fit the date" was built, and run `5654432-46734` committed under the full profile at a
68 s max gap. Run `e1c3edc-53073` drove the SAME BINARY a second time and the chain went 404 s without
a commit. So the paragraph above stands and the interlude does not overturn it: the item ships
DISCLOSED. What the second drive bought is a measurement the first could not give, because a passing
verdict captured no evidence and the fleet was destroyed under it — the lane itself is CLEAN (zero
failures, zero last-resort deliveries, zero starved control frames on four seats) and the shed's
COVERAGE is 47% (19 legs at ~1 KB against 21 that carried ~1,574,000 B). The remaining work is
therefore coverage, not another mechanism above the transport, and it is stated as a number for the
first time on a run that failed.

**Unsequenced on 19 September. Every item named here has a verdict since.** Six items on this list carried no
verdict — 11, 12, 13, 17, 18 and 19 — and two of those silences are sharper than the rest: item 11's
own done-condition names a live defect (published metadata leaks the exact plaintext byte count, which
makes the padding defence a no-op), and item 19's suite sits in the opt-in tier untested while item 20
ships disclosed on an era boundary whose stall behaviour has never been driven. Item 18's seizure
drill is cheap and answers the content-blind immutable for an outsider. None of them are ordered here,
because trading them against the four fixes above is not a builder's call to make silently.

---

## What this list deliberately does not cover

Blob-layer unobservability against a global passive adversary — the vision says outright that
silt does not promise the impossible. The full multiplicative Sybil interlock: the vision
calls it the target and not yet the guarantee, and a destination that concedes a gap cannot
be used to manufacture a gate it does not claim. Throughput numbers — bounded first, fast
second. Conformance across implementations, when there is one. Ergonomics, SDKs and
embeddability. Cross-cloud field runs: the harness is a scaffold that stops at its first
unbuilt phase, and finishing it costs days that Tier A needs.

Two limits worth carrying in writing rather than by implication. The non-globality metric and
the diversity axis both rest on **self-declared** operator domains, so both are claims about
declared diversity. And the profitable-edge commitment is about a trajectory at network
scale; any single run measures one point on it.

## Known open, carried rather than closed

*Checked against the code on 26 December 2026.* Each entry is open in the code today, or is a limit by
design.

- **How large the bonded set can grow.** Every validator receives every other validator's bond
  renewals, so the set's size is bounded by that traffic. `-max-bonded` caps the non-anchor bonded
  set in genesis; its default is no cap. The recorded field runs reach 14 validators in one epoch.
  The `CAPSHEET=1` cloud sheet fills a cap of 32; no result of it is recorded here.
- **A restarted validator can take more than five minutes to commit.** Usually it rejoins in about
  two minutes (item 13). On sheet `36ede2a8` (3 December) a restarted validator signed a height and
  did not commit it within 300 s. The cause is not yet found.
- **The chain stops when too many validators are gone.** Before the hand-off, with n launch
  validators, a commit needs n − ⌊(n−1)/3⌋ participants, including a strict majority of the launch
  validators. After it, commits need more than two thirds of the epoch's frozen
  bonded weight; losing a third or more stalls the chain until operators agree on a
  `-liveness-recovery-height`. A floor box needs a fresh `-ws-checkpoint`. By design (standard BFT);
  `docs/OPERATING.md` says how to recover.
- **Claim 1 stops at the network layer.** Token requests and the publish leave from the publisher's
  IP address. Issuance mixing, which would close the IP and timing channel, is not built
  (`core/blindtoken/blindtoken.go`, `core/demand/demand.go`). README and ADVERSARY state the
  boundary as part of the claim.
- **Two conflicting prepares that never commit go unpunished.** Equivocation is detected on a fork
  served during sync (item 13), so a double-sign that never reaches a committed fork is not
  slashed.
- **A chainless publisher needs two validators to agree on the issuer list.** If the lists
  that come back conflict and no two match, the publisher asks again up to three times and then
  refuses to publish. With one validator named, or only one answering, its answer is taken
  unchecked.
- **The chainless light client trusts the launch validators for 30 days.** For 30 days from the
  release date it accepts heads they certify; verified validator sets go stale after 30 days.
  After that it continues only from a recent set or a checkpoint (decided: fail closed). No release
  ships a checkpoint yet; the first network to hand off gets the first one.
- **No caretaker, no repair.** Repair runs only on roots a node holds a care link for. Caring for
  your own publish is off by default, because it links the publish to your node. Without a
  caretaker a file lasts until more than 6 of the 16 pieces of any one stripe are gone.
- **The blind signatures are implemented here.** RSA full-domain-hash blind signing (Chaum, 1982)
  with RFC 9474's input checks, on Go's `math/big`, not an audited library.

### History: the two September entries, both since closed

These are kept as written. The first closed with item 20 (era 4, every block after genesis; see
item 20's point 4). The second's mechanism is fixed: the renewal submit is now about 64 KB, rides a
control lane, and uses per-peer deadlines, and item 21 held on the field under delay, loss and
reordering at four validators. The size bound it describes remains, as the first entry above.

**A pruned block's body is not bound to its hash.** For a pruned block, the hash is a
stored linkage token rather than a content commitment, so an adversary can keep the token and
the real signatures while rewriting the body — including the carrier that seats validators.
The only defence is the first non-pruned descendant, whose signed state root is recomputed
over the rewritten ancestor state, and the consequence is a silent head truncation at that
descendant with the forged seating live in the replayed state. Bounded, not eliminated.

*It stopped being only a carried residual on 2026-09-15.* It is now the blocker on item 20: the
owner ruled that a floor box whose verdict COUNTS must not be flipped on while a block's body can
be rewritten under its hash. Closing it means the block carrying a commitment that SURVIVES
pruning — a format change, so a new era rather than a validity tightening — which does not happen
before the date. Item 20 therefore ships disclosed, and this residual is the reason.

**The bonded set is capped by bandwidth.** Standing lapses after a short window and renewal
runs at half of it, so each validator republishes a multi-megabyte possession proof every few
minutes, and every other validator must receive and verify all of it. Each node ingests the
set size times that volume. This is live traffic, so retention policy does not touch it, and
it caps the practical bonded set well below the intended participant count.

*THIS STOPPED BEING ONLY A SCALE CAP ON 2026-09-18.* Item 21's second half attributes a chain
wedge to this same traffic at FOUR validators: the proof rides the consensus critical path, so a
link that cannot carry 1.5 MB inside the per-attempt deadline cannot commit a height at all, and
the retry ladder re-ships the proof into the congestion it is recovering from. The residual is
therefore a LIVENESS bound on the adverse internet, not only a participant-count bound on a
healthy one. The same traffic is also what made the outbound frame queue found beside it
expensive; that queue is now BOUNDED, which removes the OOM without touching the wedge. See item 21
for the evidence and the structural close.

*AND IT IS NOW PRICED AGAINST THE THING THAT WAS BEING OPTIMISED, 2026-09-21.* Driven in
`core/node/bondreg_relay_coverage_measure_test.go`, four validators at the shipped TTL: the renewal
submits offered 45,395,784 B to a fast wire against 9,144,597 B for the proposal and prepare-QC legs
the digest relay covers — **5.0x** — and 1,327,117,662 B against 30,316,674 B on a wire at a quarter
of the assumed floor — **43.8x**, where the submits alone ask for 0.8x the link's entire capacity
across every ordered pair. So this residual is not merely the larger of two terms on a congested
link; it is the term.

*AND THE READING OF THAT 43.8x WAS WRONG, CORRECTED 2026-09-22 BY COUNTING ARRIVALS.* The sheet
above read the congested arm as a ceiling — 1.01 submits per peer per sweep called the design's
cadence, and the relay's remaining coverage gap called downstream of a delivery that never happened,
because a peer cannot report holding bytes it has never received. The simnet counted ATTEMPTED sends
only, so "offered" was being read as "delivered". Counted at arrival instead: **860 of the 876
submits ARRIVED and all 860 were QUEUED by their receivers**, while **864 acknowledgements expired**
and **609 of 863 chain-head probes** — the other carrier of the same evidence — were lost with them.
The peers hold the bytes. Only the receipt for them is destroyed.

*THE MECHANISM, AND IT IS ONE DEADLINE.* `requestTimeoutFor` extended a request by
len(payload)/`RequestSizeFloorBytesPerSec`, a constant 256 KiB/s. A 1,514,986 B registration is given
6.28 s and needs 23.1 s at 64 KiB/s, so the exchange expires while its bytes are still crossing and
can never succeed however often it is retried. Nothing records the delivery, so the proposer carries
the full proof on every gather leg AND the renewal path re-sends it to every peer on every sweep. The
1.01 per peer per sweep is therefore an AMPLIFIER, not a cadence: on a fast wire, where the receipts
return, the identical code emits **0.03**. Build-immutable #5 names the constant as the defect —
*never a magic constant*.

*THE DEADLINE IS NOW THE PEER'S, BUILT 2026-09-22, and it does not touch the renewal path.* The size
extension is computed against a per-peer rate (`core/node/peerrate.go`): a min-filtered window of
COMPLETED exchanges, plus a bounded loss backoff whose every step is paid for by a reply and which is
released whole by the first completed exchange of comparable size. The two are separate state on
purpose — an expiry cannot tell a slow link from a departed peer (build-immutable #3), and a corpse
must be evicted rather than indulged. The estimate can only ever LENGTHEN a deadline, never shorten
one, and `requestSizeExtensionCap` still bounds the total, so a peer presenting an arbitrarily slow
path holds a round open for exactly as long as it can today.

| the congested arm, four validators, shipped TTL | before | after |
|---|---|---|
| head reached | **1** — wedged | **2** |
| relay coverage | 33% | **44%** |
| renewal submits offered | 876 / 1,327,117,662 B | **468 / 708,082,198 B** |
| submits per peer per sweep | 1.01 | **0.54** |

The fast arm is byte-for-byte unchanged — 95% coverage, 30 submits, zero lost acknowledgements, zero
lost probes — which is the property the design is built around rather than a happy accident.

*AND WHAT IT DOES NOT CLOSE, said plainly.* The arm is not healthy at head 2. The deadline now
reaches `requestSizeExtensionCap` and the link still queues several ~1.5 MB payloads per ordered pair
behind it, so most acknowledgements are still lost. Two terms are named by that and neither is inside
this mechanism: the 30 s cap is itself a constant of the same species, and `maxChainReplyBytes`
derives from `RequestSizeFloorBytesPerSec` GLOBALLY rather than per peer, so a node still serves
chain-sync windows sized for a link its peer does not have. This is also simnet, which has ONE
ordered link per pair; the field has the control lane, so the probe half of the reading is not yet
attributed in the field. `21-impaired-commit` baselines the relay counters and will state it.

*AND THE FIELD NOW SHOWS THE TRAFFIC IS SELF-SUSTAINING UNDER A STALL (run `5af09a9-88230`).*
`BondRenewalDue` stays true until a block COMMITS the renewal, so a chain that has stopped
committing re-broadcasts the full proof to every peer on every sweep — 29 times in one 10-minute
window, one per 30 s `ChainSyncInterval`. The traffic this residual describes is therefore not
merely periodic: on a wedged chain it is a positive feedback loop, and it fills the per-peer
outbound budget until consensus frames are dropped outright. The residual's cap on the bonded set
now has a second term — the renewal rate a STALLED chain emits, which is set by the sweep interval
and not by the TTL.

## Tenets that could not be reduced to a demonstration

Legibility. The hexagonal core and the single lock-free loop — architectural constraints
asserted by structure, whose consequence is testable but whose violation would not
necessarily show. "Never reinvent a primitive," a negative over all future choices.
Reactive-not-eager, which states no threshold. Canon-tracks-behaviour and
throwaway-stays-throwaway, which are disciplines rather than properties of a running system.

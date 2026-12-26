# Lane postures — input to scripts/check_reachability.py

`scripts/check_reachability.py` reads this file. For every record in
`scripts/reachability_lanes.txt` it finds the record's `label` here, reads the bullet around it,
and asks whether that bullet says the lane **cannot be exercised** and names the missing client
symbol. The check works both ways. A bullet that says so about a symbol that IS in the shipped
binary fails, and a missing symbol without such a bullet fails.

Every `label` must occur exactly once in this file. Four of the fifteen records name a symbol that
is not in the binary, and pass only because of the bullets below.

## Paid lanes

  - **The paid delivery lane.** `OpenDeliverySessionRemote` and `SubmitDeliverySettle` are both
    linked into `./cmd/silt`. `silt swarm` opens and settles delivery sessions with them, the `e2e`
    tests settle one over TCP, and the cloud harness has a flow for it.
  - **The delivery top-up: it cannot be exercised, and the missing client entry point is
    `FundDeliverySessionRemote`.** Nothing outside the tests calls that function, so the linker
    drops it from `./cmd/silt`. An operator can open and settle a delivery session but cannot raise
    its budget afterwards.
  - **The paid relay client: it cannot be exercised, and the missing client entry points are
    `AcquireRelayAnchors`, `OpenRelaySessionRemote` and `SubmitRelayPay`.** Nothing outside the
    tests calls them, so none is in the shipped binary. The server half is there, and the `e2e`
    tests drive the whole lane inside one process. No operator can open a paid relay session with
    a stock build. The protocol itself is reachable: a server that accepts relay payments answers
    `MsgRelayOpen` from any peer, so a third party could write a client.

## Consensus and start-up mechanisms

  - **The committed revocation-log size.** `(*Chain).boundedLeavesV5` writes the `tagRevLogSize`
    leaf of a full node's v5 state root, with no condition. The floor box derives the same leaf
    separately when it recomputes the root (`core/chain/floorbox_recompute_stateroot_v5.go`).
  - **The two-level v5 block hash.** `setBlockDigests` writes `AnswerDigest` on each bond
    registration, and `SlashesDigest` on a block that carries slashes.
    `validateBlockDigests` refuses a block whose digests disagree with its body. Each has its own
    record.
  - **The genesis that commits the config.** `genesis.Build` takes the `ConsensusParams` as an
    argument and stamps them on height 0. The daemon's seed path passes this network's params.
    `silt genesis` passes none.
  - **The slashing-evidence byte ceiling.** `v5ValidateSlashes` checks the encoded size against
    `SlashesBytesCap` before it verifies the signatures inside the evidence.
  - **The era pair an operator reads at start-up.** `printEraObservable` backs
    `silt chain-status`. `chain.StartupEraLines` puts the newest block version this build knows
    beside the version of the chain it loaded, and the daemon prints that at start-up through the
    one-line `eraStartupLines` wrapper. The record names the function that does the work, because
    the compiler may inline the wrapper.
  - **The two refuse-to-start checks.** `chainstore.(*Writer).Recover` refuses a chain file with a
    corrupt or undecodable record, or with no block 0. An incomplete record at the very end of the
    file is what a crash leaves; it is dropped and the chain before it is kept. The daemon exits 3
    on a refusal unless it runs with `-accept-chain-loss`. `(*Chain).CheckConsensusParams` refuses
    a start whose options contradict the config the chain's genesis committed. It passes a genesis
    that carries no config.

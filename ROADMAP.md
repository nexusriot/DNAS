# Roadmap

This is the honest backlog of what DNAS does **not** do yet. For what it *does*
do, see [README.md](README.md) and [docs/DESIGN.md](docs/DESIGN.md); the trade-offs behind
each shortcut are catalogued in [docs/DESIGN.md §21 "Known limitations"](docs/DESIGN.md#21-known-limitations).

Where DNAS stands today: the properties that separate a real coin from a demo are
in place — **unbounded proof-of-work difficulty** (an LWMA-retargeted 256-bit
`nBits` target with no hard cap; `NoRetarget` only for regtest), a **canonical,
implementation-independent consensus encoding** ([core/codec.go](core/codec.go))
with a height-activated **upgrade path** ([core/upgrade.go](core/upgrade.go)),
**separate networks** whose id is bound into the genesis block, the signing
preimage and the peer handshake ([core/network.go](core/network.go)), so a
signature cannot be replayed across chains and nodes on different networks never
try to converge, and a **permissionless, eclipse/DoS-hardened network** (open
handshake, inbound caps, per-peer rate limiting, a node identity that is its own
key rather than the operator's wallet). Since then: **supply conservation is a
consensus rule** rather than a report, rule changes can be put to a **BIP9 miner
vote** instead of a hand-configured flag day, transactions are **announced and
pulled** rather than pushed to every peer, blocks relay **compactly**, and the
chain has a **Stratum-shaped pool** with per-miner difficulty and PPLNS payouts.
Since then: spending conditions are a **bounded script language** rather than
four hard-coded shapes, **compact filters and a history accumulator are
committed in the header** (so non-inclusion and ancestry are backed by the
chain's work rather than by a node's honesty), names resolve to addresses with
a **proof**, the **peer wire is binary**, the mempool does **package relay and
child-pays-for-parent**, and the state root is computed **incrementally**
rather than rebuilt over the whole ledger per block.

Since then: the consensus rules are exercised IN COMBINATION rather than one at
a time (`make test-upgrades`), which is how six real defects surfaced at once —
`checkedaddresses` forbidding every asset and name operation, the header
commitments breaking pruning, snapshot bootstrap and compact relay, and the
history accumulator making every reorg fail on a chain that activated it at
height 0. Block **selection is checked against application** by an invariant
fuzz target rather than by hand; a running node can **re-derive its own ledger**
(`-audit N`, `GET /audit`); peer frames are capped **per message type** instead
of by one 64 MiB ceiling; compact filters are served **over the wire** so a
light client can be a peer; and the consensus application path reads and writes
through a **`StateDB`** rather than indexing a map, with the commitment cache
able to live in a fixed-size file.

One structural thing changed about how the clients work, and it is worth
stating here because it was a real defect rather than a feature: every SPV
verifier outside `core` — the explorer's JavaScript, the TUI's Go, the GUI's
Python, the demo's Python — had drifted into computing a header preimage that
was never a header, and all four had been reporting failure for valid proofs.
They are gone. The explorer calls `core` compiled to WebAssembly; the others
delegate to the `dnas` binary. There is one implementation of these rules and
there is no second place for one to rot.

What remains is the long tail that turns a correct toy into something you could
defend on a live network.

It is still a learning project. Nothing below should be read as a promise to ship,
and none of it makes DNAS money. **Do not point it at the internet.**

**Effort legend:** `[S]` ≈ hours · `[M]` ≈ a day or two · `[L]` ≈ structural /
multi-day. Items are roughly priority-ordered within each section; the earlier
sections matter most for "toy → real".

---

## 1. Production-grade consensus & state

- **`[M]` Read state THROUGH the trie.** *The trie is now the state root; the
  memory bound is what remains.* The header commits a trie root
  ([core/trie.go](core/trie.go), [core/state.go](core/state.go)) instead of a
  Merkle fold over the sorted accounts, which is what makes **absence provable**:
  a key's position is fixed by the key, so arriving at an empty slot is itself
  the proof that nothing is there. `/stateproof` therefore answers for an
  address it has never seen — it used to 404 — and `dnas spv balance` prints
  "holds NOTHING, proven absent". That closes the light-client hole where a
  prover could omit a leaf and be indistinguishable from the truth.

  The incremental half is now done too ([core/statetrie.go](core/statetrie.go)).
  The root was rebuilt from the whole account set on every call — measured at
  2.25s for a 100k-account ledger, paid once per block validated, once per
  block mined, and once per `/stateproof` served, which made an
  unauthenticated read endpoint the most expensive thing a node does. A
  content-addressed trie does not need that: an update rewrites only the path
  from the changed leaf, and the undo log already names the accounts a block
  touched. At 10,000 accounts, committing a block went from 157ms to 19µs and
  a state proof from 157ms to 5µs, and both curves are logarithmic rather than
  linear. The node store is a bounded CACHE — a miss falls back to the full
  rebuild, so correctness never depends on it being warm.

  **The memory bound is now half lifted.** The application path no longer
  indexes a map: every read and write goes through `StateDB`
  ([core/statedb.go](core/statedb.go)), so where the ledger lives is a choice
  rather than an assumption, and `Range` yields in address order so a future
  backend cannot reintroduce an order-dependence into a state root. The
  commitment cache can also live on disk
  ([core/disknodes.go](core/disknodes.go), `-triecache N`): a fixed-size
  open-addressed file with NO resident index — a node's slot comes from its own
  hash — so it costs O(1) memory, survives a restart, and evicts by collision.
  All of that is safe for one reason, which is the same reason the cache was
  safe before: a miss costs a rebuild, never a wrong answer.

  **A disk-backed `StateDB` now exists** ([core/diskstate.go](core/diskstate.go),
  `dnas node -diskstate`). Committed accounts live in a sorted file beside the
  block log (`<db>.accounts`); unflushed writes live in an overlay that is
  rewritten into a new file every `diskFlushEvery` (1024) dirty accounts and on
  `Close`. `Snapshot` copies the overlay and shares the file, so a reorg or a
  candidate block costs the overlay, not the ledger. The block log stays
  authoritative: the account file is rebuilt by replay on every start, so a
  crash cannot double-apply it.

  Since then: every length read from the file is bounded (a 64 MiB per-record
  cap and the data region, so a corrupt prefix is an error rather than a 4 GiB
  allocation), and a failing flush is reported (`Blockchain.StateFlushStatus`)
  instead of discarded.

  What remains: (a) the restart replay is O(chain) — a tip marker in the file
  header would let a clean restart skip it, but the replay also rebuilds the
  undo logs, transaction index, filter-header chain and history accumulator, so
  the marker alone is not enough (deferred); (c) memory is still the default, and `-diskstate` has not been benchmarked
  against a large ledger.

  Since then: a failed account-file read is recorded and the block, the API and
  the mempool refuse to treat the account as empty (`StateReadError`), and
  `StateFlushStatus` is on `/health` and `/metrics`.
- ~~**`[M]` Prune the STORE, not just memory.**~~ **Done.** `-prune` bounded a
  node's resident size while the file kept every original record, so a pruning
  node still paid full disk for history it had discarded and still replayed all
  of it on restart. Compaction now rewrites the log to match the pruned chain
  ([core/store.go](core/store.go)), amortized over `storeCompactInterval` blocks
  and atomic (temp file + rename).

  The half that makes it correct rather than merely smaller: dropping bodies
  drops the transactions that produced the balances, so a header-only store
  cannot rebuild state. A verified **state snapshot** is written beside it
  (`chain.db.state`) and `Open` bootstraps from it exactly as a fast-synced node
  does — the snapshot's accounts must hash to the state root in a
  proof-of-work-covered header, so a corrupt or tampered one is rejected rather
  than becoming the node's ledger. `dnas db compact -keep N` does it offline,
  `dnas db verify` reports honestly which heights it could and could not
  re-check, and `/info`, `/metrics` (`dnas_store_bytes`) expose the size.

  Pruned heights keep a header-only record rather than disappearing: linkage,
  median-time-past and the retarget all read those headers. So the saving is the
  size of the transaction bodies — large on a busy chain, near zero on a devnet
  mining empty blocks.
- ~~**`[M]` Fetch the filter-header chain during fast sync.**~~ **Done, as a
  check.** `dnas fastsync` now fetches the API node's filter-header chain, folds
  every block body it validated onto it (`Blockchain.AdoptFilterHeaders`,
  [core/cfilter.go](core/cfilter.go)), and with `-peers a,b` requires each peer
  to serve the same bytes over the wire. A failure is reported without
  withholding the balances, which do not depend on it. The prefix below the
  snapshot is still only as good as the agreement of the sources asked — no
  checkpoint commits to it. The adopted headers are checked and then discarded
  even with `fastsync -db`, so a node running on the persisted store serves
  filters only from just above its snapshot; storing them is what is left.
- ~~**`[S/M]` Persist what `dnas fastsync` builds.**~~ **Done.** `fastsync`
  verified a snapshot, validated the blocks above it, printed the balances and
  discarded all of it — while a pruning node's compacted store already had
  exactly the right shape. `dnas fastsync -db PATH` now writes that store
  (`core.CreateFromSnapshot`, [core/snapshotstore.go](core/snapshotstore.go)):
  header-only records below the snapshot, the recent bodies the next block needs
  to validate as every full node does, the verified state in the sidecar, then
  every body above it as it is validated, so `dnas node -db PATH` opens it
  through the ordinary pruned-store path. The order is a compaction's (sidecar
  durable first, staged log renamed in last), a path that already holds a chain
  is refused, and a run cut short leaves a valid, shorter store.
- **`[L]` A second implementation.** *The golden-vector half is done.*
  [core/testdata/consensus_vectors.json](core/testdata/consensus_vectors.json) is a
  language-neutral corpus — 24 transactions across all three networks with their
  signing preimages, canonical encodings, txids, sizes and validity verdicts, plus
  address and script derivations, the halving schedule, the compact-target
  encoding, merkle and state roots, header preimages and the fee split. It is
  generated and verified from [core/vectors_test.go](core/vectors_test.go)
  (`-update` to regenerate) and documented for implementers in
  [core/testdata/README.md](core/testdata/README.md). What it cannot do is prove
  the spec is *right*, only that it has not silently moved: a corpus agrees with
  whatever produced it. A second client remains the real item, and this is now
  the first thing it should be run against.
- ~~**`[M]` Make a failed reorg persist atomic.**~~ **Done.**
  ([core/reorgcommit.go](core/reorgcommit.go).) A reorg writes the winning
  suffix to a side file (`<db>.reorg`, fsynced), publishes a commit record
  (`<db>.reorg.commit`, temp file + fsync + rename + directory fsync), and only
  then truncates and appends the main log. A crash before the record leaves the
  log untouched; a crash after it is finished from the side file on the next
  open, before any block is read. A failure during the apply still poisons the
  running store, but recovery is now a restart rather than a hand repair. The
  one case that still refuses to guess is a commit record whose side file does
  not check: the store will not open, and the error names `dnas db verify`.
- ~~**`[M]` Consensus-checked addresses.**~~ **Done, as a scheduled upgrade.**
  Consensus validated only that `To` was not absurdly long, so a buggy client
  could burn coin to a typo and `MaxAddressBytes` merely bounded how much junk
  became a permanent state key. The `checkedaddresses` upgrade
  ([core/upgrade.go](core/upgrade.go)) requires every address a transaction names
  — sender, each recipient, the fee payer — to be well-formed and checksummed.
  Height-activated like the others, so an existing chain replays unchanged; it
  cannot recover coin already sent to a malformed address.

  Note what this is *not*: the address FORMAT is unchanged. The security hole was
  that the existing checksum was never enforced, and that is now closed. Moving
  to bech32 (§5) is a separate, cosmetic-plus-error-detection change that would
  invalidate every address string in the project, and is deliberately not bundled
  into this.
- ~~**`[M]` BIP9-style miner signaling for upgrades.**~~ **Done.** `core/upgrade.go`
  flipped rules at fixed activation heights, like checkpoints: every node had to
  be told the same number by hand, and nothing checked that the hashpower actually
  producing blocks was running code that understood the new rule. Activate too
  early and the miners fork; too late and the change waits on the slowest
  operator. The block header now carries a `Version`
  ([core/block.go](core/block.go)) and a deployment claims one of its bits
  ([core/versionbits.go](core/versionbits.go)): when a window of blocks meets the
  threshold the rule LOCKS IN, and activates one whole window later — so every
  node learns the activation height from the chain, with warning. A locked-in
  deployment has a known height, which is exactly what upgrade.go already
  consumes, so every validation rule still just asks `IsUpgradeActive` and needs
  no notion of signaling. A reorg that unwinds a lock-in withdraws the height
  again. Configured with `-deployments name:bit:start:timeout:window:threshold`
  and voted with `-signalbits`; `/deployments` reports where each stands.
  **Consensus change** (the header gained a field, so every block hash differs).
- ~~**`[S]` Enforce supply conservation in consensus.**~~ **Done.** The identity
  was tracked and *reported*: a node whose accounting had silently inflated the
  supply printed `consistent: false` and went on building on the block that did
  it. It is now a rule, checked per block during application
  ([core/conservation.go](core/conservation.go)): a block must change the coin
  held by accounts by exactly `subsidy − burned`, and change each asset's total
  only by what it issued, minted or burned. Stating it per block rather than
  chain-wide is what makes it affordable — the delta is read from the undo log,
  so it costs the block's own footprint rather than a walk of the ledger — and
  summing the per-block identity over a chain gives back the global one. It is
  deliberately NOT height-activated: a chain that fails it was already invalid
  under the rules that produced it, so there is no valid history to protect.
- ~~**`[M]` Unique coinbase transactions (BIP34).**~~ **Done, as a votable
  upgrade.** A coinbase committed only (recipient, amount), so two blocks paying
  the same miner the same subsidy had the same txid, and an inclusion proof for
  one could only point at one of the blocks. `UpgradeUniqueCoinbase` requires the
  coinbase's `Nonce` to equal the block height, which no two blocks in a chain
  share. It is the first real user of the version-bits mechanism above — the
  project had shipped three height-activated flag days already, and this would
  have been a fourth.
- ~~**`[?]` Pick a survivable finality window.**~~ **Done: block time 5s → 60s.**
  `MaxReorgDepth` was a bare 100 blocks and `TargetBlockTime` was 5 seconds, so
  the chain tolerated about **eight minutes** of divergence: any partition longer
  than a coffee break left both halves needing a rollback consensus refuses, and
  they never reconverged. The deep-reorg guard had turned an attack into a
  permanent split.
  
  The window is now named (`FinalityWindow`, [core/params.go](core/params.go)) and
  guarded by a test that fails if it drops below 30 minutes. Raising the block
  time was the cheap lever: unlike raising `MaxReorgDepth` it does not drag
  `MinPruneKeep` up with it, so pruning nodes are unaffected. At 60s the window
  is **1h40m** and coinbase maturity becomes 3 minutes. A fast local chain now
  comes from `-regtest` and `POST /generate`, which is what they are for.

  Still open, and deliberately separate: **coinbase maturity is 3 blocks.** At 60s
  that is 3 minutes, which passes the "not meaningless" bar but is far below
  Bitcoin's 100 blocks. Raising it slows every test and demo that mines then
  spends, so it wants its own decision rather than being folded in here.
- ~~**`[M]` Bytes instead of hex in `Transaction`.**~~ **Done.** Every key,
  signature, preimage and script — and the scripts inside `MultisigScript`,
  `HTLCScript`, `VaultScript`, `ScriptAuth` and `AssetIssue` — was a hex string,
  which is what JSON wants and the worst thing for everything else: 64 bytes of
  memory and a string header per 32-byte key, two hex decodes per signature
  check, and every binary encoder guessing per field whether a string was "really"
  hex. They are now `core.HexBytes` ([core/hexbytes.go](core/hexbytes.go)), a
  `[]byte` that is lowercase hex *text* in JSON and raw bytes everywhere else.

  What it must not change, and does not: the JSON surface (the API, the CLI
  files, the explorer, the TUI and the GUI read and write what they always did)
  and the consensus encoding, which still hashes the hex TEXT of these fields, so
  every txid, fee-bearing size and signing preimage is byte-for-byte what it was
  (the golden vectors pass untouched). The store and wire records already wrote
  these fields as raw bytes, so no record version moved; the saving is resident
  memory and decode work, not wire size.

  Two consequences, written down rather than discovered. Hashing the raw bytes
  would be cleaner and would fork every chain, so the consensus encoding keeps
  its 2× expansion of these fields until someone is willing to make that a
  flag-day upgrade. And hex is case-insensitive where bytes are not: upper-case
  text now re-encodes lower-case, which makes a script witness unmalleable at
  every height — `canonicalwitness` is now a no-op name kept so configuration
  loads — and means a chain whose txids were computed over upper-case hex would
  not replay unchanged.
- ~~**`[L]` Keep block bodies off the heap.**~~ **Done, as `-offload N`.**
  `Blockchain` held every block in a slice, so a long chain cost its whole size
  in RAM. Pruning answers that by discarding bodies, which is wrong for a node
  that must keep serving history. The log already holds every body and is already
  indexed by height, so an offloading node keeps the last N in memory and reads
  older ones back on demand ([core/offload.go](core/offload.go)) behind a small
  LRU. Everything that serves a body goes through one accessor, so nothing
  answers "empty" for a block it has; startup streams the log so the peak is the
  window, not the chain; and it is exclusive with `-prune`, which would rewrite
  the log to the header-only records a cold read depends on.

  It also turned up a fault that was not new: `SnapshotAt` rolled state back
  through the undo logs, and a pruned node had dropped some — rolling back through
  a missing one changes nothing, so it returned the state of the wrong height
  with no error. It now refuses (`ErrSnapshotTooOld`, `/snapshot` answers 410)
  for pruning and offloading alike.

  What remains resident is still O(chain), and is stated rather than hidden:
  every header, one transaction-index entry per transaction, and with
  `-addrindex` an 8-byte offset per posting. A cold read is a disk read plus a
  decode, and the endpoints that walk many blocks read every cold block they
  cover without the API limiter pricing that in. A tx index that lives on disk is
  the next step if the resident size ever matters more than the lookup cost.

## 2. Networking hardening & reach

- ~~**`[M]` Binary P2P wire format.**~~ **Done.** Every relayed block was
  serialized to text, parsed back into structs, and then re-encoded to binary
  to be hashed — three passes to move it one hop. Frames are now
  self-describing ([node/wire.go](node/wire.go)): a format byte, a length, a
  payload, so a connection carries a JSON handshake and binary blocks
  afterwards without a flag day or a second port. The block, header and
  transaction encodings are EXPORTED from core
  ([core/wirecodec.go](core/wirecodec.go)) rather than reimplemented — a second
  binary format for a block would be a second thing to keep in step with the
  first, which is the mistake this repo has already made in three languages.

  The measured saving on a batch of 50 transactions is ~18%, which is less than
  it sounds and is worth stating: the payload was still mostly hex strings,
  because `Transaction` stored hashes and signatures as hex. (The next item
  down is that increment.)
- ~~**`[M]` Compact block relay (BIP152).**~~ **Done.** A block was announced as a
  hash and pulled in full, so every peer downloaded every transaction twice —
  once into the mempool, once inside the block — at exactly the moment latency
  costs the most work. A compact block ([node/compactblock.go](node/compactblock.go))
  sends the header, the coinbase and 8-byte short ids; a peer resolves them
  against its own pool and asks only for what it is missing. Two details make it
  safe rather than merely clever: the short ids are KEYED BY THE BLOCK HASH, so a
  colliding transaction cannot be prepared before the proof of work is found; and
  a reconstruction is verified against the committed merkle root before it is
  believed, so an honest collision costs a round trip rather than a wrong chain.
  Gated on the `cmpct` capability, so a peer that does not speak it still gets
  the hash it always got.
- ~~**`[M/L]` Outbound address manager + DNS seeds.**~~ **Done, with one caveat.**
  [node/addrman.go](node/addrman.go) is a tried/new address manager: addresses
  that completed a handshake are preferred over ones merely gossiped, tables are
  bucketed and bounded per network group, and — the part that actually matters —
  **live outbound connections are capped per group** (`maxOutboundPerGroup`, 2 of
  8 slots). Filling a node's outbound set now needs addresses in four distinct
  ranges rather than eight addresses anywhere. The tried table persists across
  restarts (`addrs.json`), so a node does not re-trust gossip on every start, and
  `/info` plus five `dnas_addr*`/`dnas_outbound*` metrics make the current
  diversity observable. `-dnsseeds` bootstraps from A/AAAA records when the node
  is short of peers ([node/dnsseed.go](node/dnsseed.go)); seed results get no
  special standing and are subject to the same cap.

  The caveat, restated because it is the honest limit: bucketing is by **/16, not
  by ASN**. Two ranges can share an operator, so this raises the cost of an
  eclipse rather than settling it. Real ASN diversity needs routing data this
  project has no business shipping.
- ~~**`[M]` P2P hardening pass (code analysis, Tier 0 #7–#11 and Tier 1 #1–#10).**~~
  **Done.** Bounded dials (`net.DialTimeout`) and dial loops that give up and
  free their slot; gossip feeds only the addrman and dials come from
  `addrman.Select`; bans disconnect, decay, expire, are LRU-capped and key IPv6
  by /64; `connectedTo` no longer trusts the hello address; per-peer best height
  raised only by headers at the expected difficulty, dropped on disconnect;
  `getmempool` hides Dandelion stem transactions and is answered once per
  connection; a per-peer send queue with its own writer; block answers matched
  to requests; orphan pool gated on validated headers with a per-peer cap; a
  per-transaction announcer list with retry; protocol version 3
  (`notfound`, `reject`, `getdata` by hash, `sendheaders`, `feefilter`, ping
  nonces, timestamped address gossip, `blocks`/`client` capabilities) with
  highest-common-version negotiation, so version-2 peers keep working; a
  per-peer upload byte budget; one session per identity; per-peer metrics in
  `/peers` and `Node.P2PStats()`. See DESIGN §11.

  Still open from that pass: wiring `Node.P2PStats()` (bytes/messages by type,
  queue drops, misbehaviour drops, ban-table size/evictions) into `/metrics`
  as Prometheus series — the data is in `node`, the API exposes per-peer
  counters through `/peers` today; and a node-side `sendheaders` request (the
  node prefers compact relay and only honours it).
- ~~**`[M]` Authenticated / Tor-friendly transport.**~~ **Done.** Peer-key
  pinning (`<pubkey>@host:port` in `-peers`, for nodes and light clients) was
  already in place. A node can now dial through a SOCKS5 proxy (`-proxy`,
  `-proxyall`), advertise a Tor hidden service (`-onion`), and ask the local
  gateway to forward its P2P port (`-upnp`, `-natpmp`). `.onion` peers always
  use the proxy, and public peers may gossip `.onion` names because those
  names cannot be resolved onto the dialing node's LAN. An unpinned handshake
  is still anonymous (§21). Mapping is best-effort: a gateway that refuses is
  logged and the node keeps running.
- ~~**`[M]` Network-adjusted time.**~~ **Done.** Timestamp validation read the
  local clock, which made one machine's wrong clock that machine's consensus
  problem: an hour behind and it rejects every block the network produces; an
  hour ahead and it mines on a tip its peers refuse. Peers now report their clock
  at handshake, and the node applies the **median** of those offsets, **bounded**
  to `MaxTimeOffset` (70 min), for validation only ([core/nettime.go](core/nettime.go),
  [node/nettime.go](node/nettime.go)). The median resists a lying minority, the
  bound resists a lying majority, a single peer is ignored outright, and the
  system clock is never touched. A standing offset over a minute is logged at
  WARN with the fix, because the adjustment keeps the node on the chain while the
  machine still needs correcting.
- ~~**`[M]` Windowed, scored block download.**~~ **Done.** Ranged requests were
  tracked, timed out and spread across a few peers, but the window was fixed,
  peers were asked in map order however slow they had been, and a range was only
  re-asked once its peer had timed out and been banned — so the slowest peer set
  the pace and a slow-but-honest one was punished for it.
  [node/blocksched.go](node/blocksched.go) scores each peer on delivered
  blocks/s, sizes its window to that rate, finds missing ranges as gaps (short
  answers and departed peers are re-asked at once), gives the range blocking the
  tip to the fastest idle peer, and steals it from a peer running well behind
  its own rate — retiring the slow request without a ban once the range is
  filled. Lookahead is capped at what the orphan pool can hold. A fresh node now
  catches up 600 blocks around a slow and a stalling peer in about 4 s in the
  simulator; before the cap, the same run re-requested one range in a loop.
- ~~**`[S]` Bound P2P and HTTP request sizes.**~~ **Done.** A peer frame could be
  up to 64 MiB whatever it carried, so a peer could announce a 64 MiB `ping` and
  the reader would allocate 64 MiB to find out it was a ping — nothing is
  verified before the length is believed, which makes it five bytes to send and
  the whole claim to receive. A flat ceiling could not be lowered to fix it,
  because the legitimate messages differ by orders of magnitude.

  Caps are now per message type ([node/framecap.go](node/framecap.go)), derived
  from consensus limits where a block is involved so they cannot drift from what
  a valid block is. The binary wire format puts the type first, so it is peeked
  off the buffered reader and the cap applies BEFORE the allocation; a JSON
  frame has no fixed layout and is checked after decoding, which refuses it just
  as surely. An unknown type gets the small cap, so a future message must opt
  into room rather than inherit the ceiling.

  The HTTP side was already bounded (`http.MaxBytesReader` on bodies, paging on
  the bulk reads). The last message with no natural size is gone too:
  `MsgGetChain`/`MsgChain` serialized a node's whole chain into one frame as the
  fallback for a fork the ranged path had not resolved. A fork suffix longer
  than one batch is now continued by range ([node/forksync.go](node/forksync.go)),
  bounded in blocks and bytes, and no frame is allowed the 64 MiB ceiling.

- ~~**`[M]` A peer-protocol light client.**~~ **Done.** Compact filters and the filter-header
  chain are now served over the WIRE as well as over HTTP
  ([node/cfilterwire.go](node/cfilterwire.go), gated on the `cf` capability), so
  a light client can be one peer among several instead of an HTTP client of one
  node — which is what the eclipse argument behind "a non-match proves
  non-inclusion" assumes. A node that cannot answer says where its filters start
  rather than answering with less, because an empty filter is a proof of
  ABSENCE. The client half is in: `dnas spv -peers a,b scan|history` and
  `dnas fastsync -peers …` dial each peer, do the node handshake with an
  ephemeral identity, page the filter-header chain
  ([node/lightclient.go](node/lightclient.go)), and refuse a split with the API
  node before a non-match counts as absence. Every `dnas spv` command that
  verifies the header chain also asks each `-peers` peer where its chain leaves
  the API node's ([cmd/dnas/crosscheck.go](cmd/dnas/crosscheck.go)): a heavier
  branch is refused, and the tip must be confirmed by min(2, peers). The last
  piece is in too: with `-peers`, the filters themselves and the block bodies
  a match calls for come from the peers
  ([cmd/dnas/spvpeers.go](cmd/dnas/spvpeers.go), `node.LightPeer`), rotated
  across them, each answer verified and a failing peer dropped; the API node is
  a stated fallback, not the source. Doing it turned up a real hole: a filter's
  `Key` is outside the fold, so a re-keyed filter verified and hid every address
  in its block. `core.CheckFilterBinding` now checks it against the header.

## 3. Programmability

- ~~**`[L]` Authorization script VM.**~~ **Done.**
  ([core/script.go](core/script.go), `-upgrades script:HEIGHT`.) A bounded
  stack language: no loops, no backward jumps, hard caps on script length,
  stack depth, operation count and signature checks, and no access to chain
  state beyond the height. The four hard-coded shapes are provided as
  constructors written in the language
  ([core/scriptbuild.go](core/scriptbuild.go)), which doubles as the
  specification by example. `dnas script new|inspect|spend`.

  Two decisions carry the safety argument. `OP_CHECKHEIGHTVERIFY` aborts
  rather than pushing a result, so a branch can never depend on WHEN the
  script ran — otherwise a transaction's authorization would change meaning
  between the mempool and the block. And the witness is data that is never
  executed, so a spender cannot rewrite the predicate it must satisfy.

  What it deliberately is NOT: a contract system. It answers one question —
  may this transaction spend from this account — and the only thing it can
  return is yes or no. The hard-coded shapes remain in consensus; a chain
  with the upgrade active has two ways to express a vault, and retiring the
  old one is a migration nobody has asked for yet.
- **`[M]` Asset freeze authority + optional per-asset fees.** *Mint and burn are
  done; these two are not.* An asset's supply was fixed at issuance forever. An
  issuer can now mint more of it or burn units it holds, under
  `UpgradeAssetOps` ([core/asset.go](core/asset.go)) — height-activated because a
  holder of a fixed-supply asset knows the issuer cannot dilute them, so turning
  it on changes what they are trusting.

  The part worth stealing is how AUTHORITY is checked. "Only the issuer may mint"
  seems to need a registry lookup, but the asset registry is DERIVED state that no
  header commits, so a validation rule reading it would be a consensus rule
  depending on nothing. An asset id is `sha256(issuer | ticker | nonce)`, so an
  operation that names its ticker and issuing nonce PROVES the sender is the
  issuer by reproducing the id — one hash, computed from data the transaction
  itself carries.

  **Total supply is committed** from the `assetsupply` upgrade
  ([core/assetsupply.go](core/assetsupply.go)): a supply record in the state
  root caps the asset's TOTAL (not only the issuer's holding) and an issuer can
  `seal` an asset to give up minting for good. Assets issued before the upgrade
  keep the holding-only rule.

  What is still open: FREEZE, which needs per-holder state committed in the state
  root and is the least defensible of the three anyway, paying fees in an
  asset, which is a much deeper change to fee accounting and conservation.
  A fixed-supply flag on the issuance (`issuefixed`, `AssetIssue.Fixed`,
  `dnas spv wallet issue -fixed`) seals the supply at birth.
- ~~**`[L]` Confidential amounts / stealth addresses.**~~ **Done.** `confidential`
  gates stealth payments and Pedersen commitments. `dnas stealth` pays a
  one-time address; `dnas confidential shield|send|unshield` moves value as a
  commitment, with a 64-bit range proof. Fees stay in public coin. The
  implementation is a learning one: openings live in a local file, and a
  confidential transfer names the recipient's public key.

## 4. Mempool & fee policy

- ~~**`[S]` Mempool money-range and reconcile fixes.**~~ **Done.** Fees above
  `MaxMoney` are refused and sponsor/package totals can no longer wrap;
  `Reconcile` uses admission's balance-plus-pending-credit rule to a fixed
  point, so CPFP children survive a block that skips their parent;
  `Mempool.PendingView` gives the per-address pending debits/credits; and
  `Select` reads the chain under one lock (`SelectTemplate`). Open: wiring
  `PendingView` into an API route, and building the node's template from
  `SelectTemplate` rather than separate tip/base-fee/bits reads.

- ~~**`[M]` Package relay + CPFP + ancestor/descendant limits.**~~ **Done.**
  ([core/package.go](core/package.go).) A recipient can now spend coin a queued
  transaction is paying them, and a parent is priced by the best package it
  heads, so a child's fee unsticks it. Bounded by ancestors, descendants and
  package bytes — the bounds are what make the dependency safe rather than
  merely permitted.

  One sharp edge worth recording: the ancestor and descendant counts apply to
  OTHER senders only. A sender's own nonce run is a chain of ancestors too, and
  counting it would have silently lowered `MaxPerSender` from 64 to 25 — which
  is exactly what the first implementation did, caught by the per-sender cap
  test.

  It costs something: pricing every entry by its best package is a pass over
  the pool per block template, and `BenchmarkSelect` on 2,000 transactions
  went from ~28ms to ~35ms. Fine at a 60-second block time; a much larger pool
  would want per-sender suffix sums rather than a set built per transaction.

  Still missing: package SUBMISSION. A parent and child arrive separately and
  the parent must arrive first; accepting an orphan child and holding it is a
  different feature with its own denial-of-service surface.
- ~~**`[M]` Announce transactions by hash (inv/getdata for `MsgTx`).**~~ **Done.**
  Every transaction was pushed in full to every peer, so on a well-connected node
  the same body went out eight times, seven of them to peers that already had it.
  `MsgTxInv`/`MsgGetTx`/`MsgTxs` ([node/txrelay.go](node/txrelay.go)) replace all
  but one of those copies with 64 bytes. The detail that makes it correct rather
  than merely smaller: an announcement is NOT recorded in the seen set — marking
  it there would mean that a peer which announced and never delivered made the
  transaction permanently unfetchable from anyone else. Requests are tracked
  separately, one in flight per id with an expiry, so eight peers announcing the
  same id produce one download and a peer that goes quiet does not block it
  forever. Dandelion++ is untouched: its stem still pushes the body, because the
  bandwidth argument does not apply to one peer and the extra round trip would
  widen the timing signal the stem exists to hide. This also subsumes the
  cold-start hole `MsgGetMempool` covered.
- ~~**`[S/M]` Weight-based congestion signal.**~~ **Done.** The EIP-1559 base fee
  responded to transaction *count* while charging per *byte*, so a block packed
  to `MaxBlockBytes` with a few large transactions read as under-target and
  lowered the price of the scarce resource. `UpgradeByteBaseFee`
  (`-upgrades bytebasefee:HEIGHT`) drives it from the parent's non-coinbase
  transaction bytes against `BaseFeeTargetBytes = MaxBlockBytes / 2`. It is
  height-activated because the base fee is committed in every header, so an
  existing chain replays under the count formula below the activation height.
- ~~**`[S]` Index the mempool for selection.**~~ **Done.** `Mempool.Select` used to
  rescan the whole pool once per chosen transaction, recomputing each candidate's
  hash and canonical size every pass — O(txs × block txs) sha256 work, which on a
  full pool made building one block far more expensive than mining it should be.
  It now derives hash/size/ops/rate once up front, and exploits the fact that only
  ONE transaction per sender can be ready (readiness requires an exact nonce match
  and the pool holds at most one transaction per (sender, nonce)), so each round
  examines one head per *sender* rather than the whole pool. Measured on a
  2000-transaction pool building a full block: **5.7 s → 30 ms**. Selection is also
  deterministic now — fee-rate ties break on the transaction hash instead of on
  Go's map iteration order, so two nodes with the same mempool build the same
  template.

## 5. Wallet & UX

- **`[M]` Hardware wallets.** *SLIP-0010 is done; the devices are not.* Derivation
  was a one-level scheme of this project's own invention, so a mnemonic written
  down here could only ever be restored here. It is now SLIP-0010
  ([wallet/slip10.go](wallet/slip10.go)), checked against the standard's own
  Ed25519 test vectors, on the path `m/44'/9999'/account'/0'/index'`. The old
  scheme remains reachable as `DeriveLegacy` (`-legacy`) so a mnemonic from
  before the change still reaches its coin.

  What standard derivation did NOT buy is an extended public key, and it cannot:
  BIP32's public derivation works because a secp256k1 public key is a point you
  can add to, and an Ed25519 public key is a hash of a scalar. Every level is
  therefore hardened, there is no xpub, and a watch-only export stays a LIST of
  addresses. Ledger/Trezor support is now a matter of the device protocol rather
  than of the derivation.
- ~~**`[M]` bech32 addresses**~~ **Done — as an interchange encoding, deliberately
  not a second consensus format.** The consensus-checksum half of this item was
  already closed by `UpgradeCheckedAddresses`, so what remained was the *quality*
  of the error detection: a truncated hex checksum says "these bytes are wrong"
  and nothing more. Bech32m ([wallet/bech32.go](wallet/bech32.go)) is a BCH code
  over an alphabet that excludes the characters people confuse (1/l, 0/O, b/8):
  it catches up to four wrong characters, is case-insensitive so an address
  survives being read aloud, and a test asserts that EVERY single-character
  substitution and transposition is rejected.

  The honest limit, and the reason it stops there: the same 20 bytes have two
  spellings, and every user-facing entry point normalizes to the canonical one
  before signing. Teaching consensus about both would mean two state keys for one
  owner — coin sent to `dnas1…` would sit in a different account from coin sent
  to `dnas…` — which is the kind of split that strands money. The error detection
  is worth having where typos happen; that is not.
- ~~**`[S]` Fresh addresses per invoice.**~~ **Done.** `dnas invoice new -seed
  S.json` derives the next unused SLIP-0010 address, so two invoices for the
  same amount are never the same address. The index counter is persisted beside
  the seed and advanced BEFORE the address is handed out: a crash burns an
  index rather than re-using one, because a gap costs nothing and a repeat is
  the bug being fixed. The seed file is the only thing that can spend what
  those addresses receive, and the command says so once, at creation.
- ~~**`[M]` A watch-only daemon around `invoice watch`.**~~ **Done.**
  `invoice watch` was a foreground poll over one file; when the terminal closed,
  the watching stopped. `dnas invoice serve`
  ([cmd/dnas/invoiceserve.go](cmd/dnas/invoiceserve.go)) watches a whole directory,
  remembers what it has reported across restarts, and calls a webhook when an
  invoice settles or expires.

  Its delivery guarantee is deliberately the opposite of the node's. A node's
  webhooks are AT-MOST-once behind a bounded queue — the right trade for a node
  and the wrong one for money. This keeps its state on disk and re-POSTs on every
  pass until the receiver answers 2xx, so a webhook endpoint that was down for an
  hour is told about the payment when it comes back. That makes delivery
  at-least-once, which is why every notification carries the invoice reference to
  deduplicate on.
- ~~**`[M]` Bidirectional payment channels.**~~ **Done.** Unidirectional
  channels (`dnas channel`, [cmd/dnas/channel.go](cmd/dnas/channel.go)) settle a
  stream of payments with ONE transaction on the chain: two parties lock funds
  in a 2-of-2, pass signed-but-unbroadcast settlements between themselves, and
  publish only the last. Every transaction that can spend the channel uses the
  SAME nonce, so at most one can confirm. Because that balance only moves one
  way, the newest settlement is also the one that pays the receiver most, and
  `channel fund` refuses to broadcast until the funder holds a refund the
  RECEIVER has countersigned.

  Bidirectional channels (`dnas channel -bidirectional`,
  [cmd/dnas/channelbi.go](cmd/dnas/channelbi.go)) let either party pay. An old
  state can then pay its holder more than the current one, so each state has
  two closes: the closer's balance is delayed in an HTLC, the other party is
  paid immediately, and moving to the next state reveals the closer's
  revocation preimage so a published stale close can be swept. Each party holds
  the counterparty's signature on their own close and adds their own only when
  they broadcast. The default delay is an absolute HTLC timeout, so a
  long-lived channel must refresh. `-relative` (the `csv` upgrade) measures the
  delay from the close's confirmation. `channel settle` is a cooperative close
  that pays both balances immediately. `channel tower-export` / `tower-watch`
  let a watchtower broadcast pre-signed justice claims without a spend key.
  There is still no routing.

- **`[M]` PSBT-style partial signatures as a FORMAT.** `dnas multisig` and
  `dnas sponsor` pass a transaction between signers as a JSON envelope carrying
  the network it is for, which works and is not interoperable with anything: a
  documented, versioned partial-signature encoding would be. Do it before
  hardware-wallet support, which would otherwise have to speak the JSON.
- ~~**`[L]` FROST threshold Ed25519.**~~ **Done.** `dnas frost keygen|sign|address`
  implements RFC 9591 FROST(Ed25519, SHA-512). The aggregate is an ordinary
  Ed25519 signature, so consensus is unchanged. Key generation is the
  trusted-dealer construction; the dealer sees the group secret.
- **`[L]` Multiple named wallets per node (deferred).** One node, several
  wallets, each with its own API token — which also retires the single shared
  token as the only authorization the API has. Today a node has exactly one
  wallet and the token is all-or-nothing.
- **`[S]` argon2id for key files.** *PBKDF2 is at 600k rounds.* New key files
  are encrypted by default and written with PBKDF2-HMAC-SHA256 at OWASP's 600,000
  rounds (older files keep opening at whatever count they record). argon2id is
  memory-hard and better, but lives in `golang.org/x/crypto`, and every module
  here builds from the standard library alone; the file's `kdf` field is what a
  switch would key on.
- ~~**`[S]` Seeds over the API.**~~ **Done.** The TUI and GUI derive HD addresses
  locally through `dnas wallet hd` (phrase on stdin), and `POST /wallet/hd` is
  token-only and 403 on a node without one.
- ~~**`[M]` Watch-only export with provenance.**~~ **Done.** `dnas spv wallet
  -key K export` signs the address list (labels and a birth height included) with
  a domain-separated message signature; `import` verifies it and refuses a file
  whose addresses were altered.
- ~~**`[S]` `dnas:` URIs in the clients.**~~ **Done.** The format now round-trips:
  `core.BuildPaymentURI`/`core.ParsePaymentURI` ([core/uri.go](core/uri.go)) are
  the canonical pair (the address is checksum-validated on parse, so a URI that
  survives cannot direct a payment at a typo), and every surface that would be
  handed one reads it — `dnas invoice pay -uri`, `dnas spv wallet send <uri>`, the
  TUI send prompt, the web explorer's send form, and the PyQt client. Each fills
  in the amount and memo the URI carries; an amount typed alongside one that
  disagrees is refused rather than silently overridden. The TUI, explorer and GUI
  keep their own small parsers because they import no DNAS package by design; a
  checksum-guarded shared fixture keeps them honest.

## 6. Ops, tooling & observability

- ~~**`[S]` Surface refused reorgs.**~~ **Done.** A reorg the finality guards
  declined was returned as a bare error, discarded at the call site and counted
  nowhere — so the single most consequential thing a node can do quietly (stop
  following what may be the network's chain, permanently, because the same guard
  refuses the same switch every time) was invisible. It is now a typed
  `core.ReorgRefusedError`, counted with a high-water depth and a reason, logged
  at WARN with an explicit `action`, reported by `/reorgs`, exported as
  `dnas_reorgs_refused_total`, and — the part that matters — made a `/health`
  failure reason. Nothing else in that check would have noticed: a diverged node
  has peers, a fresh tip, and by its own reckoning is not behind.
- ~~**`[M]` Move store compaction off the hot path.**~~ **Done.** Compaction is
  O(whole store), and the first version ran it inside the chain's write lock on
  the block-application path — so on a pruning node every 128th block froze the
  miner, every API read and every peer handler for the length of a full file
  rewrite (measured: 49ms on a 198 KB store, growing with the file). It is now
  three phases ([core/store.go](core/store.go), [core/prune.go](core/prune.go)):
  snapshot under a read lock, stage the rewrite with **no lock held**, then swap
  under the write lock after appending whatever blocks arrived meanwhile. A reorg
  mid-rewrite discards the staged file and leaves the request pending. Measured
  after: worst append 20.5ms against a 24.5ms no-pruning baseline — the spike is
  gone, and what remains is the disk's own fsync cost.
- ~~**`[S]` Binary block bodies on disk.**~~ **Done.** Records were the block's
  JSON, which stores every hash, key and signature as hex TEXT — a 32-byte key
  in 64 bytes, a 64-byte signature in 128. Records are now a compact binary
  encoding ([core/storecodec.go](core/storecodec.go)) behind one
  encode/decode pair, with hex fields kept as raw bytes. A JSON record begins
  with `{` and a binary one with its version tag, so **an older store still
  loads** without guessing. Measured on a 200-transaction block: **79% of the
  JSON size, and decode 5.1x faster** (104µs vs 530µs) — which is what startup
  actually pays, since every record is parsed on open. It is explicitly not the
  consensus codec: these records are local, never hashed and never sent to a
  peer.
- ~~**`[S]` A Grafana dashboard for the Prometheus metrics.**~~ **Done, with the
  half that was missing from the request.** `/metrics` now exports 63 series (67 since body offloading added four), and
  a dashboard with fifty series and no alerting is a dashboard nobody opens. So
  [scripts/monitoring/](scripts/monitoring/) ships both: a 27-panel dashboard and
  15 Prometheus alert rules, grouped by what has gone wrong. The rules are the
  failure modes this project actually found rather than imagined —
  `DnasReorgRefused` first, because a diverged node has peers, a fresh tip and by
  its own reckoning is not behind, so nothing else on the dashboard would notice
  it. A test scrapes a live node and fails if either file names a metric that is
  not exported, since a renamed series turns a panel into a flat line and an
  alert into one that can never fire — both of which look exactly like nothing
  being wrong.
- ~~**`[S]` Let a running node check its own ledger.**~~ **Done.** Every block a
  node accepted was validated on the way in, which is not the same as the
  invariants still holding now — and the gap is where the interesting failures
  live, because the per-block state check compares a root the incremental
  committer produced against the root in the header, so a committer and a header
  wrong in the same way agree.

  `-audit N` re-derives the whole ledger every N blocks and `GET /audit` does it
  on demand ([core/audit.go](core/audit.go), [node/audit.go](node/audit.go)): a
  trie rebuilt from the account map, sharing no cache and no cursor with the
  path that produced the header, plus the supply identity. Off by default
  because it is O(ledger) and holds the chain's read lock. A failure is loud,
  carries the remedy, fails `/health`, and is counted MONOTONICALLY — a node
  that has diverged once is not healthy because a later audit happened to pass,
  since the audit only inspects the tip and the damage may sit below it. The
  endpoint is token-guarded despite being a read: it is strictly more expensive
  than `/snapshot`, and even the cost-weighted limiter's 30-token charge lets a
  client run one every second and a half at the default rate.

- ~~**`[M]` JSON-RPC 2.0 interface.**~~ **Done.** `POST /rpc` dispatches each
  call to the SAME handler its REST route uses — method names are the OpenAPI
  operationIds, `rpc.discover` lists them, batches are capped at 20 — so the two
  surfaces cannot disagree about shape or auth.
- ~~**`[S]` Safe API defaults.**~~ **Done.** Loopback bind by default; a public
  bind without a token is refused unless `-insecure`; writes need
  `application/json` and a same-origin (or non-browser) caller; every request's
  Host is checked against DNS rebinding (`-api-allowed-hosts`); optional
  `-tls-cert`/`-tls-key`.
- ~~**`[M]` Event stream you can resume.**~~ **Done.** `/events` ids are
  monotonic, `Last-Event-ID` replays from a 1024-event ring, a `gap` event says
  what could not be replayed, and `?type=` / `?address=` filter it. The explorer
  is driven by it instead of polling.
- ~~**`[S]` Idempotent payments and invoices over the API.**~~ **Done.**
  `Idempotency-Key` on `POST /send` and `/tx`; `POST /invoice` with a `paid`
  event. Invoices are in memory: a restart forgets pending ones.
- **`[S]` Wider release matrix.** *The unit and the RPM are done; darwin/windows
  are not.* [scripts/packaging/dnas.service](scripts/packaging/dnas.service) is a
  sandboxed unit (`ProtectSystem=strict`, an empty capability bounding set, a
  syscall filter, one writable path) with the API token in an `EnvironmentFile`
  rather than on a command line every local user can read out of `/proc`.
  `make rpm` builds an RPM from [scripts/packaging/dnas.spec](scripts/packaging/dnas.spec).
  Unlike the `.deb` it does not cross-compile — rpmbuild runs the build itself —
  so an RPM for another architecture must be built on or in a container for it.
  What remains is darwin and windows in the default `dist` targets.
- ~~**`[S/M]` Charts in the web explorer.**~~ **Done, plus the rich list.** The
  page showed status, blocks and mempool and nothing over TIME. It now draws five
  sparklines — difficulty, base fee, block interval, transactions per block, fees
  per block — as inline SVG it renders itself, because the page is served by the
  node and must work on a machine with no internet.

  It turned out not to be purely a rendering job after all: `/chainstats`
  summarizes a window into single numbers, which cannot show a quantity MOVING (a
  median interval of 60s is the same number whether every block took 60s or half
  took 5s and half took 115s). `/series` ([core/chainstats.go](core/chainstats.go))
  is the per-height series the charts needed. `/richlist`
  ([core/richlist.go](core/richlist.go)) ranks holders through a bounded min-heap,
  so one request cannot sort a whole ledger.
- ~~**`[M]` Persist the address index.**~~ **Done.** A node with a `-db`
  keeps the index in `<db>.addridx` ([core/addrlog.go](core/addrlog.go)): an
  append-only log of `+`/`-` postings stamped with the tip it was built for,
  reused across restarts when that tip matches and rebuilt when it does not (or
  when a record is torn). RAM holds only the file offsets of each address's
  records — no transaction data — and a query reads that address's records
  alone, outside the chain lock, so a long history does not stall block
  connection. `Close` compacts the `-` records away. Still O(postings) in RAM
  for the offsets; a sorted on-disk index written at compaction would remove
  that.
- ~~**`[M]` A real mining pool, not just shares.**~~ **Done.** Shares existed with
  no pool around them: one target for everyone, no payout scheme, no persistence,
  no authentication. All four are now closed.

  `dnas node -stratum :3333` ([node/stratum.go](node/stratum.go)) serves a
  Stratum-shaped protocol — line-delimited JSON-RPC,
  subscribe/authorize/notify/submit, jobs PUSHED the moment the tip moves. It is
  explicitly NOT Bitcoin-compatible: Stratum V1's job encoding is built around
  Bitcoin's 80-byte header, so a cgminer pointed at this port would hash the
  wrong bytes, and pretending otherwise would be worse than saying so. Each
  connection gets its own EXTRANONCE, written into the coinbase memo so two
  miners on one tip search different spaces rather than racing over identical
  nonces; its own DIFFICULTY, retuned toward one share every ten seconds
  ([node/pool.go](node/pool.go)); and its shares are weighted by their own
  difficulty and paid PPLNS, so what a miner earns tracks the work it did rather
  than the shares it happened to submit. `/pool` reports what the pool owes on
  the next block it finds.

  Hardened since: the job template is built once per tip change and shared by
  every session; `mining.subscribe` is required first, one `mining.authorize` per
  session, submits are rate-limited, and the 30s refresh re-checks the tip.
- **`[L]` Real Stratum v1** (`coinb1`/`coinb2`, merkle branch, extranonce1/2,
  `mining.configure`, `suggest_difficulty`, TLS), then Stratum v2. Deferred: it
  needs a header layout a stock miner can hash, which DNAS's header is not, so
  it is a protocol design question before it is a networking one.
- ~~**`[S/M]` A public testnet with seeds and a hosted faucet.**~~ **Done.** The
  pieces existed — a distinct `testnet` network with its own genesis, and
  `-faucet` — but nothing was hosted, joining meant knowing someone's address,
  and the faucet's only protection was a per-IP cooldown that anyone with a few
  addresses walks through.

  Joining: networks now carry built-in static and DNS seeds
  (`NetworkParams.Seeds`/`DNSSeeds`, empty in the source tree — whoever hosts a
  seed adds it, or calls `core.SetNetworkSeeds`), and `-seeds` gives static
  fallbacks on the command line. They get exactly the treatment DNS seeds had:
  consulted only while the node is short of addresses, added as plain `new`
  entries, and — for the built-in ones — never used when the operator configured
  `-peers` or `-dnsseeds`, so a private deployment never dials a public seed.

  The faucet ([node/faucet.go](node/faucet.go), [node/faucetpow.go](node/faucetpow.go))
  now needs four independent limits cleared: a per-recipient cooldown; a
  per-requester cooldown keyed by the IPv4 /24 or IPv6 /48 rather than the exact
  address; a hashcash proof of work bound to the recipient and to a single-use,
  HMAC-authenticated, expiring challenge (`GET /faucet/challenge`; 20 bits by
  default on testnet, none on regtest); and a global hourly budget (600 DNAS on
  testnet). `dnas faucet` solves the challenge itself.

  Hosting: `-faucetlisten` serves the faucet publicly from a separate server with
  its own four routes (a self-contained page that solves the proof of work in the
  browser, the challenge, the claim, and a read-only `/info`), with no token, so
  the wallet API stays on loopback. `scripts/testnet/deploy.sh HOST` stands up a
  two-seed testnet (a mining faucet seed and a relay) as hardened systemd
  services, idempotently, with `status.sh` and `teardown.sh` beside it, and
  `scripts/remote-e2e.sh HOST` is the two-host end-to-end check. See
  [TESTNET.md](TESTNET.md). What is left is operational: keeping a seed up, and a
  DNS name for it.
- ~~**`[M]` Persist the reorg history and the share ledger.**~~ **Done.** Both
  were in-memory rings, so a restart lost exactly the record you want after an
  incident and cost a pool its accounting. They now get the same treatment the
  peer/ban/mempool soft state already had ([node/persist.go](node/persist.go)),
  along with the PPLNS payout window.

  One deliberate asymmetry: the reorg ENTRIES are restored and the reorg COUNTERS
  are not. `total`, `deepest` and the refusal tallies mean "what this node has
  seen since it started", and an operator reading `refused: 3` needs to know
  whether those happened in this run — because a refused reorg means the node may
  have stopped following the network's chain right now.
- ~~**`[S]` Size-bound the HTTP write endpoints.**~~ **Done.** Every write endpoint
  now decodes through `decodeBody` ([api/api.go](api/api.go)), which wraps the body
  in an `http.MaxBytesReader` and answers **413** before parsing: 64 KiB for the
  small control payloads, 4× `MaxRelayTxBytes` for a transaction and 4×
  `MaxBlockBytes` for a block (JSON with hex signatures runs several times larger
  than the canonical encoding those constants bound). The cap is on the *reader*,
  not on `Content-Length`, so a request that understates its length is still
  stopped mid-stream. The P2P half has since been done too: inbound frames are
  capped per message type ([node/framecap.go](node/framecap.go)), the §2 item.
- ~~**`[S]` Expose the empty-block interval to operators.**~~ **Done.**
  `-emptyinterval N` (and the matching `node.json` key). This was not only a
  convenience: `scripts/demo.sh` had been failing silently since the target
  block time went from 5s to 60s, because it waited 12 seconds for blocks the
  miner only minted every 60. The demo now sets it, and produces a chain again.

## 7. Assurance & testing

- ~~**`[M]` Structural / differential fuzzing.**~~ **Done.** The existing fuzz
  targets checked that nothing panics, which finds crashes and is not what is most
  likely to be wrong: a consensus bug is usually a correct-looking function that
  computes a subtly different answer, and it will not crash.
  [core/difffuzz_test.go](core/difffuzz_test.go) adds six differential targets,
  each checked against a from-scratch oracle written to be obviously correct
  rather than fast — a literal merkle fold, a trie built in the REVERSE order (so
  an insertion-order dependence shows up), a block-by-block subsidy sum, and a
  full state rebuild compared against what the undo log produced after a real
  reorg.
- ~~**`[M]` Performance regression tests.**~~ **Done.** There were a few
  benchmarks in core, but nothing ever compared two runs, so a regression could
  only be noticed by someone who happened to remember the old number — which is
  how a state root costing a full fold over the ledger survived for months.
  `make bench` / `make bench-check` record and compare against
  [benchmarks/baseline.txt](benchmarks/baseline.txt), and the suite is
  parameterised by LEDGER SIZE so a cost that scales with the wrong thing shows
  up as a shape rather than a number ([core/bench_test.go](core/bench_test.go)).

- ~~**`[S]` Reproducible builds and signed releases.**~~ **Done.**
  `make verify-reproducible` builds the release twice into two different
  directories and compares every artifact, because the build path is the usual
  thing that leaks into a binary and a check that built twice in one directory
  would not catch it. Releases carry a `SHA256SUMS`, signed when
  `DNAS_SIGN_KEY` is set and reported as UNSIGNED when it is not — a checksum
  file anyone can rewrite proves nothing about who built the release.

- ~~**`[M]` Exercise the consensus rules IN COMBINATION.**~~ **Done.** Every
  upgrade was tested on its own: a test switched on the one it was about and
  left the rest unscheduled. That shows a rule does what it says and cannot show
  one that is correct alone and wrong beside another — which is how
  `checkedaddresses` came to forbid every asset and name operation, how the
  header commitments came to break pruning, snapshot bootstrap and compact
  relay, and how the history accumulator came to make every reorg fail on a
  chain that activated it at height 0.

  `make test-upgrades` (`DNAS_TEST_UPGRADES=all`, [core/main_test.go](core/main_test.go))
  runs the whole suite a second time with everything in force, and CI runs both.
  The two header commitments activate at height 1 rather than 0, because genesis
  is a constant whose hash is the network's identity and a commitment active at
  height 0 is inside its preimage. Tests whose SUBJECT is pre-activation
  behaviour pin their own schedule instead of being skipped, so they still mean
  something under both.

- ~~**`[S]` Check that selection agrees with application.**~~ **Done.**
  `Mempool.Select` re-implements, against a simulated ledger, every rule
  `applyTxsAndCoinbase` applies for real, and the two were mirrored by hand. A
  transaction Select picks and consensus refuses does not waste a slot, it
  invalidates the whole candidate — and the node then drops a valid transaction
  to get moving again, so the symptom is a user's payment quietly disappearing.
  [core/selectapply_fuzz_test.go](core/selectapply_fuzz_test.go) asserts the
  invariant instead: whatever the pool holds, what Select returns must apply,
  across one block and across several. It found two gaps on its first run.

- ~~**`[S]` Run the checks CI never ran, and pin what CI runs.**~~ **Done.**
  Fourteen fuzz targets existed and none was ever run with `-fuzz`; `make fuzz`
  ([scripts/fuzz.sh](scripts/fuzz.sh)) runs each for a fixed time and
  [fuzz.yml](.github/workflows/fuzz.yml) does so nightly. `make lint`
  (golangci-lint, a deliberately conservative [.golangci.yml](.golangci.yml)
  with the findings that predate it named one by one) and `make vulncheck`
  (govulncheck) gate CI, as do `bench-check`, `verify-reproducible` and the GUI
  tests. Every action is pinned by commit SHA, with Dependabot for the actions,
  the Go modules and the GUI's pip requirement. Next: turn errcheck on and work
  the baseline exclusions down to nothing.

- ~~**`[M]` End-to-end coverage for the contract flows.**~~ **Done.** HTLC claim
  and refund, the asset-for-coin swap, the name service, script addresses and
  payment channels each had unit tests and a CLI, and no test drove the shipped
  binary through them. The e2e suite now does
  ([e2e/htlc_e2e_test.go](e2e/htlc_e2e_test.go),
  [e2e/name_e2e_test.go](e2e/name_e2e_test.go),
  [e2e/script_e2e_test.go](e2e/script_e2e_test.go),
  [e2e/channel_e2e_test.go](e2e/channel_e2e_test.go)), on both sides of each
  rule: the spend that should move coin does, and the one that should not is
  refused.

- **`[M]` Long-running adversarial testnet.** *In-process half done.*
  [node/soak_test.go](node/soak_test.go) runs honest nodes plus a withholding
  miner, a slow/stalling body server and a spammer under random mining,
  partitions, latency and churn for as long as `DNAS_SOAK` says (nightly: 45
  minutes), checking reconvergence, bounded structures and goroutine leaks;
  `DNAS_SOAK_SEED` replays a failing run. Still open: the same adversaries
  against real hosts over real links for days, which the hosted testnet
  ([TESTNET.md](TESTNET.md)) is the base for.
- **`[L]` Independent review / audit.** Before any word stronger than "toy" is used,
  an outside review of the consensus, cryptography, and P2P code.

---

*Have an idea that isn't here, or think a priority is wrong? This file is the place
to argue it.*

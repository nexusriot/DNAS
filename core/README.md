# core

Module `github.com/nexusriot/DNAS/core` — the ledger and consensus rules.

- `Transaction` — signed transfer (integer base units, per-account nonce,
  optional `Expiry`/`LockUntil` height window and bounded `Memo`); coinbase
  transactions mint the block reward. Authorization is a single signature, an
  M-of-N `MultisigScript`, a hash-time-locked `HTLCScript`, or a time-delayed
  `VaultScript` (all resolved by `VerifySignature`). A transaction may also name a
  `FeePayer`, in which case a second signature from that account authorizes it to
  pay the fee.
- `Output` / `Transaction.Outputs` — a multi-recipient coin transfer: many
  recipients under one fee, one nonce and one signature, bounded by
  `MaxTxOutputs` and gated by the height-activated `UpgradeMultiOutput`. The
  outputs are appended to the canonical encoding *only when present*, so a
  single-recipient transaction's txid, signature and size are unchanged.
- An **inverted height window** (`LockUntil > Expiry`) is refused by
  `CheckTxSanity`: below the lock a transaction is not yet valid and above the
  expiry it is too late, so there is no height at which it could be mined. It
  changes the validity of no block — application already refuses it everywhere —
  and keeps the pool from holding something unminable.
- `CheckTxSanity` / `checkTxAtHeight` — the context-free and height-dependent
  consensus rules, shared by `Mempool.Add`, `Mempool.Select` and block
  application, so the mempool cannot admit or the miner select a transaction the
  chain would then reject (which would stop block production, not merely waste a
  slot). `TxRejection` names which transaction in a block failed.
- `valcache.go` — `ValidationCache`: a bounded set of transaction ids whose
  authorization has been verified, shared between the mempool and the chain so a
  signature is checked once rather than twice, plus a parallel pre-warm of a whole
  block's signatures. `VerifyOps`/`BlockVerifyOps` price the worst-case
  verification cost, capped per block by `MaxBlockVerifyOps` — bytes alone do not
  bound it, since a 16-key multisig spend costs up to 256 verifications in a
  couple of kilobytes.
- `HTLCScript{Hash, Recipient, Sender, Timeout}` — a hash-time-locked contract.
  `From` is the hash of the script (like multisig); coins unlock either via the
  *claim* branch (a `Preimage` with `sha256(Preimage) == Hash` plus a `Recipient`
  signature, valid at any height) or the *refund* branch (a `Sender` signature,
  valid only once the chain reaches `Timeout`). `VerifySignature` routes to
  `verifyHTLC`; the timeout is a height rule enforced when a block is applied
  (`Transaction.HTLCRefundNotReady`), like `LockUntil`. Enables cross-chain
  atomic swaps.
- `network.go` — `mainnet` / `testnet` / `regtest`. A network's id is bound into
  the genesis block (via `PrevHash`), into the transaction signing preimage, and
  into the peer handshake, so the three are separate chains, a signature made on
  one does not authorize the same transfer on another, and nodes on different
  networks disconnect rather than failing to converge. Mainnet's id is empty and
  writes nothing, so every existing encoding is byte-for-byte unchanged.
- `VaultScript{Hot, Cold, Unlock}` — a time-delayed vault. `From` is the hash of
  the script; the **cold** key may spend at any height and the **hot** key only
  from `Unlock` on, so a stolen hot key has to wait out the delay while the
  offline cold key moves the coin to safety. Gated by `UpgradeVault`; the height
  rule (`VaultHotNotReady`) re-derives which key signed, which is why a vault
  spend costs two verifications in `VerifyOps`.
- **Fee sponsorship** (`FeePayer`, gated by `UpgradeFeeSponsor`) — the fee is
  charged to a third party instead of the sender, so an address holding no coin
  can transact. The sender signs who pays and the sponsor counter-signs the same
  bytes; the sponsor spends no nonce, so a sponsorship is bound to exactly one
  transfer. `chargeSponsor` applies the payer's own coinbase-maturity reserve.
- `assetindex.go` — a registry of what the chain has issued: `Asset(id)`,
  `Assets()`, `AssetsByTicker(t)` and `AssetHolders(id)`. An asset id is
  `hash(issuer, ticker, nonce)` and cannot be unpacked, so a balance of
  `tok3f2a…` said nothing on its own. Built as blocks connect and rolled back
  with them (like the transaction index), and always on — it is bounded by the
  number of issuances, not of transfers. A ticker resolves to a LIST, because
  anyone may issue "GOLD" and the id is the identifier.
- `prune.go` — `EnablePruning(keep)` drops the bodies of blocks deeper than
  `keep`, leaving the header-only placeholders a fast-synced chain already uses,
  so a node's resident size stops tracking the chain. `MinPruneKeep` is above
  `MaxReorgDepth` (a reorg replays the bodies it disconnects), a body-less height
  serves NO filter (an empty filter is a proof of *absence*), and
  `BlockBodyAt`/`ErrPrunedBody`/`BodyHeight`/`HasBody` let a caller tell "no such
  block" from "pruned". The asset registry survives pruning; the transaction and
  address indexes drop the entries that would point into nothing.
- `addrindex.go` — an optional address → transactions index (`EnableAddressIndex`,
  `AddressHistory`), maintained across reorgs like the transaction index. Off by
  default: its size is bounded by an address's usage, not by the chain.
- `share.go` — mining **share** targets (`ShareBits`, `MeetsShareTarget`): a
  deliberately easier target so a miner can prove work without finding a block.
  Pool accounting, never consensus — no share is stored in the chain.
- `chainstats.go` — `Blockchain.Stats(window)`: estimated network hashrate (work
  ÷ elapsed time), the block-interval distribution against `TargetBlockTime`, the
  difficulty range, fee/burn/tip totals, and the coinbase recipients of the
  window. Derived from headers and bodies already in memory, so it is reporting,
  never consensus. `FormatHashrate` renders it.
- `FoldFilterHeaders(prev, filters)` (cfilter.go) — continues the filter-header
  chain from a previous value, so a client holding a verified prefix extends it
  with only the new filters instead of re-folding from genesis;
  `FilterHeaderChain` is the special case that starts at genesis.
  `BlockFiltersFrom`/`FilterHeadersFrom` page the two accessors. The chain itself
  is **cached** as blocks connect and truncated on reorg
  (`extendFilterHeadersLocked`, `FilterHeaderBase`) — it is a running hash over
  bodies, so a node that pruned them and re-folded over what remained would
  produce values agreeing with nobody, and serving a range is now O(range)
  instead of O(chain).
- `dbtool.go` — operator tooling over a chain store without a running node:
  `StoreStat` (what is in the file), `VerifyStore` (replay it and name the first
  bad block), `ExportStore`/`ImportStore` (move a chain as a portable JSON file).
  The first two go through `readStore`, which opens the file read-only and never
  repairs a torn trailing record — `openStore` does repair one, which is right for
  a node adopting its own store and wrong for a tool inspecting a live one.
- `Block` / `MerkleRoot` / `Mine` — proof-of-work blocks; the hash commits to a
  merkle root of the transactions plus the post-block `StateRoot` and the block's
  `BaseFee`. A block's timestamp must exceed the median-time-past of the last 11
  blocks.
- `Header` — a block without its transactions; it hashes identically, so a light
  client can verify PoW and the hash chain from headers alone.
- **EIP-1559 base fee, priced per byte** (consensus) — each block commits a
  `BaseFee` in its header, derived from the parent's fullness by `expectedBaseFee`
  (rising above `BaseFeeTargetTxs` txs — or, from `UpgradeByteBaseFee`,
  `BaseFeeTargetBytes` of transaction bytes — falling below, ±1/`BaseFeeMaxChangeDenominator`
  = 12.5%, clamped to `MinBaseFee`); `Blockchain.NextBaseFee` exposes the next
  block's value. Every non-coinbase tx must pay a fee ≥ `BaseFee × Size()`
  (`BaseFeeFor`), that portion is **burned** — the coinbase may pay only
  `reward + tips` — and a block is bounded by `MaxBlockBytes` of transaction data.
- **Finality** — `MaxReorgDepth` bounds how many committed blocks a reorg may
  discard, and `checkpoint.go` pins known-good hashes at heights (genesis is
  implicit; `AddCheckpoint`); a block at a checkpointed height must match, and no
  reorg may fork below one.
- `merkle.go` — the `merkleRootOf` / `merkleProofOf` fold behind the
  transaction tree (the state tree is now the trie in `trie.go`);
  `MerkleProof` / `VerifyMerkleProof` give compact inclusion proofs.
- `state.go` — `stateRoot` commits the account set (one `stateLeaf` per
  account) into the header `StateRoot` that every block commits.
  `Blockchain.ProveAccount(addr)` serves an `AccountProof` (account + trie path)
  and `VerifyAccountProof(p, root)` checks it, so a light client can prove an
  address's balance/nonce against the header state root (see below).
- `cfilter.go` — BIP158-style **compact block filters**: a Golomb-Coded Set per
  block over the addresses it touches (every recipient + non-coinbase sender).
  SipHash-2-4 keyed by the block hash (from `UpgradeFilterCommit`, by a digest of
  `PrevHash` and `MerkleRoot`, recorded as `BlockFilter.Key`) places items, Golomb-Rice coded (P=19,
  M=784931). `BuildBlockFilter` builds one; `BlockFilter.Match`/`MatchAny` test it
  with no false negatives (a non-match proves non-inclusion) and ≈1/M false
  positives; `FilterHeaderChain` folds them into a BIP157-style filter-header
  chain. `Blockchain` exposes `BlockFilterAt`, `BlockFilters`, and `FilterHeaders`.
- `Blockchain` — thread-safe chain plus derived account state. Applies blocks
  incrementally with per-block undo logs (`AddBlock`); `ReplaceChain` and
  `ReorgFrom` perform a true reorg — roll back to the common ancestor, apply only
  the new suffix. `Locator`/`LocatorFork` support block-locator fork discovery;
  `Headers`/`HeaderAt`/`HeadersFrom`/`BlocksRange`/`BlockAt` + `ValidateHeaderChain`
  drive headers-first sync; `FindTxProof` serves light clients. `SpendableBalance`
  excludes **immature coinbase** — a reward is unspendable until buried under
  `CoinbaseMaturity` blocks, enforced both when applying a block and when the
  miner selects transactions, so a reorg can't let a vanished reward be spent.
  Block validation is split into `validateBlockStructure` (linkage/PoW/merkle/
  base-fee/coinbase shape) and `applyTxsAndCoinbase` (state changes), so
  `NextStateRoot(candidate)` can compute a candidate block's resulting state root
  before it is mined.
- `store.go` — an append-only, length-framed block log, with `compact` to rewrite
  it so it matches a pruned chain (`writeCompacted`/`adoptCompacted`; atomic: temp file + rename). `Open` backs a chain with
  it so `AddBlock` persists in O(1) and reorgs truncate+append (no whole-file
  rewrite); `Save`/`Load` remain as a JSON import/export snapshot. A reorg whose
  writes fail partway **poisons** the store: the truncate has already discarded
  the losing branch, so there is nothing to roll back to, and every later write is
  refused rather than deepening the divergence between disk and memory.
- `target.go` — proof of work is a **256-bit compact target** (`Bits`, nBits-style
  `CompactToBig`/`BigToCompact`); a hash must be ≤ the target. `expectedBits`
  (in `blockchain.go`) retargets **every block** with an LWMA toward
  `TargetBlockTime`, clamped only to `PowLimit` on the easy side — **no hard
  difficulty cap**, so difficulty rises without bound with hashpower. `NoRetarget`
  (regtest/tests) holds it at the genesis target for instant blocks.
- `codec.go` — the **canonical, length-prefixed binary encoding** used for a
  transaction's hash (txid), its fee-determining `Size()`, and its signing bytes,
  so those are reproducible by any implementation (not tied to `encoding/json`).
- `upgrade.go` — height-activated consensus upgrades: `SetUpgradeHeight` /
  `IsUpgradeActive(name, height)` gate a rule change to a coordinated flag-day.
  Fourteen are defined (`knownUpgrades`), among them `UpgradeMultiOutput` (multi-recipient transfers),
  `UpgradeVault` (time-delayed vault spends), `UpgradeFeeSponsor` (a third party
  paying the fee), `UpgradeCheckedAddresses` (every address a transaction names
  must be well-formed and checksummed — the only thing that stops a client bug
  burning coin to a typo) and `UpgradeDustLimit` (the worked example). Every
  transaction-level one is guarded in `checkTxAtHeight`, so the mempool, `Select`
  and block application enforce them identically; the block-level ones
  (`UpgradeFilterCommit`, `UpgradeHistoryRoot`, `UpgradeByteBaseFee`,
  `UpgradeUniqueCoinbase`) are checked with the block.
  `KnownUpgrade`/`Upgrades` let the CLI reject a misspelled name at startup.
- `work.go` — cumulative proof-of-work (`BlockWork = 2^256/(target+1)`,
  `ChainWork`). Fork choice is greatest cumulative work, with equal-work ties
  broken deterministically by the smaller tip hash so every node converges.
- `snapshot.go` — `Snapshot` (account state + header at a height), `SnapshotAt`,
  `VerifySnapshot` (accounts hash to the header's state root), and
  `NewFromSnapshot` (seed a chain from a verified snapshot for fast-sync).
- `asset.go` — native tokens: `AssetIssue`, `AssetID` (bound to issuer+ticker+nonce),
  ticker validation, and copy-on-write asset-balance updates. Balances live in
  `Account.Assets` and are committed in the state root (`stateLeaf`), so a coin-only
  account is unchanged and asset balances are light-client-provable. `AssetOpSeal`
  (`"seal"`) gives up minting for good.
- `assetsupply.go` — committed asset supply (`UpgradeAssetSupply`): each
  issuance from the activation height writes a supply record under a reserved
  `\x00asset:<id>` state key (its own trie domain tag), mints are capped by the
  asset's TOTAL and refused once fixed, burns lower it, a seal fixes it.
  `AssetSupply(id)` reads the record; pre-upgrade assets have none.
- `Mempool` — pool of pending transactions bounded in **both** count and bytes
  (`DefaultMempoolBytes`, 32 MiB; `NewMempoolWithLimits`) with lowest-*rate*
  eviction (fee per byte), replace-by-fee (fee-bumping), expiry pruning, and
  nonce-aware,
  rate-ordered, byte-bounded block selection (`Select`, capped at `MaxBlockBytes`
  and `MaxBlockVerifyOps`). Admission requires a transaction that could plausibly
  be mined: per sender it keeps a contiguous run of nonces from that sender's
  confirmed nonce whose total the sender can afford (needs a bound
  `AccountSource`; `MaxPerSender` caps the count), eviction never breaks a run,
  and `Reconcile` re-checks the pool after each tip change. Without those rules an
  address holding nothing fills the pool for free with work that can never be
  mined.
  Enforces a **dynamic minimum relay fee** (`MinFee`, a per-byte rate): a
  configurable base (`NewMempoolWithPolicy`) that rises quadratically with
  occupancy toward `feeFloorMaxMultiplier×base` when full; a tx is admitted when
  `fee ≥ MinFee() × size`. This is relay policy, not consensus — block validation
  ignores it. `Select` skips transactions below their per-byte base fee, and
  `EstimateTip(baseFee, capacityBytes)` estimates the tip *rate* to land within the
  next `capacityBytes` of block space (0 when uncongested), and `Stats()` buckets
  the queue by fee rate (served at `/mempool/stats`) so a sender can see what the
  queue is actually paying rather than only how deep it is. A **fee sponsor** is
  held to every fee it has promised across the pool, not one at a time, with a
  checked running total; any `Fee` (or coin `Amount+Fee`) above `MaxMoney` is
  refused at admission. `Reconcile` uses admission's rule (confirmed spendable +
  pending credit) to a fixed point, so CPFP children survive. `PendingView(addr)`
  (`mempool_pending.go`) reports an address's pending debits — including the fees
  it sponsors — pending credits, next nonce and projected balance.
  `SelectTemplate` is `Select` plus the parent/base fee/bits it chose against,
  all under one chain read lock. **Lock order is mempool → chain**: never take
  the mempool lock while holding the chain's.
- `state.go` — the header's **state root**, now the root of the trie below rather
  than a Merkle fold over the sorted accounts. That is what makes **absence**
  provable: `ProveAccount` answers for an address with no account, and
  `VerifyAccountProof` returns `(valid, present)` so a light client can tell
  "holds nothing" from "I am not showing you this". The accounts are a
  `StateDB` (a map unless opened with `-diskstate`) and the root is committed
  incrementally (`statetrie.go`).
- `nettime.go` — network-adjusted time: the bounded median of peers' clock
  offsets, applied to timestamp validation only. Stops one machine's wrong clock
  isolating it from the chain.
- `storecodec.go` — the block store's compact binary record format (local, not
  consensus), with hex fields kept as raw bytes. Reads legacy JSON records too.
  Records are VERSIONED rather than extended in place, because the transaction
  encoding is shared by every version and a reader handed a newer record would
  read the extra bytes as the next field: **V2** (pre-`Version`), **V3** (+ the
  header's `Version`, from BIP9 signaling), **V4** (+ a transaction's asset
  mint/burn), **V5** (+ the scheduled header commitments `FilterRoot` and
  `HistoryRoot`), **V6** (+ a transaction's script, name operation and NFT
  metadata). Writing emits V6 only for a block that needs it and V5 otherwise
  (`recordVersionFor`); reading accepts them all, so a store written by an
  older build still loads and replays to the same hashes.
- `script.go` / `scriptbuild.go` — the **authorization script VM**: a bounded
  stack language that decides whether a transaction may spend from an account.
  No loops, no backward jumps, hard caps on script length, stack depth,
  operations and signature checks, and no view of the chain beyond the height.
  `OP_CHECKHEIGHTVERIFY` aborts rather than pushing, so a branch can never
  depend on WHEN the script ran; the witness is data that is never executed.
  `scriptbuild.go` writes the four hard-coded shapes in the language, which is
  the specification by example, plus `DisassembleScript` so a wallet can show
  what it is about to fund.
- `name.go` — the **name service**: records in the account map under a reserved
  NUL-prefixed key that the trie hashes under its own domain tag, so no address
  can occupy a name's slot. Names are committed in the state root, so a
  resolution is provable and an unclaimed name is provably absent.
  Registration is a lease; an expired name is claimable.
- `mmr.go` — a **Merkle Mountain Range** over block hashes, committed in the
  header from `UpgradeHistoryRoot`. Makes ancestry provable in O(log n) instead
  of requiring every header in between. `BuildAncestryProof` /
  `VerifyAncestryProof`.
- `package.go` — **package relay and CPFP**: pending credits so a recipient can
  spend unconfirmed coin, ancestor/descendant/byte limits so the dependency
  cannot fill the pool with unminable work, and package fee rates so a child
  can unstick its parent. The ancestor and descendant counts are over OTHER
  senders only — a sender's own nonce run is bounded by `MaxPerSender`.
- `statetrie.go` — the **incremental state commitment**: a retained, bounded
  `NodeStore` and a committer that updates only the accounts a block touched.
  The store is a cache, never a source of truth: a miss falls back to the
  whole-set rebuild, which is also what repopulates it (with the finished trie
  only, not every intermediate version the build wrote). Each commit tells the
  store which nodes it replaced, and those are evicted first, oldest first; LRU
  applies only when none are left. That keeps the live trie cached while it
  fits. Plain LRU evicted it, because old versions written by recent blocks
  looked more recently used than live nodes deep in the ledger. Fallbacks are
  counted (`TrieRebuilds`, `dnas_trie_rebuilds_total`).
- `disknodes.go` — the same trie-node cache on disk (`-triecache N`,
  `OpenDiskNodeStore`, `<db>.trie`): a fixed-size open-addressed table with no
  resident index, possible because a node named by its own hash can never be
  stale. A collision evicts, which is fine for a cache, and the cache survives a
  restart so the first block after one does not pay a full rebuild.
- `statedb.go` — `StateDB`, the interface every read and write on the
  application path goes through, so where the ledger lives is a choice rather
  than an assumption. `memState` (the map, the default) and `diskState` implement
  it; a missing account reads as the zero `Account`, and `Range` is
  deterministic in order.
- `diskstate.go` — the disk-backed ledger (`-diskstate`): committed accounts in a
  sorted, immutable file plus an overlay of unflushed writes. `Snapshot` copies
  only the overlay and shares the file, which is what keeps a reorg or candidate
  block from costing as much as the ledger. The block log stays authoritative —
  the file is rebuilt by replay on open. Every length read from the file is
  bounded (`maxAccountRecordBytes` and the data region) before it sizes an
  allocation. `Blockchain.StateFlushStatus()` reports flush successes, failures,
  the consecutive-failure streak, the last error and the overlay size, for health
  and metrics.
- `addrlog.go` — the durable address index: `+`/`-` records appended as blocks
  connect and disconnect, with only per-address offsets in RAM. A log built for
  a different tip is rebuilt from the blocks rather than trusted.
- `reorgcommit.go` — the **atomic reorg**: write the winning suffix to an
  fsynced side file, publish a commit record (temp, fsync, rename), then apply it
  to the log. A crash at any point either leaves the old chain or is finished
  from the side file on the next open; a record that does not match its side
  file refuses to open and names `dnas db verify`.
- `audit.go` — `AuditState` → `StateAudit`: a running node's self-audit (`-audit N`,
  `GET /audit`). A trie rebuilt from the account map, sharing no cache with the
  incremental committer, plus the supply identity — a second opinion rather than
  a second copy of the first.
- `versionbits.go` — BIP9 version-bit signaling: a deployment claims a bit of
  the header's `Version`, locks in when a window has enough signals and becomes
  active one window later, and installs that height via `SetUpgradeHeight` so
  every rule keeps asking `IsUpgradeActive`. A reorg that unwinds a lock-in
  withdraws the height.
- `wirecodec.go` — exported binary encodings for the block, header and
  transaction, so the peer wire reuses the store's format rather than inventing
  a second one.
- `trie.go` — a content-addressed, path-compressed **sparse Merkle trie** keyed
  by the hash of an address: `Trie`, a pluggable `NodeStore`, and `Prove` /
  `VerifyTrieProof` giving both **membership and absence** proofs. Absence is the
  capability the old sorted-leaf fold could not offer — a prover who omitted a
  leaf produced a tree a client could not distinguish from the truth. Updates are
  O(depth) and every historical root stays readable. The header **does** commit
  this trie's root (see `state.go`), so its proofs are bound to proof of work.
  The root is updated incrementally (`statetrie.go`), and application reads and
  writes the ledger through the `StateDB` interface (`statedb.go`), so the ledger
  can live on disk with `-diskstate` (`diskstate.go`) rather than in a resident
  map.
- `hexbytes.go` — `HexBytes`, the `[]byte` a transaction holds its keys,
  signatures, preimage and scripts in: lowercase hex *text* in JSON, raw bytes
  everywhere else. `ParseHex`/`MustHex`, `String`, `Equal`, `Clone`. The JSON
  surface and the consensus encoding (`codec.go` hashes the hex text via
  `cbuf.hexstr`) are unchanged, so every txid and size is what it was; upper-case
  hex decodes to the same bytes, which is why a script witness has one spelling.
  The store codec writes/reads these fields with `hexb`/`hexbs` (reads copy out of
  the record buffer so a field never pins a whole block).
- `offload.go` — `EnableOffload(keep)` / `OpenWith(path, OpenOptions{Offload})`:
  keep the last `keep` bodies in memory and read older ones back from the block
  log through `bodyLockedErr` (a positioned read behind a 64-entry LRU, checked
  against the header's hash). A failed cold read is `ErrBodyUnavailable`, never a
  silent placeholder: `BlocksRange` stops at it (`BlocksRangeErr` reports it),
  `FindTxProofErr` distinguishes `ErrTxNotFound` / `ErrPrunedBody` /
  `ErrBodyUnavailable` (`FindTxProof` never reports `Found` without a proof),
  `BlockBodyAt` returns it, and `Save` (which now streams and fsyncs) refuses
  rather than export a chain `Load` cannot replay. Advisory readers (filters,
  stats, address history) use `bodyLocked`, which treats a failure as "no body". `coldTo` is the first height with a
  resident body and `goneBelow` the prefix with no body anywhere, so
  `BodyHeight`/`HasBody` stay truthful. Opening streams the log
  (`openStoreFileSink`) so the peak is the window. Exclusive with pruning;
  `OffloadStats` reports reads, hits and errors.
- `snapshotstore.go` — `CreateFromSnapshot(path, snapshot, headers, recent)`:
  `NewFromSnapshotWithBodies` that also writes the store (state sidecar first,
  staged log renamed in last) and returns the chain attached to it, so
  `dnas fastsync -db` leaves a store `dnas node` opens through the pruned-store
  path. `SnapshotAtChecked`/`ErrSnapshotTooOld` (in `snapshot.go`) refuse a
  height below `undoFloor` rather than rolling back through discarded undo logs.
- `prune.go` — `-prune` drops old bodies from memory AND, via compaction, from
  disk. Because a header-only store cannot rebuild balances, a verified state
  snapshot is written beside it (`chain.db.state`) and `Open` bootstraps from it
  like a fast-synced node; a snapshot that does not hash to the header's state
  root is refused.
- `uri.go` — `dnas:ADDRESS?amount=…&memo=…&ref=…` payment URIs:
  `BuildPaymentURI` / `ParsePaymentURI` / `IsPaymentURI`. Parsing
  checksum-validates the address, so a URI that survives cannot aim a payment at a
  typo; the amount is decimal DNAS, not base units. Building and parsing live
  together so a round trip is a test rather than a hope.
- `params.go` — monetary and consensus constants (coin, reward/halving,
  difficulty bounds and retarget, `CoinbaseMaturity`, `MaxReorgDepth`,
  `MaxBlockBytes`, `MaxBlockVerifyOps`, `MaxTxOutputs`, `DefaultMinRelayFee`,
  `DefaultMempoolBytes`, `MinPruneKeep`, the per-byte base-fee params
  `InitialBaseFee`/`MinBaseFee`/`BaseFeeTargetTxs`/`BaseFeeTargetBytes`/`BaseFeeMaxChangeDenominator`,
  genesis) plus the `BaseFeeFor`, `Tips`, and `CoinbaseAmount` fee helpers.

Depends on `wallet` for signature verification and address derivation.

Golden consensus vectors live in `testdata/consensus_vectors.json`, generated and
verified by `vectors_test.go` (`go test ./core -run TestConsensusVectors -update`
to regenerate). They pin every consensus-visible value — txids, signing
preimages, block hashes, state roots, address derivations, the difficulty
encoding — in a language-neutral form, so a second implementation has something
to check itself against. See `testdata/README.md`.

# DNAS design

This document explains **how DNAS works and why it is built the way it is** —
the data model, consensus, networking, and the deliberate trade-offs behind each
choice. For usage see [README.md](../README.md) and [QUICKSTART.md](../QUICKSTART.md);
each module also has its own `README.md`. For the deliberate gaps and what would
close them, see [ROADMAP.md](../ROADMAP.md).

DNAS ("Definitely Not A Scam") is a small but genuinely working proof-of-work
cryptocurrency. It is a learning project, not money.

---

## Contents

The section numbers are stable: they are referenced as `§n` from the other
documents and from comments in the code, so a new section is inserted with a
suffix (§19b) rather than by renumbering everything after it.

| | | | |
|---|---|---|---|
| [1. Goals and non-goals](#1-goals-and-non-goals) | [7. Proof of work and difficulty](#7-proof-of-work-and-difficulty) | [13. Wallet](#13-wallet) | [19. Testing](#19-testing) |
| [2. Design principles](#2-design-principles) | [8. Fork choice, timestamps, reorgs, maturity](#8-fork-choice-timestamps-reorgs-and-maturity) | [14. Light clients (SPV)](#14-light-clients-spv) | [19b. Logging and operability](#19b-logging-and-operability) |
| [3. Module layout](#3-module-layout) | [9. Issuance and monetary policy](#9-issuance-and-monetary-policy) | [15. HTTP API and explorer](#15-http-api-and-explorer) | [20. Build and release](#20-build-and-release) |
| [4. Ledger and state model](#4-ledger-and-state-model) | [10. Mempool](#10-mempool) | [16. Clients](#16-clients) | [21. Known limitations](#21-known-limitations) |
| [5. Transactions](#5-transactions) | [11. Networking](#11-networking) | [17. Consensus parameters](#17-consensus-parameters) | |
| [6. Blocks, headers, Merkle proofs](#6-blocks-headers-and-merkle-proofs) | [12. Persistence](#12-persistence) | [18. Key decisions and trade-offs](#18-key-decisions-and-trade-offs) | |

[Features at a glance](#features-at-a-glance) lists what DNAS does before the numbered sections explain how.

Section 5 has the transaction sub-forms:
[5.1 Networks](#51-networks-and-what-binds-a-chain-to-one) ·
[5.2 Time-delayed vaults](#52-time-delayed-vaults) ·
[5.3 Fee sponsorship](#53-fee-sponsorship) ·
[5.4 Spending from a multisig account](#54-spending-from-a-multisig-account-and-escrow-on-top-of-it) ·
[5.5 The memo](#55-the-memo-and-what-it-made-possible) ·
[5.6 Script-authorized spends](#56-script-authorized-spends) ·
[5.7 Names](#57-names)

## Features at a glance

What makes DNAS a cryptocurrency rather than just a hash-chain. Each item links to the code; the numbered sections below explain the design behind it.

- **Ownership by signature.** An address is `dnas` + `hex(sha256(pubkey)[:20] ‖
  checksum)`. Only the holder of the Ed25519 private key can sign a transaction
  that spends from it, and the checksum makes a mistyped recipient fail
  validation instead of burning coins. New key files are passphrase-encrypted
  at rest by default (PBKDF2-HMAC-SHA256 × 600k + AES-256-GCM; the passphrase
  from `DNAS_WALLET_PASSPHRASE` or a terminal prompt), and a wallet can be
  backed up as a **BIP39 mnemonic** that deterministically derives many **HD**
  addresses.
- **Outbound peer selection that resists eclipse.** A node keeps tried/new
  address tables ([node/addrman.go](../node/addrman.go)): addresses that completed a
  handshake are preferred over ones merely gossiped, and **live outbound
  connections are capped per network group**, so filling a node's eight outbound
  slots needs addresses in four distinct ranges rather than eight addresses
  anywhere. The tried table survives a restart, and `-dnsseeds` bootstraps from
  DNS when a node knows nobody. Bucketing is by /16, not ASN — that raises the
  cost of an eclipse rather than settling it.
- **A node identity that is not your wallet.** A node proves itself to peers with
  an Ed25519 key and sends the *public* key in the handshake — and a DNAS address
  is a hash of a public key. Using the wallet key for both therefore hands every
  peer the address holding your coin, and undercuts the Dandelion++ origin privacy
  the node already has. The identity is its own file (`nodekey.json`, `-nodekey`),
  created on first run; it holds no coin and needs no backup.
- **Spending conditions are a language, not a list.** A bounded stack VM
  ([core/script.go](../core/script.go)) decides whether a transaction may spend
  from an account: no loops, no backward jumps, hard caps on length, stack,
  operations and signature checks, and no view of the chain beyond the height.
  The four hard-coded shapes — single key, multisig, HTLC, time-delayed vault —
  are provided as constructors written in the language, which doubles as the
  specification. `dnas script new|inspect|spend`. It answers one question and
  can return only yes or no; it is not a contract system.
- **Names that resolve with a proof.** Names live in the state trie, so a light
  client can verify both that a name belongs to an address and that a name is
  unclaimed, against a header the proof of work covers — a name service you
  have to trust a server about is a phishing surface with extra steps.
  Registration is a lease, because a namespace nobody can reclaim is squatted
  once and then dead. `dnas name resolve|register|renew|transfer|release`.
- **Non-inclusion and ancestry are backed by work.** The header commits the
  block's compact-filter header, so "this address appears in no block between
  X and Y" rests on the chain rather than on the honesty of whoever answered;
  and it commits a Merkle Mountain Range over every earlier block hash, so
  proving block 10 is an ancestor of block 1,000,000 costs a logarithmic path
  instead of the headers in between.
- **One verifier, compiled once.** Every client that checks a proof runs the
  SAME code the node runs: the explorer loads `core` compiled to WebAssembly,
  and the TUI, the PyQt GUI and the demo script delegate to the `dnas` binary.
  There is deliberately no JavaScript or Python reimplementation to fall out of
  step — there were four, and all four had silently drifted into hashing
  something that was never a header.
- **Separate networks.** A node runs on `mainnet`, `testnet` or `regtest`
  (`-network`), and the network's id is bound into the **genesis block**, the
  **transaction signing preimage** and the **peer handshake**. So the three have
  different chains, a signature made on one does not authorize the same transfer
  on another, and nodes on different networks disconnect instead of failing to
  converge. Mainnet's id is empty, so every existing encoding is byte-for-byte
  unchanged.
- **M-of-N multisig, spendable.** An address can be the hash of a multisig script
  (threshold M + N public keys); spending it requires M valid signatures from
  distinct members, verified in consensus. `dnas multisig propose|sign|submit`
  passes the spend between the members as a file that gains one signature per
  stop — signing is entirely **offline**, and the file records which chain it is
  for, because a signature commits to the network id. `dnas escrow` is that with
  role names on the three members (buyer, seller, arbiter), so the happy path is
  buyer + seller and the arbiter's only power is to break a tie.
- **Time-delayed vaults.** An address can be the hash of a vault script (a *hot*
  key, a *cold* key, and an unlock height): the cold key spends at any time, the
  hot key only from the unlock height on. Steal the hot key and you must wait out
  the delay — long enough for the offline cold key to move the coin somewhere
  safe. `dnas vault address|spend` builds them; gated by the `vault` consensus
  upgrade.
- **Someone else can pay your fee.** A transaction may name a `FeePayer`: the
  sender signs who pays, that party counter-signs the same bytes, and the fee is
  charged to *them*. An address holding no coin at all can therefore transact.
  The sponsor spends no nonce, so a sponsorship is bound to exactly one transfer
  and cannot be replayed or lifted onto another. `dnas sponsor request` / `dnas
  sponsor pay` are the two halves of the flow. Gated by the `feesponsor`
  consensus upgrade.
- **Hash-time-locked contracts (HTLCs).** An address can also be the hash of an
  HTLC script: coins in it are spendable either by the recipient revealing a
  preimage of a committed hash (the *claim* branch, at any height) or by the
  sender after a timeout height (the *refund* branch). Revealing the preimage
  on-chain is what enables **cross-chain atomic swaps**; `dnas htlc` builds and
  spends them and `scripts/htlc-demo.sh` walks both branches end to end.
- **A payment can carry a memo and a deadline.** `Memo`, `Expiry` and
  `LockUntil` are signed consensus fields — an expiry is how a payment stops
  being an open-ended liability, since without one a signed transaction can be
  mined much later at a nonce that has not moved. `dnas spv wallet -memo
  -expire-in -lock-for` sets them, and an inverted window (a lock above the
  expiry) is refused by consensus as unminable at any height.
- **Proving things without spending.** `dnas wallet sign|verify` proves control
  of an address off-chain, domain-separated from transaction signing so such a
  signature can never be replayed as a transfer. `dnas anchor` publishes
  `sha256(file)` on the chain and later proves the file existed before a block.
  `dnas invoice` states what is wanted, prints a `dnas:` URI, and verifies
  settlement with confirmations against a chain it proof-of-work-checked itself.
- **Recipient addresses can be checked by consensus.** Scheduling the
  `checkedaddresses` upgrade (`-upgrades checkedaddresses:HEIGHT`) makes every
  address a transaction names — sender, each recipient, the fee payer — have to
  be well-formed and checksummed to be valid at all. Until then consensus bounds
  only their *length*, so client-side validation is the only thing between a
  buggy client and coin burned to a typo. It is height-activated like the other
  upgrades, so an existing chain replays unchanged; it cannot recover coin
  already sent to a malformed address.
- **Payment URIs that are actually read.** `dnas:ADDRESS?amount=2.5&memo=…` is
  what a payee hands over, and every surface that would be handed one parses it:
  `dnas invoice pay -uri`, `dnas spv wallet send <uri>`, the TUI send prompt, the
  web explorer and the PyQt client all fill in the amount and memo it carries. The
  address is checksum-validated on the way in, so pasting a URI is the version of
  paying that cannot mistype the recipient — which matters because consensus does
  not check recipient checksums. An amount typed alongside a URI that asks for a
  different one is refused rather than silently overridden.
- **Issuance & a per-byte EIP-1559 base fee.** New coins are created only by the
  coinbase transaction, paying the miner `reward + tips`. The reward starts at 50
  DNAS and halves every 210 000 blocks. Each block also has a **consensus base
  fee priced per byte**: every transaction must pay at least `base fee × its size`,
  and that portion is **burned** (removed from supply); the miner keeps only the
  tip (`fee − base fee × size`). The base fee adjusts each block toward a target
  fullness, so it rises under load and decays when idle, and a block is bounded by
  `MaxBlockBytes` of transaction data — block space is a metered, priced resource
  and the mempool ranks transactions by fee *rate* (fee per byte).
- **Native assets (tokens).** Beyond the base coin, any address can **issue** a
  named asset and transfer it; balances are tracked per account and **committed in
  the state root**, so a light client proves an asset balance just like a coin
  balance. Fees are always paid in coin. (`dnas spv wallet -key F issue <ticker>
  <supply>` / `... -asset <id> send <to> <amt>`.)
- **Coinbase maturity.** A freshly-mined coinbase reward cannot be spent until it
  is buried under `CoinbaseMaturity` further blocks (3 here; Bitcoin uses 100).
  Both consensus and the miner's own block builder enforce it, so a reorg that
  orphans a block can't let anyone spend a reward that has vanished.
- **No double-spends / no replay.** Amounts are integer base units
  (1 DNAS = 100 000 000 units). Each account has a running balance and a nonce;
  a transaction must use the sender's next nonce and cannot spend more than the
  balance.
- **Pay many people in one transaction.** `Outputs` carries up to
  `MaxTxOutputs` recipients, so a batch payment costs one fee, one nonce and one
  signature instead of N of each — `POST /send {"outputs":[…]}` or
  `dnas spv wallet -key F sendmany addr:amount …`. It is gated by a
  height-activated consensus upgrade (`-upgrades multioutput:HEIGHT`), and a
  single-recipient transaction encodes exactly as it always did, so no existing
  transaction id, signature or stored chain changes.
- **Time windows, memos & fee-bumping.** A transaction may carry a signed
  `Expiry` (highest valid height) and `LockUntil` (lowest valid height), so it is
  only mineable within a window and is dropped from mempools outside it, plus an
  optional bounded `Memo`. A stuck (low-fee) transaction can be replaced by
  re-sending it at the *same nonce* with a strictly higher fee (replace-by-fee).
- **Transactions survive a reorg.** Losing a race is not the same as being
  invalid. When a node reorgs, the payments confirmed only in the branch it
  abandoned are returned to its mempool to be mined again, instead of silently
  vanishing until their sender notices; anything the winning branch already
  confirms, or whose nonce it has since spent, is dropped instead. Confirmed
  transactions are located through an index (`GET /tx/{hash}` answers for both a
  mined and a still-pending transaction), so this costs one map lookup, not a scan.
- **Auditable supply.** Coin enters only through block subsidies and leaves only
  through the burned base fee, and both are tracked: `GET /supply` (or
  `dnas supply`) reports how much has ever been minted, how much has been burned,
  and how much accounts actually hold — plus the conservation check
  `minted − burned == circulating`, which must hold for every valid chain.
- **Light-client proofs (SPV) + compact filters.** Block hashes commit only to
  header fields plus a merkle root, so a client with headers alone can verify
  proof-of-work and the hash chain, then confirm a transaction is included via a
  compact merkle proof — without downloading block bodies. Each block also has a
  **BIP158-style compact filter** (a Golomb-coded set of the addresses it
  touches): a wallet tests these to find blocks that may concern it and to prove
  the ones that *don't* (non-inclusion). Each header also commits a **state root**
  (a merkle root of all accounts), so a light client can *prove* an address's
  balance and nonce — not just transaction inclusion. The bundled `dnas spv`
  command is such a light client: `sync`, `verify <txhash>`, `scan <address>`,
  `balance <address>` (state proof), and `history <address>` (reconstructs a
  wallet's transfers from filters + authenticated blocks). `dnas spv wallet` is a
  **persistent** light wallet: it watches addresses across runs, stores its
  scanned height and reconstructed balances, syncs incrementally (downloading only
  new filter-flagged blocks), detects reorgs, and can `-watch` the live event
  stream. With a key file it is also **self-custodial**: `dnas spv wallet send`
  proves the balance/nonce trustlessly, signs locally (the key never leaves the
  client), and submits only the signed transaction.
- **Snapshot fast-sync.** Because each header commits a state root, a new node can
  bootstrap from a recent trusted point without replaying the whole chain:
  `dnas fastsync` fetches the account state at a (checkpoint) height, verifies it
  against the header's committed state root, then downloads and fully validates
  only the blocks above it — reaching the same cumulative work, balances proven
  rather than trusted. It then checks the API node's filter-header chain against
  every body it validated and, with `-peers`, requires the named peers to serve
  the same chain. With `-db PATH` the verified result is **written to a block
  store** (header-only below the snapshot, bodies above it, the verified state
  beside them) that `dnas node -db PATH` opens directly, so a node is
  fast-synced once rather than on every run.
- **Bodies off the heap.** `dnas node -offload N` keeps only the last N block
  bodies in memory and reads older ones back from the block log on demand
  ([core/offload.go](../core/offload.go)), so a node that must keep *serving*
  history stops paying RAM proportional to the chain. Every header and the
  transaction index stay resident; startup streams the log, so the peak is the
  window; bodies, inclusion proofs and compact filters for old blocks are still
  served (where `-prune` would answer 410). Exclusive with `-prune`.
- **Keys and signatures are bytes, not hex text.** A transaction holds them as
  `core.HexBytes` ([core/hexbytes.go](../core/hexbytes.go)) — half the memory, no
  hex decoding in signature checks — while the JSON API, the CLI files and the
  consensus encoding (so every txid and fee-bearing size) are unchanged. It also
  means a script witness has one spelling, and so one txid.
- **External mining, with long polling and shares.** Mining is decoupled from the
  node: `GET /blocktemplate` hands out a candidate block, an external miner
  (`dnas miner`) searches for the winning nonce off-node, and `POST /submitblock`
  accepts it — so hashpower can live on a separate machine. The template request
  can **long poll** (`?longpoll=1&prev=HASH`), so a miner starts on a fresh
  candidate the instant the old one dies rather than hashing a dead one until its
  next poll. It also carries a `share_bits` target several hundred times easier
  than the block's: `dnas miner -shares` submits every hash clearing it to
  `POST /submitshare`, which is how a pool can see (and pay for) hashpower that
  has not found a block. `GET /shares` reports the ledger.
- **Mempool reconciliation.** A node asks each peer, once it has caught up, for
  the transactions it has pending — so a node that was down when a payment was
  broadcast learns about it on connect instead of waiting for someone to
  rebroadcast. Everything it is told goes through ordinary admission.
- **Address history on the node.** With `-addrindex`, `GET /address/{addr}/history`
  lists every transaction that touched an address (sender, recipient or fee
  sponsor), oldest first, paged. It is opt-in because its size is bounded by usage
  rather than by the chain. A node with a `-db` keeps it on disk
  (`<db>.addridx`), reuses it across restarts, and answers a query from that
  address's records alone without holding the chain lock.
- **A faucet for throwaway networks.** `POST /faucet {"address":…}` (or
  `dnas faucet`) pays out of the node's wallet on testnet or regtest, rate-limited
  per address and per client network (/24, /48), priced with a small proof of work
  (`GET /faucet/challenge`; on by default on testnet) and capped by an hourly
  budget. `-faucetlisten` serves it as a public web page on its own listener while
  the wallet API stays on loopback — see [TESTNET.md](../TESTNET.md). It is
  impossible on mainnet by definition rather than by policy — the network's
  parameters decide whether a faucet may exist at all, so no flag can turn a real
  chain into a free one.
- **Bounded reads, and a light client that stays light.** `/chain`, `/headers`,
  `/cfilters` and `/cfheaders` are paged (`?from=&limit=`) rather than serializing
  the whole chain into one response, and `dnas spv` keeps its **verified headers
  between runs** — so a command downloads only what is new instead of re-fetching
  every header (tens of megabytes per invocation on a long chain). The cache is
  trustless: a batch must link onto it and satisfy its own proof of work, and a
  reorg below the cached tip discards it and rebuilds.
- **Operator visibility.** `dnas peers` shows every connection in detail
  (identity, negotiated version, capabilities, direction, uptime, ban score, and
  whether it is currently serving blocks); `dnas peers bans` shows scored *and*
  banned keys with the threshold, `unban` clears one, and `add`/`drop` manage
  connections at runtime. `dnas stats` reports estimated network hashrate, the
  block-interval distribution against the target, fee/burn/tip flow and who has
  been mining. `dnas reorgs` lists the chain switches this node has lived through
  — the event stream announces one and then forgets it. `dnas health` answers
  "can I rely on this node?" and **exits non-zero** when the answer is no.
- **Fee-bumping and cancelling.** Replace-by-fee has always been in consensus;
  now a client can use it. `dnas spv wallet bump <txid>` re-sends the same
  payment at a higher fee under the same nonce, and `cancel <txid>` spends that
  nonce on a self-payment so the original can never be mined.
- **Assets you can read.** `GET /assets` / `dnas assets` describe what the chain
  has issued — ticker, issuer, fixed supply, and who holds it. An asset id is a
  hash of (issuer, ticker, nonce), so a balance of `tok3f2a…` said nothing on its
  own; a ticker resolves to a *list*, because anyone may issue "GOLD" and the id
  is the identifier.
- **A node that does not have to grow.** `-prune N` keeps the account state and
  every header for all time and drops the bodies deeper than N, so a node's
  resident size stops tracking the chain. What it can no longer serve it says
  plainly — `410 Gone`, plus `body_height` in `/info` — rather than answering
  "not found", and it never serves an *empty* compact filter for a body it lacks,
  because an empty filter is a proof of absence. The floor is above the reorg
  depth, since a reorg replays the bodies it disconnects.
- **Being told about a payment.** `-webhook URL` POSTs every block and
  transaction to a service that would rather be called than hold a connection
  open. Delivery never blocks the node, retries a 5xx with a growing delay,
  never retries a 4xx, and carries the network and height so a receiver can spot
  a gap; `GET /webhooks` reports sent/failed/dropped, because a silently failing
  webhook is otherwise invisible.
- **A bounded API.** Every HTTP request passes a per-client token bucket
  (`-apirate`/`-apiburst`, **429** with `Retry-After`). The peer protocol has had
  one per peer from early on while the API — the cheaper target, with no
  handshake and expensive plain GETs — had nothing.
- **An operator's console.** A node started in a terminal (or with `-console`)
  drops into a prompt covering the same ground the HTTP API does, read straight
  out of the running node: the only way to look at one whose API is unreachable,
  which is when it is most wanted.
- **Structured logging.** `-loglevel error|warn|info|debug` sets the volume and
  `-logjson` emits one JSON object per line, so a node's output can be counted
  rather than only read. `-printconfig` prints the effective configuration —
  flags merged over `-config`, with the defaults resolved — and exits.
- **Chain-store tooling.** `dnas db info|verify|export|import` summarizes a chain
  file, replays it through full validation and reports the first block that fails,
  and moves a chain in or out as a portable JSON file — all without a running
  node. `info` and `verify` are read-only, so they are safe against a live node;
  `export`/`import` write, so stop it first.
- **Reading a transaction before agreeing to it.** Half of this tooling passes
  transactions between parties as files. `dnas tx inspect` reports what the JSON
  does not: whether the signatures hold, the fee *rate* against the relay floor,
  which of the silent rejections applies (an expired window, a spent nonce, a
  fee below the floor), and which multisig members have signed. `dnas tx verify`
  exits non-zero when a transaction would be refused.
- **Keys you can look after.** `dnas wallet passphrase` re-encrypts a key file
  under a new passphrase (or removes it), reopening the file to compare the
  address before reporting success — it is rewriting the only copy of a key.
  `dnas backup` bundles what a re-sync cannot replace — keys, the node identity,
  watch lists, deliberately *not* the chain — into one encrypted file, finding
  key files by content so a wallet under another name is not silently omitted.
- **Deterministic genesis.** Every node computes the same genesis block, so
  independent nodes can actually agree on one chain.
- **Most-work consensus with a deterministic tie-break, MTP timestamps, and
  reorgs.** Proof of work is a **256-bit compact target** (Bitcoin-style nBits),
  retargeted every block by an **LWMA** toward the target block time with **no
  hard difficulty cap** — so difficulty rises without bound to match real
  hashpower (a devnet/regtest holds it fixed via `NoRetarget` for instant blocks).
  Peers adopt the chain with the greatest cumulative work
  (Σ 2^256/(target+1)); equal-work forks are broken by preferring the smaller tip
  hash, so every node converges on the same canonical chain. A block's timestamp
  must exceed the median of the last 11 (median-time-past), bounding timestamp
  manipulation while tolerating small out-of-order stamps. Switching chains is a
  true **reorg**: state is rolled back to the common ancestor via per-block undo
  logs and only the new suffix is applied — no replay from genesis.
- **Finality: bounded reorgs + checkpoints.** A reorg that would discard more than
  `MaxReorgDepth` (100) committed blocks, or fork below a pinned **checkpoint**, is
  refused — settled history is final, so a deep-reorg attack can't rewrite it.
  Genesis is an implicit checkpoint; operators pin more with
  `-checkpoints height:hash,…`. Initial sync and forward extension are unaffected.

---

---

## 1. Goals and non-goals

**Goals**

- Be a *real* cryptocurrency, not just a hash-chain: cryptographic ownership,
  issuance by mining, double-spend/replay protection, most-work consensus with
  reorgs, and independent nodes that converge on one chain.
- Be readable. Each concept lives in one place with a clear name; consensus
  parameters are centralized; modules have a strict dependency order.
- Be honest about layers. Consensus rules, relay policy, and client-side
  validation are kept distinct and labelled as such.

**Non-goals**

- Not money. It now runs an *open, permissionless* network (no shared key needed)
  with *real, unbounded* proof-of-work difficulty and a canonical, cross-language
  consensus encoding — the three properties that separate a simulation from a
  cryptocurrency — but it still has a single implementation, transparent balances,
  no external audit, and no economic-security guarantees. Don't secure value with
  it. (Difficulty is only clamped down to a trivial floor on a devnet/regtest,
  where `NoRetarget` holds it fixed for instant blocks.)
- No smart contracts. Confidential amounts and stealth addresses exist behind
  the `confidential` upgrade; until it is scheduled, amounts and parties stay
  public, and Dandelion++ only obscures which peer *originated* a transaction.

---

## 2. Design principles

1. **One source of truth for consensus.** Every rule a node must agree on lives
   in `core` — most of it in [`core/params.go`](../core/params.go) and
   [`core/blockchain.go`](../core/blockchain.go). Networking and clients never
   re-implement validation.
2. **Integers only in consensus.** All amounts are integer base units; there is
   no floating point anywhere in validation (floats appear only in UI
   formatting).
3. **Deterministic everything.** Genesis, difficulty retarget, fork-choice
   tie-breaks, and multisig address derivation are all deterministic, so every
   node computes identical results and converges.
4. **Separate consensus from policy.** Rules that affect block *validity* are
   consensus; rules that only affect what a node *relays or queues* (the fee
   floor, recipient checksums) are policy and are explicitly documented as such.
5. **Fail closed on ownership.** A mistyped address fails a checksum; an
   under-signed multisig spend is rejected; an immature coinbase can't be spent.

---

## 3. Module layout

DNAS is a **Go multi-module workspace** (`go.work`). Each component is its own
module `github.com/nexusriot/DNAS/<name>`; the repo root is not a module.

```
wallet → core → node → api → cmd        (dependency direction, no cycles)
```

| Module   | Responsibility                                                        |
|----------|-----------------------------------------------------------------------|
| `wallet` | Ed25519 keys, checksummed addresses, at-rest encryption, BIP39/SLIP-0010 HD, and the address kinds derived from a spending condition (multisig, HTLC, vault, script) |
| `core`   | Networks, transactions, blocks, headers, Merkle, the state trie and its incremental commitment, work, reorgs, mempool and package relay, the authorization script VM, names, assets, persistence, params, share targets, store tooling |
| `node`   | Encrypted/authenticated P2P, peer identity, ban scoring, discovery, sync, mempool reconciliation, the miner, the share ledger, the faucet |
| `api`    | HTTP interface + embedded web explorer                                |
| `cmd`    | The `dnas` CLI/daemon (`cmd/dnas`), and `cmd/wasmverify` — `core`'s verification primitives compiled to WebAssembly for the browser |

Two clients live **outside** the Go workspace and talk only to the HTTP API:

- `tui/` — a bubbletea terminal client. It is its **own module** with a nested
  `tui/go.work`, deliberately excluded from the root workspace: it pulls in
  external deps (bubbletea/lipgloss) whose `go.sum` verification would otherwise
  be forced onto the internal `v0.0.0` modules. It imports no DNAS module and
  **cannot**: adding `use ../core` to its workspace still sends Go to the proxy
  for `wallet`, because the module path looks like a sub-module of a repo and
  resolution wants a `wallet/v0.0.0` tag that does not exist.
- `gui/` — a PyQt6 desktop client (Python standard library + PyQt6 only).

Neither re-implements a consensus rule. Both shell out to the `dnas` binary for
signing *and* for verification, and the explorer served by `api` calls into
`core` compiled to WebAssembly. They used to carry their own transcriptions of
the header preimage, and every one of those transcriptions had silently drifted
out of step with it (§21).

Because the root isn't a module, build/test with directory paths
(`go build ./core/... ./node/...`), not a bare `./...`. The
[Makefile](../Makefile) wraps this.

### Repository layout

DNAS is a **Go multi-module workspace**: each component is its own module
(`github.com/nexusriot/DNAS/<name>`), tied together by `go.work`. The repo root
is not itself a module.

```
VERSION             the release number (scripts/version.sh stamps builds from it)
CHANGELOG.md        what each release contains
THREAT-MODEL.md     assets, adversaries, what each defence assumes (not an audit)
go.work             workspace tying the modules together
wallet/             module .../wallet — Ed25519 keys, addresses, signing
core/               module .../core   — transactions, blocks, chain state, work, mempool   (→ wallet)
node/               module .../node   — encrypted P2P, discovery, gossip, sync, miner       (→ core, wallet)
api/                module .../api    — HTTP API                                            (→ core, node)
cmd/                module .../cmd    — CLI/daemon in cmd/dnas; cmd/wasmverify builds
                                        core's verifiers for the browser          (→ all)
e2e/                module .../e2e    — black-box suite driving the built binary (build tag `e2e`)
tui/                terminal client — its OWN module, outside go.work (external deps)
gui/                desktop client — Python / PyQt6
benchmarks/         the recorded performance baseline (scripts/bench.sh compares against it)
api/wasmdist/       the browser verification bundle — BUILD ARTIFACTS, gitignored (`make wasm`)
scripts/            demos: demo.sh (three-node network), htlc-demo.sh, swap-demo.sh
                    packaging: build.sh (cross-compiled tarballs), build-deb.sh
                    checks: bench.sh (performance), verify-reproducible.sh, fuzz.sh
                    version.sh (the version a build stamps)
```

Dependency direction: `wallet → core → node → api → cmd` (no cycles). Each
directory above has its own `README.md`. The two clients (`tui/`, `gui/`) import
no DNAS package — they speak only the HTTP API, and for anything
consensus-critical, signing *and* verification alike, they run the `dnas`
binary rather than re-implementing it. The explorer does the same through
WebAssembly. That rule is not stylistic: all four of the hand-written verifiers
this project used to carry had silently drifted out of step with the header
format, and every one of them reported failure for valid proofs.

---

## 4. Ledger and state model

DNAS uses an **account + nonce** ledger (Ethereum-style), not UTXO — a
deliberate choice for readability: balances and replay protection are a small
map rather than a set of coins to track.

```go
type Account struct { Balance uint64; Nonce uint64; Assets map[string]uint64
                      Owner string; Expires uint64 } // Owner/Expires: name records only (§5.7)
```

- **Balances** are integer base units. `Coin = 100_000_000` (1 DNAS), so amounts
  on the wire and in state never touch floating point.
- **Nonces** are per-account and strictly sequential. A transaction must use the
  sender's next nonce, which prevents replay and orders a sender's transactions.
- Chain state is an address → `Account` store (`StateDB`: a map by default,
  disk-backed with `-diskstate`) derived by applying blocks in order. It
  is never trusted from the wire; it is recomputed from validated blocks.

**Native assets (tokens).** Besides the base coin, an account may hold balances of
any number of native assets (`Assets`, asset id → amount). A transaction with
`Issue` set mints a new asset to its sender — the id is `hash(issuer|ticker|nonce)`,
so issuances never collide — and a transaction with `AssetID` set moves that asset
instead of coin (the **fee is always paid in coin**). Asset balances are committed
in the state root alongside coin (`stateLeaf` appends the sorted asset balances),
so a light client proves an asset balance exactly as it proves a coin balance —
and `Assets` is `omitempty`, so a coin-only account hashes byte-for-byte as before
(no genesis change). Every single *holding* is capped at `MaxAssetSupply`, so
asset arithmetic can't overflow, and the asset state is updated copy-on-write so
reorg undo logs stay correct. A holding cap is not a supply cap: before the
`assetsupply` upgrade an issuer can mint to the cap, transfer the units away and
mint again, so an asset's TOTAL is bounded by nothing a holder can verify. From
`assetsupply` on, each issuance writes a **supply record** into the state (a
reserved `\x00asset:<id>` key, committed by the state root like a name record,
[core/assetsupply.go](../core/assetsupply.go)) holding the issuer, the committed
total and a `fixed` flag: a mint must keep the *total* within `MaxAssetSupply`,
a burn lowers it, and the issuer may `seal` the asset (an `AssetOp` with
`op: "seal"`) to give up minting for good; a non-fungible issuance is fixed from
birth. Assets issued before the activation height have no record and keep the
holding-only rule (§21).

---

## 5. Transactions

```go
type Transaction struct {
    From, To         string
    Amount, Fee      uint64
    Nonce            uint64
    Expiry           uint64          // highest valid height (0 = none)
    LockUntil        uint64          // lowest valid height (time-lock)
    Memo             string          // ≤ MaxMemoBytes
    Outputs          []Output        // OR pay many recipients at once (see below)
    AssetID          string          // move this native asset instead of coin (§4)
    Issue            *AssetIssue     // OR mint a new native asset to From (§4)
    AssetOp          *AssetOp        // issuer mints more of / burns an existing asset
    Name             *NameOp         // name-service operation (§5.7)
    PubKey, Signature HexBytes        // single-key authorization
    Multisig         *MultisigScript // OR multisig authorization
    Signatures       []HexBytes
    Script           *ScriptAuth     // OR script authorization (§5.6)
    HTLC             *HTLCScript     // OR hash-time-locked-contract authorization
    Preimage         HexBytes        // revealed on the HTLC claim branch
    Vault            *VaultScript    // OR time-delayed vault authorization (§5.2)
    FeePayer         string          // a third party pays the fee (§5.3)
    FeePayerPubKey   HexBytes        // must derive FeePayer
    FeePayerSig      HexBytes        // the sponsor's signature over the same signing bytes
}
```

**Bytes in memory, hex on the surface (`core/hexbytes.go`).** Every key,
signature, preimage and script in that struct — and inside `MultisigScript`,
`HTLCScript`, `VaultScript`, `ScriptAuth` and `AssetIssue` — is a `HexBytes`: a
`[]byte` that is lowercase hex *text* in JSON and raw bytes everywhere else.
They used to be hex strings, which is what JSON wants and the worst thing for
everything else: a 32-byte key cost 64 bytes of memory plus a string header,
every signature check hex-decoded two strings first, and each binary encoder
had to guess per field whether a string was "really" hex.

Two things are deliberately *not* changed by it, and both are tested
(`core/hexbytes_test.go`, and the golden vectors pass untouched):

- **JSON.** A `HexBytes` marshals as its hex string (an empty one as `""`) and
  unmarshals a hex string of either case, so the HTTP API, the CLI's envelope
  files, the explorer, the TUI and the GUI read and write what they always did.
- **The consensus encoding.** `core/codec.go` still hashes the hex *text* of
  these fields (`cbuf.hexstr`), so a txid, a fee-bearing `Size()` and a signing
  preimage are byte-for-byte what they were. Hashing the raw bytes would be
  cleaner and would fork every existing chain, which is not a trade a
  representation change gets to make. The cost is one hex encode per hash.

The store and wire record encodings were already raw bytes for these fields
(`hexb`/`hexbs` in `core/storecodec.go` write exactly the bytes the string form
did), so no record version changed and an older peer reads them unchanged. On
read the bytes are *copied* out of the record buffer: a field that aliased its
record would keep the whole block alive for as long as one key was.

One consequence is stated rather than discovered. Hex is case-insensitive and
bytes are not, so a field that arrived as upper-case text now re-encodes as
lower case. That closes a malleability (below, §5.6) and gives up one replay
guarantee: a chain that already contains a transaction whose txid was computed
over upper-case hex would hash differently here. No tool in this repository
writes upper case.

**Signing.** The signed message (`signingBytes`) covers every consensus-relevant
field (From/To/Amount/Fee/Nonce/Expiry/LockUntil/AssetID/Issue/Memo, plus Outputs,
FeePayer, AssetOp, an NFT issuance's Metadata and Name when present, and the
NETWORK ID — see §5.1) but **not** the
signature fields. Crucially it is *identical* for single-key and multisig
transactions, so the two authorization paths sign the same bytes. (A native-asset
transfer or issuance is an ordinary single-key spend by `From`; the fee is always
paid in coin — see §4.)

**Canonical encoding.** Signing bytes, the transaction hash (its txid), and the
fee-determining `Size()` are all taken over a **canonical, length-prefixed binary
encoding** ([`core/codec.go`](../core/codec.go)), *not* `encoding/json`. This matters
for being a real cryptocurrency: a JSON encoder's field ordering, escaping and
omitempty rules are library- and language-specific, so hashing over them would let
a second implementation compute different txids and fee floors and silently fork.
The binary layout — a version byte, big-endian integers, 4-byte-length-prefixed
strings, presence-flagged optional structs — is unambiguous and reproducible by
any implementation, in any language. (The block header hash and the state-root
leaf are simple `%d|%s` ASCII formats, already reproducible, so they were left as
is.) The wire transport may still be JSON; the hash *preimage* is always these
canonical bytes.

**Authorization** is resolved by `VerifySignature`:

- **Single key:** the signature must verify against the public key that hashes to
  `From`.
- **Time-delayed vault:** `From` must equal `VaultAddress(Hot, Cold, Unlock)`, and
  either key may have signed — the height rule that separates them is applied at
  block application, not here (§5.2).
- **M-of-N multisig:** `From` must equal `MultisigAddress(Threshold, PubKeys)`
  (so the script is bound to the address it spends), and at least `Threshold`
  signatures from *distinct* listed members must verify. `verifyMultisig`
  enforces distinctness so one member can't satisfy a 2-of-N alone. Two further
  rules exist for reasons that are not cosmetic:
  - **`N ≤ MaxMultisigKeys` (16).** Matching signatures to members is inherently
    `O(signatures × keys)` Ed25519 verifications, and that work is done by every
    node that merely *relays* the transaction, before any fee is charged — an
    unbounded `N` is a free network-wide CPU exhaustion. The bound also makes the
    address unambiguous: the threshold is folded in as a single byte, so an `N`
    above 255 would let a 1-of-N script hash to the same address as an M-of-N one.
  - **Every supplied signature must match a member.** Padding the list with junk
    is rejected rather than ignored, which keeps a *failed* verification linear
    instead of quadratic and removes a malleability handle — `Signatures` is
    covered by the txid but by no signature, so a relay could otherwise change a
    transaction's id and inflate the byte size its base fee is charged on.
- **Hash-time-locked contract (HTLC):** `From` must equal the hash of the
  `HTLCScript{Hash, Recipient, Sender, Timeout}` — or, once `csv` is active,
  `{Hash, Recipient, Sender, Delay}`. Two spend branches unlock it:
  the *claim* branch needs a `Preimage` where `sha256(Preimage) == Hash` plus a
  signature by `Recipient` (valid at any height); the *refund* branch needs a
  signature by `Sender` and is only valid once the chain reaches `Timeout`, or
  once `Delay` blocks have passed since the contract account's `CreditHeight`.
  The timeout and the delay are height rules enforced at block application
  (like `LockUntil`), since signature verification has no height context.
  Because the claim publishes the preimage on-chain, HTLCs compose into
  **cross-chain atomic swaps**: revealing the secret to claim on one chain lets
  the counterparty claim the mirror on the other. Same address format as any
  account, so it is funded by an ordinary transfer. A zero `Delay` encodes and
  hashes exactly as an absolute HTLC always did.

**Multi-recipient transfers.** `Outputs []Output{To, Amount}` pays several
addresses from one transaction: one fee, one nonce, one signature, and one copy of
the sender's address and public key in the block, instead of N of each. It is coin
only (an asset move or an issuance uses the single-recipient form), bounded by
`MaxTxOutputs`, and every rule that applies to a recipient applies to each output
individually — the dust limit included, so a batch cannot smuggle dust past it.
Credits are applied one at a time against live state, so a repeated recipient
accumulates and a sender paying itself nets correctly.

Two properties are worth spelling out, because they are what make the change safe
to add to a running chain:

- **Existing transactions are untouched.** The outputs are appended to the
  canonical encoding *only when present* ([core/codec.go](../core/codec.go)), so a
  single-recipient transaction's signing bytes, txid and fee-bearing size are
  byte-for-byte what they always were, and a stored chain still replays.
- **The rule is height-activated.** `UpgradeMultiOutput` (§8) gates acceptance,
  so the whole network starts allowing the new form at one agreed height instead
  of some nodes treating a block as valid while others reject it. Operators
  schedule it with `-upgrades multioutput:HEIGHT`.

**Time windows.** `Expiry` (upper bound) and `LockUntil` (lower bound) constrain
the height range in which a transaction is valid; both are signed. Expired
transactions are pruned from the mempool and rejected at submission; locked ones
are skipped during selection.

**Replace-by-fee.** A stuck transaction is bumped by re-submitting it at the
*same* `(From, Nonce)` with a strictly higher fee; the mempool replaces the old
one (§10).

**Coinbase.** The block's first transaction mints `reward + tips` to the miner
and has no signature (`IsCoinbase`) — the base-fee portion of every fee is burned
rather than paid to the miner (§9). Its *shape* is pinned by
`validateCoinbaseShape`: a recipient and an amount, nothing else, and at most
`MaxCoinbaseBytes`. The coinbase pays no per-byte base fee and is excluded from
`MaxBlockBytes` (both meter the paid transactions), so without its own cap a miner
could commit an arbitrarily large block that every node must store and relay; and
fields that mean nothing in a coinbase are required to be empty rather than left
as somewhere for two implementations to disagree.

**Verification cost is metered and paid once.** Matching signatures is the most
expensive thing a node does per transaction, and bytes do not bound it: a 16-key
multisig spend costs up to 256 verifications in a couple of kilobytes, so a
byte-legal block could take longer for the network to check than for its miner to
produce. `VerifyOps` prices that worst case per transaction and
`MaxBlockVerifyOps` caps it per block (Bitcoin meters the same thing as sigops),
with `Mempool.Select` honouring the same budget so the miner never builds a block
over it.

The work is also paid only once. A `ValidationCache`
([core/valcache.go](../core/valcache.go)) records which txids have had their
authorization verified; the node shares one between the mempool and the chain, so
a payment verified on admission costs a map lookup when the block carrying it
applies. Because the cache is keyed on the txid — which commits to the signatures
themselves — a mutated copy is a different transaction and is still checked in
full. Before the serial application pass, a block's signatures are verified across
all cores, so initial sync is not bound to one. Measured on a 400-signature block:
18.7 ms serial, 7.4 ms in parallel, 0.5 ms when already cached.

**Context-free validity.** Every rule about a transaction that depends on neither
chain state nor height lives in one exported function, `CheckTxSanity` — memo and
address lengths, `Amount + Fee` overflow, asset/issuance shape, and the rule that
a transaction carries exactly one kind of authorization. Both the mempool
(`Mempool.Add`) and block application (`applyTxsAndCoinbase`) call it, and the
height-dependent rules are shared the same way through `checkTxAtHeight`. That
sharing is a correctness requirement, not tidiness: a transaction the mempool
admits but a block cannot contain is selected into every candidate the miner
builds, so every candidate is invalid and **block production stops** until the
transaction is evicted. One function for both callers makes that divergence
impossible for this class of rule.

### 5.1 Networks, and what binds a chain to one

A DNAS process runs on exactly one **network** — `mainnet`, `testnet` or
`regtest` ([core/network.go](../core/network.go)) — selected once at startup with
`-network` and identical on every node meant to converge. A network is not a
label: its ID is bound into three places, and each closes a hole that existed
while it was not.

| Bound into | Closes |
|------------|--------|
| the genesis block, via `PrevHash` | two networks cannot share a chain; every other parameter matching no longer makes them the same chain |
| the transaction **signing preimage** (`signedFields`) | a signature made on one network does not authorize the same transfer on another — cross-network replay |
| the peer **handshake** (`MsgVersion.Network`) | nodes on different networks disconnect immediately instead of failing to converge forever |

Mainnet's id is deliberately the **empty string**, and both the genesis
`PrevHash` and the signing preimage omit an empty id entirely. So every mainnet
encoding is byte-for-byte what it was before networks existed: no flag day, no
changed txids, and a stored chain still replays. The other networks get their own
genesis hash and their own signatures for free.

`regtest` additionally holds difficulty at the genesis target (`NoRetarget`) and
defaults to its own pre-shared network key, which is how it was isolated before —
now belt *and* braces.

### 5.2 Time-delayed vaults

A `VaultScript{Hot, Cold, Unlock}` is a third script-bound address kind alongside
multisig and HTLC. Coin at `VaultAddress(Hot, Cold, Unlock)` is spendable by the
**cold** key at any height, and by the **hot** key only from `Unlock` on. The hot
key lives on a warm machine and signs day to day; the cold key stays offline. If
the hot key is stolen, the thief must wait out the delay, and the cold key can
move the coin somewhere safe first.

Which branch a spend took is decided by *which key signed*, so the height rule
(`VaultHotNotReady`) has to re-derive that independently of the signature cache —
it verifies the cold key's signature, and a spend that is not the cold key's is
the hot key's. That costs one extra verification, which `VerifyOps` charges for.

Vault spends are gated by the `vault` height-activated upgrade, and — like
multi-output transfers — the script is encoded only when present, so scheduling
the upgrade changes no existing txid and no stored chain.

One interaction is worth knowing before trusting a vault with anything. A hot-key
spend below `Unlock` can never be mined early, and the mempool treats it two ways.
More than `MaxMempoolLockAhead` (24) blocks before the unlock it is refused
outright — a transaction no block will accept for that long would sit in the pool
for free, and would let a thief holding the hot key park a spend at the vault's
nonce. Closer than that it is queued but never selected (the same treatment an
HTLC refund before its timeout gets), and the cold key's rescue — which uses that
same nonce — displaces it regardless of fee, because a transaction that cannot go
in the next block has no claim on its slot (§9).

This is the cheap version of what a script VM would express generically (the
`[L]` item in the ROADMAP): it buys a real new spending condition today at the
cost of being one more hand-rolled special case in consensus.

A consequence of §5.1 that bites in practice: **a client must be on the node's
network**. A transaction's hash and its signing preimage both carry the network
id, so a client that thinks it is on mainnet while the node runs regtest produces
signatures the node rejects and merkle roots that do not match — failures that
surface as "invalid signature" or "merkle root mismatch" rather than as the
configuration error they are. Rather than a flag that has to match, the CLI
*asks*: `GET /info` reports the network and every client command that signs,
verifies a genesis, or recomputes a transaction hash adopts it before doing so
([cmd/dnas/network.go](../cmd/dnas/network.go)). The external miner needs this as
much as a wallet does, because it recomputes the candidate block's merkle root.

### 5.3 Fee sponsorship

With `FeePayer` set, the **fee** is charged to that account instead of the
sender's. An address holding no coin at all can then transact, because someone
else pays for its block space — the onboarding problem every account-model chain
has, solved without a faucet or a special case in the fee rules. The fee itself is
unchanged: the base-fee portion is still burned and the tip still goes to the
miner; only who is debited moves.

Two signatures authorize it. The sender signs `FeePayer` along with everything
else (it is in the signing preimage), so the sponsor cannot be swapped in or out
without invalidating the transaction; the sponsor signs the *same bytes*, which
name the sender, the amount and the nonce — so a sponsorship is bound to exactly
one transfer and cannot be lifted onto another.

The sponsor has **no nonce of its own**. Replay is already impossible because the
sender's nonce is consumed exactly once, and leaving the payer's nonce alone means
sponsoring does not disturb transactions the payer has in flight. The payer's
own coinbase-maturity reserve still applies, so a miner cannot pay everyone's fees
out of a reward a reorg may take back.

The mempool tracks a running total per payer (`Mempool.sponsored`), so a sponsor
is held to everything it has promised across the pool rather than one fee at a
time — otherwise a payer could sponsor a hundred transactions it can afford one at
a time and only the first would be mineable, which is the same "queue full of
unminable work" problem the sender rules exist to prevent, moved one account over.

Gated by the `feesponsor` height-activated upgrade. Only a single-key account can
sponsor — the payer's key must derive the payer's address — so a multisig or
script account cannot currently pay someone else's fee.

Because it takes two parties, it takes two steps, and a transaction has to travel
between them half-authorized: `dnas sponsor request` builds and sender-signs it
(committing to who pays), `dnas sponsor pay` counter-signs and submits. The
half-signed file is not a bearer instrument — its sender, recipient, amount and
nonce are all covered by the sender's signature, so a payer can only agree to it
or not, never alter it. It is the shape a PSBT has, for the one case that needs
it today.

### 5.4 Spending from a multisig account (and escrow on top of it)

Consensus has verified M-of-N multisig from early on: `verifyMultisig` checks
that the script hashes to the sender address and that M *distinct* listed members
signed. Four separate surfaces would derive a multisig address (`dnas wallet
multisig`, `POST /multisig/address`, the TUI, the GUI) and nothing could spend
one — `Transaction.AddSignature` was called by tests and by nothing else. The
feature was complete except for the part where you get your coin back.

`dnas multisig` is that part, and it borrows the shape `dnas sponsor` already
had: the transaction travels between the members as a file, gaining one signature
per stop. Three properties make that safe:

- **The file is not a bearer instrument at any stage.** The recipient, the
  amount, the fee and the nonce are covered by every signature already on it, so
  a later signer can only agree to the same transfer or refuse.
- **The script is bound into the address.** A file naming a different member set
  simply does not hash to the account it is trying to drain.
- **It carries its network.** Signing is offline — the members that matter are
  the ones kept away from the machine running a node — and a signature commits to
  the network id, so a member whose CLI defaulted elsewhere would produce a
  worthless signature and nobody would find out until submission, with the coin
  still stuck. Reading the file selects the chain; there is deliberately no flag
  to get wrong.

The tool refuses the two mistakes that reach the node as the same message ("not
enough signatures"): a non-member signing, and one member signing twice. The
second matters because consensus counts M *distinct* members and rejects a
signature matching no unused one, so a doubly-signed file is not redundant, it is
unusable.

**Escrow** (`dnas escrow`) is a 2-of-3 whose three members have names: buyer,
seller, arbiter. Consensus needs none of this — it is a multisig account and
nothing more — and what the tool adds is the part that is easy to get wrong by
hand: remembering which public key is whose role, and building a spend that pays
the right one of them. It refuses two roles sharing a key, which would quietly
make a 2-of-3 into a 1-of-2 that one party can spend alone, and it re-derives the
address from the roles on every read rather than trusting the stored one. Its
payouts are ordinary multisig spend files, so the signatures are collected by the
same tool — there is no second signing protocol to keep in step with the first.

### 5.5 The memo, and what it made possible

`Memo` and the `Expiry`/`LockUntil` window are signed consensus fields that every
client left at zero for as long as they existed. Giving the light wallet flags for
them (§14) turned two other things from ideas into commands:

- **Anchoring** (`dnas anchor`) publishes `sha256(file)` in a zero-value
  self-payment and later proves it: the header chain's proof of work, a merkle
  path to a header, and — the step it would be easy to skip — reading the
  transaction to see what the proven txid actually commits to. The merkle proof
  binds a txid to a block; only the body says what that txid *means*.
- **Invoices** (`dnas invoice`) state what is wanted, hand the payer a `dnas:`
  URI, and verify settlement the way a merchant needs it verified: proof of work
  checked locally, compact filters to find the blocks touching the address, those
  bodies authenticated against their headers, and confirmations required before
  the answer is yes. A payment in the tip block alone can still be reorganized
  away, and a merchant shipping on one confirmation has been paid reversibly.
- **Payment URIs** (`core/uri.go`) are the format that invoice hands over:
  `dnas:ADDRESS?amount=DECIMAL&memo=TEXT&ref=TOKEN`. It was write-only for a long
  time — printed by `invoice new`, parsed by nothing — which meant the payer still
  read the address off it and retyped it, and retyping the address is precisely
  the step the URI exists to remove: consensus does not validate recipients (§21),
  so a typo that keeps the length is a burn. Parsing now checksum-validates the
  address, so a URI that survives cannot direct a payment at a mistyped one, and
  every surface that would be handed one reads it: `invoice pay -uri`, `spv wallet
  send`, the TUI prompt, the explorer form and the PyQt client.

  Two decisions are worth naming. The amount is **decimal DNAS, not base units** —
  a human reads this string, and a factor of 10⁸ is the most expensive mistake the
  format could invite — and building and parsing live in one file so a round trip
  is a test rather than a hope. And an amount given both in the URI and on the
  command line must **agree**: silently preferring either one means a payer who
  mistyped pays a different amount and believes they paid the right one, which for
  an invoice is the same as not paying, since (address, amount) is what the payee
  matches on. The clients that import no DNAS package (TUI, GUI, explorer) keep
  their own small parsers by necessity; a shared, checksum-guarded fixture keeps
  them agreeing with the canonical one.

Consensus gained one rule from this: an **inverted height window** is rejected
outright. Below `LockUntil` a transaction is not yet valid and above `Expiry` it
is too late, so if the two cross there is no height at which it could be mined —
the check changes the validity of no block (application already refuses it
everywhere) and keeps the mempool from holding something unminable while telling
whoever built it what is wrong.

---

### 5.6 Script-authorized spends

Multisig, HTLC and the time-delayed vault are each a hard-coded shape: a struct
on `Transaction`, a branch in `verifySender`, an address derivation, a codec
block, a CLI command and a consensus upgrade. The fifth spending condition
costs the same again, which in practice means the fifth never gets written and
somebody contorts one of the existing four instead.

`UpgradeScript` replaces the shapes with a language
([core/script.go](../core/script.go)). The sender publishes a predicate, the
spender supplies a witness, consensus runs the predicate, and the spend is
allowed if it ends with exactly one truthy value on the stack. `From` is the
address derived from the script under its own domain tag, so publishing the
script is what creates the account and nobody can attach a different predicate
to an address afterwards.

**What it is not.** It has no loops, no backward jumps, no memory beyond a
bounded stack, and no access to chain state beyond the current height. It
decides one question — may this transaction spend from this account — and the
only thing it can return is yes or no. A language that could also say "and pay
Bob 5 coin" is a different project with a different safety argument.

Three decisions carry the safety, and each closes a hole a naive stack machine
leaves open:

1. **Execution is priced before it runs, not watched while it runs.** Script
   length, stack depth, operation count and signature checks all have hard
   caps, and `VerifyOps` charges a script its WORST CASE rather than what the
   taken path happened to cost — otherwise a cheap-looking script with an
   expensive other branch would slip past the budget it was admitted under.

2. **The height opcode cannot be branched on.** `OP_CHECKHEIGHTVERIFY` aborts
   rather than pushing a result, exactly as Bitcoin's CLTV does. If height
   could push a boolean into `OP_IF`, the branch taken would depend on when the
   script ran, so a transaction's authorization would mean one thing in the
   mempool and another in the block — it would verify in one place and fail in
   the other. Aborting makes the height a constraint on WHEN, never an input to
   WHAT. The requirement it records is enforced in `checkTxAtHeight`, the same
   split the HTLC and the vault already use. `OP_CHECKSEQUENCEVERIFY` (`csv`)
   does the same for a relative delay, measured from the account's
   `CreditHeight`.

3. **The witness is data and is never executed.** A witness that could carry
   operations would let the spender rewrite the predicate it is supposed to
   satisfy.

The signature opcodes verify over `canonicalSigningBytes` — the same preimage
every other authorization shape signs — so one wallet signs for all of them and
there is no second signing format to drift. The witness itself cannot be
covered by a signature inside it, so it is covered by the txid instead, which
the block's merkle root commits once mined.

That used to leave the witness's *spelling* open: hex decodes
case-insensitively, so the same witness written in another case was a valid spend
with a different txid, and a relay could mint a second id for a payment it was
merely forwarding. The mempool refused non-lowercase hex as policy and
`UpgradeCanonicalWitness` made it a block rule from a height. A witness is now
held as bytes (`HexBytes`, §5), so it has no second spelling to mutate: whatever
case arrives is the same bytes, the same txid and the same block merkle root, at
every height. `canonicalwitness` is still a known upgrade name so a configuration
naming it loads, and it does nothing.

[core/scriptbuild.go](../core/scriptbuild.go) writes the four hard-coded shapes in
the language. That is the specification by example, and it is also where the
witness ORDER for each is documented: the stack is filled bottom-first, so an
HTLC claim puts the preimage above the signature because `OP_SHA256` takes the
top. Getting that backwards makes a perfectly good signature fail as a hash
mismatch, which is why `dnas script spend` runs the predicate locally and names
the failing check before it broadcasts anything.

The hard-coded shapes remain in consensus. A chain with the upgrade active has
two ways to express a vault; retiring the old ones would invalidate every
funded address using them, which is a migration nobody has needed.

---

### 5.7 Names

`UpgradeNameService` adds human-readable names that resolve to addresses
([core/name.go](../core/name.go)). The reason it is in consensus rather than
beside it is the only reason that matters: a name service you have to trust a
server about is a phishing surface with extra steps. The records live in the
state trie, so a light client can verify both that a name belongs to an address
and that a name is **unclaimed**, against a header the proof of work covers.
`dnas name resolve` proves by default and `-trust` opts out, which is the right
way round.

**Where they live.** Names are entries in the same account map as balances,
under a key prefixed with a NUL byte. Two independent things keep the key
spaces apart, and both are needed:

- No address may contain the prefix — `CheckTxSanity` rejects one. This is a
  string comparison.
- The trie hashes a name key under a **different domain tag** than an address
  (`trieKeyFor`). This is the cryptographic one, and it is what actually holds:
  even a crafted address string cannot land on a name's slot.

Without the second, a transfer to a carefully chosen `To` would write a balance
into a name's trie position.

**A lease, not a freehold.** A registration expires and an expired name is
claimable by anyone. A namespace nobody can reclaim is squatted once and then
dead, and there is no authority here to appeal to. Renewal extends from the
current expiry rather than from now, so renewing early never costs time, and
`resolve` distinguishes three answers rather than two: UNREGISTERED, LAPSED
(with the address it used to point at, and a warning not to pay it), and held.

A released name is **deleted** from state rather than stored empty, so a chain
where a name was claimed and given up commits the same state root as one where
it never existed. An empty record left behind would be permanent state
committing to nothing.

Two registrations of one name both look valid against the chain and the second
fails when the block is applied, which would invalidate the whole candidate —
so `Mempool.Select` tracks the names it has already placed, the same way it
simulates balances and asset holdings.

---

## 6. Blocks, headers, and Merkle proofs

```go
type Block  struct { Version, Index, Timestamp, Nonce; PrevHash; MerkleRoot; StateRoot;
                     BaseFee; Bits; FilterRoot; HistoryRoot; Transactions; Hash }
type Header struct { Version, Index, Timestamp, Nonce; PrevHash; MerkleRoot; StateRoot;
                     BaseFee; Bits; FilterRoot; HistoryRoot; Hash }
```

A block hash commits to header fields **plus two merkle roots** — a `MerkleRoot`
of its transactions and a `StateRoot` of the account set *after* the block — and
the block's `BaseFee` (§9). A `Header` hashes *identically* to its block, so a
client holding only headers can verify proof-of-work, the hash chain, that a
transaction is included (via `MerkleRoot`), and that an account holds a given
balance (via `StateRoot`) — all without block bodies. This is what makes SPV
(§14) possible.

**Two of those fields are SCHEDULED, and that is how genesis survived them.**
`FilterRoot` and `HistoryRoot` enter the proof-of-work preimage only from the
activation height of `UpgradeFilterCommit` and `UpgradeHistoryRoot`
respectively — `appendPreimagePrefix` asks `IsUpgradeActive(name, h.Index)`,
and a header's own `Index` is the height the rule is asked about, which is what
lets the preimage be height-aware with no chain in hand. Below the activation
height the bytes hashed are exactly what they always were, so **genesis and
every block under it keep their hashes**. Every previous header change here
moved genesis; this one did not. A header carrying either field before its
upgrade activates is rejected, because a field nobody validates is a field
anyone may stuff, and it would change the hash the moment the rule turned on.

The two commitments are what make non-inclusion and ancestry trustless rather
than a matter of trusting whoever answered; see §14.

`core/merkle.go` builds the shared merkle fold (`MerkleProof`, `VerifyMerkleProof`);
an odd level duplicates its last node (Bitcoin's rule), and proof and root use the
same rule so they agree. The `StateRoot` is *not* that fold: it is the root of an
authenticated sparse Merkle trie keyed by the hash of the address
([core/trie.go](../core/trie.go), [core/state.go](../core/state.go)), so an account
proof can show absence as well as membership.

**Transaction index.** Finding *which* block holds a txid used to mean scanning
every block body on every lookup, which put an O(chain × txs) walk behind
`/proof/{txhash}` and the explorer. [`core/txindex.go`](../core/txindex.go) keeps a
`txid → (height, position)` map maintained as blocks connect, so a lookup is one
map hit. It is derived state — `buildTxIndex` rebuilds it from the chain, and
replaying a store on open rebuilds it for free — and it follows reorgs: blocks are
unindexed from the tip downwards before the winning suffix is indexed upwards.

One wrinkle it has to absorb: a coinbase commits only (recipient, amount), so two
blocks paying the same miner the same subsidy carry a byte-identical coinbase and
therefore **the same txid**. The index keeps the *first* (lowest) occurrence,
which is exactly what the linear scan it replaces returned, and only deletes an
entry when the block being disconnected is the one it points at. Since blocks are
only ever disconnected from the top, the surviving first occurrence is never
dropped by mistake. The underlying duplication is a real wart — Bitcoin removed it
by putting the height in the coinbase (BIP34) — and is listed in §21.

---

## 7. Proof of work and difficulty

Proof of work uses a **256-bit target in compact form** (`Block.Bits`, like
Bitcoin's nBits — see [`core/target.go`](../core/target.go)): a block hash, read
big-endian as an integer, must be ≤ the target the block commits to. A smaller
target is exponentially harder. This replaces the older leading-zero-nibble
difficulty (a coarse integer 3–5) with a *continuous* target. Cumulative work,
comparable across forks, is:

```
BlockWork = 2^256 / (target + 1)        ChainWork = Σ BlockWork
```

Difficulty is retargeted **every block** by an **LWMA** (linearly-weighted moving
average, [`expectedBits`](../core/blockchain.go)) over the last `lwmaWindow` blocks,
weighting recent blocks more so it tracks `TargetBlockTime` smoothly rather than
in ±1 steps. Per-block solve times are clamped to `[1, 6·TargetBlockTime]`, which
also neutralises the enormous first gap from the far-past genesis timestamp — the
old step retarget collapsed to the floor on the first window; the LWMA does not.

**Difficulty is unbounded on the hard side.** The target is clamped only to
`PowLimit` on the *easy* side (a floor, the value a fresh chain starts at); there
is deliberately **no ceiling on difficulty**, so it rises without limit to match
whatever hashpower shows up. This is what gives proof of work its economic
security — rewriting history means redoing that ever-growing work — and is the
property that separates a real chain from a toy where blocks are free. For a
devnet or the test suite, `NoRetarget` (mirroring Bitcoin Core's
`fPowNoRetargeting`, set by `-regtest`) instead holds the genesis target so blocks
stay instant; a real network leaves it off. `TargetDifficulty` renders a target
as a human ratio (`PowLimit ÷ target`) for display only.

---

## 8. Fork choice, timestamps, reorgs, and maturity

**Fork choice — most work, deterministic tie-break.** Nodes adopt the chain with
the greatest `ChainWork`. Because difficulty is nearly constant, equal-work forks
are common; they are broken by preferring the **lexicographically smaller tip
hash**. This is deterministic (every node picks the same winner → immediate
convergence) and monotonic (a node only switches toward a smaller tip → no
flapping). It is *not* Bitcoin first-seen, which is per-node and wouldn't
converge here.

**Median-time-past.** A block's timestamp must exceed the median of the last 11
timestamps, and may not be more than `MaxFutureDrift` seconds ahead of network
time (the local clock adjusted by a median of peer offsets, capped at
`MaxTimeOffset` — [core/nettime.go](../core/nettime.go)). This bounds timestamp manipulation of the retarget while tolerating small
out-of-order stamps — stricter "strictly increasing" would reject honest jitter.
Regtest allows a day instead of 120 s (`NetworkParams.FutureDrift`): it mines on
demand faster than the clock, a second of timestamp per block, and it does not
retarget, so the bound protects nothing there and only stopped `/generate`
about 120 blocks into a burst.

**Reorgs with undo logs.** The chain keeps a per-block **undo log**
(`[][]undoEntry`). `AddBlock` applies a block incrementally and records how to
reverse it — no full-state clone per block. `ReplaceChain` / `ReorgFrom` find the
common ancestor (`commonPrefix`), roll a *copy* of state back to that point via
the undo logs, then apply only the new suffix. Validation happens on the copy, so
a bad suffix leaves the live chain and state untouched (atomic switch).

**Finality guards.** Before fork choice even runs, a reorg is refused if it would
discard more than `MaxReorgDepth` already-committed blocks — settled history is
treated as final, so a deep-reorg attack can't rewrite it — or if it would fork
below a **checkpoint**. Checkpoints (`core/checkpoint.go`) pin known-good block
hashes at given heights: a block at a checkpointed height must carry the pinned
hash, and no reorg may cross one. Genesis is always an implicit checkpoint;
operators add more with `-checkpoints height:hash,…` (e.g. hashes of
deeply-buried blocks from a trusted release) so a fresh or lagging node can't be
fed a bogus deep history. Both guards leave initial sync and forward extension
untouched — they only bound rolling *back* committed blocks.

**Consensus upgrades (flag-day activation).** Rule changes activate at a
configured block height ([`core/upgrade.go`](../core/upgrade.go)): a validation rule
guards itself with `IsUpgradeActive(name, blockHeight)`, so blocks below the
activation height keep the old rule and blocks at/after it enforce the new one —
the whole network switching together on a coordinated flag-day instead of forking
uncoordinated. Heights are configuration, set identically on every node at startup
(like checkpoints) via `-upgrades name:height` (or the `upgrades` key in the JSON
config), which refuses an unknown name outright — a misspelled upgrade that
silently never activates means being forked off a network where the others did.
The first two were `UpgradeMultiOutput`, which gates multi-recipient transfers
(§5), and `UpgradeDustLimit`, a worked example that rejects coin transfers below
`DustThreshold`; nineteen exist now (`knownUpgrades`: `dustlimit`, `multioutput`,
`vault`, `feesponsor`, `checkedaddresses`, `uniquecoinbase`, `assetops`,
`filtercommit`, `historyroot`, `nonfungible`, `nameservice`, `script`,
`bytebasefee`, `canonicalwitness`, `filterfeepayer`, `assetsupply`, `csv`,
`issuefixed`, `confidential`). Besides *height* activation, an upgrade can be put to a miner
version-bit vote (BIP9, [`core/versionbits.go`](../core/versionbits.go)): the
header carries a `Version` field, `-deployments name:bit:start:timeout:window:threshold`
defines a vote, `-signalbits` sets which bits this node's miner signals, and
`GET /deployments` reports the counts and the state the chain has taken each to.

**Coinbase maturity.** A coinbase mined at height `C` is spendable only once the
chain reaches `C + CoinbaseMaturity`. In an account model there are no coins to
"lock", so this is computed by a history scan: `immatureCoinbase(blocks, height,
addr)` sums coinbase-to-`addr` outputs still inside the maturity window, and
`SpendableBalance = Balance − immature`. It is enforced in **both** places that
matter:

- consensus (`applyTxTo` reserves the immature amount when checking a spend), and
- the miner (`Mempool.Select` uses `SpendableBalance`, so a node never builds a
  block its own rules would reject).

Because it is derived from block history, it reverses naturally on a reorg — no
extra state to roll back. This is what stops a reorg from letting someone spend a
reward that has since vanished.

**Transaction resurrection.** A reorg un-confirms every transaction in the branch
it discards, but those transactions are not *invalid* — they are validly signed
transfers that happened to be mined on the losing side. `ReorgFrom`/`ReplaceChain`
therefore return the discarded blocks, and the node feeds their non-coinbase
transactions back into its mempool (`Node.resurrectTxs`) so they can be mined
again. Without this, a payment confirmed only in the orphaned branch would drop
out of the network entirely until its sender noticed and re-broadcast it.

Two things are deliberately *not* resurrected: coinbases (minted by a block that
no longer exists, so they can never be re-mined) and anything the winning branch
already confirms, which the transaction index answers in O(1). Resurrection runs
*before* `reconcileMempool`, so a transfer whose nonce the winning branch has
since spent — a double-spend that lost — is re-queued and then immediately dropped
rather than sitting in the pool forever as unmineable.

---

## 9. Issuance and monetary policy

New coins are created **only** by the coinbase. The subsidy starts at
`InitialBlockReward` (50 DNAS) and halves every `HalvingInterval` (210 000)
blocks until it reaches zero. Genesis is fixed (`GenesisTimestamp`,
`GenesisPrevHash`) so every node computes an identical genesis hash and can agree
on the same chain.

**EIP-1559 base fee (consensus, burned, priced per byte).** Each block commits a
`BaseFee` in its header, derived deterministically from the parent's fullness
(`expectedBaseFee`): it rises up to 1/`BaseFeeMaxChangeDenominator` (12.5%) when
the parent held more than `BaseFeeTargetTxs` transactions and falls when fewer —
or, from the `bytebasefee` upgrade on, when the parent's non-coinbase transaction
**bytes** exceed or fall short of `BaseFeeTargetBytes` (`MaxBlockBytes / 2`) —
clamped to `MinBaseFee`. The base fee is a **price per byte**: every non-coinbase
transaction must pay a fee ≥ `BaseFee × its serialized size` (`Transaction.Size`),
so a larger transaction owes proportionally more. That base-fee portion is
**burned** (never credited to anyone, so it leaves the money supply), and the
miner's coinbase may pay only `reward + tips`, where a tip is a transaction's fee
above `BaseFee × size`. A block is additionally bounded by `MaxBlockBytes` of
transaction data, making block space a metered, priced resource. This is a genuine
consensus fee market — a block whose transactions underpay per byte, whose
coinbase over-pays, or which exceeds the byte budget is invalid — distinct from
the mempool's *relay* floor (§10), which only governs what a node queues. Because
the base fee is in the header, light clients see it and it is covered by proof of
work. (The *congestion signal* that moves the base fee was transaction count, not
bytes — a simplification that kept the retarget cheap to reason about, while the
*payment* was per byte. So a block packed to `MaxBlockBytes` with a few hundred
large transactions read as under-target and LOWERED the price of the scarce
resource. `UpgradeByteBaseFee` (`-upgrades bytebasefee:HEIGHT`) measures bytes
instead; it is height-activated because the base fee is in every header, and an
existing chain replays under the count formula below the activation height.)

**Supply accounting.** Because those are the only two ways coin moves in or out of
existence, the total is auditable, and `core/supply.go` tracks the two sides
*independently* so they can be checked against each other rather than derived from
one another:

- **minted** is a pure function of height — `CumulativeSubsidy(height)` sums the
  subsidy of every block, walking halving epochs rather than blocks, so it is
  O(halvings) at any chain length. Nothing else mints.
- **burned** is accumulated from block bodies as they connect (`blockBurned` =
  `BaseFee × size` summed over a block's transactions) and un-accumulated when a
  reorg disconnects them, so it tracks the canonical chain exactly.
- **circulating** is read straight out of the account state.

`Blockchain.Supply()` reports all three plus `Consistent`, the identity
`minted − burned == circulating`, which must hold for every valid chain — a false
there means coin was created or destroyed outside the subsidy and the burn, i.e. an
accounting bug. It is exposed as `GET /supply` and `dnas supply`, and asserted
across mining, reorgs, reopening a store, and snapshot bootstrap in the tests.
(This is the *observable* half of the supply-conservation item in
[ROADMAP.md](../ROADMAP.md) §1; enforcing the identity as a consensus rule per block
is still open.)

A fast-synced node is the one case that cannot sum the burn directly, because the
bodies below its snapshot are pruned. It derives the seed instead: everything
minted through the snapshot height that accounts no longer hold must have been
burned. That comes from the snapshot's account set, whose state root the node has
already verified against a proof-of-work-checked header, so it is exactly as
trustworthy as the balances themselves.

---

## 10. Mempool

`core/mempool.go` is a bounded pool of validated, unmined transactions.

- **Bounded with lowest-*rate* eviction.** Capped at `DefaultMempoolSize` (5000);
  once full, a new transaction is admitted only by out-bidding the queued
  transaction paying the least per byte (fee *rate*), which it evicts — so scarce
  block space, a per-byte resource, goes to the highest-paying bytes.
- **Bounded in BYTES as well as in count** (`DefaultMempoolBytes`, 32 MiB).
  A count limit is not a memory limit: 5000 transactions at the relay size limit
  is roughly half a gigabyte of resident state, all of it valid, all of it paying
  the floor, and therefore unevictable — about one block reward's worth of fees
  to hold. Whichever budget binds first evicts, and because one large transaction
  may have to displace several small ones the check is a loop, not a single
  eviction. Occupancy for the dynamic relay floor is `max(count%, bytes%)`, so a
  pool full by bytes stops quoting the floor fee.
- **Replace-by-fee.** A conflicting `(From, Nonce)` may be replaced only by a
  strictly higher fee.
- **No pinning by time lock.** A transaction waiting on a signer-chosen lock —
  `LockUntil`, an HTLC refund timeout, a vault unlock, a script height — is
  refused if that lock is more than `MaxMempoolLockAhead` (24) blocks past the
  next one. Otherwise holding a slot for something unminable for months would
  cost nothing. Upgrade activation gates are not bounded: the signer did not
  choose them.
- **Package relay and child-pays-for-parent** ([core/package.go](../core/package.go)).
  Admission used to measure a sender against its CONFIRMED balance, so a
  recipient could not queue a spend of coin a queued transaction was paying
  them — even though `Select` simulates credits as it goes and would have put
  both in one block. The pool was refusing transactions the miner two lines
  over was ready to mine. Admission now counts the confirmed balance plus what
  the pool is already paying the sender.

  That reintroduces exactly the risk the old rule existed to prevent — a queue
  entry that can never be mined, holding a nonce and never paying its fee —
  because the parent might be replaced or evicted and take the child's
  mineability with it. So the dependency is BOUNDED: `MaxPackageAncestors`,
  `MaxPackageDescendants` and `MaxPackageBytes`. The descendant limit is the
  anti-pinning one: without it an attacker attaches a large cheap tree to a
  transaction and makes replacing it mean out-bidding the whole tree.

  The ancestor and descendant COUNTS are over other senders only. A sender's
  own nonce run is a chain of ancestors too, but it is already bounded by
  `MaxPerSender` and the sender controls every entry, so counting it would
  silently lower that limit from 64 to 25.

  Once the pool knows what depends on what, a parent's worth to a miner is no
  longer its own rate but the best rate of any package it heads, so a child's
  fee can unstick a parent the sender cannot bump — and the receiver, who is
  the one actually waiting, usually cannot bump it either. Pricing costs a pass
  over the pool per block template (~28ms → ~35ms on 2,000 transactions, after
  caching sizes).

  What this is NOT is package SUBMISSION: a parent and child still arrive
  separately and the parent must arrive first. Accepting an orphan child and
  holding it for a parent that may never come is a different feature with its
  own denial-of-service surface.
- **An unmineable transaction cannot hold a nonce hostage.** Replace-by-fee
  normally requires a strictly higher fee, with one exception: a queued
  transaction that the height rules would reject for the NEXT block (expired, not
  yet time-locked, an HTLC refund before its timeout, a vault hot-key spend
  before its unlock) has no claim on the slot it occupies, so a transaction that
  *is* mineable displaces it regardless of fee. Without that rule a thief holding
  a vault's hot key could park a spend no block will accept and force the cold
  key's rescue — same account, same nonce — to out-bid them to recover their own
  coin (§5.2). The exception is narrow on purpose: between two mineable
  transactions, the higher fee still wins.
- **A time lock may only be so far away.** A transaction waiting on a
  signer-chosen height (`LockUntil`, an HTLC refund timeout, a vault unlock, a
  script's height constraint) is admitted only if it becomes mineable within
  `MaxMempoolLockAhead` (24) blocks of the next one. Such a transaction is never
  mined while it waits, so its fee is never paid: without the bound, a few funded
  addresses could fill the pool with high-fee transactions locked a billion
  blocks out and outbid every honest payment for eviction indefinitely. Upgrade
  activation gates are not bounded — those heights are an operator's schedule,
  not an attacker's.
- **Sponsors are held to their whole queue.** A fee payer's outstanding
  sponsorships are totalled per payer and checked against its spendable balance on
  every admission, and re-checked on every new block (§5.3), so a sponsor cannot
  promise the same coin to a hundred transactions.
- **Reconciliation with peers.** A node asks each peer, once, for the
  transactions it has pending (`MsgGetMempool`) — see §11. Everything it is told
  goes through this same admission path; nothing is trusted for having arrived in
  bulk.
- **Fee-rate distribution.** `Mempool.Stats` buckets the queue by fee *rate* and
  reports the min/median/max, served at `GET /mempool/stats`. A queue depth alone
  cannot tell a sender whether their fee will be picked up next block or sit
  behind a wall of higher bidders; the distribution can, and computing it needs
  the canonical size only the node has.
- **Admission requires a transaction that could plausibly be mined.** The pool
  holds, per sender, a **contiguous run of nonces starting at that sender's
  confirmed nonce**, whose **total cost the sender can afford** from its spendable
  balance, up to `MaxPerSender` entries. Both halves are load-bearing rather than
  tidiness: without them an address holding *nothing* can sign transactions at
  nonces the chain will never reach, and they are admitted, never selected, never
  expire and never pay a fee — filling the pool for free and pricing out every
  real payment. The rules need chain state, so `Mempool` is bound to an
  `AccountSource` (`node.New` does it); an unbound pool is permissive, which only
  affects tests exercising it in isolation.
- **Eviction never breaks a run.** Only the *last* entry in a sender's nonce run
  is an eligible victim, since dropping from the middle would strand every higher
  nonce behind a gap it can never cross — the exact state admission exists to
  prevent. Among those, the lowest fee per byte goes first. A sender cannot make
  room for its own next nonce by dropping its predecessor, so in that case the
  newcomer loses however much it pays.
- **`Reconcile` is the counterpart to admission.** A new block moves nonces and
  balances, so entries that were admissible on arrival may not be mineable any
  more. After every tip change the node keeps each sender's affordable contiguous
  run and drops the rest, so the pool cannot silently accumulate dead weight.
  "Affordable" is admission's rule exactly — confirmed spendable balance **plus
  pending credit** from queued payments — and the sponsor and sender passes repeat
  until nothing changes, because dropping one entry can withdraw the credit
  another was counting on. (It used to count the confirmed balance alone, so the
  first block that left a parent out evicted its CPFP child.)
- **Money-range and overflow checks.** Admission refuses a `Fee`, or a coin
  transfer's `Amount+Fee`, above `MaxMoney` (every coin the subsidy schedule will
  ever mint). Running totals — the per-sponsor fee commitment, a package's fee
  sum — are checked or saturating adds. Without both, a fee near 2^64 wrapped a
  sponsor's total to a small number, was admitted, survived `Reconcile`, and —
  never mineable, never evicted — pushed honest payments out of a full pool.
- **Per-address pending view.** `Mempool.PendingView(addr)` reports an address's
  queued debits (its own transactions plus the fees it sponsors for others), the
  pending credit queued payments owe it, its next usable nonce and the projected
  spendable balance once everything queued is mined — what a wallet, an explorer
  or an RPC should show instead of the confirmed balance alone.
- **Lock order: mempool → chain.** Admission, `Reconcile`, `PendingView` and the
  package walks read the chain (which takes its own read lock) while holding the
  mempool lock, so nothing may take the mempool lock while holding the chain's.
  `Select` therefore snapshots the pool first, releases it, and only then takes
  the chain's read lock — once, for the whole selection.
- **Consensus sanity before anything else.** `Add` runs `CheckTxSanity` (§5) first,
  so a transaction no block can contain is never queued — otherwise the miner would
  select it into every candidate and stop producing blocks. Only then come the
  cheap policy checks (`MaxRelayTxBytes`, the fee floor), and the Ed25519
  verification comes **last**: it is by far the most expensive step, and an
  unauthenticated peer must not be able to make a node pay for it on a transaction
  it would refuse anyway.
- **Dynamic minimum relay fee — *policy, not consensus*, priced per byte.**
  `MinFee()` is a *rate* (base units per byte): it starts at a configurable base
  (`NewMempoolWithPolicy`, `-minrelayfee`, default `DefaultMinRelayFee = 10`/byte)
  and rises quadratically with occupancy, and a transaction is admitted only when
  its fee ≥ `MinFee() × its size`:

  ```
  floor = base · (1 + (feeFloorMaxMultiplier−1) · fill² / 100²)      fill = %full, 0..100
  ```

  so it stays near the base on an idle devnet and reaches `base·100` when full.
  A transaction below the current floor is refused entry, but this only governs
  what *this* node queues and gossips — a block that includes an under-floor
  transaction is still valid. It is deliberately separate from the consensus base
  fee (§9): that one is committed in the header, burned, and decides block
  *validity*; this one only decides what a node is willing to hold and relay.
- **Nonce-aware, rate-ordered, byte-bounded selection.** `Select` greedily builds
  a valid sequence for the next block: each transaction must have its sender's next
  nonce, cover its per-byte base fee, and be affordable *from spendable balance*
  (so immature coinbase is never spent); recipients are credited within the
  simulation so chained spends can share a block; the highest fee *rate* wins among
  ready candidates, and selection stops at `MaxBlockBytes` of total size, the
  `MaxBlockVerifyOps` verification budget (§5), and the transaction-count cap. It also re-applies `CheckTxSanity` and
  `checkTxAtHeight` for the height being built, so a rule that activates *after*
  admission (the dust limit, §8) cannot make the miner select a transaction its
  own consensus rules would then reject. The chain is read under **one** read
  lock for the whole selection (`SelectTemplate`, which also returns the parent,
  base fee and bits the set was chosen against); it used to take a lock per
  lookup, so a block landing mid-select produced a template mixing two tips.
- **Selection is indexed, and deterministic.** The obvious way to write the above
  is to rescan the pool once per chosen transaction, and that is what it used to
  do — re-deriving every candidate's hash and canonical size on every pass, which
  is O(pool × block) sha256 work and made *building* a block cost far more than
  mining one should. Two observations fix it. Everything static — hash, size,
  verification cost, the base-fee floor, standalone validity — is fixed for the
  duration of one `Select`, so it is computed once up front. And only ONE
  transaction per sender can ever be ready, because readiness requires an exact
  nonce match and the pool holds at most one transaction per `(sender, nonce)`
  (§the `bySender` index); so each round examines one head per *sender*, with a
  cursor that advances past anything already confirmed, rather than the whole
  pool. On a 2000-transaction pool building a full block that is 5.7 s → 30 ms.
  A side effect worth having: fee-rate ties now break on the transaction hash
  rather than on Go's map iteration order, so two nodes holding the same mempool
  build the *same* block template instead of merely equally good ones.
- **Expiry pruning** drops transactions that can no longer be mined.
- **A doomed candidate is never hashed.** `buildBlockFor` computes the candidate's
  state root before mining; if a selected transaction is refused, the
  `core.TxRejection` names it, so the node drops it from the mempool and
  reassembles rather than mining a block the chain will reject. If no valid block
  can be built at all, the miner backs off instead of spinning a core on
  candidates that cannot connect.

---

## 11. Networking

**Outbound peer selection (`node/addrman.go`).** Inbound connections have had
eclipse caps for a while — a total, plus a per-network-group limit — but outbound
selection had none, and outbound is the half that matters: those are the peers a
node *chose*, and therefore the ones it trusts to tell it the truth about the
chain. Every gossiped address went into one flat set and the first `maxpeers` of
them pulled out of a Go map got a dial loop, so nine addresses in one /16 stood a
good chance of owning every slot.

The address manager is the bitcoind shape, minus the parts that only pay at
internet scale. Two tables: `new` for addresses merely heard about, `tried` for
ones that completed a handshake, with selection biased toward `tried` because an
address that worked once is evidence and an address someone mentioned is not.
Both tables are bounded and bucketed by network group, and — the control that
actually does the work — **live outbound connections are capped per group**
(`maxOutboundPerGroup`, 2 of 8 slots), so an attacker needs addresses in four
distinct ranges rather than eight anywhere. A dial loop holds its reservation for
its whole life, so a peer that keeps reconnecting keeps its group's share rather
than freeing it between attempts. The `tried` table persists (`addrs.json`),
because it is the node's own hard-won evidence about who is real and starting
cold means trusting gossip again on every restart.

Two honest limits. The bucketing is a **/16 prefix, not an ASN** — two ranges can
share an operator, so this raises the cost of an eclipse rather than settling it;
real ASN diversity needs routing data this project has no business shipping. And
loopback is exempt from the cap, or the demos and the containerized e2e suite
(every node on 127.0.0.1) could hold two peers between them.

**Bootstrapping (`node/dnsseed.go`).** Joining a network meant knowing somebody's
address out of band, which is not a network anyone can join. `-dnsseeds` resolves
A/AAAA records into the `new` table. A seed is the one thing a bootstrapping node
believes before it can verify anything, so: seeds are consulted only when the node
is genuinely short of addresses, their results get no special standing and are
subject to the same diversity cap as gossip, one seed's contribution is bounded,
and a dead seed does not block the others. A seed cannot forge a chain — every
peer still handshakes and every block is still validated — but a *single* seed can
eclipse, so configure more than one.

`node/` implements an authenticated, encrypted, identified peer-to-peer network.

**Reachability (`node/nat.go`, `node/socks5.go`).** A node behind NAT can
listen, but nobody can dial the address it hears on. `-upnp` and `-natpmp`
ask the gateway to forward the P2P port and, if `-advertise` was left at its
default, publish the mapped address. Mapping is best-effort: a gateway that
refuses is logged and the node continues. A node that runs a Tor hidden
service points `-onion` at Tor's hostname file; the `.onion` address is
gossiped beside the clearnet one. Outbound dials of an `.onion` address go
through `-proxy` (SOCKS5, so the name is resolved by the proxy, not here).
`-proxyall` sends every dial through the proxy. Public peers may gossip
`.onion` names: a hidden-service name cannot be resolved onto this node's
LAN, which is the reason other DNS names from the internet are refused.

**Secure transport (`secureConn`, `secureHandshake`) — permissionless by
default.** Every connection begins with an X25519 ECDH key exchange; traffic is
then AES-256-GCM encrypted and length-framed, with the **peer wire format**
([node/wire.go](../node/wire.go)) over it: a format byte, a length, and a payload
that is either JSON or the binary encoding. Frames are self-describing so a
reader accepts both, which is what let the wire change without a flag day — a
connection carries a JSON handshake and binary blocks afterwards, and the
writer switches as soon as the peer's version says it can read them. Block,
header and transaction bytes come from `core` ([core/wirecodec.go](../core/wirecodec.go)),
which is the store's encoding; a second binary format for a block would be a
second thing to keep in step with the first. Every length a peer announces is
checked against the bytes remaining before it is used to allocate.
Whether it is *authenticated* depends on the network key: with **no `-netkey`
(the default) the network is open/permissionless** — anyone may connect (the
handshake is anonymous but encrypted), which is what an actual cryptocurrency
requires. Supplying a `-netkey` authenticates a **private** network: a peer that
doesn't know it fails an HMAC check and is dropped (used for a devnet or regtest).
Either way, peers are still cryptographically identified afterwards by their
Ed25519 node identity (below). The handshake sends and receives concurrently so it
also works over `net.Pipe` (used in tests).

The handshake message is `[transport version][X25519 key][salt][HMAC]`. Each side
advertises its `TransportVersion`; the session runs at the lower of the two, and
a peer below `MinTransportVersion` is refused with an error naming both numbers.
The message layout is the one thing a version may never change — it is read
before the version is known — while the key schedule, nonces and framing after
it are the version's to choose. Each side's advertised version is mixed into the
key for the traffic it sends, so an on-path attacker who rewrites the byte (on an
open network the HMAC key is empty, so the HMAC alone cannot stop that) produces
two sides with different keys and a session whose first frame fails. Transport
v2 is the current and minimum version: a key per direction, a frame counter as
the nonce (so frames cannot be replayed, reordered or reflected) and frames of at
most 1 MiB. v1 — one key, random nonces, no version byte — cannot connect.

**Peer identity — and why it is NOT the wallet key.** The handshake yields a
deterministic session id; each peer then signs it with its **Ed25519 node
identity** (`MsgIdentity`), so peers are cryptographically identified, not merely
"knows the key".

That message carries the identity's PUBLIC key, and a DNAS address is
`hash(pubkey)` — so a node whose identity is its wallet key hands every peer the
address holding its coin, and they can watch its balance, its mining income and
every payment it makes. It also substantially undoes the Dandelion++ origin
privacy below: hiding which peer first relayed a transaction matters much less
when peers know which address each peer owns. The identity is therefore its own
key file ([node/identity.go](../node/identity.go), `-nodekey`, default
`nodekey.json` beside the chain), holding no coin and needing no backup — losing
it costs a node its accumulated peer reputation and nothing else. An in-process
node with no identity given still falls back to the wallet, and says so at WARN.

**Identity pinning** ([node/pin.go](../node/pin.go)). Because the identity is a stable
key, an operator can name it: a configured peer written `<pubkey>@host:port`
must prove that key after the handshake, or the dial is dropped (logged, not
banned — a rotated key and an attacker on the path both look like this, and a
ban would punish neither). It covers the connections a node DIALS, which are the
ones whose identity the dialer has an opinion about, and turns "an attacker on
the path can be any peer" into "an attacker on the path can be any peer you did
not pin". Pins come only from configuration: gossiped addresses carry none, and
a pinned address is gossiped without its pin. The light client's `-peers` accept
the same form.

**Self-connections.** Two connections cannot be told apart by address: a node
advertising `:3000` is reached as `localhost:3000`, and a string comparison sees
two different hosts — so a node would dial itself whenever a peer gossiped its
address back in a different spelling, burning an outbound slot, an inbound slot
and a goroutine on a loop into the same process, then gossiping the alias onward
so others dialed it twice. Identity settles it: a handshake that returns our own
public key is closed, and the address is recorded as a self-alias
(`peerbook.noteSelf`) so it is never dialed or gossiped again.

**Ban scoring (`banbook`).** Misbehaving peers accrue points and are cut off past
a threshold. The key depends on when the misbehaviour is detectable: a **failed
handshake** happens before a peer proves an identity, so it is scored *by IP*
(loopback exempt, so many local nodes on 127.0.0.1 don't ban one another);
**protocol-level fraud after authentication** — a bad header chain, or a block
that fails its own proof-of-work / merkle root (`Block.SelfValid`) — is scored *by
identity*. A plain fork (a well-formed block that just doesn't link to our tip) is
never penalised. Identity keying is evadable by key rotation and IP keying by
changing address; both are accepted for a friendly devnet.

Reaching the threshold **disconnects** the peer (`Node.misbehaving`) — it used
to only log, leaving the peer connected and free to go on. Scores below the
threshold **decay** one point per `banDecayInterval` (6 min, so 10 points an
hour): a peer that stalls once a day is never banned, where before ten stalls
over its whole lifetime were enough. A ban itself lasts `banDuration` (24 h) and
then lifts entirely. The table is **bounded** (`maxBanEntries`, 4096; plain
scores are evicted least-recently-touched first, active bans last), and so is
`bans.json`, which now stores each entry's timestamps so decay and expiry survive
a restart (a legacy key→score file still loads). IPv6 addresses are keyed by
their **/64** (`banKeyForIP`): a host is routinely handed a whole /64, so a
per-address key cost an attacker nothing to rotate out of and grew the table by
one entry per address. `Node.Unban` accepts a raw IPv6 address for its /64.

**Keepalive.** An established connection is pinged every `pingInterval` and
dropped if it sends nothing for `peerIdleTimeout` (a read deadline is reset on
every message). This detects a half-open connection — a peer that died without
closing — instead of leaking a goroutine and peer slot forever. With a
version-3 peer the ping carries a random nonce that the pong echoes, which
turns the keepalive into a round-trip measurement (`ping_ms`/`min_ping_ms` in
`/peers`); a pong with any other nonce is ignored.

**Per-peer send queue ([node/peer.go](../node/peer.go)).** Sending used to be
synchronous: `p.send` wrote straight to the socket under a 20-second write
deadline, so a relay loop serving every peer (`broadcastExcept`, `announceTx`,
`announceBlock`) waited on each in turn and one peer that stopped reading
delayed block relay to everyone after it by up to 20 s per message. Every
established peer now has a bounded queue (`peerSendQueue`, 1024 messages)
drained by its own writer goroutine; a send is a channel push, and a peer whose
queue is full has stopped reading and is disconnected instead of waited for.

**One session per identity.** A second connection from an identity already
connected is refused. When two nodes dial each other at once, both ends apply
the same tie-break — the surviving connection is the one dialed by the side
with the LOWER identity key — so exactly one session remains rather than each
side refusing the other's and keeping none. A same-direction duplicate (a
reconnect racing a dying session) is refused; the stale one times out.

**Who we are connected to.** `connectedTo` (which stops the node dialing an
address it already has) used to compare against the address a peer *claimed*
in its `MsgHello`, so an inbound peer could claim a seed's address and the node
would never dial the real seed. It now compares against the address a
connection is known to be (`peer.verified`): the address we dialed, for an
outbound connection; for an inbound one, the hello address only when its host
is the very IP the connection came from, otherwise the raw remote address.

**Protocol version, network, & capabilities.** Right after the identity exchange
each side sends a `MsgVersion` carrying its `ProtocolVersion`, its **network name**
and a list of capability strings. A peer below `MinProtocolVersion` is dropped, so
the wire format can evolve; a peer on a *different network* is dropped too (§5.1)
— its genesis and its signatures are not ours, so the connection could only ever
fail to converge. A peer predating network names sends none, which reads as
mainnet. Capabilities (`dand` for Dandelion++, `mpool` for mempool
reconciliation, `txinv` for announcement-based transaction relay, `cf` for
compact filters over the wire, `blocks` for "serves block bodies", `client`
for a light client) let optional features be negotiated per-connection without a
version bump.

The version spoken on a connection is the **highest common** one,
`min(ours, theirs)`. `ProtocolVersion` is 3; version 3 added `notfound`,
`reject`, `sendheaders` and `feefilter`, a nonce on ping/pong, `getdata` by
hash, and timestamped address gossip. Each addition is a new message type or
binary field (`fAddrs`, `fReason`, `fOf`, `fFeeRate`, `fNonce`), and every one is
sent only to a peer that negotiated 3 — the binary decoder refuses an unknown
field, so this is what keeps a version-2 node working unchanged against a
version-3 one.

- **`notfound`** answers a `gettx` (by `Hashes`) or `getdata` (by `Hash`/`Index`)
  the node cannot serve, so the asker moves on at once instead of timing out.
- **`reject`** (`Of`, `Hash`, `Reason`) tells a peer something it sent was
  refused; informational only (logged, counted in `rejects_received`).
- **`getdata` by hash.** Our requests now carry the announced `Hash` with the
  `Index`, and a node answers by hash when one is given — asking by height is
  ambiguous across a reorg, where the block at a height is not the one that
  was announced. An older peer ignores the hash and answers by height.
- **`sendheaders`** asks to be told about new blocks with the header itself
  (`MsgHeaders`) rather than an `inv`, saving the `getheaders` round trip; a
  node honours it for peers that do not take compact blocks. Nodes do not send
  it themselves (they prefer compact relay); it is for light clients.
- **`feefilter`** carries the sender's relay-fee floor (`Mempool.MinFee`, base
  units per byte), sent on connect and whenever it changes; the receiver stops
  announcing transactions paying less.
- **`blocks` / `client`.** Every full node advertises `blocks`; a light client
  (`dialLight`) advertises `client` and not `blocks`. A version-3 peer without
  `blocks`, or any `client`, is never assigned a block range or asked for
  headers to back with bodies — it could only stall and be ban-scored for
  something it never offered. A pre-v3 peer is assumed to serve blocks unless
  it says it is a client.

**Mempool reconciliation.** Transactions are otherwise only ever *pushed* as they
arrive, so a node that was down when a payment was broadcast never learns of it
until someone rebroadcasts or it is mined — and a miner that just joined builds
emptier blocks than it should. Each peer is therefore asked once, via
`MsgGetMempool`, for what it has pending; the answer is a bounded batch
(`maxMempoolBatch`) that goes through ordinary admission on arrival.

The request waits until we are **caught up**, which is not a nicety: admission is
checked against confirmed state, so a node still downloading the chain would
reject every transaction it was told about — the sender's coin does not exist yet
as far as it knows. The sync loop issues it once the tip reaches the best height a
connected peer has proven (`reconcileMempoolWithPeers`).

Serving it is bounded too: a node answers `getmempool` **once per connection**,
and leaves out transactions still in their **Dandelion++ stem phase**
(`dandelion.inStem`) — they sit in the pool like any other, but until they
fluff only the stem should know of them, and serving them to whoever asks (any
number of times) told a spy exactly which node a transaction was passing
through. A stem transaction is not served by id (`gettx`) either.

**Dandelion++ transaction relay (origin privacy).** A newly submitted transaction
is not broadcast to every peer immediately — that would let a network observer
pinpoint its source. Instead it travels along a **stem**: the node forwards it to
a single, *epoch-stable* successor peer (re-chosen every `dandEpochDuration`, and
only among peers advertising the `dand` capability). At each hop the transaction
either continues down the stem or, with probability `1/dandFluffDenom`,
transitions to the **fluff** phase — an ordinary broadcast to all peers. Because a
relaying node and the originator behave identically on the stem, an observer can't
distinguish them. Two safety nets prevent a transaction getting stuck: a node with
no stem successor fluffs immediately, and every stem-forward arms an **embargo**
timer (`dandEmbargo`) that fluffs the transaction itself if it isn't seen fluffing
on the network first (defeating a peer that black-holes stem transactions). It is
enabled by default (`-dandelion`) and degrades to plain broadcast when off or when
no peer supports it. (`node/dandelion.go`.)

**Discovery (`peerbook`, `addrman`).** Nodes gossip known addresses
(`MsgGetPeers` / `MsgPeers`). Gossip only ever **adds to the addrman's `new`
table**; nothing is dialed straight from a peers message any more. It used to
be — every gossiped address got a dial loop on the spot — so a peer gossiping
unreachable addresses in distinct /16s could fill every outbound slot with dial
loops that never connected and never ended. Dials are now chosen only by
`addrman.Select` (via `fillOutbound`, tried addresses first, under the
per-group cap), each connect is bounded by `dialTimeout` (10 s; `net.Dial` has
no deadline of its own), and a dial loop that fails `maxDialLoopFailures` (6)
times in a row ends and frees its outbound slot. Operator-configured peers are
never retired from the addrman, so they are picked again on the next refill.

With a version-3 peer the answer carries `Addrs` — each address with the Unix
time it was last known good and the capabilities it advertised — instead of
the bare `Peers` list an older peer still gets. Entries older than three days,
more than ten minutes in the future, from a `client`, or from a v3 node that
does not advertise `blocks`, are ignored; the rest refresh the addrman's
`seen`/`caps` and are offered freshest first.

**Eclipse & DoS resistance.** Because the network is open, a node bounds who can
fill its slots: inbound connections are admitted (`admitInbound`, before the
handshake) only under a total cap (`maxInbound`) and a **per-IP-group cap**
(`maxInboundPerGroup`, grouping by /16), so an attacker must control many distinct
address ranges to monopolise a victim's inbound peers (an eclipse attack) rather
than spinning up cheap connections from one host. Loopback is exempt so local
demos aren't limited. Each peer's read loop runs a **token-bucket rate limiter**
(`msgRatePerSec`/`msgRateBurst`): a peer that floods messages is dropped. No
message asks a node for its whole chain: every block-bearing answer is a range
capped at `maxBlocksBatch`. These bound the resource-exhaustion vectors that a
permissionless network exposes.

The message rate limit counts messages, and one `getblocks` is one message
that may be answered with `maxBlocksBatch` full blocks — so serving is bounded
separately, in **bytes**: each peer has an upload token bucket
(`uploadBytesPerSec` 4 MiB/s, `uploadBurstBytes` 64 MiB). A block batch is cut
short when the bucket runs dry (an empty batch is the honest "not now", which
the asker treats as a lack mark), and a `getdata`, `gettx` or `getmempool` that
does not fit is answered `notfound` (v3) or not at all.

**Sync protocol.** New blocks are announced by hash and pulled on demand; catch-up
is headers-first; forks transfer only the divergent suffix:

| Purpose            | Messages                                   |
|--------------------|--------------------------------------------|
| Handshake/identity | `MsgHello`, `MsgIdentity`                  |
| Tx gossip          | `MsgTxInv` → `MsgGetTx` → `MsgTxs` (with the `txinv` capability; `MsgTx` push otherwise) |
| Mempool reconciliation | `MsgGetMempool` → `MsgMempool`         |
| Block announce/pull| `MsgInv` → `MsgGetData` → `MsgBlock`       |
| Compact block relay| `MsgCmpctBlock` → `MsgGetBlockTxn` → `MsgBlockTxn` (missing transactions only; full fetch if the merkle root does not reproduce) |
| Compact filters    | `MsgGetCFilters` → `MsgCFilters`, `MsgGetCFHeaders` → `MsgCFHeaders` |
| Headers-first sync | `MsgGetHeaders` (+ block locator) → `MsgHeaders` |
| Ranged body sync   | `MsgGetBlocks` → `MsgBlocks` (several ranges in flight, tracked and timed out) |
| Fork suffix past one batch | `MsgGetBlocks` again, for the next range of the same suffix ([node/forksync.go](../node/forksync.go)) |
| Discovery          | `MsgGetPeers` → `MsgPeers` (`Addrs` with timestamps + caps for v3; `Peers` strings otherwise) |
| Misses / refusals (v3) | `MsgNotFound`, `MsgReject`             |
| Relay preferences (v3) | `MsgSendHeaders`, `MsgFeeFilter`       |

Fork resolution uses a **block locator** (`Locator` / `LocatorFork`): the peer
finds the last common block and only the suffix is transferred and applied via
`ReorgFrom`. There is no whole-chain exchange. `getchain`/`chain` used to be the
fallback when a suffix was refused or did not win, and it bought almost nothing:
`ReplaceChain` ran the same fork choice and the same finality guards over the
same blocks, so a losing suffix lost again and a refused one was refused again —
after the peer had serialized every block it had into one frame. The single case
it could win was a suffix longer than one batch whose first batch alone did not
outweigh the blocks it would discard. That needs more of the suffix, not the
chain below the fork point, so a losing full batch is now HELD and the next
range requested from the same peer, bounded by `maxForkBlocks` and
`maxForkBytes` and only for blocks carrying their own proof of work. A refused
reorg is counted where the suffix is refused, which is where that accounting
had to move for a diverged node to stay loud.

**Sync liveness ([node/sync.go](../node/sync.go)).** Catch-up used to be purely
reactive — an announcement triggered headers, headers triggered bodies, bodies
were applied — with *nothing watching whether the answers ever came*. A peer that
keeps replying to pings (so the idle timeout never fires) but silently stops
serving bodies would stall a node's sync indefinitely, and a mining node in that
state keeps building on its stale tip, forking itself off the network. So the node
now tracks what it asked for, from whom and when:

- every ranged block request is recorded against its peer, and a `syncLoop` tick
  disconnects (and ban-scores) a peer that has not answered within
  `blockRequestTimeout`, freeing the slot for someone else. Answering is not
  the same as having: a node with nothing in the range replies with an empty
  batch naming where it starts, which frees the slot at once with no penalty
  and keeps that peer out of the rotation for that window for `lackMarkTTL`.
  Only silence is treated as stalling — before the empty answer existed, an
  honest peer that was merely behind got ban-scored for it;
- each peer's **proven** best height (`peer.best`) is raised only by a header
  batch that links to our chain and passes proof of work *and the difficulty
  the chain requires at each height* (`checkHeaderDifficulty`, which runs
  `core.ValidateHeaderRunDifficulty` over the batch with our own headers
  beneath it), or by a block that connects. The network's best height is the
  maximum over CONNECTED peers, so it falls when the peer that set it leaves.
  It used to be one node-wide high-water mark raised by any `inv`, or by a
  block whose work met only the target it claimed (nearly free at the easiest
  target) — and once raised it never came down, so a single message left a
  node "behind" for its whole uptime: mempool reconciliation never ran,
  `blocks_behind` stayed wrong, and getheaders went out every tick;
- a `blocks` answer is taken only if it **matches the request** outstanding
  with that peer (starts at its `from`, stays within its `to`); anything else
  is ignored, so an unsolicited batch can neither clear a stalling peer's
  request nor be buffered;
- with a request already in flight and a long way still to go, up to
  `maxSyncPeers` *other* peers are asked for the windows beyond it, so catch-up is
  not limited to one peer's upload speed.

**Orphan blocks ([node/orphan.go](../node/orphan.go)).** A block whose parent has not
arrived yet is buffered rather than discarded, and connected the moment the parent
lands. This happens constantly — a gossip race announces N+1 while N is in flight,
and parallel ranges arrive out of order — and without the buffer each occurrence
costs a full headers-then-bodies round trip to fetch again. The pool is bounded
(by count and bytes), and it only accepts a block that a **validated header
names** (`validHdrs`: the header passed linkage, proof of work and the expected
difficulty in `onHeaders`) and that is valid on its own terms (`SelfValid`).
Proof of work against a block's own claimed target was the only check before,
and at the easiest target it is nearly free, so cheap far-future blocks could
push real out-of-order windows out of the pool. Each peer may also hold at
most `maxOrphansPerPeer` (one batch) of it.

**Transaction requests.** An announced transaction is requested from one peer,
and every other peer that announces it is remembered (`maxTxAnnouncers`). If
the asked peer withholds it — times out, answers `notfound`, or disconnects —
the next announcer is asked, so a peer that announces and never delivers no
longer stalls a transaction for good.

**Bounded memory.** The gossip de-duplication sets, the orphan pool and the
validation cache are all bounded FIFOs, and the mempool is capped, so a
long-running node's memory doesn't grow without limit.

**The miner (`mineLoop`).** The miner runs whenever the node has a wallet; an
atomic flag (`SetMining`, `POST /mine`) gates whether it actually produces
blocks, so it can be toggled at runtime. Each round it builds a candidate
(`buildBlock`), then searches for a nonce. Two counters make the search
interruptible: `tipGen` (bumped whenever the tip changes) aborts the hash loop so
work is rebuilt on the new tip instead of racing a block that already won, and
`txGen` (bumped when a transaction enters the mempool) wakes an idle miner so a
payment isn't left waiting for the next interval.

A block with **no transactions in it** is deliberately throttled: the miner waits
`Config.EmptyBlockInterval` (default one `TargetBlockTime`) before minting one, so
an idle network isn't flooded with empty blocks. This is *local mining policy*,
not consensus — peers needn't agree on it — which is why it is a knob: a devnet
or a test lowers it so proof of work is the only thing pacing block production.
(Regtest goes further and mines on demand via `Node.Generate`, bypassing both the
interval and the toggle.)

**Node lifecycle.** `Start` launches the accept loop, a dial loop per known peer,
the sync loop, and the miner. `Shutdown` closes a `quit` channel that every one of those loops
selects on — including the nonce search's abort check — and closes the listener to
unblock `Accept`, so a stopped node leaves nothing running behind it. It is
idempotent (`sync.Once`), which matters because the daemon shuts down explicitly
on a signal while embedders and tests also register it as cleanup. Without it a
"stopped" node went on redialing its peers every `dialRetryInterval` forever —
wasted work in production, and in tests a finished node that could wander into the
next one once the OS recycled its port.

### Networking and security at a glance

- **Permissionless, encrypted, identified links.** Every connection begins with a
  symmetric X25519 key exchange and AES-256-GCM encryption — a key per direction
  and a counter nonce, so frames cannot be replayed, reordered or reflected, and
  frames of at most 1 MiB. The handshake opens with a transport version byte, so
  a later transport can be negotiated instead of splitting the network. By **default there is
  no shared key — the network is open**: anyone may connect (the defining property
  of a cryptocurrency). Supplying a `-netkey` instead authenticates a *private*
  network (a peer without the key fails an HMAC check). Either way each peer proves
  its **Ed25519 node identity** by signing the session id, so peers are
  cryptographically identified.
- **Eclipse & DoS resistance.** Inbound connections are capped in total and
  per-IP-group (/16), so an attacker can't monopolise a node's peer slots without
  many address ranges; each peer is rate-limited (token bucket), and no message
  asks a node for its whole chain — every block-bearing answer is a bounded range.
- **Ban scoring.** Peers that misbehave accrue ban points and are cut off past a
  threshold: failed handshakes are scored by IP (loopback exempt), and
  post-authentication fraud — a bad header chain, or a block that fails its own
  PoW/merkle root — by identity. A simple fork is *not* penalised.
- **Keepalive.** Idle connections are pinged and dropped if they fall silent past
  a timeout, so a half-open (dead) peer doesn't leak a goroutine and slot.
- **Protocol version + capabilities.** After the handshake, peers exchange a
  protocol version (incompatible peers are dropped) and capability flags, so the
  wire format can evolve and optional features are negotiated per connection.
- **Dandelion++ transaction privacy.** New transactions are relayed along a
  private *stem* (forwarded to one epoch-stable peer) before *fluffing* into a
  normal broadcast, so a network observer can't easily pinpoint the origin; an
  embargo timer guarantees delivery if a stem peer stalls. On by default
  (`-dandelion`), it degrades to plain broadcast when disabled.
- **Headers-first, ranged sync + inventory gossip.** New blocks are announced by
  hash (`inv`); peers pull only the bodies they lack (`getdata`). Catching up is
  headers-first: fetch and PoW-check headers (`getheaders`/`headers`), then
  download bodies by range (`getblocks`/`blocks`). Forks are resolved with a
  **block locator** — the peer finds the last common block, and only the
  divergent suffix is transferred and applied as a reorg. A suffix longer than
  one batch is continued by range ([node/forksync.go](../node/forksync.go)); there
  is no whole-chain transfer.
- **Sync that cannot silently stall.** Every ranged block request is tracked
  against the peer it went to: a peer that accepts one and never answers is timed
  out, ban-scored and dropped, and its slot goes to someone else — a peer that
  keeps answering pings while serving nothing can no longer wedge a node's
  catch-up (or leave a miner building on a stale tip). Several ranges are
  downloaded from different peers at once, and blocks that arrive before their
  parent are buffered and connected the moment it lands, instead of costing
  another round trip.
- **Peer discovery.** Nodes gossip the addresses they know (`getpeers`/`peers`),
  so a node seeded with a single peer discovers the rest and dials them, up to
  `-maxpeers`. Self-dials and duplicates are avoided.
- **Tor and NAT.** `-proxy` dials through SOCKS5; `.onion` peers always use
  it. `-onion` advertises a hidden service. `-upnp` and `-natpmp` ask the
  gateway to forward the P2P port. Public peers may gossip `.onion` names.
- **A mempool slot costs real balance.** Admission requires that a transaction
  could plausibly be mined: per sender, the pool holds a contiguous run of nonces
  starting at that sender's confirmed nonce, whose total the sender can actually
  afford. Without that, an address holding *nothing* can sign transactions at
  nonces the chain will never reach — admitted, never mined, never expiring, never
  paying a fee — and fill the pool for free, pricing out every real payment.
  Eviction never breaks a run, and after each block the pool re-checks itself and
  drops whatever became unmineable.
- **Signatures verified once, and metered.** A transaction verified when it
  entered the mempool is not verified again when the block carrying it applies
  (they share a cache keyed on the transaction id), and a block's signatures are
  checked across all cores before it is applied. A block also has a
  *verification* budget, not just a byte budget, so it cannot cost the network
  more to check than it cost its miner to produce.
- **Bounded memory & dynamic relay fee.** The mempool is capped and, under
  pressure, evicts the transaction paying the least *per byte* (fee rate); the
  gossip de-duplication sets, the orphan-block pool and the validation cache are
  bounded FIFOs, so a long-running node's memory does not grow without limit. It also enforces a **dynamic minimum relay fee**
  (`-minrelayfee`, a per-byte rate) that starts at a configured base and rises
  quadratically as the pool fills — cheap to relay on an idle devnet, priced up
  under load. This is *local relay policy*, not the consensus base fee: a block
  that includes an under-floor transaction is still valid.
- **Persistent soft state.** Alongside the append-only chain store, a node
  persists its known peers, ban scores, and pending mempool beside the db file
  and restores them on the next start, so a graceful restart resumes warm (bans
  no longer reset). The chain itself remains authoritative and re-syncs from
  peers regardless.
- **API safe by default.** The API binds to `127.0.0.1:8080`; a non-loopback
  bind is refused unless `DNAS_API_TOKEN` is set (or `-insecure`). Writes need
  `Content-Type: application/json` and a same-origin or non-browser caller (no
  CSRF from a web page), every request's `Host` must be loopback, an IP literal
  or listed in `-api-allowed-hosts` (no DNS rebinding), and `-tls-cert`/`-tls-key`
  serve HTTPS. With `DNAS_API_TOKEN` set every mutating endpoint (`/send`, `/tx`,
  `/mine`, `/generate`, `/submitblock`, … — the 🔒 rows under HTTP API) needs an
  `Authorization: Bearer <token>` header (constant-time compared); read
  endpoints stay open, except the O(ledger) `/audit`. All bundled clients send
  the token when the env var is set.

---

## 12. Persistence

`core/store.go` is an **append-only, length-framed block log** (`blockStore`:
4-byte length + a binary record per block (`core/storecodec.go`; older JSON
records still load), with offsets, corrupt-tail truncation, and
a foreign-file guard). `Blockchain.Open(path)` backs a chain with it so:

- `AddBlock` persists in O(1) (one append), and
- a reorg **truncates** back to the fork point and appends the new suffix — no
  whole-file rewrite — after first committing that suffix to a side file
  (`core/reorgcommit.go`, below).

`Save`/`Load` remain as a JSON import/export snapshot. On restart a node loads its
store and re-syncs anything missing from peers. A failed append (write or
fsync) truncates the partial record rather than leaving a torn block behind a
chain that memory has already rolled back; the state sidecar and the compaction
rename are fsynced, file and directory.

**The record codec is also the wire format** (`core/storecodec.go`), so a field
it forgets is lost twice: on disk and on every binary peer. Record v5 omitted
`Transaction.Script`, `Transaction.Name` and `AssetIssue.Metadata`, so a block
with a script spend, a name operation or an NFT issuance failed its merkle check
everywhere and could not be reloaded. Record **v6** carries them, and is written
only when a block needs it, so every other block keeps its v5 bytes.

**Compaction, and why it needs a snapshot.** `-prune` drops block bodies from
memory; for a long time the file kept every original record, so a pruning node
bounded its RAM and nothing else. Compaction rewrites the log to mirror the
pruned chain — amortized over `storeCompactInterval` blocks, because it is a
whole-file rewrite, and atomic via temp-file + rename.

The subtlety is what a pruned store can no longer do. Dropping a body drops the
transactions that produced the balances, so the header chain alone cannot rebuild
state: a store that shrank and then failed to load would be strictly worse than
one that never shrank. So compaction writes a **state snapshot** beside the log
(`chain.db.state`) *before* shrinking it — that order matters, because a crash
between the two then leaves a complete store and a harmless extra file, where the
reverse leaves a pruned store with nothing to replay from. `Open` bootstraps from
that snapshot exactly as a fast-synced node does, and verifies it the same way:
the accounts must hash to the state root committed in a proof-of-work-covered
header, so a stale or tampered snapshot is rejected rather than silently becoming
this node's idea of everyone's balances.

A snapshot alone is not quite enough to validate the next block, though. Two
rules read *bodies* below the tip: coinbase maturity (which coinbases are still
immature) and the base fee (how full the parent was). Bootstrapping with no
bodies made the first read every recent coinbase as mature and the second read a
non-empty parent as empty — so a fast-synced node could fork off on its first
block, and a pruned store could refuse to reopen ("wrong base fee").
`NewFromSnapshotWithBodies` takes the recent bodies those rules need
(`SnapshotBodiesFrom`), and the pruned store's sidecar snapshot is placed
`CoinbaseMaturity` heights above the pruned range so those bodies stay in the store.

Pruned heights keep a header-only record rather than vanishing, because linkage,
median-time-past and the difficulty retarget all read those headers. The saving
is therefore the transaction bodies: large on a busy chain, near zero on a devnet
of empty blocks. And a pruned store is no longer fully re-verifiable — `dnas db
verify` replays what bodies remain and reports which heights it could not check
instead of claiming a clean bill.

**The poisoned store.** Those two writes are not equally recoverable. `AddBlock`
appends one record, and if it fails the block is simply undone in memory — disk
and RAM still agree. A reorg cannot do that: it truncates to the fork point
*before* appending the winning suffix, so the moment the truncate lands the log no
longer holds the losing branch, and a failure partway through the appends leaves
disk holding a prefix of a chain the node is not running. There is nothing left to
roll back to.

So instead of returning an error and carrying on — which would let the next
`AddBlock` stack the old chain's continuation on top of the new suffix, producing
a log that silently will not replay on the *next* restart, possibly days later —
the store is marked **poisoned** and refuses every subsequent write, naming the
original cause and `dnas db verify`. The node stays up and readable; it just stops
pretending its disk is authoritative.

**The reorg commit.** Poisoning bounds the damage; `core/reorgcommit.go` makes
it recoverable. Before the main log is touched, the winning suffix is written to
`chain.db.reorg` (magic, SHA-256 of the payload, then fork height, block count
and length-framed blocks) and fsynced, and a 52-byte commit record naming the
fork, the count and that checksum is published as `chain.db.reorg.commit` by
temp file, fsync, rename and a directory fsync. Only then is the log truncated
and appended. The rename is the switch:

- a crash before it leaves the log as it was, and the next open discards the
  orphan side file;
- a crash after it — whether or not the apply had started — is finished on the
  next open, before any block is read, because truncate-and-append is idempotent
  once the suffix is known;
- a commit record whose side file does not check is the one case that refuses to
  guess: the store will not open, and the error names `dnas db verify`.

A failure during the apply in a running node still poisons the store, so nothing
is stacked on a half-written log; the difference is that a restart now repairs
it.

**Pruning.** A `Blockchain` keeps its blocks in a slice, so a long chain costs
its whole size in RAM. `-prune N` (`core/prune.go`) keeps the state and every
header for all time and drops the bodies deeper than N, replacing them with the
same header-only placeholders a fast-synced node already uses below its snapshot
(`BlockFromHeader`) — which is why nothing in validation, supply accounting or
maturity had to change. Pruning is the right trade for a node that only
validates; a node that must keep *serving* history wants offloading instead
(next section).

Three things make that safe rather than merely smaller:

- **The floor.** `MinPruneKeep = MaxReorgDepth + 32`. A reorg replays the bodies
  it disconnects, so pruning inside the range a reorg can reach would leave a
  node unable to follow the chain it must follow. A smaller `-prune` is raised to
  the floor and logged, rather than accepted and failing later.
- **No empty filters.** A compact filter built from a missing body is a valid
  EMPTY filter, and an empty filter is a proof of *absence*. Serving one would
  tell a light client its address is provably not in a block the node cannot even
  read, so `BlockFilterAt` reports a body-less height as having no filter and the
  API answers `410 Gone` — never `404`, which a client would read as "not in the
  chain".
- **A cached filter-header chain.** The chain is a running hash over bodies, so a
  pruning node that re-folded over what it still has would produce values that
  agree with nobody. It is therefore maintained incrementally as blocks connect
  and truncated on reorg (`extendFilterHeadersLocked`), at 32 bytes a block — the
  BIP157 bargain: keep the commitments, drop the data. A node that followed the
  chain from genesis keeps serving all of it after pruning; a fast-synced node
  never saw those bodies and publishes `filter_base` above them.

The transaction and address indexes drop their entries for a pruned body (a
location holding nothing is worse than a miss); the **asset registry** does not,
because an asset issued at height 5 still exists and is still held — what is lost
is the transaction that issued it, not the fact of it.

Pruning bounds disk as well as memory: compaction (above) rewrites the store so
pruned heights keep only header-only records, and a restart bootstraps from the
sidecar snapshot rather than replaying bodies it no longer has.

**Offloading bodies (`-offload N`, `core/offload.go`).** Pruning bounds memory by
*throwing bodies away*. The block log already holds every body and is already
indexed by height (`blockStore.offsets`), so a body does not need to also be
resident to be available. An offloading node keeps the last N bodies in memory
and replaces every older one with the same header-only placeholder a pruned node
uses; the difference is that the record on disk stays whole and a read of a cold
height fetches it (`Blockchain.bodyLocked`, one positioned read plus a decode,
behind a 64-entry LRU). Everything that serves a body — `BlockAt`,
`BlocksRange`, `FindTx`/`FindTxProof`, compact filters, the address index, the
chain statistics, `Blocks()` and the JSON export — goes through that one
accessor, so history stays served and nothing answers "empty" for a block it has.

What stays resident, and why that is the bound rather than a loophole:

- **every header** — linkage, median-time-past, the retarget and the header
  commitments read them, and they are what a light client is served;
- **the transaction index** (txid → height, position): one entry per
  transaction and no body, which is what keeps "where is this transaction?" a
  map hit instead of a scan of a disk log;
- **the account state**, which is its own choice (`-diskstate`).

What does not: the transactions of every block below the window, and their undo
logs. This is safe for the reason the pruning floor is: `MinPruneKeep` is above
`MaxReorgDepth`, so no reorg reaches a cold block and a cold body is only ever
*read* (to serve a peer, an API call or a filter), never replayed. The window is
raised to that floor like `-prune`'s.

Four details are the reason it is more than a cache:

- **Streaming open.** Replaying the log used to collect every decoded block
  first, which is an O(chain) peak that defeats the point. With offloading the
  store is opened through `openStoreFileSink`, each record is applied and
  immediately offloaded, and the peak is the window. A store that is header-only
  below a snapshot (pruned, or fast-synced) cannot be streamed, is detected at
  its first record before anything is applied, and opens the usual way with the
  window armed over it.
- **`goneBelow` vs `coldTo`.** After offloading, a placeholder in memory no
  longer means "no body". The heights that genuinely have none (a pruned or
  snapshot prefix) are recorded when the window is armed, so `BodyHeight` and
  `HasBody` keep telling a client "not in the chain" from "cannot be seen from
  here", and a read of a genuinely missing body is not counted as a failed cold
  read.
- **A cold read is checked.** The record must decode, carry its height and
  match the hash the chain holds for that height; otherwise it is counted
  (`dnas_cold_read_errors_total`) and reported as unavailable rather than served.
- **Exclusive with pruning.** Pruning compacts the log down to header-only
  records, which is exactly what a cold read depends on. `-offload` with
  `-prune` is refused at startup and `EnablePruning` on an offloading chain
  does nothing.

The undo logs below the window are gone, so state can no longer be rolled back
to a cold height. `SnapshotAt` used to *succeed* in that case — rolling back
through a missing undo log changes nothing — and return the state of the wrong
height, which a fast-syncing client would reject against the header's state
root at best. It now refuses (`SnapshotAtChecked`, `ErrSnapshotTooOld`) and
`/snapshot/{height}` answers `410 Gone`. This was a latent fault of `-prune`
too, and is fixed for both through one `undoFloor`.

`/info` carries an `offload` object and `/metrics` exports `dnas_offload_keep`,
`dnas_cold_reads_total`, `dnas_cold_cache_hits_total` and `dnas_cold_read_errors_total`: reads
climbing while hits do not means the window is too small for the traffic.

**Soft state.** Beside the authoritative chain, a node also persists four
*conveniences* to the same directory (`peers.json`, `addrs.json` — the address
manager's `tried` table, §11 — `bans.json`, `mempool.json`),
loading them on start and rewriting them on graceful shutdown. This lets a
restart resume warm — known peers, accrued ban scores, and pending transactions
survive instead of resetting — while the chain stays the single source of truth
that re-syncs from peers regardless. A hard kill may lose the latest soft state
(re-learned from the network), so it is written via temp-file+rename to avoid
torn files.

---

## 13. Wallet

`wallet/` owns keys and identity.

**Addresses.** `dnas` + `hex( sha256(pubkey)[:20] ‖ checksum[4] )`, where the
checksum is `sha256("dnas" ‖ body)[:4]`. `ValidateAddress` verifies prefix,
length, and checksum so a mistyped recipient fails validation instead of burning
coins. (Checksums are enforced **client-side** — in `/send` and the console — and
reach consensus only once the `checkedaddresses` upgrade is scheduled
(`UpgradeCheckedAddresses`); until then a malicious client can still burn its own
coins.)

**At-rest encryption.** Key files are encrypted with PBKDF2-HMAC-SHA256
(600,000 rounds, stored per file so older 200,000-round files still open) +
AES-256-GCM, **by default**: the CLI takes the passphrase from
`DNAS_WALLET_PASSPHRASE` (kept out of flags so it doesn't leak into `ps`) or an
echo-off terminal prompt, and with neither refuses to write a plaintext key
unless the operator opts out explicitly (`DNAS_WALLET_PLAINTEXT=1`,
`-plaintext-wallet`). It used to be opt-in, which meant almost every key file was
plaintext. argon2id would be the better KDF, but it is not in the standard
library and every module here is stdlib-only. Key material is zeroed
(`Wallet.Wipe`) when a command is done with it.

**BIP39 + HD.** A wallet can be backed up as a BIP39 mnemonic (vendored canonical
English wordlist, PBKDF2 seed) that deterministically derives many addresses.
Derivation is **SLIP-0010** for Ed25519 ([wallet/slip10.go](../wallet/slip10.go)),
hardened-only, at `m/44'/9999'/account'/0'/index'` (`DNASCoinType` is an
unregistered 9999), so a mnemonic restores the same addresses in any SLIP-0010
wallet told the coin type. The original one-level scheme,
`HMAC-SHA512(seed, "dnas/ed25519" ‖ index)`, survives as `DeriveLegacy` for
restoring old backups.

**Multisig.** `MultisigAddress(threshold, pubKeysHex)` sorts the keys (so the
address is order-independent) and hashes them into the *same* address format and
checksum as a normal address — so a multisig account is funded and spent like any
other address.

**Message signing.** `wallet/message.go` signs arbitrary data under a *domain
tag*: the preimage is `sha256("DNAS signed message v1\n" ‖ len(msg) ‖ msg)`. The
tag is not decoration. A wallet that signs whatever bytes it is handed can be
asked to "prove you own this address" with the serialization of a transaction,
and the answer is a valid transfer — so a message preimage is a tagged hash while
a transaction preimage is a codec-versioned encoding, and neither can ever be
presented as the other. The length is committed too, so two messages cannot share
a preimage by shifting bytes across a field boundary. `VerifyMessage` returns the
address a signature *proves*, which a caller must compare against the one it
expected: a verifier that skips the comparison accepts any valid signature from
anybody.

**Passphrase rotation.** Encryption at rest used to be write-once —
`DNAS_WALLET_PASSPHRASE` decided how a file was created and nothing could change
it. `dnas wallet passphrase` re-encrypts in place (and `-remove` decrypts), and
because it rewrites the only copy of a key it reopens the file and compares the
address before reporting success. An encrypted file opened without a passphrase
now says so instead of failing on a seed-length check.

**Encrypted blobs.** `wallet/blob.go` is the same KDF and cipher for something
that is not a single key — a backup bundle of key files, identities and watch
lists (`dnas backup`). It writes 0600 through a temp file and a rename, because an
interrupted write must not leave a truncated backup where the previous good one
was, and it refuses an empty passphrase rather than writing key material in the
clear. GCM's authentication is what makes a modified bundle unrestorable rather
than silently wrong; a nonce of the wrong length is rejected instead of panicking
(GCM panics rather than erroring, and these files are untrusted input).

---

## 14. Light clients (SPV)

Because a `Header` hashes identically to its block and commits to a Merkle root,
a client with headers alone can:

1. verify each header's proof-of-work and that it links to its parent — and that
   its `Bits` equals the LWMA retarget the chain below it implies
   (`core.ValidateHeaderDifficulty`). Meeting its *own* target is not enough:
   a header that names an easy target meets it trivially, and a server could
   forge a whole header chain at `PowLimit` in a fraction of a second; then
2. confirm a transaction's inclusion by folding a compact `MerkleProof` to the
   header's Merkle root.

`Blockchain.FindTxProof` serves a `TxProof` (block index, confirmations, Merkle
root, proof steps). The API exposes `/headers`, `/header/{index}` (or `{hash}`),
`/proof/{txhash}`; `dnas spv` is a real light client that trusts only headers;
and the web explorer does the same fold in-browser by running `core` compiled
to WebAssembly (`cmd/wasmverify`, built by `make wasm`).

**Compact block filters (BIP158-style) — non-inclusion.** A merkle proof shows a
transaction *is* in a block; it says nothing about a block a client didn't ask
about. To let a wallet learn which blocks concern it — and prove which do *not* —
each block also has a **Golomb-Coded Set** filter (`core/cfilter.go`) over the
addresses it touches (senders and recipients, and — from the `filterfeepayer`
upgrade on — fee sponsors, whose balance a block debits too). Items are placed with SipHash-2-4 and delta-encoded with
Golomb-Rice coding (P=19, M=784931). Testing the filter for an address gives no
false negatives: a non-match is a **proof of non-inclusion** for that block; a
match is "probably present, download to confirm" (≈1/M false positives). The API
serves `/cfilter/{index}`, `/cfilters`, and a BIP157-style filter-header chain at
`/cfheaders`; `dnas spv scan <addr>` PoW-verifies the headers, checks each filter
is bound to its header (height, block hash and SipHash key) and consistent with
the filter-header chain, then reports
matches and how many blocks the address is provably absent from.

**Cross-checking the tip** ([cmd/dnas/crosscheck.go](../cmd/dnas/crosscheck.go)).
Every proof a light client checks is checked against a header chain that the
API node also served, and proof of work says only that a chain cost something,
not that it is the chain. So with `-peers`, before anything else, the client
sends each peer a locator built from the verified headers
(`core.HeaderLocator`) and the peer answers with its headers after the highest
block they share (`node.FetchHeadersAfter`; a node now answers `getheaders`
even when it has nothing newer, naming where its answer starts). The client
validates that answer — linkage, work, and the retarget's difficulty — and
classifies the peer as agreeing, ahead, behind, on a lighter branch, or on a
**heavier** branch. A heavier branch is refused outright: it is direct evidence
the API node is serving a stale or minority chain, and producing one costs real
work. An answer that does not check out only fails to count, since lying that
way is free. The tip must be confirmed (same tip, peer ahead, or peer at most
two blocks behind) by `min(2, len(-peers))` peers, and a warning is printed when
every confirming peer sits in one /16 (or IPv6 /32) — the same coarse
"one operator" proxy the node uses for outbound diversity.

**The filter key, and why it had to move.** Below `UpgradeFilterCommit` the
SipHash key is the block's own hash, as BIP158 does it, and the filter's
correctness rests on the honest-node / multi-peer assumption — a client
cross-checks peers or falls back to downloading the block.

From the activation height the header commits the block's filter header in
`FilterRoot`, so a forged filter does not fold to the committed value and
non-inclusion is backed by the chain's work instead of by the honesty of
whoever answered. The two halves of that change are inseparable: a filter keyed
by the hash of the block it describes cannot have its commitment placed inside
that same hash. So above the activation height the key is derived from
`PrevHash` and `MerkleRoot` instead — both fixed before the nonce search
begins, which is what makes the filter computable before the header exists.
Both inputs are needed: a merkle root alone repeats across two blocks with
identical transaction sets, and a prev-hash alone repeats across siblings at
one height.

The committed chain starts AT the activation height, because the parent of the
first committed block carries no root to extend. A client verifies filters
against the commitment from there forward and falls back to the uncommitted
filter-header chain below it. `core.VerifyCommittedFilter` is the fold;
`core.VerifyFilterAgainstHeader` is the whole check (fold plus the binding
below), and it is what the browser bundle's `dnas.verifyCommittedFilter` runs.

**What the fold does not cover.** A filter's commitment is its item count and
its encoded set — not its height, its block hash, or its `Key`. So a filter can
fold to the committed root, uncommitted or committed alike, and still be keyed
by a digest the server chose; every address in the block then fails to match,
which is a forged proof of absence with the chain's work apparently behind it.
The key is never something a client has to take on trust, though: it is the
block hash below the upgrade and a digest of `PrevHash` and `MerkleRoot` above
it, and the header carries all three. `core.CheckFilterBinding` checks height,
block hash and key against the PoW-verified header, and every CLI path that
treats a non-match as absence calls it before the fold. (It used to check the
block hash only.)

**Filters and blocks from peers** ([cmd/dnas/spvpeers.go](../cmd/dnas/spvpeers.go)).
Once the header chain and the filter-header chain are confirmed across
`-peers`, nothing the API node serves afterwards can lie — a filter must fold
and bind, a block must hash to its header and fold to its merkle root. It could
still *withhold*: a node that refuses the filter or the block a wallet needs
leaves it nothing to verify. So with `-peers` the filters (in chunks of 1024
heights) and the bodies a match calls for are fetched over the peer protocol
(`node.LightPeer`: `getcfilters` and `getblocks` on one session per peer),
rotating across the peers so no one of them carries a whole scan. An answer that
is short, misordered, a pruned placeholder, or fails verification drops that
peer for the rest of the command and the next is asked; the API node is the
fallback only when every peer has failed a range, and the client says so. The
genesis filter is built locally — every client holds that block, and a node
answers filters over the wire from its body base, height 1.

**Ancestry proofs.** A header chain proves ancestry only by holding all of it:
knowing block 10 is an ancestor of block 1,000,000 means having the 999,990
headers in between. From `UpgradeHistoryRoot` the header commits a **Merkle
Mountain Range** over every block hash below it ([core/mmr.go](../core/mmr.go)),
so the same fact is a path through an accumulator — logarithmic in the chain's
length, independent of the distance. `GET /ancestry?height=N&as_of=M` serves
one and `core.VerifyAncestryProof` checks it against a root the client takes
from a header whose proof of work it verified. The verifier recomputes
everything the proof asserts and ignores the proof's own `Root` field, because
a prover that could choose it could prove anything.

**State proofs (balances).** Inclusion and non-inclusion are about
*transactions*; the header's `StateRoot` (§6, §9) lets a client prove *state*.
`Blockchain.ProveAccount` serves an `AccountProof` — the account's balance and
nonce plus a trie path to the tip's `StateRoot`, or proof of its absence — and `VerifyAccountProof`
folds it. `dnas spv balance <addr>` PoW-verifies the headers, then checks the
proof folds to the verified header's state root, proving the balance
trustlessly (`GET /stateproof/{addr}`). `dnas spv history <addr>` combines all
three: it uses the filters to find the (few) blocks touching an address,
downloads *only* those bodies (`GET /block/{index}`), authenticates each against
its PoW-verified header, reconstructs the transfers, and cross-checks the
resulting net against a state proof. This is a real light wallet — it never
trusts a served balance or downloads the whole chain.

**Persistent SPV wallet.** `dnas spv wallet` turns those one-shot commands into a
stateful light wallet (`cmd/dnas/spvwallet.go`). It watches a set of addresses and
stores, in a small JSON file, the height it has scanned to and each address's
reconstructed balance and history. Each `update` fetches and PoW-verifies the
header chain and filters, then folds in *only* the new blocks a filter flags for a
watched address (authenticating each body against its header) — so a resumed
wallet downloads just the handful of blocks since last time, not the chain. If the
block at the last-scanned height no longer carries the hash it recorded, a reorg
happened below it and the wallet rescans from scratch. With `-watch` it follows
the `/events` SSE stream and re-syncs the instant a block or reorg arrives. The
sync core is a pure function over (headers, filters, fetch), so it is unit-tested
without a node.

**Self-custodial sending.** Given a key file (`-key`, encrypted via
`DNAS_WALLET_PASSPHRASE`), `dnas spv wallet send` becomes a real wallet, not just
a viewer: it proves the sender's balance and nonce trustlessly (a state proof
against a PoW-verified header, `provenAccount`), **signs the transaction locally**
— the private key never leaves the client — and submits only the signed
transaction (`POST /tx`). A local next-nonce counter lets several sends queue
before a confirming block without colliding, catching up to the proven nonce as
they confirm.

**Memo and height window.** `send`/`sendmany` take `-memo`, `-expiry`/
`-expire-in` and `-lock-until`/`-lock-for`. All three are signed consensus fields
that had carried zero from every client since they existed. An expiry is how a
payment stops being an open-ended liability: without one a transaction signed
today can be mined next month at a nonce that has not moved, and the only way to
retract it is to spend that nonce on something else. The relative forms are what
a person means ("expire in twenty blocks") and are resolved against the tip
*before* signing, because a signature has to commit to a specific window. What
can be checked offline is checked before signing — an over-long memo, an inverted
window — because afterwards the wallet has already advanced its own next-nonce
and the node's answer is a bare rejection. Consensus also now rejects an inverted
window outright: below `LockUntil` a transaction is not yet valid and above
`Expiry` it is too late, so if the two cross there is no height in between, and
such a transaction could never have been mined at any height anyway.

**A node that cannot show you everything.** A pruning or fast-synced node serves
filters only for the bodies it holds. `verifiedFilters` therefore asks `/info`
where the node's data starts and scans from there, and the reports name the range
they covered ("provably absent from heights 8..140") plus what they could not
see. "Absent from every block I was given" is not "absent from the chain", and
saying the latter is the one way a non-inclusion claim could mislead.

**The verified-header cache.** A light client that re-downloads the header chain
on every command is not light, and that is exactly what `dnas spv` did: every
command PoW-verifies the chain before trusting anything, and every command
fetched all of it. Headers are self-authenticating — each commits to its
predecessor's hash and to its own proof of work — so the verified prefix can be
KEPT ([cmd/dnas/headercache.go](../cmd/dnas/headercache.go)) and only the suffix
downloaded. Trust is unchanged: a fetched batch must link onto the cached tip and
satisfy `ValidateHeaderChain` and `ValidateHeaderDifficulty`, a cache from another network or format version is
discarded, and a node serving a different hash at a height we already hold is
treated as a reorg — the cache is dropped and rebuilt, because a client cannot
tell a reorg from a lie and the honest answer to both is to verify again. The
same holds when the node serves nothing at the cached tip's height: that is
"behind on the same chain" only if the node's own tip is a header the cache
holds, and otherwise a reorg onto a SHORTER branch (or another chain) — which
the cache used to miss, returning itself unchecked. The
filter-header chain is cached alongside for a stronger reason: it is a running
hash, so a client with a verified prefix folds new filters onto it
(`core.FoldFilterHeaders`) instead of re-folding from genesis, and a wallet that
has scanned to height H fetches filters for H+1.. only.

**Snapshot fast-sync (`core/snapshot.go`).** Because a header commits a
`StateRoot`, the entire account set at a height can be verified in one shot:
recompute `stateRoot(accounts)` and check it equals the (PoW-verified, ideally
checkpointed) header's committed root. `SnapshotAt` serves such a `Snapshot`
(rolling state back through the undo logs), the API exposes it at
`/snapshot/{height}`, and `dnas fastsync` bootstraps from it — PoW-verifying the
header chain, verifying the snapshot against the header's state root and an
optional pinned `-checkpoint`, seeding a chain with `NewFromSnapshot` (header-only
placeholders below the snapshot, real state at it), then downloading and *fully*
validating only the block bodies above it. It reaches the full chain's cumulative
work without replaying settled history — the balances proven, never trusted.
Reorgs below the snapshot are impossible by the finality guards (§8), so the
pruned bodies are never needed.

With `-db PATH` the result is *kept* (`core.CreateFromSnapshot`,
`core/snapshotstore.go`): header-only records below the snapshot, the bodies
`SnapshotBodiesFrom` says the next block needs to validate as every full node
does, the verified state in the sidecar, and then every body above it as it is
validated. That is exactly the shape a compacted pruning store (§12) has, so
`dnas node -db PATH` opens it through the ordinary pruned-store path and
carries on from the tip; fast-sync is done once per node rather than on every
run. The order is a compaction's, so a crash leaves nothing at the path or a
complete store: the sidecar is made durable first and the staged log is renamed
into place last. It refuses a path that already holds a chain (installing a
snapshot over history would be a reorg with no fork choice behind it) and a
seed without the recent bodies (a placeholder-only chain reopens validating
differently from the network on its first block). A run cut short above the
snapshot leaves a valid, shorter store that a node extends by syncing. What it
does not persist is the filter-header chain below the snapshot: it is checked
and discarded, so the resulting node reports `filter_base` above its snapshot.

So this SPV layer proves transaction *inclusion* trustlessly, *non-inclusion*
under the filter honest-node assumption (or the chain's work, from
`UpgradeFilterCommit`), and account *balances* — membership and absence —
against the PoW-committed state root.

---

## 15. HTTP API and explorer

`api/` exposes a small HTTP interface (`Handler()` is extracted so tests drive it
with `httptest`). Highlights:

- **Read:** `/info` (network, height, tip, work, mempool, `min_relay_fee`,
  `base_fee`, peers, mining, and whether the address index and faucet are
  available), `/chain`, `/balance/{addr}`, `/account/{addr}`, `/mempool`,
  `/mempool/stats` (the pending queue's fee-rate distribution, §10),
  `/tx/{txhash}` (one transaction by id, answering for both stages of its life —
  `confirmed` with block and confirmation count via the transaction index, or
  `pending` from the mempool — so a wallet polls one endpoint from submission to
  confirmation instead of guessing which to ask), `/supply` (minted, burned,
  circulating and the conservation check, §9), `/peers`, `/address`,
  `/estimatefee?blocks=N` (recommended fee = base fee + estimated tip),
  `/metrics` (Prometheus text — 67 series: chain, mempool count *and bytes*, peers
  and their ban scores, reorg totals and depth, orphan count, hashrate and block
  intervals, supply, tip age, blocks-behind, shares, and webhook delivery. Most of
  those numbers existed already but only as JSON on five different endpoints,
  which is the wrong shape for the one consumer that wants them continuously),
  and `/shares` (the share ledger, below).
- **Paged bulk reads.** `/chain`, `/headers`, `/cfilters` and `/cfheaders` take
  `?from=HEIGHT&limit=N` and answer at most `defaultPageLimit` (2000) entries.
  They used to serialize the WHOLE chain into one response, which is a
  memory-amplification attack anyone can run with curl, and which made the light
  client the heaviest participant on the network (`dnas spv` re-fetched every
  header on every command — tens of megabytes per invocation on a long chain).
  The response stays a plain JSON array, so a client pages with `from` and reads
  the total from `/info`. Since the chain is cached rather than re-folded (§12),
  serving filter headers is now O(range) rather than O(chain).

  `?last=N` was the missing half. Paging silently changed what an
  *unparameterized* request means: every client that draws a chain view wants the
  TAIL, and each of them was fetching the whole chain and slicing. Once `/chain`
  was paged, "no parameters" started meaning "the OLDEST page", so the explorer,
  the TUI and the GUI would all have sat frozen at genesis on a long chain.
  Asking for the newest N has to be one request that does not depend on knowing
  the height first; `from` and `last` together are refused rather than one being
  quietly ignored.
- **Peers, bans, and control:** `GET /peers` reports every live connection in
  full — advertised address, remote IP, authenticated identity, negotiated
  version, capabilities, direction, uptime, ban score, and whether a block
  request is outstanding to it. All of that was already known per connection and
  discarded in favour of a list of address strings, which cannot tell you which
  peer is misbehaving or stalling. `GET /bans` lists scored keys *including those
  below the threshold* (seeing a peer at 80 of 100 is most of the value of
  scoring), `POST /unban` clears one — previously impossible without stopping the
  node and editing `bans.json` — and `POST /addpeer` / `POST /droppeer` manage
  connections at runtime.
- **Chain analytics:** `GET /chainstats?window=N` ([core/chainstats.go](../core/chainstats.go))
  turns the header numbers into what they imply: estimated network hashrate
  (window work ÷ elapsed time), the block-interval distribution against
  `TargetBlockTime`, the difficulty range, fee/burn/tip totals with the fullest
  block as a percentage of the limit, and the coinbase recipients of the window —
  the closest thing to a hashpower distribution a chain this size has. Reporting
  only; a node computing it differently is not on a different chain.
- **Reorg history:** `GET /reorgs` ([node/reorghist.go](../node/reorghist.go)) is a
  bounded ring of the chain switches this node has lived through — depth, fork
  height, both tips, and how many of the orphaned branch's payments were
  re-queued — plus lifetime counters and the current orphan-pool depth. The SSE
  stream announces a reorg to whoever is listening at that instant and then
  forgets it; this is the record you want afterwards.
- **Readiness:** `GET /health` answers 200 only when the node is actually usable
  and **503 with the reasons** when it is not (no peers, behind the best known
  height, at genesis, or sitting on a stale tip). `/info` cannot serve this
  purpose: it answers 200 while syncing, un-peered, or on a tip that stopped
  moving hours ago. `dnas health` exits non-zero to match, so it works as a
  supervisor or CI check.
- **Address history:** `GET /address/{addr}/history?from=&limit=` lists the
  transactions that touched an address, oldest first, from the optional address
  index (`-addrindex`, [core/addrindex.go](../core/addrindex.go)). Without the index
  the endpoint answers **503** rather than "no history", because a node that
  simply is not indexing must not be mistaken for an address that has done
  nothing. The index is opt-in because it is the one index whose size is not
  bounded by the chain — an address appearing in a million transactions has a
  million entries — and it is maintained across reorgs by the same
  unindex-from-the-tip-down discipline as the transaction index.
- **SPV / filters / state:** `/headers`, `/header/{index|hash}`, `/block/{index|hash}`,
  `/proof/{txhash}`, `/cfilters`, `/cfilter/{index}`, `/cfheaders`,
  `/stateproof/{addr}` (a balance proof against the header state root), and
  `/snapshot/{height}` (the full account state at a height, for fast-sync).
- **Assets:** `GET /assets` (with `?ticker=X`) and `GET /asset/{id}` describe
  what the chain has issued (`core/assetindex.go`). An asset id is
  `hash(issuer, ticker, nonce)` and cannot be unpacked, so an account holding one
  showed `tok3f2a…: 500` and nothing else — not the ticker, not the issuer, not
  whether 500 is most of the supply. The registry is built as blocks connect,
  rolled back with them, and always on: it is bounded by the number of issuances,
  not of transfers. `?ticker=` returns a LIST on purpose — anyone may issue
  "GOLD", so the id is the identifier and collapsing a ticker to one asset would
  be choosing an issuer for the caller. `/asset/{id}` serves the held total next
  to the issued supply, because an asset's total is conserved and a client can
  then check that rather than trust the figure.
- **Webhooks:** `-webhook URL` POSTs every event to a service that wants to be
  *called* rather than hold an SSE connection open — a shop backend, a bot, a
  cron job ([node/webhook.go](../node/webhook.go)). Delivery runs off a bounded
  queue per URL, each on its own goroutine, and never blocks block processing —
  nor another receiver: one dead URL used to stall delivery to all the others
  behind a single shared queue. A receiver far
  enough behind to fill its queue loses events, which it had lost either way, and
  stalling a node to wait for somebody's web server would be the wrong trade in
  every direction. A 5xx or a transport error is retried a few times with a
  growing delay; a 4xx is not, because a retry cannot fix a request the receiver
  says is wrong. Every delivery carries the network and the node's height, so a
  receiver can tell a regtest event from a mainnet one and can spot a gap.
  `GET /webhooks` reports sent/failed/dropped/queued — a silently failing webhook
  is otherwise invisible from outside, since "nothing" is also what a quiet chain
  looks like. With a secret configured (`-webhooksecret` / `DNAS_WEBHOOK_SECRET`)
  every delivery is signed: `X-DNAS-Timestamp: <unix seconds>` and
  `X-DNAS-Signature: sha256=<hex HMAC-SHA256(secret, timestamp + "." + raw body)>`,
  re-signed on every retry. A receiver recomputes the HMAC over the raw body,
  compares in constant time and rejects stale timestamps
  (`node.VerifyWebhook`), which stops both forgery and replay.
- **Bounded request bodies.** Every write endpoint decodes through `decodeBody`,
  which wraps the body in an `http.MaxBytesReader` and answers **413** *before*
  parsing: 64 KiB for the small control payloads (an address, a peer, a bool),
  4× `MaxRelayTxBytes` for a transaction and 4× `MaxBlockBytes` for a block —
  the multiplier because JSON with hex-encoded signatures runs several times
  larger than the canonical encoding those constants bound. The read side was
  paged long before this and the P2P side caps a frame, but a POST body used to be
  read with no bound at all: the only thing between a request and an arbitrarily
  large allocation was the size check that ran *after* the whole body had been
  decoded into memory. The cap sits on the reader rather than on
  `Content-Length`, so a request that understates its length is still stopped
  mid-stream. Endpoints gated on node configuration (`/generate`, `/faucet`)
  refuse with **403** before reading anything at all.
- **Rate limiting:** a token bucket per client IP in front of everything
  ([api/ratelimit.go](../api/ratelimit.go)), `-apirate`/`-apiburst`, answering
  **429** with `Retry-After`. The peer protocol has had a per-peer bucket from
  early on and the HTTP API had nothing, while being the cheaper target of the
  two: no handshake, no protocol, just a URL — and the expensive endpoints are
  plain GETs (`/chain?limit=2000` serializes two thousand blocks, `/snapshot`
  walks the whole account state, `/stateproof` builds a proof per call). So a
  request is charged by **cost**, not counted (`routeCost`): 1 token for a cheap
  read, 3 for a proof, `/metrics` or an address query, 5 for a whole-state or
  window pass (`/richlist`, `/series`, `/chainstats`, `/supply`), 30 for
  `/snapshot` and `/audit`, and 2 plus one per hundred items for a paged bulk
  read — never more than the burst, so every endpoint stays reachable. It keys
  on the IP rather than host:port (a client uses a new source port per request;
  an IPv6 client is keyed by its /64) and deliberately ignores `X-Forwarded-For`:
  trusting a client-set header would let anyone claim a new identity per
  request, turning the limiter into a memory allocator for the attacker.
  `/events` is exempt — it is one long-lived request that then sends many
  messages, and dropping a live feed because of an unrelated burst of reads would
  be the wrong answer — and is bounded instead by `MaxEventStreams` (256)
  node-wide and `MaxEventStreamsPerClient` (8).
- **What this node can serve:** `/info` publishes `body_height`, `filter_base`
  and the pruning counters, and `/block/{i}`, `/cfilter/{i}` and `/cfheaders`
  answer **410 Gone** rather than 404 for data this node has pruned (§12). The
  distinction is the whole point: a client told "not found" concludes the chain is
  shorter than it is, when the right move is to ask another node.
- **Events:** `GET /events` is a **Server-Sent Events** stream that pushes a
  small JSON envelope on every new block, reorg, and mempool transaction, so a
  browser (`EventSource`) or any HTTP client refreshes the instant something
  changes instead of polling. SSE was chosen over WebSockets deliberately: it is
  one-directional server→client (exactly the need), plain HTTP with no framing or
  extra dependency (keeping the `api` module self-contained), and drops straight
  into the explorer. Internally a node has a tiny publish/subscribe bus
  (`node/events.go`) whose subscribers get a buffered channel; a slow consumer
  drops events rather than stalling the node's hot paths. Because events can be
  lost, the API numbers them: one hub (`api/events.go`) subscribes once, gives
  each event a monotonic id and keeps the last 1024 in a ring. A client that
  reconnects with `Last-Event-ID` is replayed what it missed, and when the ring
  has moved past that it gets a `gap` event instead of silence — the signal to
  re-sync from the REST reads. `?type=` and `?address=` filter server-side, so a
  merchant watching one address is not sent every mempool tx. A `paid` event
  reports an invoice (`POST /invoice`) settled by a block.
- **Write (guarded):** `POST /send` (built + signed by the node wallet; optional
  nonce/expiry/lock_until/memo), `POST /tx` (a fully-signed tx incl. multisig,
  HTLC, a vault spend, a sponsored transfer, an asset transfer or an issuance),
  `POST /mine` (`{on}` toggles mining at runtime), `POST /generate` (`{n}`,
  regtest only: mine N blocks on demand), `POST /submitblock` (accept a block
  mined by an external miner), `POST /submitshare` (below), and `POST /faucet`
  (`{address}`, testnet/regtest only).
- **Mining:** `GET /blocktemplate?address=ADDR` returns a candidate block (every
  field filled but the winning nonce) so an external miner (`dnas miner`) can hash
  it off-node and submit the result to `/submitblock` — mining is fully decoupled
  from the node. Two things make that efficient rather than merely possible
  ([node/shares.go](../node/shares.go)):
  - **Long poll.** `?longpoll=1&prev=HASH` holds the request until the tip moves
    off `HASH` (or `&timeout=SECONDS` elapses), so a miner starts on a fresh
    candidate the moment the old one dies instead of hashing a dead template until
    its next poll. A `prev` the node has already passed answers immediately, so a
    miner can never be parked waiting for a change it has missed.
  - **Shares.** The template also carries `share_bits`, a deliberately easier
    target. A hash that clears it proves work was done without being a block, which
    is what lets a pool pay for hashpower that has not found one; `POST /submitshare`
    accepts them and `GET /shares` reports the ledger. A share that also clears the
    real target is submitted as the block it is, so a miner never has to tell the
    two apart. None of this is consensus — no share is stored in the chain, and a
    node that ignores them is on the same network.
- **Faucet.** `POST /faucet {"address":…}` pays out of the node's own wallet on a
  network whose parameters permit it — never mainnet, by definition rather than by
  policy (`core.NetworkParams.Faucet`), so no flag can turn a real chain into a
  free one. It is off unless the operator passes `-faucet`, and rate-limited by
  recipient *and* by the client's connection IP (deliberately not a forwarded
  header, which a client can set freely). It exists because otherwise joining a
  throwaway network means asking a stranger for coin.

  When `DNAS_API_TOKEN`
  is set these require an `Authorization: Bearer <token>` header
  (constant-time compared); read endpoints stay open. The token is read from the
  environment, not a flag, so it doesn't leak into `ps`. An unset token leaves
  the writes open, which is why the API now **binds to 127.0.0.1 by default** and
  refuses a public bind without a token (`-insecure` overrides). Loopback alone
  is not enough against a browser, which will happily post to localhost on a
  hostile page's behalf, so every request also passes `api/security.go`: the
  `Host` must be loopback, an IP or an allowed name (DNS rebinding), and a write
  must be JSON and not cross-site (CSRF). `/send` and `/tx` accept an
  `Idempotency-Key` so a client that lost a reply can retry without paying twice,
  and `POST /rpc` exposes the same route table as JSON-RPC 2.0 for tooling that
  expects it.
- **Stateless wallet helpers:** `POST /multisig/address`, `POST /htlc/address`
  and `POST /vault/address` compute an address without touching node state or
  holding a secret. They exist so the thin clients (§16) share one crypto
  implementation instead of re-deriving it. `POST /wallet/hd` did the same for HD
  derivation, but it carries a mnemonic — every key the wallet will ever have —
  over HTTP, so it is now token-only and deprecated; the clients call
  `dnas wallet hd` locally instead.

The web explorer (`api/explorer.html`, embedded via `//go:embed`) is served at
`/`: live status, expandable blocks, mempool, the asset registry, a panel for
what the node can serve (readiness, hashrate, reorgs, pruning), a send form, and
an in-browser SPV verifier.

One **search box** takes whatever identifier a person has and works out which it
is: digits are a height, a `dnas` prefix is an address, and a 64-character hash
is resolved by asking the node (transactions first, since that is what somebody
pasting a hash almost always has, then the recent blocks — a node has no index
from block hash to height, and the page says so rather than implying the search
covered the whole chain).

Its transaction line renders every form the ledger allows — multi-output, asset
transfer, issuance, multisig, HTLC, vault, sponsored, memo, height window —
because a page that shows a multi-recipient payment as a transfer of zero to
nobody, or drops a memo and a deadline that are signed parts of the transaction,
is showing something that did not happen. A memo is arbitrary data chosen by a
stranger, so it is escaped like everything else on the page.

The page reads `/health` through a helper that decodes the body whatever the
status: readiness answers **503** with the reasons, and treating that as a
transport error would drop the readiness line on exactly the nodes that are not
ready.

**Verification runs in WebAssembly, and there is no fallback.** The page's SPV
check calls into `core` itself, compiled for the browser
([cmd/wasmverify](../cmd/wasmverify)) and served from `/wasm/`. It used to be
JavaScript, and that JavaScript was wrong: it hashed a preimage that had never
gained the header's `Version` field, so every "verification FAILED" the page
produced was the page's own bug, for months, because nothing compiles a
template literal (§21). The bundle is a build artifact — `make wasm` — and a
binary built without it answers 404, at which point the page says its verifier
is unavailable. That is deliberate: a JavaScript fallback is the bug class
being removed, not a safety net.

Before verifying anything the page installs the node's scheduled upgrades from
`/info`, because the scheduled header commitments are part of the
proof-of-work preimage from their activation height and a verifier working
from the wrong schedule computes the wrong hash. That is configuration
arriving from the server, not a trust decision: a node that reports the wrong
heights only makes its own headers fail to verify.

### Endpoint reference

| Method | Path              | Purpose                                                       |
|--------|-------------------|---------------------------------------------------------------|
| GET    | `/info`           | network, height, tip, next difficulty, work, mempool, min relay fee, base fee, peers, this node's `identity` (what others pin it by), mining, address-index/faucet/webhook availability, the address manager's tables (`addrs`: new/tried counts and how many network groups the outbound peers occupy), the on-disk store's size and what compaction has reclaimed (`store`), and what this node can serve (`body_height`, `filter_base`, `pruned`) |
| GET    | `/chain`          | block bodies, paged: `?from=HEIGHT&limit=N`, or `?last=N` for the newest N |
| GET    | `/balance/{addr}` | balance (raw + formatted)                                     |
| GET    | `/account/{addr}` | balance (raw + formatted), nonce, and any native-asset balances |
| GET    | `/assets`         | assets the chain has issued (`?ticker=X` to filter), paged    |
| GET    | `/asset/{id}`     | one asset: ticker, issuer, supply, and who holds it (holders paged, `holders_total`) |
| GET    | `/mempool`        | pending transactions, sorted by hash and paged (`?from=`/`?limit=`/`?last=`; total in `X-Total-Count`) |
| GET    | `/mempool/stats`  | the pending queue's fee-rate distribution (min / median / max + buckets) |
| GET    | `/tx/{txhash}`    | one transaction, confirmed (block + confirmations) or pending |
| GET    | `/supply`         | coin supply: minted, burned, circulating, conservation check  |
| GET    | `/richlist`       | the largest holders, ranked (`?limit=N`); no index needed, the answer is already in the resident account state |
| GET    | `/series`         | per-height difficulty, block interval, base fee and fee flow — the series `/chainstats` cannot show, for charts |
| GET    | `/deployments`    | BIP9 rule changes under a miner vote, and where the chain has taken each |
| GET    | `/pool`           | PPLNS payout accounting: who has a claim on the next block the pool finds |
| GET    | `/openapi.json`   | this API's OpenAPI 3.1 document, generated from the same route table that registers the handlers |
| GET    | `/peers`          | connected peers in detail (identity, version, caps, direction, uptime, ban score) |
| GET    | `/bans`           | scored and banned keys, with the threshold                    |
| POST   | `/unban` 🔒       | `{"key":"…"}` — clear a ban score                             |
| POST   | `/addpeer` 🔒     | `{"addr":"[<pubkey>@]host:port"}` — dial a peer now (a pubkey pins its identity) |
| POST   | `/droppeer` 🔒    | `{"peer":"addr-or-identity"}` — close a connection            |
| GET    | `/chainstats`     | `?window=N` → hashrate, block intervals, fee flow, miners     |
| GET    | `/reorgs`         | chain switches this node has lived through                    |
| GET    | `/audit` 🔒       | re-derive the ledger and check it against what the chain commits; **500** on a mismatch (token-guarded despite being a read: it is O(ledger)) |
| GET    | `/health`         | readiness: 200 when usable, 503 + reasons when not            |
| GET    | `/address`        | this node's wallet address                                    |
| GET    | `/address/{addr}/history` | transactions touching an address, oldest first (`?from=&limit=`; needs `-addrindex`) |
| GET    | `/estimatefee`    | `?blocks=N` → recommended fee **rate** per byte (base fee + estimated tip) |
| GET    | `/blocktemplate`  | `?address=ADDR` → candidate block + share target; `&longpoll=1&prev=HASH[&timeout=S]` waits for the tip to move |
| POST   | `/submitblock` 🔒 | submit an externally-mined block                          |
| POST   | `/submitshare` 🔒 | submit a hash meeting the easier **share** target (pool accounting) |
| GET    | `/shares`         | the share ledger: submitted / accepted / stale, and per-miner totals |
| GET    | `/headers`        | block headers, paged: `?from=HEIGHT&limit=N` or `?last=N` (SPV) |
| GET    | `/header/{index}` | one block header (SPV); `{index}` may also be a 64-hex block hash on the active chain |
| GET    | `/block/{index}`  | one full block body (light clients fetch only flagged blocks), by height or block hash; **410** when this node has pruned it |
| GET    | `/proof/{txhash}` | transaction-inclusion merkle proof (SPV)                      |
| GET    | `/stateproof/{addr}` | proof of an address's balance/nonce vs the header state root — or, for an address with no account, a proof that it holds **nothing** (`found:false`, still verifiable) |
| GET    | `/snapshot/{height}` | full account state at a height (fast-sync; `/snapshot/latest`); **410** below the undo history a pruning or offloading node has kept |
| GET    | `/ancestry`       | `?height=N&as_of=M` → proof that block N is an ancestor of M, logarithmic in the distance (needs `historyroot`) |
| GET    | `/name/{name}`    | resolve a name; `held:false` with no owner means unregistered, with an owner means LAPSED |
| GET    | `/names`          | every name currently held                                     |
| GET    | `/nameproof/{name}` | state proof for a name (a name's state key holds a NUL byte, so it cannot ride `/stateproof`) |
| GET    | `/wasm/{file}`    | the browser verification bundle: `dnas.wasm`, `wasm_exec.js`; **404** when built without `make wasm` |
| GET    | `/cfilters`       | compact block filters, paged (light-client scan)              |
| GET    | `/cfilter/{index}`| one block's compact filter; **410** when the body is pruned (an empty filter would falsely prove absence) |
| GET    | `/cfheaders`      | the filter-header chain, paged (BIP157-style); **410** below a fast-synced node's snapshot |
| GET    | `/events`         | Server-Sent Events: blocks / reorgs / mempool txs / paid invoices, each with a monotonic `id:`; `Last-Event-ID` or `?since=` replays from a 1024-event ring, a `gap` event reports what could not be; `?type=` and `?address=` filter |
| GET    | `/metrics`        | Prometheus-format node metrics: height, difficulty, mempool depth/bytes, peers, fees, plus reorgs, orphans, ban scores, hashrate, block intervals, supply, tip age, webhook delivery, and the address manager's eclipse-resistance signals (67 series) |
| GET    | `/webhooks`       | webhook delivery counters (sent / failed / dropped / queued)  |
| POST   | `/send` 🔒        | `{"to","amount","fee","expiry"?,"lock_until"?,"memo"?,"nonce"?}` — signed by the node wallet; `Idempotency-Key` header makes a retry safe |
| POST   | `/tx` 🔒          | submit a fully-signed transaction (plain / multisig / HTLC / vault / fee-sponsored); honours `Idempotency-Key` |
| POST   | `/invoice` 🔒     | `{"amount","address"?,"memo"?,"expires_in"?}` → a payment request with a `dnas:` URI; a `paid` event fires on `/events` when a block pays it |
| GET    | `/invoice/{id}`   | one payment request: `pending` / `paid` (with tx, height, confirmations) / `expired` |
| POST   | `/rpc`            | JSON-RPC 2.0 over this table: method = OpenAPI operationId (`get_info`, `post_send`, …), `rpc.discover` lists them; each needs the token exactly when its route does |
| POST   | `/mine` 🔒        | `{"on":bool}` — toggle mining at runtime                      |
| POST   | `/generate` 🔒    | `{"n":N}` — regtest only: mine N blocks on demand (at most 10000 per request) |
| POST   | `/faucet` 🔒      | `{"address":"…","challenge"?,"nonce"?}` — testnet/regtest only: pay out of the node's wallet; the challenge/nonce are the proof of work when one is required |
| GET    | `/faucet/challenge` | `{challenge, bits, expires}` — find `nonce` with `sha256(challenge+address+nonce)` having `bits` leading zero bits |
| POST   | `/multisig/address` | `{"threshold","pubkeys":[…]}` → M-of-N multisig address (stateless helper) |
| POST   | `/htlc/address`   | `{"hash","recipient","sender","timeout"}` → HTLC address (stateless helper) |
| POST   | `/vault/address`  | `{"hot","cold","unlock"}` → time-delayed vault address (stateless helper) |
| POST   | `/wallet/hd` 🔒   | **deprecated**: `{"mnemonic"?,"passphrase"?,"count"?}` → BIP39 mnemonic + HD addresses. 403 on a node with no token — derive locally with `dnas wallet hd` instead |

🔒 = requires `Authorization: Bearer $DNAS_API_TOKEN` when that env var is set (otherwise open).
Every POST must be `Content-Type: application/json`, and a browser request from
another origin is refused (403).

Every request is rate-limited per client IP (a token bucket, `-apirate`/
`-apiburst`, generous enough that a person clicking around the explorer never
sees it). Requests are priced by cost — a cheap read is one token, a proof
three, a `/snapshot` or `/audit` thirty, a paged read more the more it asks for.
A refused request answers **429** with `Retry-After`, which the `dnas` CLI
honours: it waits and retries a refused GET rather than failing part way. The limit covers
reads as well as writes, because the expensive requests here are reads — a paged
`/chain`, a `/snapshot`, a `/stateproof`.

Write bodies are size-bounded before they are parsed, so an enormous POST costs
the sender the upload rather than the node the memory: 64 KiB for the small
control payloads, 400 KB for a transaction and 4 MB for a block. Over the limit
answers **413**. The cap is on the reader rather than on `Content-Length`, so a
request that understates its length is still stopped mid-stream.

`/send` validates the recipient's checksum, auto-selects the next nonce (pass an
explicit `nonce` with a higher `fee` to fee-bump a stuck transaction), and
accepts optional `expiry`/`lock_until` heights and a `memo`.

```sh
curl -s localhost:8080/info
curl -s -H 'Content-Type: application/json' -X POST localhost:8080/send -d '{"to":"dnas...","amount":300000000,"fee":10000000}'

# follow one transaction from submission to confirmation (same endpoint for both)
curl -s localhost:8080/tx/<txhash>

# SPV: fetch a proof and the header it commits to
curl -s localhost:8080/proof/<txhash>
curl -s localhost:8080/header/<index>

# live event stream (blocks / reorgs / mempool txs) as Server-Sent Events
curl -sN localhost:8080/events

# if the node is locked down with DNAS_API_TOKEN, writes need the token
curl -s -H "Authorization: Bearer $DNAS_API_TOKEN" -H 'Content-Type: application/json' -X POST localhost:8080/mine -d '{"on":true}'
```

### The explorer, in use

Every node serves a self-contained web explorer at its API root — just open the
API address in a browser:

```sh
go run ./cmd/dnas node -api 127.0.0.1:8080 -mine   # then visit http://localhost:8080/
```

It shows live chain status (pushed over `/events`, not polled), recent blocks
(click to expand their transactions), the mempool with a fee-rate histogram, the
assets and names the chain holds, address history when `-addrindex` is on, what
this node can and cannot
serve (readiness, hashrate, reorgs, whether it prunes), and the node wallet with
a send form — which, on a node with `DNAS_API_TOKEN`, asks for the token (kept in
the tab's `sessionStorage` only) and stays disabled until it has one. One search box takes whatever identifier you have — a height, a
block hash, a transaction hash or an address — and works out which it is.

It also acts as a **light client**: paste a transaction hash and it fetches the
proof + header and verifies inclusion *in your browser* — folding the merkle
proof and checking the header's proof-of-work with `core` itself, compiled to
WebAssembly (`make wasm`), exactly as an SPV client would.

---

## 16. Clients

Both clients drive the same HTTP API and can launch a local node so mining works
out of the box.

- **TUI** (`tui/`, Go/bubbletea): live dashboard, send, SPV verify, mining
  toggle, a **fee-rate histogram** of the pending queue (from `/mempool/stats`), a
  **transaction watcher** (`w`) that follows one payment from submission to
  confirmation on the same refresh signal as everything else, and — via the
  stateless helpers — multisig address derivation (`x`) and HD wallet
  generate/restore (`h`).
- **GUI** (`gui/`, PyQt6): the same plus a "Wallet tools" panel. Polling runs on
  a background thread and updates the UI via a Qt signal so a slow node never
  freezes the window.

The web explorer and the TUI subscribe to the `/events` SSE stream and refresh
the instant a block or transaction arrives, keeping only a slow poll as a
fallback (for a dropped stream or a node without the endpoint); the GUI polls.

Neither standalone client can import the Go `wallet` package (the TUI is out of
the workspace; the GUI is Python), which is exactly why multisig/HD/HTLC address
derivation is exposed as **stateless API endpoints** — one source of truth for
the crypto — except HD derivation, which needs the seed: for that both run the
local `dnas` binary (`dnas wallet hd`, mnemonic on stdin), so the phrase never
leaves the machine. All of them attach `DNAS_API_TOKEN` to write requests when it is set,
so a locked-down node still works from the same host.

**Self-custodial mode.** Both clients paid through `POST /send`, which asks the
*node* to sign with the *node's* wallet: fine for a private node you own, and
against a shared one it spends somebody else's coin. Given `-key`/`--key` they
sign locally instead — by running `dnas spv wallet -key … send`, not by
implementing the transaction encoding a second and third time.

**Verification goes the same way, and did not used to.** `SPV verify` in both
clients now runs `dnas spv verify` rather than recomputing the header hash
locally. The local versions were wrong — both of them, along with the
explorer's and the demo script's, all four having missed the `Version` field
BIP9 signaling added — so each reported failure for valid proofs (§21). The
asymmetry is the argument: a signer that is wrong produces a transaction a
node rejects and you find out, while a verifier that is wrong tells you a
payment is proven and you do not. What remains local in each client is
cosmetic only, labelled as such: the TUI and the GUI still decode an nBits
target to render a difficulty column, where a drift misdraws a number instead
of asserting that money arrived.

That delegation is the deliberate part. The canonical encoding is what
signatures cover; a hand-written copy of it in a UI is how a client comes to
produce signatures a node rejects, or to verify one incorrectly. This project has
already had exactly that bug, in the GUI's SPV header format, which went unnoticed
because nothing exercised it. The cost is a process launch per payment and a
dependency on the binary; a wallet is not a hot path, and `-spawn` already assumes
the binary is there.

Two details that only show up in practice: the CLI writes its log lines to stderr
and its result to stdout, so the helpers keep the two streams apart (a merged
stream has no reliable last line); and a refusal the CLI handles itself — an
insufficient balance, a rejected transaction — is printed with a *zero* exit
status, so the outcome is read from the output rather than inferred from the exit
code.

### Command-line reference

```sh
dnas spv -api localhost:8080 sync              # verify the header chain (PoW only)
dnas spv -api localhost:8080 verify <txhash>   # prove a payment is included
dnas spv -api localhost:8080 scan    <address> # find/prove non-inclusion of an address (compact filters)
dnas spv -api localhost:8080 balance <address> # prove an address's balance against the state root
dnas spv -api localhost:8080 history <address> # reconstruct a wallet's history (light wallet)

# cross-check against peers (p2p ports): every command asks each peer where its
# chain leaves the API node's and refuses a heavier branch; with two or more,
# scan/history also require them to agree on the filter-header chain before a
# non-match is accepted as proof that an address is absent
dnas spv -api localhost:8080 -peers node-a:3000,node-b:3000 scan <address>
# pin a peer's node identity (its "identity" in /peers): any other key is refused
dnas spv -api localhost:8080 -peers <pubkey>@node-a:3000,node-b:3000 balance <address>
dnas fastsync -api localhost:8080 -peers node-a:3000 <address>
# ...and keep the result: write a store a node can run on
dnas fastsync -api localhost:8080 -db fast/chain.db && dnas node -db fast/chain.db -peers localhost:3000

# a regtest node mines on demand instead of waiting on the block interval
dnas node -regtest -api localhost:8080 &
curl -s -H 'Content-Type: application/json' -X POST localhost:8080/generate -d '{"n":10}'   # mine 10 blocks instantly

dnas wallet pubkey -o alice.json               # print a wallet's public key (to build multisig/HTLC/vault)
dnas htlc new                                  # mint a preimage + its hash for a swap
dnas htlc address -hash H -recipient R -sender S -timeout T
dnas htlc claim  -wallet alice.json -hash H -sender S  -timeout T -preimage P -to <addr>
dnas htlc refund -wallet bob.json   -hash H -recipient R -timeout T           -to <addr>
dnas htlc claim  ... -asset <id>               # an HTLC can hold a native asset too
dnas htlc swap -hash H -asset-owner A -coin-owner B -asset <id> \
     -asset-amount 500 -coin-amount 10 -coin-timeout 100 -asset-timeout 200
                                               # derive BOTH legs of an asset-for-coin swap + print the steps

# fee sponsorship is a two-party flow: the sender signs, the payer counter-signs
dnas sponsor request -key sender.json -to <addr> -amount 1.5 -payer <payer-addr> -o tx.json
dnas sponsor pay -wallet payer.json -in tx.json -submit

# payment channels: many payments off chain, ONE transaction on it
# (the funder must hold the receiver's countersigned refund BEFORE funding —
#  `channel fund` refuses otherwise, because a receiver who vanishes would
#  otherwise keep the capacity forever)
dnas channel open -key alice.json -peer-pubkey BOB_PUB -amount 10 -expire-in 720
dnas channel countersign -in refund-request.json -key bob.json   # receiver
dnas channel arm  -in channel.json -refund signed-refund.json    # funder
dnas channel fund -in channel.json -key alice.json
dnas channel pay  -in channel.json -key alice.json -add 0.5      # repeat, off chain
dnas channel accept -in bob-channel.json -settlement settlement.json
dnas channel close  -in bob-channel.json -key bob.json           # the only on-chain tx

# bidirectional: either party can be paid, so an old state is punishable.
# Each party holds the other's signature on THEIR close; funding is refused
# until that signature is on disk. `channel watch` claims a delayed output
# and punishes a revoked close. `-relative` measures that delay from the
# close's confirmation (needs `csv`). `channel settle` pays both balances
# immediately. `channel tower-export` signs justice claims a watchtower can
# broadcast without holding a spend key.
dnas channel open -bidirectional -key alice.json -peer-pubkey BOB_PUB -amount 5 -peer-amount 5
dnas channel countersign -bidirectional -in channel-offer.json -key bob.json
dnas channel arm -in channel.json -key alice.json -accept channel-accept.json
dnas channel arm -in bob-channel.json -key bob.json -ack channel-arm-ack.json
dnas channel settle -in channel.json -key alice.json -o settle.json
dnas channel settle -in bob-channel.json -key bob.json -accept settle.json

# spending conditions, as scripts rather than hard-coded shapes
dnas script new -type timelock -api localhost:8080 -pubkey PUB -height 1000 -o tl.json
dnas script new -type htlc -secret "the secret" -recipient R -sender S -height 900
dnas script inspect -in tl.json                # disassemble before you fund it
dnas script spend -in tl.json -to <addr> -amount 3 -key alice.json
# the witness is assembled bottom-of-stack first: signatures, then any
# -preimage, then -branch on top. The constructors document the order each
# predicate expects; getting it backwards makes a good signature look like a
# hash mismatch.

# names, resolved with a proof rather than taken on a node's word
dnas name register alice-shop -key alice.json -api localhost:8080
dnas name resolve alice-shop                   # PROVEN against a verified header
dnas name resolve alice-shop -trust            # ...or just ask, if you must
dnas name transfer alice-shop -to <addr> -key alice.json
dnas name list

# a unique token: the supply is 1 and no mint or burn can ever name its id
dnas spv -api URL wallet -key alice.json issue DUCK 1 -file duck.png

# a fresh address per invoice, so two invoices for the same amount differ
dnas invoice new -amount 2.5 -seed merchant-seed.json

# operational checks, with what to do about each
dnas doctor -api localhost:8080

# an address's whole history, for accounting (node needs -addrindex)
dnas tx export -address <addr> -o history.csv

# assets: the issuer can mint more or burn what it holds (needs the assetops upgrade)
dnas spv -api localhost:8080 wallet -key alice.json mint GOLD 0 500
dnas spv -api localhost:8080 wallet -key alice.json burn GOLD 0 100

# addresses have a second, better-checksummed spelling for handing to a person
dnas wallet bech32 <address>

dnas vault address -hot HOT_PUB -cold COLD_PUB -unlock H         # a time-delayed vault
dnas vault spend -wallet cold.json -hot HOT_PUB -unlock H -to <addr>   # cold key: any time
dnas vault spend -wallet hot.json -cold COLD_PUB -unlock H -to <addr>  # hot key: from H on

# spend FROM a multisig account: the spend travels as a file, gaining a signature
# per stop (the file records its network, so the members sign offline)
dnas multisig address -threshold 2 -pubkeys a,b,c
dnas multisig propose -threshold 2 -pubkeys a,b,c -to <addr> -amount all -o spend.json
dnas multisig sign -wallet mine.json -in spend.json     # each member, in turn
dnas multisig inspect -in spend.json                    # who has signed, and what it does
dnas multisig submit -in spend.json

# a 2-of-3 escrow is that with names on the members: buyer + seller normally,
# and the arbiter only to break a tie
dnas escrow new -buyer PK -seller PK -arbiter PK -terms "one bicycle"
dnas escrow release -in escrow.json     # a spend paying the SELLER
dnas escrow refund  -in escrow.json     # a spend paying the BUYER
                                        # then: dnas multisig sign / submit

# timestamp a file on the chain, and prove later that it existed
dnas anchor add    -file report.pdf -key wallet.json
dnas anchor verify -file report.pdf     # re-hashes, then verifies against a PoW chain

# ask to be paid, and verify that you were (SPV, with confirmations)
dnas invoice new   -amount 2.5 -memo "two coffees" -key shop.json
dnas invoice watch -in invoice.json -wait
dnas invoice pay   -in invoice.json -key mine.json
# or pay a pasted URI, with no invoice file in sight
dnas invoice pay   -uri 'dnas:dnas1abc…?amount=2.5&memo=two+coffees' -key mine.json
dnas spv -api localhost:8080 wallet -key mine.json send 'dnas:dnas1abc…?amount=2.5'

# prove you control an address without spending from it (domain-separated, so a
# message signature can never be replayed as a transaction)
dnas wallet sign   -o mine.json -m "I control this address" -out sig.json
dnas wallet verify -in sig.json -address <addr>

# change (or remove) a key file's passphrase; the address must survive, and is checked
DNAS_WALLET_PASSPHRASE=old dnas wallet passphrase -o wallet.json

# back up what a re-sync cannot replace (keys, identity, watch lists — not the chain)
dnas backup save -o bundle.json         # encrypted; DNAS_BACKUP_PASSPHRASE
dnas backup list    -in bundle.json
dnas backup restore -in bundle.json -d ./restored
dnas backup verify  -in bundle.json     # rehearse a restore: open every key, write nothing

# read a transaction before agreeing to it: fee rate, height window, who signed
dnas tx inspect -in spend.json          # or -hash <txhash>
dnas tx verify  -in spend.json          # exits non-zero if it would be refused

# what assets exist, and who holds them (an asset id is a hash: unreadable alone)
dnas assets
dnas assets show <asset-id>

# a payment with a memo and a height window (consensus has always allowed both)
dnas spv wallet -key F -memo "rent" -expire-in 20 -lock-for 1 send <addr> 1.5

# the light wallet keeps private labels and can export a key-free watch list
dnas spv wallet label <address> rent
dnas spv wallet note  <txhash> "invoice 41"
dnas spv wallet export watch.json              # addresses + labels, no keys
dnas spv wallet import watch.json              # on another machine: watch-only

# fee-bump or void a stuck payment (replace-by-fee, same nonce)
dnas spv wallet -key F bump   <txhash> [fee]
dnas spv wallet -key F cancel <txhash> [fee]

# look after a running node
dnas peers                              # connections, in detail
dnas peers bans                         # who is scored, and how close to the limit
dnas peers unban <identity-or-ip>
dnas peers add [<pubkey>@]<host:port>   # dial now, no restart (a pubkey pins it)
dnas peers drop <addr-or-identity>
dnas stats [-window N]                  # hashrate, block timing, fee flow, miners
dnas reorgs                             # chain switches this node has lived through
dnas health                             # exits non-zero when the node is not ready

# inspect, check and move a chain store without a node
dnas db info   -db chain.db -network regtest
dnas db verify -db chain.db -network regtest
dnas db export -db chain.db -o chain.json
dnas db import -db restored.db -in chain.json

# on a testnet/regtest node started with -faucet
dnas faucet -api localhost:8080 -address <addr>
```

### Standalone clients, in use

Beyond the built-in console and web explorer, two standalone clients drive the
same HTTP API (live status, wallet balance, send, SPV verify, a mining toggle,
plus wallet tools to derive a **multisig** address and generate/restore an **HD**
wallet):

- **Terminal UI** (Go / bubbletea) — [`tui/`](../tui/): `cd tui && go build -o dnas-tui . && ./dnas-tui -api localhost:8080` (keys: `[x]` multisig, `[h]` HD wallet, `[w]` watch a transaction to confirmation; it also draws a fee-rate histogram of the mempool)
- **Desktop GUI** (Python / PyQt6) — [`gui/`](../gui/): `python3 gui/dnas_gui.py --api localhost:8080` (see the "Wallet tools" panel)

Both can also launch a local node so mining works out of the box.

Either can spend **your** key instead of the node's:

```sh
./dnas-tui -api localhost:8080 -key mine.json -dnas ./dnas
python3 gui/dnas_gui.py --api localhost:8080 --key mine.json --dnas ./dnas
```

Without `-key` a payment is `POST /send`, which asks the *node* to sign with the
*node's* wallet — fine for a private node you own, and against a shared one it
spends somebody else's coin. With `-key` the transaction is signed locally and
the node only ever receives a signed transaction.

Neither client implements the signing itself: it delegates to the `dnas` binary
(`dnas spv wallet -key … send`). The canonical transaction encoding is
consensus-critical, and a second hand-written copy of it in a UI is how a client
comes to produce signatures a node rejects — this project has had that bug once
already, in the GUI's SPV header format.

---

## 17. Consensus parameters

Mostly in [`core/params.go`](../core/params.go); the rest live next to the code they
govern — the proof-of-work targets and `lwmaWindow` in
[core/target.go](../core/target.go), `MaxTickerLen`/`MaxAssetSupply` in
[core/asset.go](../core/asset.go), `MaxPerSender` in [core/mempool.go](../core/mempool.go),
`DefaultShareFactor` in [core/share.go](../core/share.go), `MinPruneKeep` in
[core/prune.go](../core/prune.go), the address-manager and DNS-seed bounds in
[node/addrman.go](../node/addrman.go) and [node/dnsseed.go](../node/dnsseed.go),
`MaxMultisigKeys` in
[wallet/wallet.go](../wallet/wallet.go), the script bounds in
[core/script.go](../core/script.go), the name bounds in
[core/name.go](../core/name.go), the package bounds in
[core/package.go](../core/package.go), `ProtocolVersion` in
[node/protocol.go](../node/protocol.go), the rate-limit defaults in
[api/ratelimit.go](../api/ratelimit.go), and the network ids in
[core/network.go](../core/network.go). Every node must agree on the consensus ones.

| Parameter             | Value            | Meaning                                   |
|-----------------------|------------------|-------------------------------------------|
| `Coin`                | 100 000 000      | base units per DNAS                       |
| `InitialBlockReward`  | 50 · Coin        | first-epoch coinbase subsidy              |
| `HalvingInterval`     | 210 000          | blocks between reward halvings            |
| `GenesisBits`         | ~2^240 target    | compact PoW target at genesis (nBits)     |
| `PowLimit`            | ~2^244 target    | easiest target (difficulty floor); no hard ceiling — difficulty is unbounded |
| `TargetBlockTime`     | 60 s             | desired spacing (LWMA retarget target). Was 5 s; see `FinalityWindow` |
| `FinalityWindow`       | `MaxReorgDepth` × `TargetBlockTime` = 1 h 40 m | wall-clock divergence the chain can heal from. At the old 5 s it was ~8 min, so any longer partition split the network permanently |
| `MaxTimeOffset`        | 70 min           | bound on how far peers may move this node's clock for timestamp validation ([core/nettime.go](../core/nettime.go)) |
| `lwmaWindow`          | 20               | blocks the LWMA retarget averages over    |
| `ProtocolVersion`     | 2                | P2P wire version (peers below `MinProtocolVersion` = 1 are dropped) |
| network id            | "" / `dnas-testnet` / `dnas-regtest` | bound into genesis, the signing preimage and the handshake (§5.1) |
| `CoinbaseMaturity`    | 3                | blocks before a reward is spendable       |
| `MaxReorgDepth`       | 100              | deepest reorg allowed (finality guard). Raising it drags `MinPruneKeep` with it, which is why the finality window was widened via the block time instead |
| `MaxBlockTxs`         | 1000             | non-coinbase txs per block                |
| `MaxBlockBytes`       | 1 000 000        | total non-coinbase tx bytes per block     |
| `MaxBlockVerifyOps`   | 8000             | worst-case signature verifications per block |
| `MaxTxOutputs`        | 64               | recipients in a multi-recipient transfer  |
| `MaxMemoBytes`        | 256              | per-tx memo cap                           |
| `MaxAddressBytes`     | 90               | per-tx From/To length cap (bounds state-key bloat) |
| `MaxCoinbaseBytes`    | 1024             | serialized coinbase cap (it pays no per-byte fee) |
| `MaxMultisigKeys`     | 16               | N in an M-of-N script (bounds verification cost) |
| `MaxTickerLen`        | 8                | native-asset ticker length cap            |
| `MaxAssetSupply`      | 2^62             | native-asset supply cap (overflow-safe)   |
| `DustThreshold`       | 1000             | min coin transfer once UpgradeDustLimit is active |
| `MaxFutureDrift`      | 120 s            | how far ahead a timestamp may be (regtest: 1 day) |
| `DefaultMinRelayFee`  | 10 /byte         | base of the dynamic fee floor (policy, per byte) |
| `MaxRelayTxBytes`     | 100 000          | largest tx a node will queue/gossip (policy, not consensus) |
| `MaxPerSender`        | 64               | queued txs one address may hold (policy)  |
| `DefaultMempoolSize`  | 5000             | pending txs kept before eviction (policy, `-mempool`) |
| `DefaultMempoolBytes` | 32 MiB           | the pool's **byte** bound; the count alone does not bound memory (policy, §10) |
| `MinPruneKeep`        | `MaxReorgDepth` + 32 = 132 | floor on `-prune`: a node may not drop a body a legal reorg could still need |
| `InitialBaseFee`      | 10 /byte         | EIP-1559 base fee at genesis (consensus, per byte) |
| `MinBaseFee`          | 1 /byte          | base-fee floor (per byte)                 |
| `BaseFeeTargetTxs`    | MaxBlockTxs / 2  | per-block tx count the base fee targets    |
| `BaseFeeTargetBytes`  | MaxBlockBytes / 2 | per-block tx bytes the base fee targets once `bytebasefee` is active |
| `BaseFeeMaxChangeDenominator` | 8        | max base-fee change per block (1/8 = 12.5%) |
| `GenesisTimestamp`    | 1735689600       | fixed genesis time (2025-01-01Z)          |
| `DefaultShareFactor`  | 256              | how many times easier a mining share is than a block (pool accounting, not consensus) |
| `DefaultAddressHistoryLimit` / `MaxAddressHistoryLimit` | 100 / 1000 | paging bounds for the optional address index (policy) |
| `defaultPageLimit` / `maxPageLimit` | 2000 | entries one bulk read returns (policy, [api/api.go](../api/api.go)) |
| `DefaultAPIRate` / `DefaultAPIBurst` | 20 /s / 60 | per-client HTTP token bucket (policy, `-apirate`/`-apiburst`, [api/ratelimit.go](../api/ratelimit.go)) |
| `maxControlBody` / `maxTxBody` / `maxBlockBody` | 64 KiB / 4× `MaxRelayTxBytes` / 4× `MaxBlockBytes` | HTTP request-body ceilings by endpoint class (policy, 413, [api/api.go](../api/api.go)) |
| `DefaultStatsWindow`  | 144              | blocks `/chainstats` covers by default (reporting) |
| `reorgHistoryCapacity` | 64              | reorgs kept in the in-memory ring ([node/reorghist.go](../node/reorghist.go)) |
| `banThreshold`        | 100              | ban score at which a peer is cut off ([node/ban.go](../node/ban.go)) |
| `maxOutboundPerGroup` | 2                | live outbound peers allowed per network group — the outbound eclipse control ([node/addrman.go](../node/addrman.go)) |
| `maxNewEntries` / `maxTriedEntries` | 4096 / 1024 | address-table bounds; gossip is attacker-controlled, so both evict |
| `maxEntriesPerGroup`  | 64               | addresses one network group may occupy in the tables |
| `maxDialFailures` / `maxTriedDialFailures` | 5 / 12 | consecutive failures that retire an address (a `tried` one is kept longer — it worked once) |
| `peerRefillInterval`  | 20 s             | how often the outbound set is topped back up |
| `dnsSeedThreshold`    | 8                | known addresses below which DNS seeds are consulted ([node/dnsseed.go](../node/dnsseed.go)) |
| `maxAddrsPerSeed`     | 32               | addresses one DNS seed may contribute per round |
| `dnsSeedTimeout`      | 10 s             | bound on one round of seed resolution |
| `MaxScriptBytes` / `MaxScriptOps` / `MaxScriptStack` | 1024 B / 256 / 64 | script VM bounds, checked before execution rather than during ([core/script.go](../core/script.go)) |
| `MaxScriptItemBytes` / `MaxScriptWitness` | 520 B / 32 | one stack item, and how many witness items a spender may supply |
| `MaxScriptSigChecks`  | 20               | signature verifications one script may perform; `VerifyOps` charges a script this many twice, its worst case |
| `MinNameLen` / `MaxNameLen` | 3 / 32     | name length bounds ([core/name.go](../core/name.go)) |
| `NameLeasePeriod`     | 100 000          | blocks one registration or renewal lasts |
| `MaxNameLeases`       | 10               | lease periods buyable in one operation |
| `MetadataHashLen`     | 64               | hex length of a non-fungible asset's sha256 commitment ([core/asset.go](../core/asset.go)) |
| `MaxPackageAncestors` / `MaxPackageDescendants` | 25 / 25 | unconfirmed dependants, **over other senders only** (policy, [core/package.go](../core/package.go)) |
| `MaxPackageBytes`     | 101 000          | total size of one dependency package (policy) |
| `DefaultTrieCacheNodes` | 250 000        | retained account-trie nodes (about 2.4 per account in the live trie); a bounded cache that evicts nodes a commit replaced before anything live, so a miss costs a rebuild and never a wrong root (policy, [core/statetrie.go](../core/statetrie.go)) |
| `wireMinBinaryVersion` | 2               | peer protocol version from which binary frames are sent ([node/wire.go](../node/wire.go)) |

---

## 18. Key decisions and trade-offs

| Decision | Why | Trade-off |
|----------|-----|-----------|
| Unbounded PoW difficulty (LWMA, no hard cap) + `NoRetarget` for devnet | Real economic security — rewriting history costs ever-growing work; a devnet still gets instant blocks | Genesis starts easy; security only exists once real hashpower is present |
| Canonical binary consensus encoding (not JSON) | txid/size/signing are reproducible by any implementation, so a second client can't silently fork | The wire transport is a separate encoding (binary records negotiated per peer, JSON still accepted) — two formats besides the consensus one |
| Height-activated consensus upgrades | Rule changes roll out on a coordinated flag-day, not an uncoordinated fork | Heights are operator configuration; a BIP9 miner vote (`versionbits.go`) is the alternative route to setting one |
| Mempool admission checks the sender's confirmed state | Occupying the pool costs real balance, so it cannot be filled for free by an account holding nothing | Unconfirmed incoming coin counts only through bounded package relay (§10); a child cannot arrive before its parent |
| Multi-recipient outputs encoded only when present | The new form costs nothing to add: every existing txid, signature and stored chain stays valid | One transaction shape has two encodings to reason about |
| Verification cost metered per block, and cached across mempool and chain | A block cannot cost more to check than to produce, and a signature is verified once rather than twice | Another consensus limit to agree on; the cache is memory |
| Permissionless by default; `-netkey` opt-in for a private net | Anyone can join — the defining property of a cryptocurrency | The open handshake is anonymous (no MITM authentication); safety rests on many peers + identity + eclipse caps |
| Inbound caps (total + per-IP-group) + per-peer rate limiting | Eclipse/DoS resistance for an open network | Heuristic caps; the address manager groups by /16, not by ASN (§11) |
| Account+nonce, not UTXO | Simpler state & replay logic to read | Coinbase maturity needs a history scan instead of per-coin locks |
| Smaller-tip-hash tie-break | Deterministic → all nodes converge; monotonic → no flapping | Not first-seen; a heavier/smaller-hash block always wins |
| Coinbase maturity by history scan | No new state, reverses on reorg for free | O(maturity) scan per spend check (tiny here) |
| Two-layer fees: consensus base fee + relay-policy floor | Base fee (burned, in-header) is a real fee market; the relay floor tunes what a node queues | Two knobs to understand; the relay floor doesn't affect block validity |
| Base fee committed in the header | Light clients see it; it's covered by PoW; supply drop is verifiable | Changing the header format invalidates old chains (fine for a dev chain) |
| Fees priced per byte; blocks bounded by bytes | Block space is a metered, priced resource; a big tx pays its share; the mempool ranks by fee rate | `Size()` is the canonical encoding's length, not the wire or store form a node actually holds |
| Base fee *congestion signal* is tx-count until `bytebasefee`, then bytes | Byte signal matches what the fee prices; height activation keeps old chains replaying | Two formulas in the code, selected by height; documented in §9 |
| Finality: max-reorg-depth + checkpoints | Settled history can't be rewritten; a fresh/lagging node can't be fed a bogus deep chain | A genuinely longer fork past the depth is also refused (a node stuck offline too long must resync from a trusted store) |
| 256-bit compact target (nBits) + LWMA retarget | Continuous difficulty, smooth per-block retargeting, and fixes the genesis-timestamp collapse | Header change (genesis hash changed); compact encoding is lossy in the low bits |
| Snapshot fast-sync, verified against the state root | Trustless bootstrap without replaying settled history — composes checkpoints + state roots | `dnas fastsync` runs in memory and writes no store (a pruning node's compacted store persists the same shape, §12) |
| Dandelion++ on by default | Transaction-origin privacy | Adds relay latency, bounded by the embargo; a small devnet fluffs within a few hops |
| Light wallet signs locally | A real self-custodial wallet — the key never leaves the client | The next nonce is tracked locally between confirmations |
| Native assets in the account, committed in the state root | Tokens with light-client-provable balances; `omitempty` keeps coin-only state (and genesis) unchanged | Fees are always coin (no per-asset fee market); it's balances, not a scripting/contract system |
| External miner protocol (`getblocktemplate`/`submitblock`) | Mining decoupled from the node — hashpower can live elsewhere | A stale template is rejected; the miner refetches |
| Adversarial sim via an injected transport | Stress reorg/finality/sync/partitions in-process, deterministically | Test-only; a reliable stream transport models latency/partitions, not packet loss |
| State root in the header, over a TRIE | Light clients prove balances AND that an address holds nothing | Another header field, and the trie root is a consensus change from the earlier Merkle fold |
| Regtest = on-demand `/generate`, not fast continuous mining | Deterministic, controlled block production; no runaway chain | A separate mode, with its own genesis and signing preimage (§5.1) as well as its own default netkey |
| Miner throttles empty blocks by one `TargetBlockTime`, overridable per node | An idle network doesn't fill with coinbase-only blocks | It caps how fast an idle chain advances regardless of hashpower, so devnets and tests must lower `EmptyBlockInterval` rather than wait it out |
| Network id bound into genesis, the signing preimage and the handshake | A chain and its signatures belong to exactly one network; cross-network replay and accidental peering become impossible | A third thing every node must be configured with identically; mainnet keeps the empty id so nothing already stored changes |
| Fee sponsorship with no sponsor nonce | An address holding nothing can transact; replay is already prevented by the sender's nonce, and the payer's own in-flight transactions are undisturbed | The pool must track a per-payer total, and a sponsor's affordability is state the sender cannot see |
| Vault as a third hand-rolled script kind | A real new spending condition (delayed hot key, instant cold recovery) today, reusing the multisig/HTLC plumbing | One more special case consensus must carry until a script VM subsumes it; the height rule costs a second verification |
| Address index opt-in, logged to disk | An explorer or wallet on a full node stops re-deriving history from filters | Its size is not bounded by the chain, and RAM still holds an offset per posting (§21) |
| Mempool reconciliation once per peer, after catch-up | A node that was offline learns pending payments instead of waiting for a rebroadcast | Asking before catch-up would reject everything (admission needs confirmed state), so it is one request, not a continuous protocol |
| Shares as pool accounting outside consensus | A pool can pay for hashpower that has not found a block, and the mining path gets exercised far harder | The ledger is unauthenticated and node-local: it is lost on restart and a node operator could fake it |
| Faucet allowed by the network, not by config | No flag, config key or API call can make a real chain give coin away | Testnet coin is free for anyone who can reach the node; the cooldown is a speed bump, not a defence |
| Node identity in its own key file, never the wallet | The identity public key goes to every peer, and an address is a hash of a public key — sharing them publishes the node's wallet address | One more file to keep; an in-process node with no identity still falls back to the wallet (with a warning) |
| Self-connections detected by identity, not address | The same host is reachable under several spellings, so a string comparison cannot see it; identity always can | The alias is only learned by completing a handshake with ourselves once |
| Bulk reads paged, response shape unchanged | A node can no longer be asked to serialize its whole chain into one response, and clients page instead | Callers must page; filter headers are served from the incrementally maintained chain (§12), so a page costs its range |
| Light client keeps its verified headers | A command downloads only what is new instead of the whole chain, which is what "light" was supposed to mean | A cache file per wallet, and a reorg below its tip forces a full rebuild |
| An unmineable transaction is displaced for free | A vault's cold-key rescue cannot be held hostage by a parked hot-key spend at the same nonce | One narrow exception to replace-by-fee that both the pool and its readers must know about |
| Reorg history in a bounded in-memory ring | The one question worth asking after a surprise becomes answerable, without unbounded memory | Lost on restart; it is telemetry, not chain state |
| /health separate from /info, exiting non-zero in the CLI | A supervisor can tell "running" from "usable"; /info answers 200 while syncing, un-peered or stale | Another endpoint, and a readiness policy (stale-tip window) that is a judgement call |
| Log levels + optional JSON, wrapping the stdlib logger | A node's output can be quietened, turned up, or counted | Two output formats to keep readable; call sites carry key/value fields |
| Checksums client-side until `checkedaddresses` activates | Avoids a consensus validation cascade on an existing chain; the upgrade makes it a rule at an agreed height | Below the activation height a malicious client can still burn its own coins |
| SLIP-0010 HD derivation | A mnemonic written down here restores in a standard wallet, which is what made a fresh address per invoice worth exporting | The pre-SLIP-0010 scheme still has to be derivable (`DeriveLegacy`) for keys made before the change |
| TUI as its own module | Keeps external deps' `go.sum` off the internal v0.0.0 modules | It cannot import `core` or `wallet` at all — a workspace `use ../core` still resolves `wallet` through the proxy, because the module path looks like a sub-module and Go wants a `wallet/v0.0.0` tag. Multisig/HD go through API helpers, and verification and signing shell out to the binary |
| Static (CGO-free) binaries | One binary runs on any matching kernel | lintian flags "statically-linked" (acknowledged via an overrides file) |
| HTLC as a script-bound address (not a new UTXO type) | Reuses the multisig pattern; account model unchanged | The claim/refund timeout is enforced at apply-time, not in signature checks |
| Compact filters committed in the header, behind an upgrade | Non-inclusion backed by proof of work instead of by the honesty of whoever answered | It forced the filter to be re-keyed off `PrevHash`+`MerkleRoot`: a filter keyed by its own block hash cannot be committed inside that hash. Below the activation height the old keying and the old trust assumption stand |
| Both new header commitments gated inside the preimage, not bolted on | `filtercommit` and `historyroot` add a field to the proof-of-work preimage only from their activation height, so **genesis and every block below it hash exactly as before** — the first header change here that did not move genesis | Two nodes that disagree about the activation height disagree about block hashes, which is a louder failure than a soft-forked rule |
| A script VM alongside the hand-rolled shapes, not replacing them | Spending conditions become a language without invalidating any funded multisig, HTLC or vault | A chain with `script` active has two ways to express a vault; retiring the old ones is a migration nobody has needed |
| Names in the account map under a NUL-prefixed key | They are committed by the state root for free, so a resolution is provable and an unclaimed name is provably absent | The key space has to be kept apart from addresses in two independent ways (a reserved prefix AND a separate trie domain tag), and `CheckTxSanity` must reject addresses that look like one |
| A non-fungible asset id derived under its own domain tag | Supply-one immutability is proven by construction: a mint cannot reproduce the id, so no registry lookup and no committed per-asset state is needed | An NFT and a fungible asset with the same issuer, ticker and nonce are different ids, which is correct and still surprising |
| Package limits count foreign ancestors only | A sender's own nonce run is already bounded by `MaxPerSender`; counting it would silently lower that from 64 to 25 | Two different notions of "ancestor" in one file — the pricing set includes a sender's own run, the limit set does not |
| SSE for the event stream, not WebSockets | One-directional, plain HTTP, zero deps, native `EventSource` | No client→server messaging over it (not needed) |
| API auth as relay-style policy (token on writes only) | Locks spending/mining without breaking public reads or the explorer | Not per-user auth; a shared bearer token, reads unauthenticated |
| Soft state persisted, chain authoritative | Warm restart (bans/peers/mempool survive) without trusting them | A hard kill can lose the latest soft state (re-synced from peers) |
| Mempool and orphan pool bounded in BYTES as well as in count | A count limit is not a memory limit: 5000 relay-size transactions is ~500 MB of valid, unevictable state for about one block reward | Two budgets to reason about, and a big arrival may displace several small ones |
| Pruning drops bodies but keeps the filter-header chain | A node's resident size stops tracking the chain, and it can still serve light clients the part it holds | It cannot serve old bodies, proofs or filters, and says so with 410 rather than 404 |
| A body-less block serves NO filter | An empty filter is a proof of absence; serving one would tell a light client its address is provably not in a block the node cannot read | Filter lists are sparse on a pruning node, and clients must read the range they were actually given |
| `MinPruneKeep` above `MaxReorgDepth` | A reorg replays the bodies it disconnects, so pruning into that range would leave a node unable to follow the chain | An operator's smaller `-prune` is silently raised (and logged) rather than honoured |
| Message signing domain-separated from transaction signing | "Sign this to prove it's you" cannot be answered with a valid transfer | One more preimage format to keep straight, and the two must never converge |
| Multisig/escrow spends travel as a file carrying their network | Members sign offline, which is the point of multisig, and a signature commits to one chain | A new file format per flow, versioned, that has to be refused rather than guessed at when unknown |
| Webhooks never block the node | A shop's web server being down cannot slow block processing | Delivery is at-most-once: a receiver far enough behind loses events |
| API rate limit keyed on IP, ignoring `X-Forwarded-For` | A client-set header would hand out a fresh bucket per request, making the limiter an allocator for the attacker | A node behind a real proxy must limit at the proxy |
| The TUI and GUI delegate signing to the `dnas` binary | One copy of the consensus-critical encoding; this project has already shipped a client whose hand-written copy had silently rotted | A process launch per payment, and the binary must be present |
| The console reads the node in process, not over HTTP | It works on a node whose API is unreachable, which is when it is most wanted | It duplicates the API's shape, and `-console` exists only so a script can drive it |

---

## 19. Testing

- **Unit tests** in every module, run under `-race`; the standing rule is that
  each feature lands with a focused test.
- **Native Go fuzzers** (`core/fuzz_test.go`, `wallet/fuzz_test.go`) over
  transaction/header/Merkle/amount decoding and address/mnemonic validation.
- **In-process integration tests** (`node/integration_test.go`) spin up multiple
  nodes on ephemeral ports and assert sync/discovery/convergence. They run the real
  miner, so they shorten `EmptyBlockInterval`: at the production default (one
  60 s `TargetBlockTime`), three blocks cost three minutes of waiting before any hashing, which under `-race` on a loaded CI
  runner ate the entire deadline. `node/lifecycle_test.go` covers the other half of
  that story — that `Shutdown` really stops the node's loops, so nodes left behind
  by a finished test can't slow down or interfere with the next one.
- **Adversarial network simulation** (`node/simnet_test.go`) wires nodes through a
  switchboard (injected via `Node.dialFn`/`listenFn`) that adds latency and can
  partition links on demand, then asserts that a network which forks under a
  partition re-converges on the most-work chain after healing — stressing reorg,
  fork choice and sync under conditions the plain integration tests don't reach.
- **Delegation tests for the clients.** The TUI and GUI sign by running the
  `dnas` binary (§16), so their tests stand a shell script in for it and check the
  two things that can actually be wrong: the arguments passed, and that the
  outcome is read from stdout rather than assumed from the exit code. Each script
  writes its log line AFTER the result, which is precisely what a merged
  stdout+stderr stream cannot survive.
- **GUI tests** (`gui/test_dnas_gui.py`) run headless (`QT_QPA_PLATFORM=offscreen`)
  against a stub HTTP server. The client once carried its *own* crypto
  (`header_string`, `meets_target`), which fell out of step silently when the
  chain moved to an nBits target and a state root, and again when BIP9 added
  `Version`; verification is now delegated to the `dnas` binary, and the tests
  check the arguments it is called with and that the result is read from stdout
  (see the guard below).
- **Black-box end-to-end suite** (`e2e/`, behind the `e2e` build tag) starts the
  shipped `dnas` binary and drives it over HTTP and the CLI, importing no DNAS
  package. Everything above tests the code; this tests the *product* — wire
  formats, CLI output, startup flags, persistence across a restart — so it fails
  on breaks the unit tests cannot see. Each node gets a kernel-assigned port and
  its own temp directory, and runs in regtest so blocks are mined on demand
  (deterministic heights, no race with a miner). `make e2e-docker` runs the same
  suite hermetically — both binaries compiled at image build time from pinned,
  digest-locked base images with `GOPROXY=off`, then run with `--network none`
  on a read-only root as a non-root user — which is how CI runs it. The host
  supplies Docker and nothing else, and a red run can only be the source.
- **End-to-end demo** (`scripts/demo.sh`) runs a three-node network exercising
  auth, discovery, a converging transfer, expiry, the fee floor, multisig, HD,
  and SPV. `scripts/htlc-demo.sh` settles both HTLC branches, and
  `scripts/swap-demo.sh` settles a whole asset-for-coin atomic swap (both legs
  funded, the preimage published by one claim and used by the other).
- **What unit tests structurally cannot catch.** Everything above runs in one
  process on one network, so the class of bug where a *client* and a *node*
  disagree is invisible to it: the network id is part of a transaction's hash and
  its signing preimage (§5.1), so a client on the wrong network produces
  signatures and merkle roots the node rejects, and every in-process test agrees
  with itself. Every bug of that shape found so far — an external miner
  recomputing merkle roots on the wrong network, the faucet pricing its fee below
  the node's own relay floor, and a multisig member signing offline on whatever
  network their CLI defaulted to — was caught by running a real node and the real
  CLI against it. That is what `e2e/` is for, and why it is worth its runtime.
  The same round found two more that only a live run shows: `/account` served no
  formatted balance, so the explorer's address search rendered "balance
  undefined"; and a CLI flag written *after* a positional argument
  (`dnas assets show ID -api URL`) silently queried the default node, because
  Go's flag parser stops at the first positional.
- **What regtest could not deliver.** Block timestamps advance a second per
  block and `MaxFutureDrift` was 120 seconds there too, so a single `/generate`
  call stopped around 120 blocks in — a node refused its own block as too far in
  the future. Tests needing a deeper chain (pruning's 132-body floor) had to live
  in the unit suites. Regtest now allows a day of drift, and `e2e/` mines past
  the prune window and a 300-block chain directly.

- **Performance benchmarks with a recorded baseline**
  ([core/bench_test.go](../core/bench_test.go), [scripts/bench.sh](../scripts/bench.sh)).
  There were already a few benchmarks here, but nothing ever compared two runs,
  so a regression could only be caught by someone who happened to remember the
  old number — which is how a state root that cost a full fold over the whole
  ledger survived for months. Correctness tests use tiny chains, so a term that
  grows with the LEDGER never shows up in one; the benchmarks are therefore
  parameterised by ledger size, so a cost scaling with the wrong thing appears
  as a shape rather than a number. `make bench-check` fails past a loose
  threshold — loose because this runs on developer machines, where the signal
  worth catching is "several times slower", not "ten percent slower".
- **A guard against the client verifiers growing back.** `gui/test_dnas_gui.py`
  asserts that `header_string`, `meets_target` and `sha` are *absent* from the
  module. A comment saying "do not re-implement this" did not work — the file
  carried one, describing the first time it had drifted, while it was drifting
  again.

`make test` runs the Go suites plus the GUI tests (skipped if PyQt6 is absent);
`make test-race` runs the Go suites under the race detector; `make e2e` /
`make e2e-docker` run the end-to-end suite, which the tagged build keeps out of
the default runs; `make bench` / `make bench-check` measure and compare.

### Demo scripts

`./scripts/demo.sh` builds the binary and starts a three-node network to show,
end to end:

- **auth/encryption** — a node started with the wrong `-netkey` is rejected;
- **discovery** — node 3 is seeded with node 1 only, yet finds node 2 by gossip;
- **consensus** — three racing miners produce equal-work forks that the
  deterministic tie-break resolves; a signed transfer confirms on every node and
  heights/work converge;
- **expiry** — a transaction whose expiry is in the past is refused;
- **fee floor / wallet tools** — the current dynamic minimum relay fee, plus a
  derived 2-of-3 multisig address and a freshly generated BIP39 HD wallet;
- **SPV** — the light client (`dnas spv verify`) fetches a header + merkle proof
  and verifies the transfer's inclusion (header PoW + proof fold).

`./scripts/htlc-demo.sh` is a focused companion demo: on a single mining node it
funds two hash-time-locked contracts and settles one via the **claim** (preimage)
branch and the other via the **refund** (timeout) branch.

`./scripts/swap-demo.sh` goes one step further and settles a whole **asset-for-coin
atomic swap**: Alice issues a token and wants coin, Bob has coin and wants the
token, `dnas htlc swap` derives both legs, and the trade completes with no escrow
— Alice's claim publishes the preimage on-chain, which is what lets Bob take the
asset.

(Edit the `190xx`/`191xx` ports at the top of each script if they are taken.)

---

## 19b. Logging and operability

Everything a node had to say went through `log.Printf` at one volume: every
accepted block, every peer connect and disconnect, with no way to quieten a busy
node or turn up detail on one problem. On a chain then producing a block every
five seconds that was a log nobody reads, which is the same as no log at all.

`node/logging.go` adds levels (`error`, `warn`, `info`, `debug`; `-loglevel`) and
an optional machine-readable form (`-logjson`), one JSON object per line with the
fields already separated — `accepted block 41 0000abc…` is fine for a human and
useless to anything that wants to count blocks per hour. It wraps the standard
logger rather than replacing it, so any remaining `log.Printf` still lands at
info. Misbehaviour is WARN (a rejected peer, a dropped transaction, a discarded
block), an unbuildable candidate is ERROR, and the rest is INFO.

`-printconfig` answers the other operability question: a node's settings come
from a JSON file and the command line, and several are then adjusted by the code
(`-regtest` rewrites the network, a network supplies a default netkey, an unset
`-nodekey` resolves to a path beside the chain, a `-prune` below the floor is
raised, zero means "default"). The effective configuration is therefore not
readable off either input, so the node can print the merged, resolved result and
exit without touching the chain.

**The console** (`cmd/dnas/repl.go`) is the third. A node started in a terminal
drops into a prompt, and it is the only way to look at a node whose HTTP API is
unreachable — which is exactly when somebody most wants to look. It had six
commands (send, balance, address, info, peers, mempool) while the node grew a
couple of dozen surfaces around it, so it now covers the same ground the API does,
read directly out of the node in process: no HTTP, no token, no listener. Its
commands are a table rather than a switch, so `help` cannot drift from what
exists; `-console` forces the prompt on when stdin is a pipe, which is what makes
it drivable by a script and testable at all.

---

## 20. Build and release

- **[Makefile](../Makefile)** is the entry point: `build`, `wasm`, `test`,
  `test-race`, `test-upgrades`, `bench`, `vet`, `fmt`, `dist`, `deb`, `rpm`,
  `install`, `demo`.
- **`make wasm`** compiles [cmd/wasmverify](../cmd/wasmverify) for `js/wasm` into
  `api/wasmdist/`, alongside the `wasm_exec.js` shim copied from the toolchain
  that built it (the two must match). Both are gitignored build artifacts; the
  directory is embedded with `//go:embed all:wasmdist` so a plain `go build`
  still works without them, and `build` depends on `wasm` so a locally built
  binary serves a working explorer. `dist`, `deb`, `rpm` and `scripts/build.sh`
  do NOT run it, so release tarballs and packages are built without the bundle
  and their explorer reports the verifier as unavailable (`/info.verifier` is
  false) until `make wasm` is run first.
- **`scripts/build.sh`** cross-compiles static binaries (`CGO_ENABLED=0`,
  `-trimpath`) for `linux/amd64` + `linux/arm64` and tarballs them.
- **Releases are reproducible**, and that is checked rather than asserted:
  `make verify-reproducible` builds the whole release twice, into two
  *different* directories, and compares every artifact. Two directories is the
  point — the build path is the usual thing that leaks into a binary, and a
  check that built twice in one place would not catch it. Getting there needed
  `-buildid=` cleared (Go derives it from inputs that include toolchain paths),
  every file in the tarball given the same mtime from `SOURCE_DATE_EPOCH`
  (defaulting to the commit date, which is a property of the source and
  therefore the same for everyone), sorted tar entries with numeric owners, and
  `gzip -n`. Without reproducibility a published checksum attests only to
  whatever the release machine happened to produce, which is exactly the thing
  a reader cannot check.
- **`SHA256SUMS`** covers every artifact, so one signature covers the release.
  It is signed when `DNAS_SIGN_KEY` names a GPG key and the build says
  **UNSIGNED** out loud when it does not — a checksum file anyone can rewrite
  proves nothing about who built it.
- **`scripts/build-deb.sh`** builds lintian-clean `.deb` packages (amd64/arm64)
  with `dpkg-deb --root-owner-group`.
- The build **version is stamped** via `-ldflags "-X main.version=…"` and
  reported by `dnas version`. The release number lives in the
  [VERSION](../VERSION) file and `scripts/version.sh` turns it into what a build
  stamps. It used to come from `git describe`, which cannot answer in the two
  places it most needs to: the e2e container has no `.git` (`.dockerignore`
  drops it) and neither does a source tarball, so both silently fell back to a
  hard-coded `0.1.0` or reported `dev`. Now the file is the source of truth and
  git only adds the detail it alone knows — which commit, and whether the tree
  is dirty: `0.5.0`, `0.5.0+g1a2b3c4`, `0.5.0+g1a2b3c4.dirty`. `VERSION=1.2.3`
  in the environment overrides the lot, and [CHANGELOG.md](../CHANGELOG.md) records
  what each release contains (a test fails if the two disagree).
- **CI** ([`.github/workflows/ci.yml`](../.github/workflows/ci.yml)) runs two jobs on
  every push and pull request: a gofmt check plus `make vet`, `make build`,
  `make test-race` and `make test-upgrades` (the suites again with every
  consensus upgrade active), and — in parallel — the containerized black-box suite via
  `make e2e-docker` (§19). On a version tag (`v*`), and only if both pass, a
  release job runs `make dist` + `make deb` and uploads the tarballs and `.deb`s
  as build artifacts. Note the trigger is `v*`: the existing `0.2` tag has no
  `v` prefix and therefore never produced one.

See [scripts/README.md](../scripts/README.md) for the script details.

### Make targets, CI and packaging

The quickest path is the **Makefile**:

```sh
make build          # compile the wasm bundle + dnas + dnas-tui into bin/
                    # (needs Go 1.27+, the version every go.mod pins)
make wasm           # just the browser verification bundle (api/wasmdist/)
make test           # go tests (all modules + tui) + the GUI tests
make test-race      # the same under the race detector
make bench          # performance benchmarks for the consensus hot paths
make bench-check    # fail if one regressed past the recorded baseline
make bench-update   # re-record the baseline (do this deliberately)
make e2e            # black-box end-to-end suite: drives the real binary (see e2e/)
make e2e-docker     # the same suite, hermetically, in a container (needs only Docker)
make dist           # cross-compiled release tarballs (linux/amd64 + arm64) → dist/
make deb            # .deb packages (amd64 + arm64) → dist/
make verify-reproducible   # build the release twice and check the artifacts match
make fuzz           # run every fuzz target for FUZZTIME each (default 30s; FUZZTIME=10s for a smoke run)
make lint           # golangci-lint across every Go module (config: .golangci.yml)
make vulncheck      # govulncheck per module (known vulnerabilities reachable from the code)
make install        # install dnas + dnas-tui to /usr/local/bin (PREFIX overridable)
make help           # list all targets
```

Override the stamped version or targets, e.g. `make deb VERSION=1.2.3`,
`make dist PLATFORMS="linux/amd64"`, `make deb ARCHES="arm64"`.

Under the hood (the root is not a module, so build/test through the workspace
with directory paths — a bare `./...` from the root won't match the sub-modules):

```sh
# everything
go build ./api/... ./cmd/... ./core/... ./node/... ./wallet/...
go test  -race ./api/... ./cmd/... ./core/... ./node/... ./wallet/...

# the TUI client is its own module (external deps); build/test from its dir
( cd tui && go test ./... )

# just the binary
go build -o dnas ./cmd/dnas
```

#### What CI runs

[.github/workflows/ci.yml](../.github/workflows/ci.yml), on every push and pull
request: gofmt, `make vet`, `make build`, `make test-race`, `make test-upgrades`,
`make lint` + `make vulncheck`, `make bench-check` (with a looser 4x threshold
for a shared runner), `make verify-reproducible`, the GUI tests under PyQt6 with
`QT_QPA_PLATFORM=offscreen`, and `make e2e-docker`. A tag additionally builds the
release artifacts once all of those pass.
[.github/workflows/fuzz.yml](../.github/workflows/fuzz.yml) fuzzes every target
nightly (2 minutes each; dispatch it by hand for a longer budget) and uploads any
crashing input. Every action is pinned by commit SHA, and Dependabot
([.github/dependabot.yml](../.github/dependabot.yml)) proposes the bumps for the
actions, every Go module and the GUI's CI requirement.

#### Cross-compiling & Debian packages

`scripts/build.sh` cross-compiles static (CGO-free) binaries and bundles each
target as a tarball; `scripts/build-deb.sh` produces `.deb` packages. Both honor
`VERSION`, and select targets via `PLATFORMS` / `ARCHES`:

```sh
PLATFORMS="linux/amd64 linux/arm64" ./scripts/build.sh
ARCHES="amd64 arm64"                ./scripts/build-deb.sh

# pin the stamped version instead of deriving it
VERSION=1.2.3 ./scripts/build.sh
```

**Versioning.** The release number is in the [VERSION](../VERSION) file and
`scripts/version.sh` turns it into what a build stamps — the bare number on a
clean tree at the release commit, otherwise with the commit and dirty state
appended (`0.5.0+g1a2b3c4.dirty`). Keeping it in the tree rather than in a git
tag means the version survives where git does not: the e2e container excludes
`.git`, and so does a source tarball. `make version` prints it, `dnas version`
reports what a binary was stamped with, and [CHANGELOG.md](../CHANGELOG.md) says
what each release contains.

A package installs `dnas`, `dnas-tui`, and a `dnas-gui` launcher (plus the PyQt
script and docs); it `Recommends` `python3` + `python3-pyqt6` for the desktop
client. `dnas version` prints the stamped build version.

---

## 21. Known limitations

- The network is open/permissionless with eclipse caps on both directions now —
  inbound (total + per-IP-group) and outbound (a tried/new address manager with a
  per-group cap on live connections, §11) — plus per-peer rate limiting. But
  identities and IPs are still cheap and the diversity signal is a **/16 prefix
  rather than an ASN**, so an attacker with addresses across enough distinct
  ranges still wins: this raises the cost of an eclipse, it does not settle it.
  There is no proof-of-work/stake peer gating. The open handshake is anonymous —
  it has no MITM authentication unless the operator pins a peer's identity
  (`<pubkey>@host:port`); otherwise safety rests on connecting to many peers. Bans
  persist across a graceful restart but a hard kill can lose them (re-learned
  from peers). Bans now disconnect, decay and expire (24 h), the table is capped
  at 4096 entries, and IPv6 is keyed by /64 — so a ban is a speed bump for a
  determined attacker with many /64s or keys, not a wall. The per-peer upload
  budget and send queue bound what one peer can cost, not what many can. The
  one-session-per-identity rule and the inbound `connectedTo` check trust the
  remote IP the transport reports, which on a NATed or proxied host is the
  proxy's.
- Address gossip (v3 `Addrs`) carries a timestamp and capabilities that are
  the gossiping peer's word; they are screened for age, future dates and
  "serves blocks", but a peer can still advertise a fresh timestamp on an
  address that does not exist. That costs the victim at most one dial loop
  (bounded by `dialTimeout` and `maxDialLoopFailures`), and `tried` addresses
  are preferred over anything gossiped.
- Consensus is defined by a canonical binary encoding (portable across
  implementations), but there is still only ONE implementation — no second client
  has verified the spec. A language-neutral corpus of golden consensus vectors
  ([core/testdata/consensus_vectors.json](../core/testdata/consensus_vectors.json),
  checked by [core/vectors_test.go](../core/vectors_test.go)) is what one would be
  tested against; so far only this client has been.
- Recipient checksums are consensus-enforced once the `checkedaddresses` upgrade
  activates; below that height they are a client-side convention, so a buggy
  client could burn coin to a typo.
- API auth is a single shared bearer token on write endpoints, not per-user
  authentication; reads are unauthenticated.
- Locator sync transfers only the divergent suffix, by range; there is no
  whole-chain exchange. A competing suffix still losing after `maxForkBlocks`
  (8 batches) is dropped rather than followed. Reorgs deeper than `MaxReorgDepth`, or
  crossing a checkpoint, are refused (finality) — a node offline past that depth
  must resync from a trusted store rather than over the wire.
- The fee market is a burned, **per-byte** EIP-1559 base fee (consensus) plus
  rate-based eviction, replace-by-fee, and a per-byte relay-policy floor; its
  congestion signal is transaction count until the `bytebasefee` upgrade
  activates, and transaction bytes from then on (§9).
- Mempool admission counts a sender's **confirmed** balance plus what the pool
  is already paying it, so a recipient can spend coin that is still unconfirmed
  (§10, [core/package.go](../core/package.go)). The dependency is bounded by
  ancestor, descendant and package-byte limits, which is what keeps it from
  being a way to fill the pool with work that can never be mined. A parent is
  priced by the best package it heads, so a child's fee can unstick it.

  It is not free. Pricing every queued transaction by the best package it heads
  costs a pass over the pool per block template: `BenchmarkSelect` on a
  2,000-transaction pool went from ~28ms to ~35ms, after caching transaction
  sizes (each `Size()` is a full canonical re-encode, and the naive version
  read one per package member, which cost nearly 2x rather than 1.25x). At a
  60-second block time that is not a problem; on a much larger pool it would
  want per-sender suffix sums instead of a set per transaction.

  Two honest limits. The ancestor and descendant counts apply to OTHER senders
  only — a sender's own nonce run is already bounded by `MaxPerSender`, and
  counting it would silently lower that from 64 to 25. And there is no package
  SUBMISSION: a parent and child arrive separately and the parent must arrive
  first, because accepting an orphan child and holding it for a parent that may
  never come is a different feature with its own denial-of-service surface. Chained spends still work within a *single
  sender's* nonce run, and for a recipient whose funds have confirmed.
- Transactions are announced by hash and pulled (`MsgTxInv`/`MsgGetTx`/`MsgTxs`,
  gated on the `txinv` capability), so a body crosses each link once rather than
  once per peer; a peer that does not advertise the capability still receives the
  full push. Blocks are relayed compactly (`MsgCmpctBlock`, §11): a header plus
  8-byte short ids that a peer resolves against its own mempool, asking only for
  what it lacks. The short ids are keyed by the block hash, and a reconstruction
  that does not reproduce the committed merkle root falls back to a full fetch —
  so a collision costs a round trip, never a wrong chain.
- Merkle SPV proves inclusion trustlessly. Compact filters add non-inclusion,
  and from `UpgradeFilterCommit` that is backed by the chain's work rather than
  by the honest-node/multi-peer assumption: the filter's header is a field in
  the proof-of-work preimage. The two halves of that change are inseparable — a
  BIP158 filter is keyed by the hash of the block it describes, so the filter's
  commitment cannot also live inside that hash. Above the activation height the
  key is derived from `PrevHash` and `MerkleRoot` instead, which are fixed
  before the nonce search. Below it, filters are keyed and trusted as before.
  State proofs prove account membership AND absence against the header's trie
  state root ([core/trie.go](../core/trie.go), [core/state.go](../core/state.go)), so
  "this address holds nothing" is verifiable rather than taken on a node's word:
  a key's position in the trie is fixed by the key, so arriving at an empty slot
  is itself the proof. The root is now computed INCREMENTALLY against a
  retained node store ([core/statetrie.go](../core/statetrie.go)): an update
  rewrites only the path from the accounts a block touched, so committing a
  block and serving a state proof both cost the block rather than the ledger
  (at 10,000 accounts, 157ms to 19µs and 157ms to 5µs respectively). The store
  is a bounded cache and a miss falls back to the full rebuild, so correctness
  never depends on it being warm. The ledger is a resident map by default;
  `-diskstate` ([core/diskstate.go](../core/diskstate.go)) moves committed accounts
  to a sorted file with an overlay of unflushed writes, at the cost of
  replaying the block log on every start (ROADMAP §1).
- A coinbase transaction commits only its recipient and amount **until
  `UpgradeUniqueCoinbase` activates**, so before that height two blocks paying
  the same miner the same subsidy share a **txid** (Bitcoin's pre-BIP34 problem)
  and lookups resolve a duplicated coinbase to its first occurrence (§6). From
  the activation height the coinbase carries the block's height in its `Nonce`,
  which makes every coinbase distinct. The upgrade may be scheduled by hand or
  put to a BIP9 miner vote (`-deployments`, [core/versionbits.go](../core/versionbits.go)).
- Supply conservation is a consensus RULE, not only a report: applying a block
  must change the coin held by accounts by exactly its subsidy minus the base fee
  its transactions burned, and must change each asset's total only by what that
  block issued, minted or burned ([core/conservation.go](../core/conservation.go)).
  The per-block identity sums to the chain-wide `minted − burned == circulating`
  that §9 reports, so a block that would inflate or destroy coin is rejected
  rather than noticed afterwards.
- HTLC refund timing and coinbase maturity are enforced at block application, not
  in signature verification. Proof of work is a continuous
  256-bit target (nBits) retargeted by an LWMA with **no hard difficulty cap**, so
  on a real network difficulty tracks hashpower without bound; only a devnet /
  regtest (`NoRetarget`) holds it at the easy genesis floor for instant blocks.
- The retarget can be pushed toward EASIER by backdated timestamps. It clamps
  each per-block solve time to `[1, 6·TargetBlockTime]`, so a block stamped in
  the past (median-time-past allows roughly five blocks back) counts as one
  second rather than as a negative interval, while the next honestly-stamped
  block counts the whole jump back to real time. The two do not cancel: every
  backdated block leaves phantom solve time in the window, and a minority of
  miners stamping `MTP+1` makes blocks look slower than they are and lowers
  difficulty for everyone — faster emission, less work per unit time, and no
  miner is worse off for it, so nothing discourages it. The standard fix
  (measure each solve time from the running maximum timestamp in the window,
  as later LWMA revisions do) changes `expectedBits` and therefore needs a
  height-activated upgrade; it is not scheduled.
- Snapshot fast-sync bootstraps trustlessly (state verified against the header
  state root, anchored by a checkpoint) and, with `-db`, writes the result to a
  store a node opens directly (§14). It still cannot persist the filter-header
  chain below the snapshot, and a fast-synced node cannot fold the filter
  commitments of bodies it never saw, so it reports `filter_base` above its
  snapshot and answers 410 below it: it can validate the chain it has, and it
  cannot serve a light client the old part of it. The checks fast-sync runs
  against peers (`-peers`) are made once, at bootstrap, and are not repeated by
  the node that later runs on the store.
- `-prune` now bounds a node's disk as well as its memory: the log is compacted
  to match the pruned chain and a verified state snapshot is written beside it to
  restart from (§12). Two honest limits remain. Pruned heights keep a header-only
  record — the headers are load-bearing for linkage, MTP and the retarget — so
  the saving is the transaction bodies, which on a chain of empty blocks is close
  to nothing. And a pruned store is no longer fully re-verifiable: `dnas db
  verify` replays the bodies it still has and takes everything below the cutoff
  on the snapshot's authority, which it says rather than glosses. The bodies it
  drops still take their inclusion proofs and compact filters with them (410,
  `body_height`).
- Webhook delivery is at-most-once behind a bounded queue per URL: a receiver
  far enough behind loses events rather than the node growing a backlog for it.
  A service that must not miss a payment should reconcile against `/chain` or
  `/address/{addr}/history`. Signing is optional and off by default; an
  unsigned webhook cannot be told apart from anyone else POSTing to the
  receiver.
- The Stratum server frames jobs Stratum-style but the job is a DNAS candidate
  block, not `coinb1`/`coinb2` plus a merkle branch, so off-the-shelf Bitcoin
  mining software cannot use it (real Stratum v1 framing is deferred; ROADMAP).
- The API rate limit keys on the client IP and ignores `X-Forwarded-For` on
  purpose (a client-set header would hand out a fresh bucket per request), so a
  node behind a real proxy needs the limit at the proxy. It is also per-process:
  nothing is shared between two nodes behind one address. Request *bodies* are
  bounded (413 past 64 KiB / 400 KB / 4 MB by endpoint class, §15). On the P2P
  side each message type has its own cap ([node/framecap.go](../node/framecap.go)):
  the binary format puts the type first, so a short peek identifies it and the
  frame is refused before its body is allocated; the JSON format keeps the
  64 MiB `maxFrame` ceiling for the allocation and is checked against the
  per-type cap once decoded.
- An invoice is matched by (address, amount, height ≥ its own), so two invoices
  for the same amount at the same address cannot be told apart. The fix is a
  fresh address per invoice: `dnas invoice new -seed FILE` derives the next
  SLIP-0010 address from a seed file ([cmd/dnas/invoiceaddr.go](../cmd/dnas/invoiceaddr.go)),
  so each invoice gets its own. An invoice made without `-seed` still pays the
  shared address and has the old ambiguity.
- A message signature is domain-separated from a transaction signature, so
  neither can be replayed as the other — but it proves only control of a key at
  the moment it was made. There is no revocation and no expiry on one.
- No client re-implements a consensus rule, and this is the strongest statement
  in this document because it was bought with a real defect. There were four
  hand-written SPV verifiers outside `core` — the explorer's JavaScript, the
  TUI's Go, the PyQt GUI's Python and `scripts/demo.sh`'s Python — and every
  one of them computed a header preimage starting at `index`, having never been
  given the `Version` field that BIP9 signaling added. All four were hashing
  something that was never a header, and all four reported failure for valid
  proofs. The GUI's test built its fixture from the GUI's own hashing, so the
  two agreed with each other and both disagreed with the chain.

  They are gone. The explorer loads `core` compiled to WebAssembly
  ([cmd/wasmverify](../cmd/wasmverify), served at `/wasm/`) and there is
  deliberately NO JavaScript fallback — a page that says its verifier is
  unavailable is strictly better than one quietly running a second
  implementation. The TUI, the GUI and the demo script delegate to the `dnas`
  binary, which is what the TUI and GUI already did for signing. The cost is a
  process launch per operation, a dependency on the binary being present, and
  `make wasm` in the build. The alternative cost was a verifier that said
  "PROVEN" about arithmetic nobody had checked.
- Asset supply is committed only for assets issued at or after the
  `assetsupply` upgrade. An older asset's total was never committed and cannot
  be reconstructed from the state, so it keeps the holding-capped mint rule and
  cannot be sealed. Fixing supply at issuance is two transactions (issue, then
  `seal`, which may share a block), not a flag on the issuance itself — that
  would have changed the transaction encoding.
- Compact filters include a transaction's fee payer only from the
  `filterfeepayer` upgrade on. Below it, a block that debited a sponsor's balance
  does not match the sponsor's address, so a sponsoring light client must not
  read a non-match below that height as proof its balance was untouched.
- The mempool's affordability rule (admission and `Reconcile`) is a greatest
  fixed point: two queued transactions that pay each other can keep each other
  admissible although neither sender could fund its own. `Select` never mines
  such a pair (it simulates credits in order), so they sit at the top of their
  runs as eviction candidates until they expire.
- A disk-state flush that fails leaves the overlay in RAM and retries at the next
  threshold; it no longer fails silently (`Blockchain.StateFlushStatus`: failure
  count, consecutive-failure streak, last error, overlay size), but nothing stops
  the overlay growing while the cause persists — that is for an operator alerted
  by health/metrics to fix. There is still no tip marker: every start replays the
  block log into a fresh account file. Skipping the replay would also need the
  undo logs, transaction index, filter-header chain and history accumulator the
  replay rebuilds, so it is not a matter of trusting the file alone.
- An offloaded body that cannot be read back is an error (`ErrBodyUnavailable`),
  not a placeholder: `BlocksRange` stops before it, `FindTxProof` reports a miss
  (`FindTxProofErr` says which kind), and `Save` refuses — as it does for a
  pruned chain, which it can no longer export as a file `Load` cannot replay.
  A pruned node de-indexes pruned transactions, so its miss is reported as both
  `ErrTxNotFound` and `ErrPrunedBody`: it cannot know which is true.
- The asset registry describes what the chain issued, but a fast-synced node
  cannot recover the issuances below its snapshot: the balances are in the
  snapshot's state and the descriptions are not, and they only appear if the
  chain is walked from a full peer.
- Dandelion++ hides a transaction's origin along the stem, but on a tiny devnet
  with few peers the anonymity set is small; it is a demonstration of the scheme.
- Native assets are balances committed in the state root and fees are always
  paid in coin (no per-asset fee market). Asset logic is issue, transfer, mint,
  burn, and — under `nonfungible` — a supply-one token committing a digest.
  There is a script VM for AUTHORIZATION (§5.6), but no contract layer: a
  script decides whether a spend is allowed and cannot cause an effect of its
  own, so "transfer this asset when X" is not expressible.
- Regtest and testnet now have their **own genesis** and their own signing
  preimage (§5.1), so they are separate chains rather than the same chain behind a
  different pre-shared key. Still point each at its own data directory: a store
  from one network is refused by a node on another, but the error is easier to
  read than to prevent.
- The address index (`-addrindex`) is on disk (`chain.db.addridx`,
  [core/addrlog.go](../core/addrlog.go)) and survives restarts, but RAM still holds
  an 8-byte offset per posting, and its size is bounded by *usage*, not by the
  chain: an address appearing in a million transactions has a million entries.
  It is off by default for that reason.
- Mempool reconciliation is one request per peer, sent once we are caught up — not
  a continuous set-reconciliation protocol. A transaction broadcast during the
  window between that request and the peer's next push is still missed until
  someone rebroadcasts it.
- Mining shares are node-local, unauthenticated accounting: they are not stored in
  the chain, they are lost on restart, and nothing stops a node operator from
  reporting whatever ledger they like. That is enough to run a toy pool between
  machines you control and nothing more.
- Fee sponsorship makes a transaction's affordability depend on an account the
  sender does not control. The mempool holds a sponsor to its whole queued total,
  but a sponsor that spends its balance elsewhere still invalidates the
  sponsorships it has outstanding, which are then dropped at the next block.
- The faucet spends the node's own wallet with a per-address and per-IP cooldown.
  On any network where the coin were worth something that would be far too weak —
  which is why the network parameters, not a flag, decide whether one may exist.
- Reorg history is a bounded (64-entry) in-memory ring, lost on restart: operator
  telemetry rather than chain state.
- A reorg whose persistence fails **poisons** the block store (§12): the node
  stops writing and says so, rather than continuing onto a log that has diverged
  from memory. A restart then finishes the reorg from its committed side file
  (§12, the reorg commit). Only a commit record whose side file fails its
  checksum still needs a manual `dnas db verify` and re-sync.
- `/chainstats` reports estimates. Hashrate is window work ÷ elapsed time, and
  proof-of-work variance means a short window describes luck as much as
  hashpower; a window whose blocks share a timestamp reports no rate at all
  rather than an infinite one.
- Paging bounds responses, and for filter headers the work too: the node keeps
  the cumulative chain incrementally (§12) and serves a page as a slice of it. A
  client holding its own verified prefix (the SPV header cache) folds new
  filters onto it instead of refetching the chain.
- `/health`'s stale-tip window is a fixed multiple of `TargetBlockTime`, not
  something the operator can tune.

- The script VM ([core/script.go](../core/script.go)) decides one question — may
  this transaction spend from this account — and can return only yes or no. It
  has no loops, no backward jumps, no state beyond a bounded stack, and no view
  of the chain beyond the height. It is not a contract system and cannot become
  one without a different safety argument. The four hard-coded authorization
  shapes also remain in consensus, so a chain with the upgrade active has two
  ways to express a vault; retiring the old ones is a migration nobody has
  needed yet. `OP_CHECKSENDERVERIFY` is reserved and rejected rather than
  ignored, so a script using it cannot be funded and then found unspendable.

- A name is a LEASE and an expired name is claimable by anyone. That is
  deliberate — a namespace nobody can reclaim is squatted once and then dead —
  but it means a payer who cached a resolution must re-check it, and
  `dnas name resolve` distinguishes UNREGISTERED from LAPSED for exactly that
  reason. There is no renewal reminder, no grace period, and no dispute
  process, because there is no authority here to appeal to.

- A non-fungible asset commits a sha256 of what it represents and nothing more.
  Where those bytes live, and whether they are still there, is not something
  consensus can speak to. The chain can say this token is unique, that its
  supply is permanently one, and that it commits to this digest; it cannot say
  the digest still resolves to anything.

- A transaction holds its keys, signatures, preimage and script as bytes
  (`HexBytes`, §5), but the *consensus* encoding still hashes their hex text, so
  the fee-bearing size and the txid carry a 2× expansion of those fields that a
  byte encoding would not. Changing it is a flag-day consensus change (every
  txid moves) and was deliberately not bundled with a representation change.
  The binary store and wire records were already raw bytes for these fields, so
  they gained nothing in size from it; the saving is resident memory and the
  decode work in signature verification.
- Hex is case-insensitive and `HexBytes` is not: upper-case hex decodes to the
  same bytes and re-encodes lower-case. That makes a witness unmalleable at every
  height, and means a chain containing a transaction whose txid was computed over
  upper-case text would not replay unchanged. `canonicalwitness` is kept as a
  no-op name so existing configuration loads.
- `-offload` keeps old bodies in the block log, not in memory, and what stays
  resident is still O(chain): every header, one transaction-index entry per
  transaction, and (with `-addrindex`) an 8-byte offset per posting. A read of a
  cold body is a disk read plus a decode behind a 64-entry cache; the endpoints
  that walk many blocks (`/series`, `/chainstats` with a large window, `/chain`
  with a large page, `/cfilters`) read every cold block they cover, and the API
  limiter prices them by what was asked for, not by whether it was cold. It is
  exclusive with `-prune`, and the undo logs below the window are gone, so a
  snapshot below it is refused (410).

- The browser verifier is a 4 MB WebAssembly binary that must be built
  (`make wasm`) and is gitignored. A binary built without it serves no
  verifier, and the explorer says so rather than falling back to JavaScript.
  That is the intended behaviour: the fallback IS the bug class being removed.

Each limitation is a chosen stopping point. [ROADMAP.md](../ROADMAP.md) turns this
list into a prioritized plan (reading state through the trie, a second
implementation, and the rest).

It is a toy. Do not point it at the internet.

### Known limitations, in summary

The same limits in brief, one line of reasoning each; the sections above go deeper.

- The network is open/permissionless with inbound caps (total + per-IP-group) and
  per-peer rate limiting for eclipse/DoS resistance, but node identities and IPs
  aren't cost-bound, so it isn't fully sybil-resistant (no PoW/stake peer gating,
  no ASN-diversity addrman — grouping is by /16, which raises the cost of an
  eclipse rather than settling it), and the open handshake is anonymous (no MITM
  auth).
  Ban scores persist across a *graceful* restart but a hard kill can lose the
  latest state (re-synced from peers).
- Consensus uses a canonical binary encoding (portable across implementations),
  but there is still only one implementation. A language-neutral corpus of
  golden consensus vectors ([core/testdata/consensus_vectors.json](../core/testdata/consensus_vectors.json),
  checked by [core/vectors_test.go](../core/vectors_test.go)) is what a second
  client would be tested against; nothing has been tested against it yet but this one.
- Locator sync transfers only the divergent suffix, by range, and nothing ever
  transfers a whole chain. A competing suffix that has not out-worked ours
  within `maxForkBlocks` (8 batches) is given up on rather than followed further.
- Recipient checksums are consensus-enforced once the `checkedaddresses` upgrade
  activates; below that height they are a client-side convention, so a buggy
  client could burn coin to a typo. Addresses also have a bech32m spelling with
  far better error detection, but it is an interchange encoding only — consensus
  and the account state see exactly one spelling per account.
- The fee market is a burned EIP-1559 base fee (consensus) plus eviction,
  replace-by-fee, and a dynamic relay-policy floor; its congestion signal is
  transaction count until the `bytebasefee` upgrade activates, and transaction
  bytes from then on.
- State-root proofs prove membership AND absence: the root is a trie root, so a
  key's position is fixed by the key and arriving at an empty slot is itself the
  proof that nothing is there. The root is computed incrementally against a
  retained node store, so committing a block costs the accounts it touched
  rather than the whole ledger. The ledger itself is a resident map by default;
  `-diskstate` moves it to a sorted file with a small overlay, at the cost of a
  full replay of the block log on every start.
- Merkle SPV proves *inclusion*; compact filters add *non-inclusion*, and from
  the `filtercommit` upgrade that is backed by the chain's work rather than (as
  in BIP157/158) by an honest-node / multi-peer assumption: the filter's header
  is a field in the proof-of-work preimage. It needed the filter to be re-keyed
  off `PrevHash` and `MerkleRoot`, because a filter keyed by the hash of its own
  block cannot be committed inside that hash. Below the activation height
  filters are keyed and trusted as before.
- Proof-of-work difficulty is unbounded (it tracks hashpower); a devnet/regtest
  pins it to the easy genesis floor (`NoRetarget`) so a laptop mines instantly.
- Consensus rules change either at a height set at startup (`core/upgrade.go`,
  `-upgrades name:height`) or by a BIP9 miner vote on a block-header version bit
  (`core/versionbits.go`, `-deployments`, `-signalbits`). A locked-in deployment
  simply installs its activation height in the same table, so validation never
  learns which route set the number.
- Mempool admission counts a sender's confirmed balance plus what the pool is
  already paying it, so a recipient can spend coin that is still unconfirmed,
  and a parent is priced by the best package it heads so a child's fee can
  unstick it. Bounded by ancestor, descendant and package-byte limits — over
  OTHER senders only, since a sender's own nonce run is already bounded by
  `MaxPerSender`. There is no package *submission*: the parent must still
  arrive first.
- The address index (`-addrindex`) is on disk and survives restarts, but RAM
  still holds 8 bytes per posting (the record offsets), so it grows with usage
  rather than with the chain. A node without `-db` keeps the old in-memory map.
- Mining shares are node-local accounting: nothing is stored on chain, and
  nothing stops an operator reporting whatever they like. The pool side is real
  enough to point miners at — `-stratum` gives each connection its own extranonce
  and its own difficulty, shares are paid PPLNS by weight, and the ledger now
  survives a restart — but a miner is "authenticated" only by the address it asks
  to be paid at.
- Transaction relay announces ids and pulls bodies, which also closes the
  cold-start gap the one-shot mempool request covered. It is still not a
  continuous set-reconciliation protocol (Erlay); what it guarantees is that a
  body crosses each link once rather than once per peer.
- Fee sponsorship makes a transaction depend on an account the sender does not
  control: a sponsor that spends its balance elsewhere invalidates the
  sponsorships it has outstanding, which are dropped at the next block.
- The faucet's limits — per-address and per-/24 cooldowns, a proof of work per
  request and an hourly budget — bound how fast it can be drained, not whether.
  The coin is worthless, and the *network parameters*, not a flag, decide
  whether a faucet may exist at all.
- Pruning (`-prune`) bounds disk as well as memory: the log is compacted to match
  the pruned chain and a verified state snapshot is written beside it to restart
  from. Two honest limits remain. Pruned heights keep a header-only record — the
  headers are load-bearing for linkage, median-time-past and the retarget — so the
  saving is the transaction bodies, which on a chain of empty blocks is close to
  nothing. And a pruned store is no longer fully re-verifiable: `dnas db verify`
  replays the bodies it still has and takes everything below the cutoff on the
  snapshot's authority, which it says rather than glosses.
- Webhook delivery from the NODE is at-most-once with a bounded queue: a receiver
  that is down long enough loses events rather than the node growing a backlog for
  it. That is the right trade for a node and the wrong one for money, so a service
  that must not miss a payment should reconcile with `/chain` or
  `/address/{addr}/history` — or use `dnas invoice serve`, which keeps its state
  on disk and retries until the receiver acknowledges.
- The API rate limit keys on the client IP and deliberately ignores
  `X-Forwarded-For` (a client-set header would hand out a fresh bucket per
  request). A node behind a real proxy needs the limit at the proxy.
- An invoice is matched by (address, amount, height): an address can be paid more
  than once, so two invoices for the same amount at the same address cannot be
  told apart. Use a fresh key per invoice — now that derivation is SLIP-0010, one
  mnemonic backs an address per invoice.
- Message signing is domain-separated from transaction signing, so neither can be
  replayed as the other — but a signature still only proves control of a key at
  the moment it was made, and this project has no revocation.
- The TUI and the GUI sign by shelling out to the `dnas` binary rather than
  implementing the transaction encoding themselves. That keeps one copy of the
  consensus-critical part, at the cost of a process launch per payment and a
  dependency on the binary being present.
- Reorg history is a bounded ring (64 entries) and is operator telemetry, not
  chain state. The entries now survive a restart; the COUNTERS deliberately do
  not, because `refused: 3` means "since this node started" and an operator needs
  to know whether those happened in this run.
- `/chainstats` is a *reporting* view: the hashrate figure is an estimate over a
  window, and proof-of-work variance means a short window says more about luck
  than about hashpower.
- Paging bounds the response and, because the filter-header chain is cached as
  blocks connect, the work too: serving a range costs the range. A client that
  keeps its own verified prefix (which `dnas spv` now does) still saves the
  transfer.

- A unidirectional channel moves the balance only from funder to receiver.
  A bidirectional one (`dnas channel -bidirectional`) lets either party pay,
  with revocation and a penalty: each state has two closes, the closer's
  balance is delayed in an HTLC, and publishing a revoked close lets the
  other party take that HTLC. The default delay is an absolute height, so a
  long-lived channel must refresh; `-relative` measures it from the close.
  `channel settle` closes cooperatively. A watchtower can broadcast pre-signed
  justice claims. There is still no routing and no HTLC hop. The unidirectional
  receiver must also close before the refund's expiry, or the funder can take
  the capacity back.
- An asset's issuer can mint and burn once `assetops` activates, so a holder is
  trusting them not to dilute. There is no freeze authority and no way to renounce
  minting — both need per-asset state the state root does not commit yet.

Each of these is a deliberate stopping point, not an oversight; the prioritized
plan for closing them is in [ROADMAP.md](../ROADMAP.md).


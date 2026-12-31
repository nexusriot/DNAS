# Changelog

Notable changes to DNAS. The current release number is in
[VERSION](VERSION); `scripts/version.sh` turns it into what a build stamps.

This file starts at 0.3.0. Everything before it is in the git history — the
entries below for earlier commits in the 0.3.0 cycle are summarized from it
rather than written at the time.

It is still a learning project, not money. Do not point it at the internet.

## 0.6.0 — unreleased

A public testnet (seeds, DNS seeding, a hosted proof-of-work faucet and the
scripts to run one), windowed and scored block download, an adversarial soak,
the fixes from the ANALYSIS.md review, and what a two-host run and the
benchmarks found in them.

### Networking and channels

- **Tor and NAT traversal.** A node can dial through a SOCKS5 proxy
  (`-proxy`, `-proxyall`), advertise a hidden service from Tor's hostname
  file (`-onion`), and ask the local gateway to forward its P2P port
  (`-upnp`, `-natpmp`). `.onion` peers always use the proxy. Public peers
  may gossip `.onion` addresses; other DNS names from the internet are
  still refused. `dnas spv` and `dnas fastsync` take the same `-proxy`
  flags. Mapping is best-effort.
- **Bidirectional payment channels.** `dnas channel -bidirectional` lets
  either party pay. Each state has two closes: the closer's balance is
  delayed in an HTLC the other party can take with a revocation preimage,
  and the remote party is paid immediately. `channel watch` claims a
  delayed output and punishes a revoked close. Unidirectional channels
  are unchanged.
- **Relative timelocks (`csv`).** An HTLC can refund `Delay` blocks after
  the contract is funded, and a script can use `OP_CHECKSEQUENCEVERIFY`.
  The funding height is committed as `CreditHeight` from the upgrade on.
  Bidirectional channels take `-relative` so a force-close delay starts
  when the close confirms.
- **Cooperative channel close.** `dnas channel settle` pays both balances
  of a bidirectional channel immediately, with no delay.
- **Channel watchtower.** `channel tower-export` writes pre-signed justice
  claims; `channel tower-watch` broadcasts them and holds no spend key.

### Consensus, privacy, and threshold signing

- **Disk-state read errors.** A failed account-file read is recorded instead of
  panicking or looking like an empty account. Block application, `/account`,
  `/balance`, `/health` and the mempool fail closed.
- **Fixed supply at issuance (`issuefixed`).** `AssetIssue.Fixed` seals an
  asset when it is issued. `dnas spv wallet issue -fixed`.
- **Confidential amounts and stealth addresses (`confidential`).** Shield,
  confidential transfer and unshield use Pedersen commitments and 64-bit range
  proofs. Stealth payments use a one-time address. `dnas stealth` and
  `dnas confidential`.
- **FROST threshold Ed25519.** `dnas frost` produces a signature that verifies
  as ordinary Ed25519. Trusted-dealer key generation.

### Review fixes (whole-tree review, all modules)

Found by a review of the whole tree; each has a regression test
(`*/review_*_test.go`, `api/explorer_escape_internal_test.go`,
`e2e/review_e2e_test.go`).

- **explorer: stored XSS through chain-supplied strings.** An address is any
  string up to 90 bytes until `checkedaddresses` is active; the explorer spliced
  `short(tx.to)` into `innerHTML` unescaped and built an inline `onclick` from a
  rich-list address with an `esc()` that left quotes alone. A transaction was
  enough to run script in the node's own origin, where `/send` lives. Every
  chain string is now escaped (quotes included), the handler reads a data
  attribute, and the page is served with a CSP, `nosniff` and `X-Frame-Options`.
- **api:** invoices follow a reorg (a payment reorged out no longer reads
  `paid`; one that arrives in a replacement block is no longer missed); a
  JSON-RPC batch pays each call's REST cost; `/chainstats?window=` is capped
  (`core.MaxStatsWindow`); `/series?from=` ≥ 2^63 no longer panics; the
  idempotency replay path no longer races the request that fills it; an SSE
  cursor ahead of the newest event gets a `gap` and a replay instead of silence.
- **core (consensus-tightening, no valid block changes):** a coinbase may not
  pay a reserved state key (name / asset-supply record) and, under
  `checkedaddresses`, must pay a valid address; non-fungible issuance shape and
  "no asset operation on a multi-output transaction" are checked in
  `CheckTxSanity`, not only at application; from `assetsupply`, a mint must name
  an issuance nonce below its own; `SelfValid` rejects a body that repeats a
  transaction (merkle mutation), with `core.HasDuplicateTxs` for other callers.
- **core:** account proofs and snapshots refuse an account whose asset ids are
  not of the derived shape (the state leaf is not injective over arbitrary
  ids); a reorg forking below a snapshot's undo history is refused as such
  (`below_history`) rather than misjudged as an invalid block; a
  snapshot-seeded node serves no filter headers until it has adopted real ones;
  a disk-cached trie node that does not hash to its key is a miss; the mempool
  refuses and reconciles away asset transactions that can never be mined;
  a refused arrival no longer evicts anything; selection mirrors the recipient
  holding cap. The LWMA retarget's handling of backdated timestamps is
  documented as a limitation (DESIGN §21), not changed.
- **node (p2p):** block-range answers are checked index by index and a peer's
  download rate is fed only by blocks that were of use, so junk answers no
  longer win it the tip range forever; gossiped addresses and capability lists
  are length-bounded; unknown message types share one counter; a merkle-padded
  block can no longer poison the seen-set or an orphan slot; decoders do not
  preallocate from a claimed count; `getheaders`, `getblocktxn`, `getcfilters`
  and `getcfheaders` are charged to the upload budget; the binary frame type
  must come first and once; compact reconstructions are per peer; public peers
  may gossip IP literals only; a block batch is cut below the frame limit; a
  handshake that echoes our own key fails.
- **node (pool, webhooks, logs):** Stratum jobs recompute the filter
  commitment (with `filtercommit` active every Stratum-found block was refused
  and counted as a share); a session that does not read is closed and job
  pushes fan out concurrently; PPLNS payouts are computed from a fresh total
  and clamped to the reward; `/submitshare` requires the chain's own difficulty
  bits and a valid coinbase address; worker names are bounded and restricted;
  webhooks do not follow redirects; log values cannot forge lines and JSON
  logs are valid JSON; share accounting is written every minute, not only at a
  clean shutdown, and state files are written atomically.
- **cmd / wallet:** `bump`/`cancel` refuse a node's answer that does not hash
  to the named txid or is unsigned; channel refunds and settlements must be
  byte-for-byte the ones the channel defines; `channel fund` proves the channel
  address is unused, and `channel accept -api` proves it is funded; the light
  client rejects bodies with repeated transactions; `NormalizeAddress`
  lower-cases hex and spending commands use the result; a partial SPV sync is
  no longer double-counted and a shorter chain triggers a rescan; a stale local
  nonce is reconciled against the node's pending view; `htlc`/`vault` validate
  `-to`; `backup save -add` refuses names `restore` would refuse; SPV state
  files are written atomically at 0600 and a corrupt one is an error.

### core

- **The state-trie cache no longer evicts the live trie, so block commits stay
  incremental as the ledger grows.** Every block wrote new versions of the
  nodes on the paths it changed. The cache's plain LRU then treated the old
  versions those blocks replaced as recently used, and the live nodes deep in
  the ledger that no recent block had read as stale. It evicted the live nodes
  first, and the next block that reached one missed and rebuilt the root from
  the whole ledger. With the default 250k-node cache, a 10k-account ledger
  touching 20 accounts per block fell back on 39% of blocks (~350 ms each). Past
  ~18k accounts it got worse: the rebuild itself copied every intermediate
  version it wrote (about 5.8× the live trie) into the cache, evicting the trie
  it had just built, so from then on every block was a full rebuild. Now each
  commit tells the cache which nodes it replaced, those go first, and a rebuild
  copies only the finished trie. `BenchmarkAddBlock/txs=100` at 200 iterations
  (a ~20k-account ledger) went from 89 ms to 6.7 ms per block, and
  `TestLiveTrieStaysCachedUnderChurn` holds a churning ledger in a cache far
  smaller than its history with no fallback at all. Found by running the
  benchmarks at a larger iteration count: `BenchmarkStateCommitIncremental`
  uses an unbounded store, so it could never see eviction.
- **Full rebuilds are counted**: `Blockchain.TrieRebuilds`, exported as
  `dnas_trie_rebuilds_total` alongside the new `dnas_trie_cache_nodes` gauge.
  The `DnasTrieCacheThrashing` alert
  ([scripts/monitoring/prometheus-alerts.yml](scripts/monitoring/prometheus-alerts.yml))
  fires on a sustained stream of them, which means the live trie has outgrown
  the cache (`-triecache`).

- **A block range overlapping blocks the node already holds no longer causes a
  self-reorg.** `ReorgFrom` skips the leading blocks the chain already has at
  the same heights. Found in the two-host run: a `getblocks` answer arriving
  after compact relay had moved the tip made the node disconnect up to five of
  its own blocks and reconnect identical copies, recording each as a reorg in
  `/reorgs` and pushing their transactions back through the mempool.
- **Name operations from a non-owner are refused at admission.** A renew,
  transfer or release from an address that neither holds the name nor has it
  queued to it used to be admitted, skipped by block selection forever, and
  hold the sender's nonce so every later transaction from them failed.
- **Mempool fee overflow fixed.** The per-sponsor fee total and package fee sums
  use checked/saturating adds, and admission refuses any `Fee` (or coin
  `Amount+Fee`) above `core.MaxMoney`. A fee near 2^64 used to wrap a sponsor's
  total, be admitted, survive `Reconcile` and push honest payments out of a full
  pool.
- **`Reconcile` keeps CPFP children.** It now counts confirmed spendable balance
  plus pending credit (admission's rule) and iterates to a fixed point, so a
  block that leaves a parent out no longer evicts the child spending it.
- **`filterfeepayer` consensus upgrade** (`core.UpgradeFilterFeePayer`): compact
  filters include each transaction's fee payer from the activation height, so a
  sponsoring light client is no longer told a block that debited it is
  "provably absent" of its address. Height-gated because filters are committed.
- **Cold-body read failures are errors.** `core.ErrBodyUnavailable`;
  `BlocksRange` stops at the first unreadable body; new `BlocksRangeErr` and
  `FindTxProofErr` (with `ErrTxNotFound`, `ErrPrunedBody`); `FindTxProof` never
  returns `Found` without a proof; `BlockBodyAt` surfaces the error; `Save`
  refuses pruned or unreadable bodies instead of writing an unreplayable file.
- **`Save` streams**, fsyncs file and directory, and no longer holds the chain
  read lock for the whole export.
- **`assetsupply` consensus upgrade** (`core.UpgradeAssetSupply`): an asset's
  TOTAL supply is committed in the state root (a reserved supply record),
  mints are capped by the total rather than only the issuer's holding, and a new
  `seal` asset operation (`core.AssetOpSeal`) gives up minting permanently.
  `Blockchain.AssetSupply(id)`. Pre-upgrade assets keep the old rule.
- **`Mempool.PendingView(addr)`**: per-address pending debits (including
  sponsored fees), pending credits, next nonce and projected balance.
- **`Mempool.SelectTemplate`**: block-template selection from one consistent
  chain read (one read lock for the whole selection), returning the parent,
  base fee and bits it chose against. `Select` uses it.
- **Fast-sync checks difficulty in the library.** `NewFromSnapshotWithBodies`
  and `CreateFromSnapshot` run `ValidateHeaderDifficulty`.
- **Disk-state hardening.** Record lengths in the account file are bounded
  (64 MiB per record and the data region) so a corrupt file cannot force a
  4 GiB allocation; `Blockchain.StateFlushStatus()` exposes flush failures that
  were previously discarded.
- Documented the mempool → chain lock order.

### api / cmd / wallet

- **OpenAPI document version 1.1.0** (was 1.0.0): additive changes only,
  namely `GET /faucet/challenge`, the faucet's proof-of-work fields, and per-peer
  download rate and window in `/peers`. A client generated against 1.0.0 keeps
  working.

- **A faucet that survives being public.** A payout now clears a per-recipient
  cooldown, a per-requester cooldown keyed by IPv4 /24 or IPv6 /48 (it was the
  exact IP), a hashcash proof of work bound to the recipient and to a single-use,
  HMAC-authenticated, ten-minute challenge (`GET /faucet/challenge`;
  `-faucetpow`, 20 bits by default on testnet, none on regtest, reported as
  `faucet_pow_bits` in `/info`), and a global hourly budget (`-faucetbudget`,
  600 DNAS by default on testnet). Cooldown and budget refusals carry
  `Retry-After`. `dnas faucet` fetches and solves the challenge itself.
- **`-faucetlisten ADDR`: a hosted faucet.** A separate public server with only
  `/` (a self-contained page that solves the proof of work in the browser),
  `/faucet/challenge`, `/faucet` and `/info`; no token needed, the main API's
  JSON-only, same-origin, body-size and rate rules kept, and refused without
  `-faucet` (so never on mainnet). The wallet API stays on loopback.
- **Seeds.** `-seeds host:port,…` gives static fallback seeds, and a network can
  carry built-in `Seeds`/`DNSSeeds` (empty in the source tree;
  `core.SetNetworkSeeds` sets them). Both are consulted only while the node is
  short of addresses, enter the addrman as plain `new` entries, and the built-in
  ones are ignored whenever `-peers` or `-dnsseeds` is given.
- **`scripts/testnet/`** (`deploy.sh`, `status.sh`, `teardown.sh`) stands up a
  two-seed public testnet on one host as hardened systemd services, and
  **`scripts/remote-e2e.sh HOST`** is the two-host end-to-end check used for the
  VPS rounds, now in the repo. See [TESTNET.md](TESTNET.md).

- `GET /pending/{address}`: the mempool's view of one address (queued debits,
  sponsored fees, pending credit, projected balance, next nonce).
- `/proof/{hash}` and `/chain` say why a body cannot be served: 410 for a
  pruned body, 503 for a failed read of an offloaded one, 404 otherwise.
- `/health` reports the disk-state flush status and turns unhealthy while
  flushes keep failing; `/metrics` adds `dnas_state_flush_*` and the node-wide
  P2P counters (`dnas_p2p_*`, `dnas_ban*`).

- **BREAKING: the API listens on `127.0.0.1:8080` by default** (was `:8080`, every
  interface). A non-loopback `-api` is refused at startup unless
  `DNAS_API_TOKEN` is set or `-insecure` is passed — before, anyone who could
  reach the port could spend the node's wallet through `/send`.
- **BREAKING: write requests must be `Content-Type: application/json`** (415
  otherwise) and are refused (403) when `Origin` is another site or
  `Sec-Fetch-Site` is not `same-origin`/`none`. `curl -d` without
  `-H 'Content-Type: application/json'` no longer works. Stops a web page from
  POSTing to a local node without a CORS preflight.
- **BREAKING: DNS-rebinding protection.** Every request's `Host` must be a
  loopback name, an IP literal, or a name given with the new
  `-api-allowed-hosts` (`*` disables the check).
- **BREAKING: `POST /wallet/hd` requires the token and answers 403 on a node
  without one.** The TUI and GUI no longer send mnemonics to the node; they
  derive locally through the new stateless `dnas wallet hd` (phrase on stdin).
- **BREAKING: new key files are encrypted by default.** The passphrase comes
  from `DNAS_WALLET_PASSPHRASE` or a no-echo terminal prompt; with neither,
  creating a key file is refused unless `DNAS_WALLET_PLAINTEXT=1`,
  `dnas node -plaintext-wallet` or `dnas wallet -plaintext` opts out. Existing
  plaintext files keep opening. Services must put the passphrase in their
  environment file.
- Wallet KDF raised to PBKDF2-HMAC-SHA256 × 600,000 for new files; files written
  under 200,000 still decrypt (the count is read from the file, capped at 10M),
  and opening one prints how to re-encrypt. Key material is zeroed after use
  where Go allows (`Wallet.Wipe`, `HDWallet.Wipe`). argon2id was not adopted: it
  would be the workspace's first non-stdlib dependency.
- `dnas node -tls-cert/-tls-key` serve the API over HTTPS.
- `/events`: monotonic `id:` on every event, `Last-Event-ID` (or `?since=`)
  replay from a 1024-event ring, an explicit `gap` event when the ring no longer
  holds what was missed, and `?type=` / `?address=` filters.
- Paging (`?from=`/`?limit=`/`?last=`, total in `X-Total-Count`) on `/mempool`
  (now sorted by hash), `/names`, `/assets` and `/asset/{id}` holders (with
  `holders_total`; `held` still sums every holder).
- `Idempotency-Key` on `POST /send` and `POST /tx`: a retry with the same key
  replays the first answer for 24h (4096 keys max); the same key with another
  body is 422, one still in flight is 409.
- `POST /invoice` / `GET /invoice/{id}`: node-side payment requests, settled
  when a block pays the address at least the amount, announced by a `paid`
  event on `/events`. In memory only.
- `POST /rpc`: JSON-RPC 2.0 over the route table (method = OpenAPI operationId,
  `rpc.discover`, batches ≤ 20); documented in `/openapi.json`.
- `/info` reports `api_auth`. The explorer sends writes as JSON with an
  `Authorization` header from a token kept in `sessionStorage`, disables Send
  until one is entered when auth is on, updates live from `/events` (polling
  only as a fallback), and gained a fee-rate histogram, a names list, paged
  mempool/assets, and address history when `-addrindex` is on.
- `dnas backup verify`: decrypts a bundle and opens every key in it, writing
  nothing.
- Watch-only export v2: `dnas spv wallet -key K export` signs the address list
  and records a birth height; `import` verifies the signature and refuses
  altered files. v1 files still import.
- Escrow, invoice, anchor, multisig and sponsor files are written atomically
  (temp + fsync + rename) at 0600 instead of `os.WriteFile` at 0644.

### node

- **Windowed, scored block download** (`node/blocksched.go`). Peers are scored
  on delivered blocks/s and asked for windows sized to their rate; missing
  ranges are found as gaps (so short answers, departed peers and retired
  requests are re-asked immediately) and the one blocking the tip goes to the
  fastest idle peer; a range running well behind its peer's rate is re-asked of
  a faster peer, and the slow peer's request is retired without a ban once
  filled. Lookahead is capped at what the orphan pool can buffer — asking one
  peer for more than its per-peer orphan allowance used to drop the excess on
  arrival and re-request it in a tight loop. Headers now trigger the scheduler
  directly instead of waiting for the next 2 s tick, and the next windows go out
  as each batch lands. New `/peers` fields `dl_blocks_per_sec`, `dl_window`;
  new metrics `dnas_sync_block_requests`, `dnas_sync_steals`,
  `dnas_sync_retired`, `dnas_sync_stalls`, `dnas_sync_orphans`.
- **A block batch overlapping the tip is an extension, not a fork.** Held
  blocks are trimmed from the front of a `blocks` answer (and of a header batch
  before bodies are requested). Over a WAN link nearly every batch used to take
  the fork path and log "connected out-of-order blocks".
- **Peers can no longer plant local addresses.** A hello or gossiped address
  is kept only if it is reachable at least as widely as the peer that sent it,
  so an internet peer cannot make a node dial its own loopback, LAN or
  link-local services (found in the two-host run: the VPS node kept dialing
  the remote peer's advertised `127.0.0.1` listen address on its own host).
- Out-of-order blocks connected through the fork path on a slow link are
  logged as "connected out-of-order blocks", not "reorged onto fork"; the
  reorg history was already unaffected.
- **Protocol version 3, negotiated down.** Each connection speaks the highest
  common version (`min(ours, theirs)`); every v3 addition is sent only to a peer
  that negotiated 3, so version-2 nodes keep working. New: `notfound`, `reject`,
  `sendheaders`, `feefilter` messages; `getdata` by hash (a reorg no longer makes
  a height request ambiguous); ping/pong nonces; timestamped address gossip with
  capabilities (`Addrs`); new capabilities `blocks` (serves block bodies) and
  `client` (light client — never assigned block ranges).
- Outbound dials use `net.DialTimeout` (10s); a dial loop that fails 6 times in
  a row ends and frees its outbound slot; nothing is dialed straight from
  `MsgPeers` gossip any more — gossip only feeds the addrman, and dials come
  from `addrman.Select`. Operator-configured peers are never retired.
- Bans: reaching the threshold now disconnects the peer; scores decay (10
  points/hour); bans expire after 24h; the ban table and `bans.json` are capped
  at 4096 entries (LRU); IPv6 is keyed by /64 (`Unban` accepts a raw IPv6
  address). `bans.json` now stores timestamps; the old map format still loads.
- `connectedTo` no longer trusts the self-claimed `MsgHello` address: outbound
  uses the dialed address, inbound the remote address (or the hello address only
  when it names the connection's own IP).
- Best height is tracked per peer, raised only by header batches that validate
  including the expected difficulty, or by blocks that connect, and dropped when
  the peer disconnects. A bare `inv` or a self-easy block no longer leaves the
  node "behind" forever.
- `getmempool` excludes Dandelion++ stem-phase transactions and is answered once
  per connection; `gettx` does not serve stem transactions either.
- Per-peer bounded send queue (1024) with a dedicated writer goroutine; a peer
  whose queue fills is dropped, and relay never waits on a slow peer.
- Block answers must match the outstanding request (start at its `from`, stay
  within its `to`); unsolicited batches are ignored.
- Orphan pool admits only blocks named by a validated header, with a per-peer
  cap of one batch.
- Transaction requests remember every announcer and move to the next on timeout,
  `notfound` or disconnect.
- Per-peer upload byte budget (4 MiB/s, 64 MiB burst) for `getblocks`,
  `getdata`, `gettx` and `getmempool`.
- One session per identity, with a deterministic tie-break for simultaneous
  dials. The dial loop whose session lost the tie-break stops and gives its
  outbound slot back, instead of re-handshaking a peer it already holds every
  few minutes for the life of the node.
- Per-peer metrics in `/peers` (`best_height`, `serves_blocks`, bytes and
  messages in/out by type, `ping_ms`/`min_ping_ms`, `send_queue`,
  `upload_bytes`, `fee_filter`) and node-wide `Node.P2PStats()` (totals, queue
  and misbehaviour drops, duplicate sessions, upload, rejects, ban-table stats).
- Stratum: the job template is built once per tip change and shared across
  sessions, not rebuilt for every connection.
- Stratum: `mining.subscribe` is required before authorize/submit; one
  successful `mining.authorize` per session; repeated failed authorizations
  disconnect.
- Stratum: per-session submit rate limit (5/s, burst 20; error 26); a sustained
  flood disconnects.
- Stratum: the 30s refresh re-checks the tip and pushes a clean job when a
  tip-change event was missed.
- Webhooks: a bounded queue and delivery goroutine per URL, so one dead receiver
  no longer stalls the others.
- Webhooks: optional HMAC-SHA256 signing (`X-DNAS-Timestamp`,
  `X-DNAS-Signature: sha256=…` over `timestamp.body`) via the new
  `-webhooksecret` flag or `DNAS_WEBHOOK_SECRET`; new `node.SignWebhook` /
  `node.VerifyWebhook` helpers.

### CI / testing

- **Go 1.27.** Every module, both workspaces (`go.work`, `tui/go.work`), the CI
  and nightly jobs (`go-version: "1.27"`, the newest 1.27.x patch) and the RPM
  spec move from 1.26. The e2e container builds on `golang:1.27-alpine` and runs
  on `alpine:3.25`, both still pinned by multi-arch digest. golangci-lint
  v2.15.0, govulncheck v1.10.0, the pinned GitHub Actions and PyQt6 6.12.1 were
  already the latest releases.
- **TUI on bubbletea v2.2.0 and lipgloss v2.1.1** (`charm.land/...`; lipgloss
  v1 is deprecated), with every other TUI dependency at its latest. This
  replaces Dependabot's v1 bump. v2 changes how keys and pastes arrive: keys
  are matched by `KeyPressMsg` code and text, a bracketed paste arrives as its
  own `PasteMsg` (pasting an address or `dnas:` URI into a prompt still works;
  control characters, including a pasted newline sent as `\r`, become spaces),
  and the alternate screen is set on the view. `TestPromptInputUnderBubbleteaV2`
  covers the input handling; a run in a real terminal (tmux) checked drawing,
  typing, bracketed paste and quitting.

- **The e2e suite no longer leaks its binary.** `TestMain` ended in
  `os.Exit(m.Run())`, which skips cleanup, so every run left a ~13 MB
  `dnas-e2e-bin*` directory in the temp dir (45 of them, 583 MB, in a day of
  runs; it filled a disk).
- **`scripts/bench.sh`** passes `-timeout` (`BENCHTIMEOUT`, default `60m`):
  the full set ran past `go test`'s 10-minute default on a busy machine, and
  on a one-vCPU host `BenchmarkSelectReference` alone takes far longer. Results
  now print as each benchmark finishes instead of all at the end.
- **`scripts/remote-e2e.sh`** checks that the remote's P2P port is reachable
  before part B. A host firewall dropping it (ufw on a stock VPS) used to show
  up ~20 minutes later as a dozen unrelated peering, sync and relay failures;
  now it stops in seconds and names the port to open.
- **`.gitignore`**: `cmd/dnas/dnas` (what `go build` writes inside
  `cmd/dnas`; a 14 MB copy had been committed on this branch), agent worktrees
  under `.claude/worktrees/`, Serena's `.serena/`, and `remote-e2e-*/` output.

- **Adversarial soak** (`node/soak_test.go`): honest nodes plus a withholding
  miner, a slow/stalling body server and a spammer under random mining,
  partitions, latency jitter and node churn; asserts reconvergence, every
  bounded structure within bounds, the spammer scored, and no goroutines left
  after shutdown. A short run is part of the normal suite; `DNAS_SOAK=<dur>`
  for a long one, `DNAS_SOAK_SEED` to replay. Nightly workflow `soak.yml`
  runs 45 minutes. `TestSimSyncAroundSlowAndStallingPeers` checks a fresh node
  catches up 600 blocks around a slow and a stalling peer.

- **Nightly fuzzing.** `make fuzz` ([scripts/fuzz.sh](scripts/fuzz.sh))
  enumerates every fuzz target in `core` and `wallet` with `go test -list` and
  runs each with `-fuzz=^Name$ -fuzztime $FUZZTIME`;
  [.github/workflows/fuzz.yml](.github/workflows/fuzz.yml) runs it nightly and
  uploads any crashing input. A 10-second and a 60-second pass over all 14
  targets found nothing.
- **Static checks.** `make lint` runs golangci-lint v2 (govet, staticcheck,
  ineffassign, unused; [.golangci.yml](.golangci.yml)) and `make vulncheck`
  runs govulncheck per module; both gate CI. The findings that predate the
  linter are excluded by path and message so new instances still fail: unused
  helpers in `api/ratelimit.go`, `core/addrlog.go`, `core/codec.go`,
  `core/hexbytes.go`, `core/offload.go`, `core/storecodec.go`, `node/node.go`,
  `node/wirebuf.go` and `tui/`, and an always-false `b > 255` on a byte in
  `wallet/bech32.go`. errcheck stays off for now (~60 unchecked results).
- **CI runs what it never did:** `make bench-check` (4x threshold on a shared
  runner), `make verify-reproducible`, and the GUI tests under PyQt6 with
  `QT_QPA_PLATFORM=offscreen` ([gui/requirements-ci.txt](gui/requirements-ci.txt)).
  gofmt now covers `e2e/` as well.
- **Pinned actions.** Every GitHub Action is pinned by full commit SHA (tag in
  a comment); [.github/dependabot.yml](.github/dependabot.yml) proposes updates
  for the actions, every Go module directory, and the GUI's pip requirement.
- **End-to-end tests for the contract flows:** `TestHTLCClaimAndRefund`,
  `TestAssetForCoinSwap`, `TestNameServiceLifecycle`, `TestScriptSpendEndToEnd`,
  `TestChannelCloseEndToEnd` and `TestChannelRefundAfterExpiry`. One behaviour
  they surfaced: a name operation the sender cannot perform (a transfer of a
  name someone else holds) is admitted to the mempool and then never selected,
  so it sits there holding the sender's nonce until it expires or is replaced.

### Docs

- **The README is now a front page**: what DNAS is, a fresh explorer
  screenshot, a regtest quick start, the clients, and an index of the other
  documents. Everything else it held has moved:
  - Configuration went to the new
    [docs/CONFIGURATION.md](docs/CONFIGURATION.md): setting precedence, the
    networks, every node flag, environment variables, the files a node writes,
    and the build variables. The old flag table was missing six flags
    (`-api-allowed-hosts`, `-insecure`, `-plaintext-wallet`, `-tls-cert`,
    `-tls-key`, `-webhooksecret`) and gave the wrong `-api` default; the new
    table is checked against `dnas node -h`.
  - Design and reference material went to DESIGN.md, which moved to
    [docs/DESIGN.md](docs/DESIGN.md). The section numbers code comments cite
    as `§n` are unchanged; the README material went in as unnumbered
    subsections (features at a glance, the endpoint and command-line
    references, repository layout, make targets and CI, demo scripts).
- The release tarball, `.deb` and RPM ship `CONFIGURATION.md` beside the
  README and quickstart.
- One new screenshot, `docs/screenshots/explorer.png`, replaces the two old
  ones.

## 0.5.0 — unreleased

Identity pinning and the light-client tip cross-check, and what a multi-node
end-to-end run on a real host found in them.

### Added

- **`dnas node -offload N`: block bodies off the heap.** Keeps the last N bodies
  in memory and reads older ones back from the block log on demand
  ([core/offload.go](core/offload.go)); every header and the transaction index
  stay resident, history keeps being served (`/block`, `/proof`, `/tx`,
  `/cfilter`, `/address/.../history`), and startup streams the log so the peak is
  the window. Floor 132 (above the reorg depth, like `-prune`), exclusive with
  `-prune`. `/info` carries an `offload` object and `/metrics` exports
  `dnas_offload_keep`, `dnas_cold_reads_total`, `dnas_cold_cache_hits_total` and
  `dnas_cold_read_errors_total`. `core.OpenWith(path, OpenOptions{StatePath, Offload})`.
- **`dnas fastsync -db PATH` persists the result.** The verified snapshot, the
  recent bodies the next block needs and every body above the snapshot are
  written to a store that `dnas node -db PATH` opens directly
  (`core.CreateFromSnapshot`). A path that already holds a chain is refused.
- New e2e tests: a persisted fast-sync that a node runs on and follows from,
  an offloading node serving cold bodies across a restart, and a 300-block
  fork resolved by ranges.

### Changed

- **Transaction keys, signatures, preimages and scripts are bytes in memory.**
  `core.HexBytes` replaces hex strings in `Transaction`, `MultisigScript`,
  `HTLCScript`, `VaultScript`, `ScriptAuth` and `AssetIssue`
  ([core/hexbytes.go](core/hexbytes.go)). The JSON surface and the consensus
  encoding are unchanged — every txid, size and signing preimage is
  byte-identical and the golden vectors pass untouched — so this changes no
  stored chain, peer or client. Go callers constructing these fields by hand now
  use `core.MustHex`/`core.ParseHex` (or the `wallet` raw-byte methods
  `PublicKey`, `SignRaw`, `VerifyRaw`, `MultisigAddressRaw`, `HTLCAddressRaw`,
  `VaultAddressRaw`, `ScriptAddressRaw`).
  **One replay caveat:** hex is case-insensitive and bytes are not, so upper-case
  hex now re-encodes lower-case; a chain containing a transaction whose txid was
  computed over upper-case text would hash differently. No tool here writes upper
  case.
- **`canonicalwitness` is now a no-op upgrade name.** A script witness is held as
  bytes, so it has one spelling and one txid at every height; the mempool's and
  the consensus rule's lower-case checks (`canonicalScriptHex`) are gone because
  there is nothing left for them to refuse. A configuration naming the upgrade
  still loads.
- **No whole-chain message.** `getchain`/`chain` are removed from the peer
  protocol: a node no longer serves its whole chain in one frame and ignores
  one it is sent. They were the fallback for a fork the ranged path had not
  resolved, and re-ran the same fork choice and finality guards over the same
  blocks. A fork suffix longer than one batch is instead held and continued by
  range from the same peer ([node/forksync.go](node/forksync.go)), bounded by
  `maxForkBlocks`/`maxForkBytes` and by proof of work. Non-linking headers are
  answered with a fresh locator (throttled per peer), a refused reorg is now
  counted where the suffix is refused, and the 64 MiB `chainCap` frame cap is
  gone. An older node that still asks a newer one for its chain gets no answer
  and continues by ranges.

### Fixed

- **`/snapshot/{height}` could return the state of the wrong height** on a node
  that prunes (and, now, offloads): rolling state back through an undo log the
  node had already discarded changes nothing, so the snapshot of a height below
  its undo history came back with no error and the wrong accounts. It now answers
  **410 Gone** (`core.ErrSnapshotTooOld`, `Blockchain.SnapshotAtChecked`).

### Added

- **Identity pinning.** A `-peers` entry may be `<pubkey>@host:port` — for
  `dnas node`, `dnas spv` and `dnas fastsync` alike. The peer must prove that
  node key after the handshake, or the dial is dropped (logged, not banned).
  Pins come only from configuration and are never gossiped. This closes the
  "active MITM on the handshake" gap for the peers an operator names
  (`node.ParsePeerAddr`, [node/pin.go](node/pin.go)).
- **Light-client tip cross-check.** With `-peers`, `dnas spv` asks each peer,
  over the peer protocol, where its chain leaves the API node's
  (`node.FetchHeadersAfter`, `core.HeaderLocator`), validates the answer, and
  refuses outright if any peer holds a branch with more work. The tip must be
  confirmed by `min(2, len(-peers))` peers; a warning is printed when every
  confirming peer is in one /16 (IPv6: /32). Nodes now answer `getheaders` even when they
  have nothing newer — an empty batch naming its start height — so "you are at
  my tip" is distinguishable from a dead peer.
- **A transport version in the handshake.** The encrypted handshake now opens
  with a version byte (`node.TransportVersion` = 2, `MinTransportVersion` = 2);
  the session runs at the lower of the two sides' versions, and a peer below the
  minimum is refused with an error naming both. The next transport change can
  therefore be negotiated rather than splitting the network. Each side's
  advertised byte is mixed into its send key, so rewriting it in transit breaks
  the session instead of downgrading it. (Part of the same wire break as
  peer transport v2 in 0.4.0, which never shipped either.)
- **`canonicalwitness` consensus upgrade** (`core.UpgradeCanonicalWitness`).
  From its activation height a block may not carry a script spend whose script
  or witness hex is not lowercase, so a script spend has exactly one txid. The
  mempool already refused such spends as relay policy; this binds miners too.
- **A block hash index.** The chain keeps a hash → height map in step with every
  connect and reorg (rebuilt from the headers on open; placeholders keep their
  hash, so pruning and snapshots are covered). `getheaders` locators are now one
  lookup per hash. `core.Blockchain.HeightOf` exposes it, and `GET /block/{ref}`
  and `GET /header/{ref}` accept a 64-hex block hash as well as a height.

- **Filters and block bodies from peers.** With `-peers`, `dnas spv scan`,
  `history`, `wallet update` and invoice scans fetch compact filters and the
  matched block bodies over the peer protocol (`node.LightPeer`,
  `getcfilters`/`getblocks`), rotating across the peers in 1024-height chunks.
  Every answer is verified exactly as an HTTP one is; a peer whose answer is
  short, misordered, pruned or fails verification is dropped for the rest of
  the command, and the API node is used only when every peer has failed a
  range — with a warning, since not depending on it was the point
  ([cmd/dnas/spvpeers.go](cmd/dnas/spvpeers.go)). The genesis filter is built
  locally: a node serves filters over the wire from height 1.

### Security

- **A re-keyed compact filter was accepted as a proof of absence.** The
  filter-header fold (and, from `UpgradeFilterCommit`, the header's
  `FilterRoot`) commits a filter's `N` and `Data` only. Clients checked the
  fold and the block hash, but not `BlockFilter.Key` — so a server could keep a
  filter that folds correctly, swap its SipHash key, and make every address in
  the block a non-match. `core.CheckFilterBinding` checks height, block hash
  and key against the PoW-verified header (the key is the block hash below the
  upgrade and a digest of `PrevHash`/`MerkleRoot` above it, all header fields),
  and every CLI filter path now calls it. The WebAssembly bundle's
  `dnas.verifyCommittedFilter` now takes the HEADER as its third argument
  instead of a bare filter root, and checks binding and committed fold together
  (`core.VerifyFilterAgainstHeader`); a header that commits no root is a
  failure, not a pass. Nothing in the explorer called it yet, so no page breaks.

### Fixed — found by an end-to-end run on a separate host

The unit and e2e suites were run from cross-compiled binaries on a 1-CPU
Ubuntu host, then multi-node scenarios (pinning, cross-checks, forks, restarts,
private nets, garbage on the p2p port), a 3000-block sync over an SSH-tunnelled
WAN link with a dropped connection, and a real-PoW testnet run with
retargeting. Every suite passed as it was; these came from the scenarios.

- **The light client trusted a stale header cache when its node moved to a
  shorter chain.** With nothing served at the cached tip's height, the cache
  assumed the node was merely behind and returned itself unchecked — so after
  a reorg onto a shorter (heavier) branch, or against a different chain,
  `dnas spv` reported the old tip and proved payments in orphaned blocks. It
  now checks the node's tip is a header it holds and rebuilds otherwise.
- **The CLI tripped a node's default rate limit.** One `dnas fastsync` with
  `-peers` spends more than the default burst on paged reads and a snapshot, and
  finished with its filter headers unverified on a 429. CLI reads (GET only)
  now wait out a 429 for as long as `Retry-After` says, within the request's
  deadline; and the node's `Retry-After` is now the actual refill time (it was
  always 1 s, short of what a 22-token paged read needs at 20/s).
- **`POST /addpeer` and `dnas peers add` took a pinned address as the
  address.** They answered "dialing" and the dial of `<key>@host:port` could
  never connect. The pinned form is now parsed, recorded and enforced as in
  `-peers`; a malformed pin is a 400.
- **A refused session reset the dial backoff.** A socket that connected but
  failed the session — a wrong pin, a wrong netkey, another network — was
  retried at the 3 s floor forever, a full handshake (and a signature from the
  peer) each time. It now backs off like a failed dial; only an established
  session resets the delay.
- **Regtest could not mine more than ~120 blocks at a time.** `/generate`
  stamps each block a second after its parent, so a burst runs ahead of the
  clock, and the 120 s future-drift bound stopped it and kept it stopped until
  real time caught up. Regtest now allows a day of drift
  (`core.NetworkParams.FutureDrift`, `core.FutureDrift()`); mainnet and testnet
  keep 120 s. One `/generate` is also capped at 10000 blocks — it mines
  synchronously, and an unbounded `n` kept a node busy as long as asked.
- **A node's own identity was not readable from the node.** The docs pointed
  at the `-nodekey` file, which holds a seed (encrypted under a passphrase),
  not the public key. `/info` now reports `identity`, and the startup log
  prints it with the ready-to-use `pin=<identity>@<advertise>`.

### Changed

- **`getblocks` is always answered.** A node that has nothing in the range
  replies with an empty `blocks` batch naming where it starts, as `getheaders`
  already did. It used to stay silent, so a light client waited out a 10 s read
  timeout per peer — and a syncing node waited 20 s, then disconnected and
  ban-scored an honest peer for "stalling" when it was only behind. An empty
  answer to the request actually outstanding frees the slot with no penalty and
  keeps that peer out of the rotation for that window for 20 s
  (`node.onEmptyBlocks`, `lackMarkTTL`); an unsolicited one is ignored. A peer
  that accepts a request and never answers is still dropped as before.

- **`scripts/version.sh`** prints `X.Y.Z+dirty` for the tagged commit with
  uncommitted changes; it printed `X.Y.Z.dirty`, which reads as a fourth
  version number rather than semver build metadata.
- **`.gitignore`** covers the rest of a node's soft state beside `-db`
  (`addrs.json`, `shares.json`, `pool.json`, `reorgs.json`), which was only
  ignored at the repository root.

## 0.4.0 — never tagged

The release number reached 0.4.0 in [VERSION](VERSION) but, like 0.3.0, no
commit was tagged for it, so nothing below shipped under that number.

### Review hardening

A pass over consensus, storage, the peer layer and the clients, looking for
the places where the code did something other than what its comment — or its
caller — assumed. Several are consensus-relevant; one (the store codec) meant a
chain using this release's own features could not be relayed or reloaded.

**Fixed — consensus and storage**

- **The binary codec dropped three fields.** The store record format
  ([core/storecodec.go](core/storecodec.go)), which is also the P2P wire
  format, silently omitted `Transaction.Script`, `Transaction.Name` and
  `AssetIssue.Metadata`. Any block with a script spend, a name operation or an
  NFT issuance therefore failed its merkle check on every binary peer and could
  not be reloaded from disk. Record **v6** carries them; it is written only
  when a block needs it, so every other block keeps its v5 bytes.
- **Snapshot and pruned bootstrap kept no bodies near the snapshot.** Coinbase
  maturity then read immature coinbases as mature, and the base fee read a
  non-empty parent as empty — so a fast-synced node could fork off on its first
  block, and a pruned, compacted store could fail to reopen ("wrong base fee").
  `core.NewFromSnapshotWithBodies` / `SnapshotBodiesFrom` bootstrap with the
  bodies those rules need, and the pruned store's sidecar snapshot now sits
  `CoinbaseMaturity` heights above the pruned range so they stay in the store.
- **Reorg commit crash recovery** ([core/reorgcommit.go](core/reorgcommit.go)).
  The commit record is removed before the side file (with a directory fsync); a
  leftover record no longer truncates blocks appended after an applied reorg; a
  record without its side file opens if the log already holds the reorg; and a
  failed commit-record write withdraws the record.
- **Block store append.** A failed write or fsync now truncates the partial
  record instead of leaving a block that memory had already rolled back. The
  state sidecar and the compaction rename are fsynced, file and directory.
- **Asset credits are capped.** A transfer may not take a holder's balance past
  `MaxAssetSupply`; an issuer could otherwise mint and transfer repeatedly and
  wrap a holder's balance mod 2^64.
- **Mempool pinning by time lock.** The pool refuses a transaction waiting on a
  signer-chosen lock — `LockUntil`, an HTLC refund timeout, a vault unlock, a
  script height — more than `MaxMempoolLockAhead` (24) blocks past the next one.
  Holding a slot for something unminable was free. Upgrade activation gates are
  not bounded: those are the network's schedule, not the signer's.
- **`core.VerifyTrieProof` panicked** on a proof with more siblings than key
  bits — reachable from any SPV client fed a hostile proof. It is now refused.

**Fixed — node and API**

- **Block seen-set ordering.** A block's hash was marked seen before it was
  validated, so a peer could censor the real next block by sending an empty body
  under its hash. It is now validated first.
- **Peer write deadline.** Every send has a 20s deadline; a peer that stops
  reading is disconnected instead of freezing relay node-wide.
- **Peer address book capped** at 4096 entries and 262-byte addresses, and
  `getpeers` answers a bounded sample.
- **Duplicate shares** on the same tip are rejected by stratum and
  `/submitshare`, which closes a PPLNS inflation.
- **Compact blocks** must extend our tip with the expected `Bits` — a
  self-declared easiest target is no longer accepted — and anything else takes
  the full-block path. Only the peer asked can complete a reconstruction.
- **HTTP server timeouts** (`ReadHeaderTimeout` 10s, `ReadTimeout` 30s,
  `IdleTimeout` 2m; no `WriteTimeout`, deliberately, for `/events` and long
  poll); **`/events` caps** of 256 streams node-wide and 8 per client; the rate
  limiter keys IPv6 clients by **/64** and caps its client map at 65536 (LRU).

**Fixed — CLI and wallet**

- **Light clients checked proof of work, not difficulty.** SPV, `fastsync` and
  the header cache accepted any header whose hash met its own `Bits`, so a
  server could forge a whole header chain at `PowLimit` in a fraction of a
  second. Each header's `Bits` must now equal the LWMA retarget
  (`core.ValidateHeaderDifficulty`).
- **SPV proofs are bound to the address asked about.** Balance, history and
  wallet proofs go through `core.VerifyAccountProofFor`, so a valid proof about a
  *different* account is refused, and the unverified "not found" shortcut is
  gone. The wasm `verifyAccountProof` takes an optional third argument, the
  address.
- **Wallet key files** are written atomically (temp file, fsync, rename) and
  always `0600`; backup restore is atomic too and refuses bundle entries that
  are not plain file names.
- **`dnas wallet new|mnemonic|restore` refuse to overwrite** a key file holding
  a different key unless `-force`; `-index`/`-account` must be below 2^31.
- **`ParseAmount`** rejects overflow (above ~184e9 DNAS — a few extra digits
  used to wrap into a tiny amount) and junk after the fraction ("1.00000000junk"
  parsed as 1 DNAS). Digits past the eighth decimal are still truncated, as the
  consensus vectors pin, but must be digits.
- **A node-suggested fee rate** from `/estimatefee` is capped at 1000×
  `DefaultMinRelayFee` per byte, with a warning, so a hostile node cannot talk a
  wallet into paying an absurd fee.

**Fixed — second pass (lower severity)**

- **Peer transport v2 — wire-incompatible with earlier builds.** Each direction
  now has its own AES-256-GCM key and each frame's nonce is that direction's
  frame counter, which the reader requires in order. With one key and random
  nonces an on-path attacker could replay, drop, reorder or reflect frames.
  Writes are split into frames of at most 1 MiB and the reader refuses a longer
  length prefix, so an unauthenticated connection can no longer make the node
  allocate 64 MiB per frame. The session id's domain tag is now
  `dnas-session-v2`; nodes from before this change cannot complete a handshake
  with nodes after it, so upgrade every node of a network together.
- **JSON wire frames are capped by type before allocation**, like binary
  ones: the type is peeked off the head of the frame, and a large JSON frame
  whose head carries no readable type is refused outright.
- **`getheaders` locators** consider at most `core.MaxLocatorLen` (128)
  hashes, each resolved in the chain's hash index (below), instead of building a
  hash map of the whole chain per request.
- **Stratum sessions are bounded**: 1024 overall, 64 per address, 30s to
  authorize and a 10-minute idle read deadline.
- **Reorgs are validated against the suffix's own versionbits votes.** A
  suffix was judged by the activation table of the chain being replaced, so a
  node could refuse (or accept) a branch every node that synced it straight
  would accept (or refuse). Each suffix block now sees the activations its own
  branch implies; the real table is restored on every exit.
- **Disk ledger read errors fail loudly.** A failed read of the account file
  used to look like "no such account" — a funded account read as empty, or an
  existing one re-created at nonce 0. It now panics, as `Range` already did. A
  chain refuses writes after `Close` (`core.ErrChainClosed`).
- **The on-disk address index** fsyncs its records before its header claims a
  tip, fsyncs its compaction rename, and no longer swallows a failed write: the
  index stops answering, resets its header, and is rebuilt on the next start.
- **Vault keys are compared as bytes**, so the same key in two hex cases is
  refused as a one-key vault.
- **Script witness malleability (relay policy).** The mempool refuses a script
  spend whose script or witness hex is not lowercase; flipping the case left the
  spend valid with a different txid. Consensus is unchanged.
- **The wasm verifier checks difficulty.** `validateHeaderChain` binds each
  header's `Bits` to the retarget wherever the run holds the window beneath it
  (`core.ValidateHeaderRunDifficulty`) and reports `difficulty_checked`.
- **`dnas invoice pay`** shows the fee and total before asking, and signs that
  fee (`-fee` overrides the estimate). **`dnas faucet`** sends
  `DNAS_API_TOKEN` only to a node on this machine. The invoice seed (the
  mnemonic), the invoice daemon's state and channel files are written with
  fsync + rename.

**Added / Changed**

- **`bytebasefee` consensus upgrade** (`core.UpgradeByteBaseFee`). The base fee
  was charged per byte but moved by transaction *count*, so a block packed to
  `MaxBlockBytes` with a few large transactions read as under-target and lowered
  the price of the scarce resource. From the activation height
  (`-upgrades bytebasefee:HEIGHT`) it follows the parent's non-coinbase
  transaction bytes against `BaseFeeTargetBytes = MaxBlockBytes / 2`.
- **The cost-weighted API limiter** (see Changed below) now prices whole-ledger
  work (`/snapshot`, `/audit`) at 30 tokens, account/window passes at 5, paged
  reads at 2 + 1 per 100 items, proofs, `/metrics` and `/address*` at 3, and
  everything else at 1; a cost above the burst is charged as the burst.

### Added

- **An authorization script VM** ([core/script.go](core/script.go)). Multisig,
  HTLC and the time-delayed vault were each a hard-coded shape: a struct, a
  branch in `verifySender`, an address derivation, a codec block, a CLI command
  and an upgrade. The fifth condition cost the same again, which in practice
  meant the fifth never got written. A bounded stack language replaces the
  shapes: no loops, no backward jumps, a hard cap on script length, stack
  depth, operation count and signature checks, and no access to chain state
  beyond the height. `dnas script new|inspect|spend` builds, disassembles and
  spends; constructors for the four existing shapes are provided, written in
  the language, as the specification by example. Scheduled with
  `-upgrades script:HEIGHT`.

  Two decisions are load-bearing. `OP_CHECKHEIGHTVERIFY` aborts rather than
  pushing a result, so a branch can never depend on *when* a script ran — a
  predicate that verified in the mempool and failed in the block would be a
  transaction whose authorization changes meaning in transit. And the witness
  is data that is never executed, so a spender cannot rewrite the predicate it
  is supposed to satisfy.

- **A name service, committed in the state root** ([core/name.go](core/name.go)).
  Names resolve to addresses, and the resolution is *provable*: the records
  live in the state trie, so a light client can verify both that a name
  belongs to an address and that a name is unclaimed, against a header the
  proof of work covers. A name service you have to trust a server about is a
  phishing surface with extra steps. Registration is a lease — a namespace
  nobody can reclaim is squatted once and then dead. `dnas name
  resolve|list|register|renew|transfer|release`, `GET /name/{name}`,
  `/names`, `/nameproof/{name}`. Scheduled with `-upgrades nameservice:HEIGHT`.

- **Non-fungible assets** ([core/asset.go](core/asset.go)). An issuance may
  carry a sha256 commitment to what it represents, which forces supply to one
  and makes the token permanently unique. The immutability needs no lookup and
  no committed per-asset state: an NFT's id is derived under its own domain
  tag, so a mint or burn naming it cannot reproduce the id and fails authority
  by construction. `dnas spv wallet ... issue TICKER 1 -file PATH` hashes the
  file, because a commitment typed by hand is one nobody checked. Scheduled
  with `-upgrades nonfungible:HEIGHT`.

- **Compact filters are committed in the header** (`UpgradeFilterCommit`).
  Non-inclusion rested on asking several peers and hoping; it now rests on the
  chain's work. The two halves are one change because the first is impossible
  without the second: a BIP158 filter is keyed by the hash of the block it
  describes, so the filter's commitment cannot also be inside that hash.
  Re-keying on `PrevHash` and `MerkleRoot` — fixed before the nonce search —
  breaks the cycle.

- **A Merkle Mountain Range over block hashes in the header**
  ([core/mmr.go](core/mmr.go), `UpgradeHistoryRoot`). A header chain proves
  ancestry only by holding all of it; the accumulator makes "block 10 is an
  ancestor of block 1,000,000" a proof logarithmic in the distance.
  `GET /ancestry?height=N&as_of=M`.

- **Package relay and child-pays-for-parent** ([core/package.go](core/package.go)).
  Admission measured a sender against its *confirmed* balance, so a recipient
  could not spend coin a queued transaction was paying them — even though the
  miner two lines over was ready to put both in one block. The dependency is
  now allowed and bounded (ancestors, descendants, package bytes), and a
  parent is priced by the best package it heads, so a child's fee can unstick
  it. The limits count *foreign* ancestors only: a sender's own nonce run is
  already bounded by `MaxPerSender`, and counting it would have silently
  lowered that from 64 to 25.

- **A binary peer wire format** ([node/wire.go](node/wire.go)). Consensus and
  the block store were binary; the envelope was still JSON, so every relayed
  block was serialized to text, parsed back, and re-encoded to be hashed.
  Frames are self-describing, so a connection carries a JSON handshake and
  binary blocks afterwards without a flag day. The block, header and
  transaction encodings are *exported from core*, not reimplemented.

- **A browser verification bundle**: `core` compiled to WebAssembly
  ([cmd/wasmverify](cmd/wasmverify)), served at `/wasm/`, and used by the
  explorer. `make wasm`.

- **A benchmark suite with a recorded baseline** ([scripts/bench.sh](scripts/bench.sh)):
  `make bench`, `make bench-update`, `make bench-check`.

- **Reproducible release builds**, verified by building twice into two
  directories and comparing ([scripts/verify-reproducible.sh](scripts/verify-reproducible.sh)):
  `make verify-reproducible`. Releases carry a `SHA256SUMS`, signed when
  `DNAS_SIGN_KEY` is set and said to be unsigned when it is not.

- **A fresh address per invoice** (`dnas invoice new -seed S.json`). Two
  invoices for the same amount at the same address could not be told apart;
  SLIP-0010 derivation gives each invoice its own address from one backup
  phrase.

- **`-emptyinterval`**, so an operator can set how long the miner idles before
  minting an empty block. It defaults to one target block time, which is right
  for a network and far too slow for a demo.

- **A disk-backed account ledger** ([core/diskstate.go](core/diskstate.go),
  `dnas node -diskstate`). Committed accounts live in a sorted file,
  `<db>.accounts`; unflushed writes live in an overlay that `Snapshot` copies
  while sharing the file, so a reorg or candidate block costs the overlay rather
  than the ledger. The file is rebuilt by replaying the block log on every start,
  so the log stays authoritative. Memory remains the default.

- **A persistent address index** ([core/addrlog.go](core/addrlog.go)). With a
  `-db`, `-addrindex` keeps an append-only `+`/`-` posting log in
  `<db>.addridx`, stamped with the tip it was built for and reused across
  restarts. RAM holds only each address's record offsets; a query reads that
  address's records alone, outside the chain lock.

- **Atomic reorg persistence** ([core/reorgcommit.go](core/reorgcommit.go)).
  The winning suffix goes to a checksummed side file and a fsynced commit record
  before the block log is truncated; the next open finishes an interrupted
  reorg instead of leaving a poisoned store for hand repair.

- **Multi-peer filter-header checks** ([node/lightclient.go](node/lightclient.go)).
  `dnas spv -peers a,b scan|history` and `dnas fastsync -peers …` fetch the
  filter-header chain over the peer protocol and refuse a split with the API
  node. `fastsync` also checks the served chain against every body it validated
  (`Blockchain.AdoptFilterHeaders`).

### Changed

- **The state root is computed incrementally** ([core/statetrie.go](core/statetrie.go)).
  Every root was built by inserting the whole account set into a throwaway
  store — measured at 2.25s for a 100k-account ledger, paid once per block
  validated, once per block mined, and once per `/stateproof` served, which
  made an unauthenticated read endpoint the most expensive thing a node does.
  The trie is content-addressed, so an update rewrites only the path from the
  changed leaf, and the undo log already names the accounts a block touched.
  At 10,000 accounts: committing a block went from 157ms to 19µs and a state
  proof from 157ms to 5µs, and both curves are now logarithmic rather than
  linear. The node store is a bounded *cache* — a miss falls back to the full
  rebuild, so correctness never depends on it being warm.

- **The API rate limiter is cost-weighted.** It was a flat per-client bucket in
  which `/info` and `/stateproof` cost the same token, which at the default 20
  requests per second let one address demand far more CPU than the limit
  suggests.

### Fixed

- **Review fixes to the above, before release.** A ledger flush that hit a
  read error wrote a short account file instead of failing; the reorg commit
  record was renamed without a directory fsync; the light client looped forever
  on a peer that answered below the requested height; `fastsync` withheld the
  verified balances when the filter-header check failed; and `spv -peers` with
  one address was silently ignored.

- **Every SPV verifier outside `core` was broken.** The explorer's JavaScript,
  the TUI's Go, the PyQt GUI's Python and `scripts/demo.sh`'s Python each
  computed the header preimage starting at `index` — none had been given the
  `Version` field that BIP9 signaling added. All four therefore hashed
  something that was never a header, and reported `VERIFICATION FAILED` for
  valid proofs. The GUI's test built its fixture from the GUI's own hashing, so
  the two agreed with each other and both disagreed with the chain; nothing
  compiles a template literal, so nothing else noticed either. All four copies
  are gone: the explorer calls into `core` compiled to WebAssembly, and the
  TUI, the GUI and the demo delegate to the `dnas` binary, which is the same
  thing the TUI and GUI already did for *signing*.

- **`scripts/demo.sh` had been failing silently** since the target block time
  went from 5s to 60s: it waited 12 seconds for blocks the miner only mints
  every 60, so the chain stayed at height 0 and every subsequent step reported
  an empty wallet. It now runs the miner with `-emptyinterval 2`.

- **`buildAssetIndex` reported a stale supply after a snapshot restore.** The
  rebuild path never applied mints or burns and never set `Issued` at all, so a
  restored node reported the supply as it was at issuance and the issued amount
  as zero — two numbers that disagreed, neither of them right.

## 0.3.0 — never tagged

The release number reached 0.3.0 in [VERSION](VERSION) but no commit was ever
tagged for it (the newest tag is `0.2`), so nothing below shipped under that
number. It is kept as its own section rather than folded into 0.4.0 because
the work is distinct, and labelled honestly rather than described as a
release.

### Fixed

- **A failed reorg can no longer corrupt the block store silently.**
  `reorgLocked` truncates the store to the fork point *before* appending the
  winning suffix, so once the truncate lands there is no old chain left on disk
  to roll back to. A write that failed partway used to leave disk holding a
  prefix of a chain the node was not running, and the next `AddBlock` would
  stack the old chain's continuation on top of it — producing a log that would
  fail to replay on some later restart, long after the disk error that caused
  it. The store is now **poisoned** on any such failure
  ([core/store.go](core/store.go)): every subsequent write is refused with an
  error naming the original cause and `dnas db verify`. This bounds the damage
  rather than preventing it; making the sequence atomic is still open work
  ([ROADMAP.md](ROADMAP.md) §1).

- **A refused reorg is no longer silent.** When the finality guards decline a
  reorg that fork choice preferred, the node may have stopped following the
  network's chain — permanently, since the same guard refuses the same switch
  every time. That was returned as a bare error, discarded at the call site and
  counted nowhere, so a diverged node looked perfectly healthy: peers connected,
  fresh tip, not behind by its own reckoning. It is now a typed
  `core.ReorgRefusedError`, counted with a high-water depth and reason, logged at
  WARN with an explicit recovery action, reported by `/reorgs`, exported as
  `dnas_reorgs_refused_total`, and surfaced as a `/health` failure reason.

- **The state root is a trie root, so absence is provable.** The header used to
  commit a Merkle fold over the sorted account set, which proves membership and
  nothing else: a prover who omitted a leaf produced a tree a client could not
  distinguish from the truth, so "holds nothing" and "I am not showing you this"
  looked identical. A light client had no way to reject a forged "you were never
  paid". The header now commits a trie root ([core/state.go](core/state.go)) —
  a key's position is fixed by the key, so landing on an empty slot IS the proof
  — and `/stateproof` answers for an address it has never seen instead of
  returning 404. **Consensus change**: genesis and every block hash after it
  differ.
- **Block time 5s → 60s, and the finality window is now named and guarded.**
  `MaxReorgDepth` (100 blocks) at a 5-second block time tolerated about eight
  minutes of divergence, so any partition longer than a coffee break left both
  halves needing a rollback consensus refuses — the deep-reorg guard turned an
  attack into a permanent split. `FinalityWindow` makes the trade-off explicit
  and a test fails if it drops below 30 minutes. At 60s the window is **1h40m**;
  raising the block time rather than the depth avoids dragging `MinPruneKeep`
  with it, so pruning is unaffected. Fast local chains come from `-regtest` and
  `POST /generate`. **Consensus change.**

### Performance

- **Store compaction no longer freezes the node.** It is O(whole store) and ran
  inside the chain's write lock on the block-application path, so on a pruning
  node every 128th block stalled the miner, every API read and every peer handler
  for a full file rewrite (49ms on a 198 KB store, growing with the file). It is
  now snapshot-under-read-lock, stage-with-no-lock, swap-under-write-lock. Worst
  append after: 20.5ms against a 24.5ms no-pruning baseline — the spike is gone.
- **The block store is a compact binary format**, not JSON. Records stored every
  hash, key and signature as hex text; they now store raw bytes behind one
  encode/decode pair ([core/storecodec.go](core/storecodec.go)). **79% of the
  JSON size and 5.1x faster to decode** on a 200-transaction block, which is what
  startup pays. An older JSON store still loads — the leading byte distinguishes
  them.
- **Timestamp validation uses network-adjusted time.** It read the local clock,
  so one machine's wrong clock was that machine's consensus problem. Peers report
  their clock at handshake and the node applies the bounded median
  ([core/nettime.go](core/nettime.go)); the median resists a lying minority, the
  70-minute bound resists a lying majority, one peer is ignored, and the system
  clock is untouched.
- **Block assembly is ~188× faster on a full mempool.** `Mempool.Select` used to
  rescan the whole pool once per chosen transaction, re-deriving every
  candidate's hash and canonical size on each pass — O(pool × block) sha256
  work, which made building a block cost far more than mining one should. It now
  computes everything static once up front, and exploits the fact that only one
  transaction per sender can ever be ready (readiness needs an exact nonce match,
  and the pool holds at most one transaction per `(sender, nonce)`), so each
  round examines one head per *sender* rather than the whole pool. Measured on a
  2000-transaction pool building a full block: **5.7 s → 30 ms**.

### Consensus

These change what a node accepts. The two header changes below alter every block
hash, so a store written by an earlier build does not replay — which is what the
golden vectors in [core/testdata/consensus_vectors.json](core/testdata/consensus_vectors.json)
are there to make loud rather than silent.

- **Supply conservation is a RULE, not a report.** `minted − burned ==
  circulating` was tracked and printed: a node whose accounting had silently
  inflated the supply reported `consistent: false` and went right on building on
  the block that did it. Applying a block must now change the coin held by
  accounts by exactly its subsidy minus the base fee its transactions burned, and
  change each asset's total only by what that block issued, minted or burned
  ([core/conservation.go](core/conservation.go)).

  Stating it per block rather than chain-wide is what makes it affordable: the
  delta is read from the undo log, so it costs the block's own footprint rather
  than a walk of the ledger, and summing the per-block identity over a chain
  gives back the global one. It is deliberately NOT height-activated, unlike the
  rules in `upgrade.go`: those are tightenings that can refuse a transaction which
  was legal when it was mined, and this one cannot — a chain that fails it was
  already invalid under the rules that produced it.

- **Block headers carry a `Version`, and rule changes can be put to a miner
  vote.** Upgrades activated at a height every operator had to be told by hand,
  and nothing checked that the hashpower actually producing blocks understood the
  new rule. A BIP9 deployment claims one bit of the new field; when a window of
  blocks meets the threshold the rule LOCKS IN and activates one whole window
  later ([core/versionbits.go](core/versionbits.go)). A locked-in deployment has a
  known height, which is exactly what the existing upgrade table consumes, so
  every validation rule still just asks `IsUpgradeActive`. A reorg that unwinds a
  lock-in withdraws the height again, because a rule that stayed on by the
  strength of a discarded branch would have the node validating against a chain
  nobody else is on. Configure with
  `-deployments name:bit:start:timeout:window:threshold`, vote with
  `-signalbits`, watch with `/deployments`. **Consensus change.**

- **Unique coinbase transactions (BIP34)** — the `uniquecoinbase` upgrade. A
  coinbase committed only (recipient, amount), so two blocks paying the same
  miner the same subsidy had the same txid and an inclusion proof for one could
  only ever point at one of the blocks. From the activation height a coinbase
  carries the block's height in its `Nonce`, which no two blocks share. It is the
  first real user of the version-bits mechanism above.

- **Assets can be minted and burned by their issuer** — the `assetops` upgrade. A
  supply was fixed at issuance forever. It is height-activated because a holder of
  a fixed-supply asset knows the issuer cannot dilute them, so turning it on
  changes what they are trusting.

  Authority is checked without a lookup. "Only the issuer may mint" looks like it
  needs the asset registry, but that registry is DERIVED state no header commits,
  so a validation rule reading it would depend on nothing. An asset id is
  `sha256(issuer | ticker | nonce)`, so an operation naming its ticker and issuing
  nonce PROVES the sender is the issuer by reproducing the id
  ([core/asset.go](core/asset.go)). Freeze authority and fees paid in an asset are
  still open — both need state the root does not commit yet.

### Networking

- **Transactions are announced and pulled, not pushed to everyone.** Every
  transaction went to every peer in full, so a node with eight peers sent the same
  body eight times, seven of them to peers that already had it.
  `MsgTxInv`/`MsgGetTx`/`MsgTxs` ([node/txrelay.go](node/txrelay.go)) replace all
  but one of those copies with 64 bytes, gated on the `txinv` capability so an
  older peer loses nothing.

  The detail that makes it correct rather than merely smaller: an announcement is
  NOT recorded in the seen set. "Seen" means "we have it and processed it", and
  marking a transaction on its announcement would mean that a peer which announced
  and never delivered made it permanently unfetchable from anyone else. Requests
  are tracked separately — one in flight per id, with an expiry — so eight peers
  announcing the same id produce one download, and a peer that goes quiet does not
  block the transaction forever. Dandelion++ is untouched: its stem still pushes
  the body, because the bandwidth argument does not apply to one peer and the
  extra round trip would widen the timing signal the stem exists to hide.

- **Compact block relay.** A block was announced as a hash and pulled in full, so
  every peer downloaded every transaction a second time at exactly the moment
  latency costs the network the most wasted work. A compact block
  ([node/compactblock.go](node/compactblock.go)) sends the header, the coinbase and
  8-byte short ids; a peer rebuilds the block from its own mempool and asks only
  for what it lacks.

  Two things make it safe. The short ids are KEYED BY THE BLOCK HASH, so a
  colliding transaction cannot be prepared in advance — the hash does not exist
  until the proof of work is found. And a reconstruction is checked against the
  merkle root the header commits before it is believed, so an honest short-id
  collision costs one round trip rather than a wrong chain.

- **A Stratum-shaped mining pool.** Shares existed with no pool around them: one
  target for every miner however fast, no payout scheme, no persistence, no
  authentication. `dnas node -stratum :3333` ([node/stratum.go](node/stratum.go))
  gives each connection its own extranonce (written into the coinbase memo, so two
  miners on one tip search different spaces rather than racing over identical
  nonces), its own difficulty retuned toward one share every ten seconds, and
  PPLNS payouts weighted by each share's own difficulty
  ([node/pool.go](node/pool.go)) — so what a miner earns tracks the work it did
  and not the shares it happened to submit. `/pool` says what the pool owes on the
  next block it finds.

  It is deliberately NOT Bitcoin-compatible, and says so: Stratum V1's job
  encoding is built around Bitcoin's 80-byte header, so a cgminer pointed at this
  port would hash the wrong bytes. The framing, the method names and the session
  lifecycle are Stratum's; the job carries a DNAS block.

- **The reorg log, share ledger and payout window survive a restart.** All three
  were in-memory rings, so a restart lost exactly the record you want after an
  incident and cost a pool its accounting. The reorg ENTRIES are restored and the
  reorg COUNTERS deliberately are not: `refused: 3` means "since this node
  started", and an operator needs to know whether those happened in this run.

### Changed

- **Block templates are deterministic.** Fee-rate ties in `Mempool.Select` now
  break on the transaction hash instead of on Go's map iteration order, so two
  nodes holding the same mempool build the same template rather than merely
  equally good ones.
- **The version comes from the [VERSION](VERSION) file**, not from `git
  describe`. The old scheme could not read a version from the source alone: the
  e2e container has no `.git` (it is excluded by `.dockerignore`) and a source
  tarball has none either, so both fell back to a hard-coded `0.1.0` or reported
  `dev`. `scripts/version.sh` now reads the file and adds the git detail only
  when git is there to supply it (`0.3.0`, `0.3.0+g1a2b3c4`,
  `0.3.0+g1a2b3c4.dirty`). The e2e image stamps its binary too.

### Added

- **Unidirectional payment channels** — `dnas channel`
  ([cmd/dnas/channel.go](cmd/dnas/channel.go)). A stream of payments settles with
  ONE transaction on the chain: two parties lock funds in a 2-of-2, pass
  signed-but-unbroadcast settlements between themselves for as long as they like,
  and publish only the last. No consensus change: it is a protocol over a multisig
  address, `LockUntil`, multi-output transfers and the partial-signature envelope,
  all of which already existed.

  Two properties carry it, and both fall out of the account model. Every
  transaction that can spend the channel uses the SAME nonce, and an account's
  nonce advances exactly once, so of all the alternatives at most one can ever
  confirm — an old settlement is not a second payment, it is a dead one. And
  because the balance only moves one way, the newest settlement is also the one
  paying the receiver most, and only the receiver can complete it; no revocation
  or penalty machinery is needed, which is the reason this stops at
  unidirectional.

  The one rule that cannot be relaxed is an ordering one, so the tool enforces it:
  `channel fund` refuses to broadcast until the funder holds a refund the RECEIVER
  has countersigned. Without it, a receiver who vanishes keeps the capacity
  forever.

- **`dnas doctor`** — one command that runs the operational checks an operator
  would otherwise have to know to run by hand
  ([cmd/dnas/doctor.go](cmd/dnas/doctor.go)). Every number it reads was already
  exposed by `/info`, `/health`, `/metrics` and `/reorgs`; what those do not do is
  say which numbers MATTER or what a bad one means. That knowledge had been
  accumulating in this project's prose, and prose is not something you can run
  before going to bed. Each finding is a thing that goes wrong, how it is visible,
  and what to do about it — refused reorgs first, then peer count, outbound
  address-group concentration, clock skew against peers, orphan backlog, and an
  untokened write API on a non-loopback address. Exits non-zero when something is
  wrong, so it works from cron.

- **An OpenAPI 3.1 document at `/openapi.json`**, generated from the same route
  table that registers the handlers ([api/routes.go](api/routes.go),
  [api/openapi.go](api/openapi.go)). Registration used to be forty-odd
  `mux.HandleFunc` lines with a trailing comment each — readable, and not a
  description a machine can act on, so all four clients in this repo hand-rolled
  their own idea of what the endpoints return and nothing caught the day one of
  them drifted.

  Every response and request type is now named, and the schemas are derived by
  REFLECTION over the Go structs, so a renamed field renames itself in the spec.
  Tests walk the table and fail on an endpoint with no summary, a path parameter
  that is not declared, a `$ref` that does not resolve, a duplicate operationId —
  and, the one that matters most, on any route marked as requiring the token that
  does not actually refuse an unauthenticated request. Publishing a security
  property the server does not have would be worse than publishing none.

- **`dnas invoice serve`** — a watch-only daemon over a directory of invoices
  ([cmd/dnas/invoiceserve.go](cmd/dnas/invoiceserve.go)). `invoice watch` was a
  foreground poll over one file; when the terminal closed, the watching stopped.
  Its delivery guarantee is deliberately the opposite of the node's: the node's
  webhooks are at-most-once behind a bounded queue, which is the right trade for a
  node and the wrong one for money, so this keeps its state on disk and re-POSTs
  every pass until the receiver answers 2xx. A webhook endpoint that was down for
  an hour is told about the payment when it comes back.

- **bech32m addresses, as an interchange encoding**
  ([wallet/bech32.go](wallet/bech32.go)). The canonical spelling's checksum is
  enforced by consensus already, so what was missing was the QUALITY of the error
  detection: a truncated hex checksum says "these bytes are wrong" and nothing
  more. Bech32's is a BCH code over an alphabet that excludes the characters
  people confuse (1/l, 0/O, b/8), it catches up to four wrong characters, and it
  is case-insensitive so an address survives being read aloud. A test asserts that
  every single-character substitution and every transposition is rejected.

  It is NOT a second consensus format, deliberately. The same 20 bytes have two
  spellings and every user-facing entry point normalizes to the canonical one
  before signing; teaching consensus about both would give one owner two state
  keys, so coin sent to `dnas1…` would sit in a different account from coin sent
  to `dnas…`.

- **SLIP-0010 HD derivation** ([wallet/slip10.go](wallet/slip10.go)), checked
  against the standard's own Ed25519 test vectors, on
  `m/44'/9999'/account'/0'/index'`. The old scheme was invented here, so a
  mnemonic written down could only ever be restored here; it stays reachable as
  `-legacy` so existing mnemonics still reach their coin. What standard derivation
  does not buy is an extended public key, and it cannot: BIP32's public derivation
  works because a secp256k1 public key is a point you can add to, and an Ed25519
  public key is a hash of a scalar. Every level is hardened, and a watch-only
  export stays a list of addresses.

- **A monitoring bundle** — a 27-panel Grafana dashboard AND 15 Prometheus alert
  rules ([scripts/monitoring/](scripts/monitoring/)). A dashboard with fifty
  series and no alerting is a dashboard nobody opens. The rules are failure modes
  this project actually found: `DnasReorgRefused` first, because a diverged node
  has peers, a fresh tip and by its own reckoning is not behind, so nothing else
  would notice it. A test scrapes a live node and fails if either file names a
  metric that is not exported — a renamed series turns a panel into a flat line
  and an alert into one that can never fire, and both look exactly like nothing
  being wrong.

- **Charts and a rich list in the web explorer.** Five sparklines over time —
  difficulty, base fee, block interval, transactions per block, fees per block —
  drawn as inline SVG the page renders itself, because it is served by the node
  and must work with no internet. This needed a new endpoint after all:
  `/chainstats` summarizes a window into single numbers, which cannot show a
  quantity MOVING, so `/series` serves the per-height series. `/richlist` ranks
  holders through a bounded min-heap, so one request cannot sort a whole ledger.

- **`dnas tx export`** — an address's whole history as CSV or JSON
  ([cmd/dnas/export.go](cmd/dnas/export.go)), for accounting. It resolves each
  transaction into what it did TO THAT ADDRESS, because the same transaction is a
  debit for its sender and a credit for its recipient, and a fee is a cost rather
  than a payment — charged to the sponsor when there is one.

- **A hardened systemd unit and an RPM** ([scripts/packaging/](scripts/packaging/),
  `make rpm`). The unit sets `ProtectSystem=strict`, an empty capability bounding
  set, a syscall filter and one writable path, and keeps the API token in an
  `EnvironmentFile` rather than on a command line every local user can read out of
  `/proc`.

- **Differential fuzzing** ([core/difffuzz_test.go](core/difffuzz_test.go)). The
  existing targets checked that nothing panics, which finds crashes and is not
  what is most likely to be wrong: a consensus bug is usually a correct-looking
  function computing a subtly different answer, and it will not crash. Six new
  targets check the real implementation against a from-scratch oracle written to
  be obviously correct rather than fast — including a trie built in the REVERSE
  order, so an insertion-order dependence in the state root would show up, and a
  full state rebuild compared against what the undo log produced after a real
  reorg.


- **Consensus can check recipient addresses** — the `checkedaddresses` upgrade
  (`-upgrades checkedaddresses:HEIGHT`). Consensus validated only that an address
  was not absurdly long, so a buggy client could burn coin to a typo; every
  client checked before signing, but that is a convention, not a rule. Once
  scheduled, every address a transaction names — sender, each recipient, the fee
  payer — must be well-formed and checksummed. Height-activated, so an existing
  chain replays unchanged. It cannot recover coin already sent to a malformed
  address, and it does **not** change the address format: moving to bech32 is a
  separate change and is deliberately not bundled in.
- **Pruning now bounds disk, not just memory.** The append-only log is compacted
  to match the pruned chain, amortized and atomic. Because dropping bodies drops
  the transactions that produced the balances, a verified state snapshot is
  written beside the store and `Open` bootstraps from it the way a fast-synced
  node does — a snapshot that does not hash to the header's state root is
  rejected rather than becoming the node's ledger. `dnas db compact -keep N` runs
  it offline; `dnas db verify` reports which heights it could and could not
  re-check; `/info` and `dnas_store_bytes` expose the size. Pruned heights keep a
  header-only record (linkage, MTP and the retarget need them), so the saving is
  the transaction bodies — large on a busy chain, near zero on empty blocks.
- **Golden consensus vectors.**
  [core/testdata/consensus_vectors.json](core/testdata/consensus_vectors.json) is
  a language-neutral corpus of every consensus-visible value: 24 transactions
  across all three networks with their signing preimages, canonical encodings,
  txids, sizes and validity verdicts, plus address and script derivations, asset
  ids, the halving schedule, the compact-target encoding, merkle and state roots,
  header preimages and the fee split. Generated and verified from
  [core/vectors_test.go](core/vectors_test.go); documented for implementers in
  [core/testdata/README.md](core/testdata/README.md). It cannot prove the spec is
  right — a corpus agrees with whatever produced it — but it does mean a
  consensus-visible value can no longer move without a test failing that names
  the field.
- **An outbound address manager, closing the outbound eclipse vector.**
  Inbound connections have had eclipse caps for a while; outbound selection had
  none, so the first `maxpeers` addresses pulled out of a Go map got the slots
  and an attacker who gossiped nine addresses in one /16 stood a good chance of
  owning all of them. [node/addrman.go](node/addrman.go) adds tried/new tables —
  addresses that completed a handshake are preferred over ones merely gossiped —
  bounded and bucketed by network group, and **caps live outbound connections per
  group** (2 of 8 slots), so filling a node's outbound set now needs addresses in
  four distinct ranges. The tried table persists across restarts (`addrs.json`).
  Bucketing is by /16 rather than by ASN, which raises the cost of an eclipse
  rather than settling it; that limit is stated in the ROADMAP and the threat
  model rather than glossed.
- **DNS seed bootstrapping** (`-dnsseeds`, [node/dnsseed.go](node/dnsseed.go)).
  Joining a network previously meant being told somebody's address out of band.
  Seeds are consulted only when the node is short of addresses of its own, their
  results enter the `new` table with no special standing and under the same
  diversity cap, and one dead seed does not block the others.
- **An authenticated state trie** ([core/trie.go](core/trie.go)): a
  content-addressed, path-compressed sparse Merkle trie keyed by the hash of the
  address, with membership **and absence** proofs, a pluggable `NodeStore`, and
  O(depth) updates (~16µs at 10 000 accounts, flat as the ledger grows).
  **Not yet wired into consensus** when it landed; it became the state root
  later in this cycle (see *Fixed* above).
- **A threat model** ([THREAT-MODEL.md](THREAT-MODEL.md)): assets, adversaries,
  what each defence assumes, what is explicitly out of scope (majority hashpower,
  side channels, supply chain), and where an outside reviewer should attack
  first. It is not an audit and says so.
- **Request bodies on the HTTP API are size-bounded.** Every write endpoint
  decodes through `decodeBody`, which wraps the body in an
  `http.MaxBytesReader` and answers **413** before parsing — 64 KiB for the
  small control payloads, 4× `MaxRelayTxBytes` for a transaction, 4×
  `MaxBlockBytes` for a block. Previously the read side was paged and the P2P
  side capped a frame, but a POST body had no bound at all: the only thing
  between a request and an arbitrarily large allocation was the size check that
  ran *after* the whole body had been decoded into memory. The cap is on the
  reader rather than on `Content-Length`, so a request that understates its
  length is still cut off mid-stream.
- **`/metrics` covers what the node actually knows** — 45 series, up from 12.
  Added reorg totals and depth, orphan count, ban scores and the threshold,
  hashrate and block intervals, supply (minted / burned / circulating), tip age,
  blocks-behind, mempool bytes, and webhook delivery counters. All of these
  existed already but only as JSON spread across `/reorgs`, `/chainstats`,
  `/bans`, `/supply` and `/health`, which is the wrong shape for the one
  consumer that wants them continuously. Five more cover the address manager,
  of which `dnas_outbound_groups` is the one to alert on: a node whose outbound
  peers all sit in one network group is cheap to eclipse however many peers it
  appears to have.
- **`dnas:` payment URIs are read, not just printed.** `dnas invoice new` has
  always emitted `dnas:ADDRESS?amount=…&memo=…&ref=…` and nothing ever parsed
  one back, so the payer still read the address off it and retyped it — which is
  precisely the step the format exists to remove, since consensus does not
  validate recipients and a typo that keeps the length burns the coin.
  `core.BuildPaymentURI` / `core.ParsePaymentURI` ([core/uri.go](core/uri.go))
  are now the canonical pair, and parsing **checksum-validates the address**.
  Every surface that would be handed one reads it: `dnas invoice pay -uri`,
  `dnas spv wallet send <uri>`, the TUI send prompt, the web explorer's send
  form and the PyQt client. Each fills in the amount and memo the URI carries;
  an amount typed alongside one that disagrees is **refused** rather than
  silently overridden, because the payee matches on (address, amount) and paying
  a different amount is the same as not paying.
- **This changelog**, and a regression test tying it to the VERSION file.

### Known gaps

- **The state trie is the state root, but the ledger is still resident.**
  `applyBlock` reads and writes a `map[string]Account`, so memory bounds the
  ledger, and the root is rebuilt from the whole account set per call rather than
  updated incrementally. Both need a state accessor threaded through the
  application path plus a disk-backed node store. ROADMAP §1 records the work.
- **Channels are unidirectional, and assets have no freeze or renounce.** Both
  stop where they do for the same kind of reason: a bidirectional channel needs
  revocation and penalty transactions, and freeze/renounce need per-asset or
  per-holder state the state root does not commit. Half-shipping either would be
  worse than not shipping it.
- **bech32 is interchange, not consensus.** Teaching consensus both spellings
  would give one owner two state keys, so coin sent to `dnas1…` would sit in a
  different account from coin sent to `dnas…`.
- **No independent audit.** The threat model was written by the same hands that
  wrote the code and inherits its blind spots. ROADMAP §7 still lists this open.

### Documentation

- `dnas help` listed 24 of the 31 flags `dnas node` accepts; the missing seven
  (`-prune`, `-webhook`, `-apirate`, `-apiburst`, `-console`, `-faucetamount`,
  `-faucetcooldown`) are now there, along with a mention of the interactive
  console, which the help text never acknowledged existed. A test now reads the
  flag names back out of `runNode`'s own source and fails if the help text and
  the binary disagree in either direction.
- DESIGN.md §17 was missing `DefaultMempoolSize`, `DefaultMempoolBytes`,
  `MinPruneKeep` and the API rate-limit defaults.
- DESIGN.md and QUICKSTART.md gained tables of contents (23 and 37 sections
  respectively, neither previously navigable).
- Two ROADMAP items contradicted each other about whether P2P frames were
  bounded; they now agree on what is actually true (a coarse 64 MiB cap, no
  per-message-type limits).
- Several claims had gone stale against the code and are now corrected: DESIGN.md
  §21 and this file's own "Known gaps" both still said the state trie was "not
  yet wired into consensus" *while the Fixed section above recorded shipping it*;
  ROADMAP §6 listed "Binary block bodies on disk" twice, once struck through as
  done and once still open below it; and the README's limitations still described
  client-side-only address checksums, membership-only state proofs, HMAC-SHA512
  HD derivation, a share ledger lost on restart, and pruning that did not touch
  the store — all of which had since changed.

### Earlier in this cycle

Summarized from git history between the `0.2` tag and this release:

- A large feature round ("Integrity"): fee sponsorship, 2-of-3 escrow, on-chain
  file anchoring, invoices with SPV-verified settlement, spending from a
  multisig account, time-delayed vaults, native-asset tooling, chain-store
  tooling (`dnas db`), the operator commands (`peers`, `stats`, `reorgs`,
  `health`), the interactive console, per-client API rate limiting, and a
  light-client header cache.
- Hash-time-locked contracts and coin-for-asset atomic swaps.
- Finality checkpoints, and consensus upgrades activated at a fixed height.
- A binary, length-framed block store replacing whole-file rewrites.
- A containerized end-to-end suite (`make e2e-docker`) that runs with no
  network, a read-only root and no privileges.
- A node-lifecycle race fix, and a review round that tightened transaction
  sanity rules and multisig verification limits.

## 0.2 and earlier

See the git history. This file did not exist yet.

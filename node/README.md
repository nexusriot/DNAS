# node

Module `github.com/nexusriot/DNAS/node` — the peer-to-peer daemon.

- `Node` / `Config` — ties the chain, mempool and wallet to the network and the
  miner. Handles inventory-based block gossip, headers-first ranged sync,
  transaction gossip, discovery, and most-work consensus with reorgs.
- **Mining & regtest** — `buildBlock` assembles a candidate (selecting mempool
  txs, setting its `StateRoot` via `chain.NextStateRoot` and `BaseFee` via
  `chain.NextBaseFee`, and paying the coinbase `reward + tips` with the base fee
  burned) and `commitMined` applies and gossips it. A candidate whose state root
  cannot be computed is never hashed: the `core.TxRejection` names the offending
  transaction, which is dropped from the mempool before reassembling, so one
  unmineable transaction cannot stop block production; both are shared by the miner
  loop and `Node.Generate`. The nonce search aborts when the tip moves (rebuild on
  the winner) and an idle miner wakes on a new mempool transaction. A block with no
  transactions in it waits `Config.EmptyBlockInterval` first (default one
  `TargetBlockTime`) so an idle network isn't flooded with empty blocks — local
  mining policy, not consensus, which is why a devnet or test can lower it. In
  **regtest** mode (`Config.Regtest`, `Node.Regtest`) `Node.Generate(n)` mines N
  blocks immediately to the node wallet — bypassing the interval and the mining
  toggle — the primitive behind `POST /generate`.
- `sync.go` — sync liveness. Every ranged block request is recorded against the
  peer it went to; a `syncLoop` tick drops (and ban-scores) a peer that has not
  answered within `blockRequestTimeout` and frees its slot, and keeps up to
  `maxSyncPeers` ranges in flight across different peers (never to a light
  client). Without this a peer that answers pings while serving no bodies
  stalls catch-up indefinitely. The network's best height is the max over
  CONNECTED peers of what each has PROVEN — raised only by header batches that
  validate including the expected difficulty, or by blocks that connect; a bare
  `inv` no longer moves it, and it falls when the peer leaves. A `blocks` answer
  counts only if it matches the request outstanding with that peer.
- `blocksched.go` — the block-download scheduler. Each peer is scored on what
  it delivers (EWMA of blocks/s from request to answer; an unmeasured peer is
  ranked as good as the best measured one so it gets tried, ties go to the lower
  round trip) and asked for a window sized to that rate (`minBlockWindow` to a
  full batch). It works from GAPS — heights a validated header names that are
  neither in flight nor buffered — so a short answer, a departed peer or a
  retired request is re-asked at once; the lowest gap goes to the fastest idle
  peer, and nothing is requested further ahead than the orphan pool can hold
  (`orphanPoolCapacity` overall, `maxOrphansPerPeer` per peer). A range blocking
  the tip that runs well past its peer's own rate is STOLEN (re-asked of a faster
  idle peer); once filled elsewhere the slow request is retired without a ban.
  Only a peer that answers nothing within `blockRequestTimeout` is a staller.
  A batch overlapping blocks already held is trimmed and treated as an
  extension, not a fork. `/peers` shows `dl_blocks_per_sec`/`dl_window`;
  `/metrics` has `dnas_sync_*`.
- `forksync.go` — a fork is resolved by the SUFFIX, in ranges. The peer's
  headers say where its chain leaves ours; bodies come `maxBlocksBatch` at a time
  and a reorg is attempted on what has arrived. A full batch that loses the fork
  choice is held (bounded by `maxForkBlocks` and `maxForkBytes`, and only blocks
  carrying their own proof of work) and the next range is requested from the same
  peer. There is no whole-chain message: `getchain`/`chain` were the fallback for
  a suffix that was refused or did not win, and re-ran the same fork choice and
  finality guards over the same blocks. A refused reorg is counted where the
  suffix is refused (`noteRefusedReorg`), and non-linking headers are answered
  with a fresh locator, throttled per peer.
- `identity.go` — the node's NETWORK identity key, deliberately separate from
  the wallet: `MsgIdentity` carries the identity's public key and a DNAS address
  is a hash of a public key, so sharing them publishes the address holding the
  node's coin (and undercuts the Dandelion++ origin privacy below). Defaults to
  `nodekey.json` beside the chain; a node given none falls back to the wallet and
  warns.
- `peerinfo.go` — `Peers()` reports every live connection in full (identity,
  version, capabilities, direction, uptime, ban score, whether a block request is
  outstanding); `Bans()`/`Unban()` expose and clear the scores that were
  previously kept, persisted and unreachable; `AddPeer()`/`DropPeer()` manage
  connections at runtime.
- `reorghist.go` — a bounded ring of the chain switches this node has lived
  through (depth, fork height, both tips, transactions re-queued) plus lifetime
  counters. The event stream announces a reorg once and forgets it.
- `logging.go` — log levels (`error`/`warn`/`info`/`debug`) and an optional
  one-JSON-object-per-line form, wrapping the standard logger so any remaining
  `log.Printf` still lands at info.
- **Self-connection detection** — a handshake that returns our own identity is
  closed and the address recorded as a self-alias (`peerbook.noteSelf`), so it is
  never dialed or gossiped again. Addresses cannot settle this: a node
  advertising `:3000` is reached as `localhost:3000`.
- `shares.go` — the pool-facing half of external mining. `WaitForTip` powers the
  template **long poll** (`/blocktemplate?longpoll=1&prev=HASH`), so a miner starts
  on a fresh candidate the moment the old one dies instead of hashing a dead one;
  `SubmitShare` accepts a candidate that met the easier **share** target, credits
  its coinbase address in a ledger (`Shares`), and submits it as a block if it also
  met the real target. None of it is consensus — the ledger is node-local and
  nothing is written to the chain.
- `faucet.go` — hands out coin from the node's own wallet on a network whose
  parameters permit one (never mainnet, by definition rather than by policy), and
  only when the operator sets `Config.Faucet`. Rate-limited per recipient and per
  requester, with a refused request stamping nobody's cooldown.
- **Mempool reconciliation** — a node asks each peer once, via `MsgGetMempool`, for
  the transactions it has pending, so one that was down when a payment was
  broadcast learns of it on connect. The request waits until catch-up completes:
  admission is checked against confirmed state, so a node still syncing would
  reject everything it was told.
- `orphan.go` — `orphanPool`: bounded buffer of blocks whose parent has not
  arrived yet (out-of-order parallel ranges), connected as soon as the parent
  lands instead of being refetched. Admission needs a validated header naming
  the block plus `SelfValid`, and each source peer may hold at most one batch.
- **Lifecycle** — `Start` launches the accept loop, a dial loop per known peer, the
  sync loop and the miner; `Shutdown` closes an internal quit channel they all select on (plus the
  listener, to unblock `Accept`), so a stopped node stops mining, accepting and
  redialing rather than leaving loops running. It is idempotent, so a daemon that
  shuts down on a signal and a test that registers it as cleanup can both call it.
- `secure.go` — `secureConn`: an X25519 handshake + AES-256-GCM encrypted,
  length-framed message stream, with a key per direction, counter nonces the
  reader requires in order, and frames of at most 1 MiB (a longer message
  spans several). The handshake opens with a transport version byte
  (`TransportVersion`, `MinTransportVersion`); the session runs at the lower of
  the two sides' versions, and each side's byte is bound into its send key so a
  rewritten byte breaks the session rather than downgrading it. **Permissionless by default** — with no network key
  the handshake is anonymous (anyone may connect); a non-empty key authenticates a
  private net (HMAC-gated). Returns a session id used to bind node identities.
- Node identity: after the encrypted handshake, each side signs the session id
  with its Ed25519 key (`MsgIdentity`) to prove who it is (open net or not).
- `pin.go` — identity pinning: a configured peer `<pubkey>@host:port`
  (`ParsePeerAddr`) must prove that key on every dial, or the connection is
  dropped. Pins come from `-peers` or `AddPeer` (`/addpeer`), never from gossip,
  and a pinned address is never gossiped with its pin. The node logs its own
  identity at startup in pin form, and the API reports it in `/info`.
- `socks5.go`, `onion.go`, `dial.go` — outbound dials, including `.onion`
  addresses through a SOCKS5 proxy (`Config.Proxy`; `ProxyAll` sends every
  dial through it). `SetDialProxy` is the process-wide setting the light
  client uses.
- `nat.go`, `upnp.go`, `natpmp.go` — hidden-service advertisement from a
  Tor hostname file, and best-effort UPnP / NAT-PMP port mapping. A failed
  mapping is logged; the node keeps running.
- `lightclient.go` — the peer-protocol light client: `dialLight` (handshake,
  identity, optional pin, version), `FetchCFHeaders` / `CompareCFHeaderChains`
  for filter headers, and `FetchHeadersAfter`, which sends a locator and returns
  the peer's headers after the fork point — what `dnas spv -peers` uses to
  cross-check the API node's tip. `getheaders` is always answered, with an empty
  batch naming its start height when the peer has nothing newer.
- Eclipse/DoS resistance: inbound connections are admitted (`admitInbound`) under
  a total and per-IP-group cap (loopback exempt); each peer read loop runs a
  token-bucket `rateLimiter` (`ratelimit.go`), and what a peer may make us
  SERVE is bounded in bytes by a per-peer upload budget (`byteBudget` in
  `peer.go`: 4 MiB/s, 64 MiB burst; a `getblocks` answer is cut short when it
  runs dry). The orphan pool is bounded in **bytes** as well as in count
  (`orphan.go`), takes only blocks a validated header names (the header passed
  linkage, PoW and the EXPECTED difficulty), and caps each peer's share
  (`maxOrphansPerPeer`).
- `peer.go` — one connected peer: a bounded **send queue** (1024 messages)
  drained by its own writer goroutine, so `broadcastExcept`/`announceTx`/
  `announceBlock` never wait on a slow peer (a peer whose queue fills is
  dropped); its proven best height; the address it is KNOWN to be (`verified`:
  the dialed address, or an inbound hello only when it names the connection's
  own IP — `connectedTo` uses this, never the self-claimed hello); and its
  counters (bytes and messages in/out by type, ping RTT, queue drops, upload
  bytes), surfaced in `Peers()` and the node-wide `P2PStats()`.
- `p2pv3.go` — the protocol-version-3 handlers: `getdata` by hash with
  `notfound`, `reject`, `feefilter` updates, upload budgeting, and timestamped
  address gossip (`Addrs`: address, last-known-good time, capabilities) with
  stale/future/non-serving entries screened out. Gossip only feeds the
  addrman; dials are chosen by `addrman.Select`.
- `ban.go` — `banbook`: ban scoring. Failed handshakes are scored by IP (loopback
  exempt; IPv6 by its /64); post-authentication fraud (bad header chains, headers
  at the wrong difficulty, or blocks failing their own `SelfValid` PoW/merkle
  check) by identity. A plain fork is not penalised. Reaching the threshold
  **disconnects** the peer (`Node.misbehaving`); scores below it decay (one
  point per 6 minutes); a ban lasts 24 hours; the table and `bans.json` are
  capped at 4096 entries (least-recently-touched scores evicted first).
- Keepalive: an established connection is pinged (`ping`/`pong`) and dropped if it
  falls silent past an idle read deadline, so a dead peer doesn't leak a slot. A
  version-3 ping carries a nonce the pong echoes, which measures the RTT.
- **One session per identity** (`admitPeer`): a duplicate is refused; when two
  nodes dial each other, the connection dialed by the lower identity survives on
  both ends.
- `peerbook.go` — known-peer bookkeeping for discovery: dedup, self-exclusion
  and an outbound-dial cap. The book is capped (4096 entries, addresses ≤ 262
  bytes) and `getpeers` answers a bounded sample, so gossip cannot grow it
  without bound.
- `addrman.go` — the outbound **address manager**: tried/new tables (a handshake
  promotes an address to `tried`, which selection prefers), bounded and bucketed
  by network group, and a cap on how many LIVE outbound connections may share one
  group. That cap is the outbound eclipse defence — filling a node's slots needs
  addresses in several distinct ranges, not several addresses in one. Grouping is
  by /16, which is weaker than an ASN and is documented as such. `fillOutbound`
  and `peerLoop` keep the outbound set topped up as peers come and go.
- `dnsseed.go` — bootstrap from DNS A/AAAA records (`-dnsseeds`), consulted only
  when the node is short of addresses of its own. Seed results are ordinary `new`
  entries under the same diversity cap; a single seed could otherwise eclipse a
  starting node, so configure more than one.
- `seen.go` — bounded FIFO `seenSet` for gossip de-duplication. A block's hash
  is marked seen only **after** it validates: marking it on arrival let a peer
  send an empty body under the real next block's hash and have this node ignore
  the real one when it came.
- Fork sync uses a **block locator**: `getheaders` carries locator hashes, the
  peer replies from the last common block, and only the divergent suffix is
  pulled and applied via `ReorgFrom`, by range for a suffix longer than one batch
  (`forksync.go`). There is no whole-chain message.
- `wire.go` / `wirebuf.go` — the **framed peer wire**. A frame is a format
  byte, a length and a payload, so a reader accepts both JSON and binary and a
  connection can carry a JSON handshake followed by binary blocks without a
  flag day. The writer switches once the peer's version says it can read
  binary. Block, header and transaction bytes come from `core` rather than
  being re-encoded here. Every length is checked against the bytes remaining
  before it is used to allocate — these are bytes from a peer that has proved
  nothing. Every write has a 20s deadline (`peerWriteTimeout`), on the peer's
  own writer goroutine. Version-3 fields (`fAddrs`, `fReason`, `fOf`,
  `fFeeRate`, `fNonce`) are only ever written to a peer that negotiated 3: the
  decoder refuses an unknown field, so this is what keeps older peers working.
- `framecap.go` — **per-message-type frame caps**. A flat 64 MiB ceiling let a
  peer announce a 64 MiB `ping` and have it allocated; the binary format puts the
  type first, so a short peek identifies it and an oversized frame is refused
  while its body is still on the socket. JSON frames keep the global ceiling for
  the allocation and are checked against the per-type cap once decoded.
- `compactblock.go` — **compact block relay** (BIP152-shaped): a header, the
  coinbase and 8-byte short ids resolved against the mempool, asking only for
  what is missing. A compact block is only reconstructed if it extends our tip
  with the expected `Bits` — a self-declared easy target is not accepted — and
  only the peer asked can complete a reconstruction; anything else takes the
  full-block path. A reconstruction that does not reproduce the merkle root
  falls back to a full fetch.
- `txrelay.go` — announcement-based transaction relay (`txinv`): announce the
  id, let a peer pull what it lacks. An announcement is not recorded as seen, so
  a peer that announces and never delivers cannot suppress the transaction:
  every other announcer is remembered (up to 8), and when the asked peer times
  out, answers `notfound` or disconnects, the next one is asked. Peers that sent
  a `feefilter` are not told about transactions paying less.
- `cfilterwire.go` / `lightclient.go` — compact filters on the peer wire, and a
  light client that speaks the peer protocol (`FetchCFHeaders`,
  `CompareCFHeaderChains`) so `dnas spv -peers` can ask several nodes and a
  filter non-match has a second opinion rather than one HTTP server's word.
- `nettime.go` — the bounded median of peers' clock offsets, recomputed
  periodically, which timestamp validation adds to the local clock (see
  `core/nettime.go`).
- `stratum.go` — a Stratum-shaped mining server (`-stratum ADDR`): one long TCP
  connection, jobs pushed when the tip moves, line-delimited JSON-RPC
  subscribe/authorize/notify/submit. The framing is Stratum's; the job is a DNAS
  candidate block, so it is not Bitcoin-miner compatible and does not pretend to be.
  Sessions are capped (1024 overall, 64 per IP), must authorize within 30s
  and are dropped after 10 minutes of silence. The job template is built once
  per tip change (plus once per 30s refresh) and shared by all sessions; each
  session's job only adds its own extranonce. `mining.subscribe` must come first
  (error 25); one successful `mining.authorize` per session (error 24; the
  session is dropped after 3 failed attempts); `mining.submit` is rate-limited
  to 5/s with a burst of 20 (error 26; disconnected after 50 refused submits).
  The 30s tick re-checks the tip and sends a clean job if a tip-change event was
  missed.
- `pool.go` — pool accounting: per-miner vardiff share targets and a PPLNS
  payout window (`/pool`), persisted with the node's soft state. The share
  ledger (`shares.go`) rejects a duplicate share on the same tip, so a miner
  cannot inflate its PPLNS weight by resubmitting.
- `audit.go` — the periodic self-audit (`-audit N`): runs `core`'s `StateAudit`
  on a schedule, logs a failure loudly with the remedy (`dnas db verify` or a
  resync — a diverged node cannot recover by syncing), fails `/health`, and
  counts failures monotonically.
- `protocol.go` — the message envelope and message types: `identity`,
  `version` (protocol version + capability negotiation), `hello`,
  `getpeers`/`peers`, `tx` (with a Dandelion++ `stem` flag),
  `txinv`/`gettx`/`txs`, `getmempool`/`mempool`,
  `inv`/`getdata`/`block`, `cmpctblock`/`getblocktxn`/`blocktxn`,
  `getheaders`/`headers` (+locator), `getblocks`/`blocks`,
  `getcfilters`/`cfilters`, `getcfheaders`/`cfheaders`,
  and `ping`/`pong` (keepalive). `ProtocolVersion` is 3 and each connection
  speaks the highest common version; v3 adds `notfound`, `reject`,
  `sendheaders`, `feefilter`, ping nonces, `getdata` by hash, and timestamped
  `Addrs` gossip, plus the `blocks` (serves block bodies) and `client` (light
  client: never assigned block ranges) capabilities.
- **Mempool privacy** — `getmempool` is answered once per connection and leaves
  out transactions still in their Dandelion++ stem phase (`dandelion.inStem`);
  `gettx` does not serve them either.
- `dandelion.go` — Dandelion++ transaction relay: a new tx is forwarded down a
  private **stem** to one epoch-stable successor, then **fluffs** into a normal
  broadcast (by chance, on embargo timeout, or when no capable successor exists),
  hiding its origin. `relayTx`/`fluff`/`stemSuccessor` in `node.go` drive it.
- **External mining:** `BuildTemplate(addr)` returns a candidate block for an
  off-node miner and `SubmitMinedBlock` validates+appends a mined one (behind the
  `/blocktemplate` and `/submitblock` API endpoints; `dnas miner` is the client).
- **Injectable transport:** `Node.dialFn`/`listenFn` default to TCP but let tests
  drive nodes over an in-memory switchboard with latency and partitions
  (`simnet_test.go`), for adversarial reorg/finality/sync convergence testing.
  `soak_test.go` runs a network of honest nodes plus a withholding miner, a
  slow/stalling body server and a spammer under random mining, partitions,
  latency and churn, asserting reconvergence, bounded structures and no
  goroutine leak; `DNAS_SOAK=2h` makes it a real soak (`DNAS_SOAK_SEED` replays).
- `events.go` — a tiny in-process publish/subscribe bus. `Node.Subscribe()`
  hands out a buffered `<-chan Event` plus an unsubscribe func; an
  `Event{Type: "block"|"reorg"|"tx"|"audit_failed", …}` is emitted on
  mined/accepted/synced blocks, reorgs, mempool txs, and a failed self-audit. A slow subscriber drops events rather than
  blocking the node. The API's `/events` SSE endpoint consumes it.
- `webhook.go` — `-webhook URL` POSTs every event to a service that wants to be
  *called* rather than hold an SSE connection open. Each URL has its own bounded
  queue (256 events) and delivery goroutine, so a slow or dead receiver delays
  and drops only its own events, and none of it blocks block processing; 5xx
  and transport errors are retried with a growing delay, a 4xx is not, and every
  delivery carries the network and the node's height so a receiver can spot a
  gap. `WebhookStats` (totals across URLs) feeds `/webhooks`, because a silently
  failing webhook is otherwise invisible from outside.

  **Signed webhooks.** Set `DNAS_WEBHOOK_SECRET` (or `-webhooksecret S`; the
  environment keeps it out of `ps`) and every delivery carries
  `X-DNAS-Timestamp: <unix seconds>` and `X-DNAS-Signature: sha256=<hex>`, where
  the hex is `HMAC-SHA256(secret, timestamp + "." + body)` over the exact raw
  request body bytes. To verify, recompute the HMAC over the raw body before
  parsing it, compare in constant time, and reject timestamps more than a few
  minutes from your own clock (this blocks replays). Retries are re-signed with
  a fresh timestamp. Go receivers can call
  `node.VerifyWebhook(secret, ts, sig, body, time.Now(), 5*time.Minute)`.
- **Dialing** — every connect is bounded by `dialTimeout` (10s), and a dial loop
  that fails `maxDialLoopFailures` (6) connects in a row ends and frees its
  outbound slot (operator-configured peers are never retired from the addrman,
  so the next refill picks them again). Nothing is dialed straight from gossip.
- **Dial backoff** — a failed dial doubles its retry interval up to
  `dialRetryMax` (5 minutes), and an established session resets it. A socket
  that connects but is refused — a pin the peer does not match, a wrong netkey,
  another network — counts as failed for the backoff (not for the addrman,
  since the address is reachable); it used to reset the delay, so a stale pin
  meant a full handshake every 3 seconds forever. A dead
  seed address was previously retried every 3 seconds for the node's whole
  uptime: 1200 attempts an hour, per address, which at the far end looks exactly
  like being scanned.
- `persist.go` — when `Config.StateDir` is set, the node persists `peers.json`,
  `addrs.json`, `bans.json`, `mempool.json`, and the share ledger, PPLNS window
  and reorg log (`shares.json`, `pool.json`, `reorgs.json`) there, loading them on `Start`
  and rewriting them on graceful `Shutdown` (via temp-file+rename). `addrs.json`
  is the address manager's table; its `tried` half is the node's own evidence
  about which peers are real, and losing it means trusting gossip again on every
  restart. The chain stays
  authoritative and re-syncs from peers regardless.

Depends on `core` and `wallet`.

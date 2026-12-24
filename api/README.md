# api

Module `github.com/nexusriot/DNAS/api` — a small HTTP interface to a running
node.

The bulk reads — `/chain`, `/headers`, `/cfilters`, `/cfheaders` — are **paged**
(`?from=HEIGHT&limit=N`, capped at 2000 entries). They previously serialized the
whole chain into one response, which is a memory-amplification attack anyone can
run with curl and which made the light client re-download everything on every
command. The shape is still a plain JSON array; a client pages with `from` and
reads the total from `/info`, or asks for `?last=N` — the newest N entries in one
request. That last form is not a convenience: paging silently changed what an
*unparameterized* request meant, and every client that draws a chain view wants
the tail, so without it the explorer, the TUI and the GUI would all have sat at
genesis on a long chain.

**Safe defaults** (`security.go`). The node binds the API to `127.0.0.1:8080`
(`DefaultAPIAddr`); `CheckBind` refuses a non-loopback address unless a token is
set or the operator passes `-insecure`, because an open API on a public
interface spends the node's wallet for anyone who can reach it. In front of the
mux, `protect` enforces, on every request:

- **Host check** (DNS rebinding): `Host` must be an IP literal, `localhost` /
  `*.localhost`, or a name given to `SetAllowedHosts` (`-api-allowed-hosts`;
  `*` disables the check). A hostile page that re-points its own name at
  127.0.0.1 is answered 403.
- **Cross-site check** (CSRF): a write whose `Sec-Fetch-Site` is `cross-site` /
  `same-site`, or whose `Origin` (including `null`) does not match `Host`, is
  403. Non-browser callers send neither header and pass.
- **JSON only**: a write must be `Content-Type: application/json` (415 otherwise),
  which a plain HTML form cannot send without a CORS preflight the API never
  grants.

`POST /wallet/hd` is **token-only** now: it takes or returns a mnemonic, and a
seed is not something to send over HTTP, so with no token configured it is 403.
The TUI and GUI derive locally with `dnas wallet hd`. `-tls-cert`/`-tls-key`
make `StartTLS` serve HTTPS.

**Paging of the other lists** (`listpage.go`): `/mempool` (now sorted by hash,
so a page is stable), `/assets`, `/asset/{id}`'s holders and `/names` take
`?from=&limit=` or `?last=N`, default and cap 2000, and report the full count in
an `X-Total-Count` header (`holders_total` in the asset body).

**Idempotency** (`idempotency.go`): `POST /send` and `POST /tx` honour an
`Idempotency-Key` header. The first answer is cached for 24h (4096 keys, keyed
by path + credential + key); a retry with the same body gets the same answer and
`Idempotent-Replayed: true`, a different body 422, a retry racing the first 409.
5xx answers are not cached, so a failed attempt can be retried.

**Invoices** (`invoice.go`): `POST /invoice` (guarded; `{"amount","address"?,
"memo"?,"expires_in"?}`) records a payment request against the node's wallet or
a given address and returns it with a `reference` and a `dnas:` URI;
`GET /invoice/{id}` reports `pending` / `paid` / `expired`. On each block (and
after a reorg) the node matches coin outputs to open invoices — a memo carrying
the reference wins, otherwise the oldest open invoice for that address and
amount — and publishes a `paid` event on `/events`. A reorg is followed, not just scanned past: an invoice whose paying block was replaced goes back to `pending` (or is re-settled at the height the payment was re-mined), and `confirmations` only ever counts blocks on the current chain. There is no "unpaid" event — a consumer acting on `paid` should wait for the confirmations it needs, or watch for `reorg`. The book is in memory: a
restart forgets open invoices.

**JSON-RPC 2.0** (`jsonrpc.go`): `POST /rpc` exposes every JSON route of the
table under its OpenAPI `operationId` (`get_info`, `post_send`, `get_block`…);
path parameters are named params, the rest go as the query (GET) or body (POST).
Batches up to 20, notifications, and `rpc.discover`. Each call goes through the
route's own handler, so it needs the token exactly when the route does and the
`Authorization` / `Idempotency-Key` headers of the outer request apply. A
non-2xx route answer is error -32000 with `data.status`.

Every request passes a **per-client token bucket** (`ratelimit.go`,
`-apirate`/`-apiburst`), answering **429** with `Retry-After` when it is
exceeded. `Retry-After` is the time until the bucket holds enough for that
request (whole seconds, rounded up), not a constant: a paged read can cost more
than a second of refill. The `dnas` CLI waits it out on its reads. It keys on the client IP and deliberately ignores `X-Forwarded-For`: a
client-set header would hand out a fresh bucket per request. An IPv6 client is
keyed by its **/64**, since one subscriber is routinely handed a whole /64 and
would otherwise have 2^64 buckets to rotate through. The bucket map itself is
capped (65536 clients, least-recently-seen evicted first, idle ones expired), so
the limiter's memory is bounded by a constant rather than by how many source
addresses an attacker has. `/events` is exempt from the budget, being one
long-lived request that then sends many messages — but it is capped instead: at
most 256 concurrent streams node-wide and 8 per client, **429** beyond that.

The bucket is **cost-weighted**: an endpoint debits tokens in proportion to
what it costs the node, rather than one each. It used to be flat, which priced
`/info` and `/stateproof` identically — and a state proof on a large ledger
cost several orders of magnitude more than an `/info`, so the nominal limit
and the actual CPU a client could demand were not the same number. The file's
own comment had named the expensive endpoints and then charged them like the
cheap ones. The weights (`routeCost`) are in units of one cheap read:

| Cost | Endpoints |
|------|-----------|
| 30 | whole-ledger work: `/snapshot/{h}`, `/audit` |
| 5 | a pass over every account or a window of blocks: `/richlist`, `/series`, `/chainstats`, `/supply` |
| 2 + 1 per 100 of `?limit=` (or `?max=`) | the paged reads: `/chain`, `/headers`, `/cfheaders`, `/cfilters` |
| 3 | a proof built per call: `/stateproof/`, `/nameproof/`, `/proof/`, `/ancestry`, `/cfilter/` |
| 3 | `/metrics`, `/address*` |
| 1 | everything else |

A cost above the burst is charged as the burst, so a client with a full bucket
can always make any single request.

The HTTP server sets `ReadHeaderTimeout` 10s, `ReadTimeout` 30s and
`IdleTimeout` 2m, so a slow-loris client cannot hold a connection open by
trickling a request. There is deliberately **no** `WriteTimeout`: `/events` and
the long-polled `/blocktemplate` are responses that are *meant* to stay open.

The browser verification bundle is served from `/wasm/` (`dnas.wasm`,
`wasm_exec.js`), embedded from `wasmdist/`. It is a build artifact: a binary
built without `make wasm` answers 404 and the explorer reports that its
verifier is unavailable. There is deliberately no JavaScript fallback — the
fallback is the bug class the bundle exists to remove.

Read endpoints: `/info` (includes the `network` this node runs on,
`next_bits`/`next_difficulty`, `min_relay_fee`, the current dynamic fee floor, the
consensus `base_fee` — both per byte — and whether the address index and faucet
are available), `/chain`, `/balance/{addr}`, `/account/{addr}` (balance, nonce,
and any native asset balances), `/mempool`, `/mempool/stats` (the pending queue's
fee-rate distribution), `/address/{addr}/history` (transactions touching an
address, oldest first, paged — 503 unless the node runs with `-addrindex`, since
"no index" must not be mistaken for "no history"), `/shares` (the mining share
ledger), `/tx/{txhash}` (one transaction by id — `confirmed`
with its block and confirmation count, resolved through the chain's transaction
index, or `pending` from this node's mempool, so a wallet polls one endpoint from
submission to confirmation), `/supply` (minted, burned, circulating, and the
`consistent` conservation check `minted − burned == circulating`),
`/assets` (every asset the chain issued, `?ticker=X` to filter — a LIST, since
anyone may issue "GOLD"), `/asset/{id}` (one asset plus its holders and the held
total, which must equal the issued supply), `/webhooks` (delivery counters),
`/peers`, `/address`, `/estimatefee?blocks=N`
(recommended per-byte fee = base fee + estimated tip, never below the relay
floor), `/metrics` (Prometheus format: 67 series covering the chain, the mempool
by count *and* bytes, peers and their ban scores, reorg totals and depth, orphan
count, hashrate and block intervals, supply, tip age, blocks-behind, the share
ledger and webhook delivery — most of these were previously reachable only as
JSON spread across `/reorgs`, `/chainstats`, `/bans`, `/supply` and `/health`).

**Write bodies are bounded.** Every write endpoint decodes through `decodeBody`,
which wraps the request in an `http.MaxBytesReader` and answers **413** before
parsing: 64 KiB for the small control payloads, 4× `core.MaxRelayTxBytes` for a
transaction, 4× `core.MaxBlockBytes` for a block (JSON with hex signatures runs
larger than the canonical encoding those bound). The cap is on the reader, not on
`Content-Length`, so a request that understates its length is still cut off
mid-stream. Endpoints gated on node configuration (`/generate`, `/faucet`) refuse
with **403** before reading the body at all.

A node running with `-offload` serves old bodies from its block log instead
(`body_height` stays 1, nothing answers 410), and reports its window and cold-read
counters in `/info`'s `offload` object and `dnas_cold_*` in `/metrics`.

A node that has **pruned** a block body, or fast-synced above it, answers
`/block/{i}`, `/cfilter/{i}` and `/cfheaders` with **410 Gone** rather than 404,
and publishes `body_height`/`filter_base`/`pruned` in `/info`. The distinction
matters: a client told "not found" concludes the chain is shorter than it is,
when the right move is to ask another node. A body-less block serves no filter at
all, because an empty filter is a proof of *absence*.

`/pending/{address}` is the mempool's view of one address: what its own queued
transactions take (`pending_debit`), what it has agreed to pay for others
(`sponsored_fees`), what queued payments bring in (`pending_credit`), the
`projected` balance once everything queued is mined, and the `next_nonce` its
next transaction should use.

SPV / light-client endpoints: `/headers`, `/header/{index}`, `/block/{index}` (both
also take a 64-hex block hash, resolved through the chain's hash index; a hash
not on the active chain is 404)
(one full block body, so a light client downloads only filter-flagged blocks),
`/proof/{txhash}` (a merkle inclusion proof, verifiable against a header's merkle
root; **410** when the block's body was pruned, **503** when an offloaded body
could not be read back, 404 only when the transaction is unknown), `/stateproof/{addr}` (an account balance/nonce proof against the header
state root — for an account that does not exist it answers a verifiable
*absence* proof with `found: false`, not 404, since arriving at an empty trie slot
is itself the proof that nothing is there), `/snapshot/{height}` (the full account
state at a height — or `/snapshot/latest` — verified against the header's state
root, for `dnas fastsync`; **410** for a height below the undo history a pruning
or offloading node still holds, rather than the state of some other height), plus the compact block filters `/cfilters`,
`/cfilter/{index}`, and the BIP157-style filter-header chain `/cfheaders` for
non-inclusion scans. `/nameproof/{name}` is the state proof for a name (it takes
the name and derives the key server-side, because a name's key contains a NUL byte
and cannot travel in a path — the client must still check the proof is about the
key it derived itself), and `/ancestry?height=H[&as_of=T]` proves a block is an
ancestor of a later one through the header's Merkle Mountain Range, in
logarithmic size (needs the `historyroot` upgrade active at both heights).

Name service: `/names` (every name the chain holds) and `/name/{name}` (resolve a
name to its address, returning the state key so the answer can be checked with
`/stateproof/{key}` or `/nameproof/{name}`).

Charts and ranking: `/series?from=H&limit=N` (or `?last=N`) is per-height
difficulty, interval, base fee and fee flow — `/chainstats` summarizes a window
into single numbers, which cannot show a quantity *moving*. `/richlist?limit=N`
ranks the largest holders straight from resident account state, bounded to a
top-N so one request cannot sort a whole ledger.

`/info` also carries the node's own `identity` — the key it proves to every
peer, and the one another operator pins it by (`<identity>@host:port`).

Operator endpoints: `/peers` (every connection in detail — identity, negotiated
version, capabilities, direction, uptime, ban score, whether a block request is
outstanding), `/bans` (scored keys *including* those below the threshold, plus
the threshold itself), `POST /unban`, `POST /addpeer` (`{"addr"}`, which may be pinned:
`<identity>@host:port`), `POST /droppeer`,
`/chainstats?window=N` (estimated hashrate, block timing against the target, fee
flow, miners), `/reorgs` (the chain switches this node has lived through), and
`/health` — which answers **503 with reasons** when the node is not usable.
`/info` cannot serve that purpose: it answers 200 while syncing, un-peered, or on
a tip that stopped moving hours ago. `/deployments` reports each BIP9 versionbits
deployment — miner signal counts and the state the chain has taken it to — and
`/pool` the PPLNS payout accounting (who has a claim on the next block found).

`GET /audit` re-derives the ledger (rebuilds the state trie over every account
and re-checks the supply identity) independently of the incremental committer,
and answers **500** when it disagrees with what the chain commits. It is
**token-guarded despite being a read**: it is O(ledger), strictly more expensive
than `/snapshot`. Its *result* is public through `/health` and `/metrics`
(`dnas_audit_*`); running one on demand is the operator's call.

`GET /openapi.json` is the API's OpenAPI 3.1 document, generated from the same
route table (`routes.go`) that registers the handlers, so it cannot describe an
endpoint that is not served or miss one that is.

Event stream: `GET /events` is a Server-Sent Events stream that pushes a small
JSON envelope on every new block, reorg, and mempool transaction, on a failed
ledger audit (`audit_failed`), and on a settled invoice (`paid`) (`events.go`,
fed by the node's pub/sub bus). Every event carries a monotonic `id:`; the last
1024 are kept in a ring, so a client reconnecting with `Last-Event-ID` (or
`?since=ID`) gets what it missed, and when the ring no longer reaches back far
enough a `gap` event (`{"from","to"}`) says which ids are lost — re-sync with the
REST reads then. `?type=block,tx` and `?address=A,B` filter the stream (an
address matches a tx's sender or recipients); `gap` always passes.

Write endpoints: `POST /send` (`{"to","amount","fee","expiry"?,"lock_until"?,"memo"?,"nonce"?}`,
signed by the node's wallet — set `nonce`+higher `fee` to fee-bump; or
`{"outputs":[{"to","amount"},…]}` instead of `to`/`amount` to pay several
recipients in one transaction, every address checksum-validated before signing),
`POST /tx`
(submit a fully-signed transaction, including multisig, HTLC, a vault spend, a
fee-sponsored transfer, a native-asset transfer, or an issuance), `POST /mine`
(`{"on":bool}`, toggle mining at runtime), `POST /generate` (`{"n":N}`, **regtest
only**: mine N blocks on demand, at most 10000 per request), and `POST /faucet` (`{"address":…}`, testnet or
regtest only, and only when the node was started with `-faucet` — it pays out of
the node's own wallet, rate-limited per recipient and per client network, IPv4 /24
or IPv6 /48; see below for its proof of work and budget). `POST /invoice` is
guarded the same way. When
`DNAS_API_TOKEN` is set these require an `Authorization: Bearer <token>` header
(constant-time compared); reads stay open. `api.New(n)` reads the env var,
`api.NewWithToken(n, token)` sets it explicitly (used in tests), and
`Server.AuthEnabled()` reports whether it is on (`/info` shows it as `api_auth`).

The faucet's abuse controls (`faucetsite.go`, and `node/faucet.go`,
`node/faucetpow.go` for the rules): when the node requires proof of work —
`-faucetpow`, 20 bits by default on testnet, none on regtest; `/info` reports it
as `faucet_pow_bits` — a claim must carry `challenge` (from `GET
/faucet/challenge`: `{challenge, bits, expires}`, stateless, HMAC-authenticated,
10 minutes, single use) and a `nonce` such that `sha256(challenge + address +
nonce)` starts with `bits` zero bits. The address is inside the hash, so a
solution cannot be redirected. A global hourly budget (`-faucetbudget`, 600 DNAS
on testnet) caps payouts across all requesters. Refusals that clear by
themselves — cooldown, budget — are 400 with a `Retry-After`.

`-faucetlisten ADDR` serves the faucet publicly from a **separate** server
(`FaucetSite`) with its own four routes and nothing else: `GET /` (a
self-contained page that solves the proof of work in the browser — with
`crypto.subtle` where the page is a secure context, a bundled SHA-256 where it
is plain HTTP), `GET /faucet/challenge`, `POST /faucet` and `GET /info`
(network, height, peers, payout, cooldown, `pow_bits`, budget left). It needs no
token whatever the main API's is, keeps the same JSON-only, same-origin, body
size and per-client rate rules, and is refused on a node without `-faucet` (so
never on mainnet). The wallet API stays on loopback. See [TESTNET.md](../TESTNET.md).

External mining: `GET /blocktemplate?address=ADDR` returns a candidate block
(every field but the winning nonce) and `POST /submitblock` accepts an
externally-mined block, so an off-node miner (`dnas miner`) can hash and submit
without the node mining itself. `/submitblock` (and `/submitshare`) is guarded like the other writes.

Two things make that efficient rather than merely possible. The template request
**long polls** with `&longpoll=1&prev=HASH[&timeout=S]`: it does not answer until
the tip moves off `HASH`, so a miner never burns time on a candidate that is
already dead (a `prev` the node has passed answers immediately, so a miner cannot
be parked). And the template carries `share_bits`, a target several hundred times
easier than the block's: `POST /submitshare` accepts hashes meeting it and
`GET /shares` reports who has been submitting work. A share that also clears the
real target is accepted as the block it is. Shares are pool accounting, never
consensus — nothing is written to the chain.

Stateless wallet helpers (compute-only; no node state or secrets touched):
`POST /multisig/address` (`{"threshold","pubkeys":[…]}` → M-of-N address),
`POST /htlc/address` (`{"hash","recipient","sender","timeout"}` → HTLC contract
address), `POST /vault/address` (`{"hot","cold","unlock"}` → time-delayed vault
address). `POST /wallet/hd` (`{"mnemonic"?,"passphrase"?,"count"?}` → a BIP39
mnemonic plus HD addresses) is **deprecated and token-only** — see above.

The root path `/` serves a self-contained web explorer (`explorer.html`, embedded
via `//go:embed`): live status pushed over `/events`, blocks, the mempool with a fee-rate
histogram, assets, names, address history, a send form (asking for the API
token, kept in `sessionStorage`, when the node has one), and in-browser SPV
verification. `Handler()` returns the mux so tests can drive it with `httptest`.

See [docs/DESIGN.md](../docs/DESIGN.md#endpoint-reference) for the full endpoint table. Depends on `core` and `node`.

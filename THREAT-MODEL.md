# DNAS threat model

**This is not a security audit, and it is not a substitute for one.** An audit's
value is that it is performed by people who did not write the code and who are
paid to disagree with it. This document was written alongside the
implementation, so it inherits exactly the blind spots the implementation has:
it can tell you what the code *intends* to defend against, and it cannot tell
you what its author failed to imagine. Treat it as a map of the assumptions, and
as the thing an outside reviewer should start by trying to break.

[ROADMAP.md](ROADMAP.md) §7 still lists an independent review as an open item.
Nothing here closes it.

DNAS is a learning project. Do not point it at the internet.

---

## 1. What is being protected

| Asset | Why it matters |
|---|---|
| Coin balances and asset holdings | The ledger is the product. Loss or forgery is total failure. |
| Private keys (`wallet.json`, HD seeds) | Compromise means unrecoverable theft; there is no chargeback. |
| The node's view of the canonical chain | A node fed a false chain accepts payments that do not exist. |
| Node identity keys (`nodekey.json`) | Impersonation, and correlation of a node with its operator. |
| Availability of a node's API and P2P | An unreachable node stops accepting payments. |
| Transaction origin privacy | Linking a transaction to an IP deanonymises a payer. |

## 2. Who the adversaries are

- **A remote peer.** Speaks the P2P protocol, sends anything it likes, may run
  many identities in a few network ranges. The default adversary — the network
  is permissionless.
- **A malicious miner.** Some hashpower; wants to double-spend, censor, or claim
  more subsidy than the schedule allows.
- **A majority miner.** More hashpower than everyone else combined. Explicitly
  **out of scope for defence** — see §5.
- **A DNS seed operator.** Chooses which addresses a bootstrapping node learns.
- **An API client.** Can reach the HTTP API; may or may not hold the bearer token.
- **A local attacker.** Reads the node's disk or its process list.
- **The counterparty in a multi-party flow** (multisig, escrow, HTLC, sponsorship).

## 3. Defences that exist, and what each assumes

### Consensus and ledger integrity

| Threat | Defence | Assumption it rests on |
|---|---|---|
| Forged spend | Ed25519 signature over a canonical, length-prefixed preimage ([core/codec.go](core/codec.go)) | Ed25519 is sound; the signing key is secret |
| Replaying a transaction | Per-account nonce, consumed exactly once | — |
| Replaying across networks | Network id bound into the signing preimage (§5.1) | Operators run the right `-network` |
| Malleability (same transfer, different txid) | Every field, including the fee payer, is inside the txid preimage | — |
| Inflation | Subsidy is a function of height; the base-fee portion of every fee is burned; **supply conservation is a consensus RULE** — applying a block must move the coin held by accounts by exactly its subsidy minus what its transactions burned ([core/conservation.go](core/conservation.go)) | The per-block identity is the right one; a block that would inflate is rejected rather than noticed afterwards |
| Spending an orphaned reward | `CoinbaseMaturity` (3 blocks) | Reorgs stay shallower than 3 blocks. Thin, though less so since the target block time became 60s |
| Deep history rewrite | `MaxReorgDepth` (100) + operator checkpoints | See §5: this is also a liveness hazard. A refusal is now counted, logged and surfaced by `/health` rather than silent |
| Oversized/expensive blocks | `MaxBlockBytes`, `MaxBlockTxs`, `MaxBlockVerifyOps`, `MaxCoinbaseBytes` | The verification-cost model matches real cost |
| Timestamp manipulation | Median-time-past, `MaxFutureDrift` (120s; regtest allows a day via its per-network `FutureDrift`), plus a bounded median-of-peers clock offset ([core/nettime.go](core/nettime.go)) | Peers are majority-honest. The offset is capped at `MaxTimeOffset` (70 min), so a hostile peer set moves the clock at most that far |
| A corrupt store after a failed reorg | The suffix is committed to a checksummed side file before the log is touched; a failed apply poisons the store, and the next open finishes the reorg from the side file ([core/reorgcommit.go](core/reorgcommit.go)) | A commit record whose side file fails its checksum is refused, and recovery from that is manual |

### Networking

| Threat | Defence | Assumption |
|---|---|---|
| Inbound eclipse | Total + per-network-group inbound caps | A /16 approximates an operator — weaker than an ASN |
| **Outbound eclipse** | Address manager: tried/new tables, per-group cap on live outbound peers ([node/addrman.go](node/addrman.go)) | Same /16 approximation; an attacker with addresses in many ranges still wins |
| Gossip flooding memory | Bounded tables with eviction, per-group entry caps | — |
| Peer resource abuse | Per-peer token bucket, ban scoring, per-message-type frame caps ([node/framecap.go](node/framecap.go)) — a frame's type (binary or JSON) is peeked and an oversized one refused before its body is allocated; the type must be a binary frame's first field and appear once, and the cap is checked again against the decoded type, so a frame cannot be sized as one message and read as another; a claimed element count never sizes an allocation beyond 1024 entries; encrypted frames are at most 1 MiB, so an unauthenticated connection cannot make the node allocate more per frame | — |
| Expensive header requests | A `getheaders` locator is at most 128 hashes, each one lookup in the chain's hash index | — |
| Stratum socket exhaustion | 1024 sessions overall, 64 per address; 30s to authorize, 10 min idle deadline; subscribe required first, one authorize per session, submits rate-limited (5/s, burst 20); one shared job template per tip | — |
| A peer that stops reading | Each peer has a bounded send queue drained by its own writer goroutine (20s write deadline); a peer whose queue fills is disconnected, and no relay loop waits on it | Before the queue, relay waited on each peer in turn, so one stalled socket delayed everyone after it |
| Outbound slots held by dead addresses | Dials are `net.DialTimeout` (10s); a dial loop ends after 6 consecutive failures and frees its slot; gossip only feeds the addrman, and dials are chosen by `addrman.Select` | Before, gossiped unreachable addresses could hold every outbound slot forever |
| A remote peer pointing this node at its own loopback / LAN services (SSRF through gossip) | A hello or gossiped address is recorded only if it reaches at least as widely as the peer that sent it: an internet peer cannot plant `127.0.0.1`, RFC 1918, ULA or link-local (e.g. `169.254.169.254`) addresses; unspecified, multicast and port-0 addresses are never taken. A host name is taken from gossip only from a private or loopback peer (a public peer may name IP literals only, since what a name resolves to cannot be scoped until it is dialed), and `localhost` only from a loopback peer. Addresses longer than 262 bytes are refused everywhere they are stored | Before, any peer could make a public node repeatedly dial arbitrary ports on its own loopback or private network |
| Claiming another node's address | `connectedTo` compares against the dialed address, or an inbound hello only when it names the connection's own IP | The remote IP is what the transport reports (a proxy's, behind one) |
| Fake best height | Per-peer best height raised only by headers that validate including the expected difficulty, or blocks that connect; the max is over connected peers | — |
| Cheap far-future orphans | The orphan pool admits only blocks a validated header names, with a per-peer cap | — |
| A banned peer staying connected / ban-table growth | Reaching the threshold disconnects; scores decay, bans expire after 24h; the table and `bans.json` are capped (4096), IPv6 keyed by /64 | Bans are a speed bump against many keys or /64s |
| Serving cost | A per-peer upload byte budget bounds what one peer can make the node send (`getblocks`, `getdata`, `gettx`, `getmempool`) | Bounds one peer, not many |
| Light clients assigned block ranges | Peers advertise `blocks`/`client`; ranges go only to block servers | — |
| Duplicate sessions | One session per identity, with a deterministic tie-break for simultaneous dials | — |
| Withheld transactions | Every announcer is remembered; on timeout, `notfound` or disconnect the next is asked | — |
| Censoring the next block by hash | A block's hash enters the seen-set only after it validates, so an empty or bogus body sent under the real block's hash no longer makes the node ignore the real one | — |
| Address-book bloat | The peer book is capped (4096 entries, addresses ≤ 262 bytes) and `getpeers` answers a bounded sample | — |
| Compact block with a self-declared easy target | A compact block is only reconstructed if it extends our tip with the expected `Bits`, and only the peer asked can complete it; anything else takes the full-block path | — |
| PPLNS share inflation | A duplicate share on the same tip is rejected (stratum and `/submitshare`) | — |
| Passive eavesdropping | Encrypted, authenticated transport ([node/secure.go](node/secure.go)) | — |
| Replaying, reordering or reflecting frames | A key per direction and a counter nonce the reader requires in order | — |
| Transport downgrade | The handshake carries a version byte; each side's byte is bound into its send key, so a rewritten one breaks the session | `MinTransportVersion` is raised when an old version must stop being spoken |
| **Active MITM on the handshake** | Identity pinning: a configured peer written `<pubkey>@host:port` must prove that key or the dial is dropped ([node/pin.go](node/pin.go)); the light client's `-peers` take the same form | Only pinned dials are covered. An unpinned or inbound connection is still anonymous, and safety there rests on connecting to many peers |
| Transaction origin linkage | Dandelion++ stem/fluff; stem-phase transactions are not served by `getmempool` (answered once per connection) or `gettx` | Anonymity set is tiny on a small network |
| Forged webhook deliveries | Optional HMAC-SHA256 signature over `timestamp.body` (`X-DNAS-Signature`, `X-DNAS-Timestamp`) with a configurable secret | Off unless `-webhooksecret`/`DNAS_WEBHOOK_SECRET` is set; the receiver must verify and check freshness |
| One dead webhook receiver stalling others | A queue and delivery goroutine per URL | — |
| Hostile bootstrap | DNS seeds enter the `new` table with no special standing, subject to the same diversity cap; consulted only when short of peers | Configure more than one seed. A single seed *is* an eclipse vector |

### API and keys

| Threat | Defence | Assumption |
|---|---|---|
| Unauthorised writes | API binds to loopback by default; a non-loopback bind is refused without a token (unless `-insecure`); bearer token on mutating endpoints, constant-time compare | One shared token; no per-user auth. Loopback is not a user boundary: any local process can call a tokenless API |
| A web page driving the API from the operator's browser (CSRF) | Writes must be `Content-Type: application/json` (415 otherwise) and a write whose `Origin` or `Sec-Fetch-Site` says it came from another site is refused (403) | A non-browser local process is not a browser and is not stopped by this |
| DNS rebinding (a hostile name re-pointed at 127.0.0.1, so the browser treats the API as same-origin) | Every request's `Host` must be an IP literal, `localhost`, or a name in `-api-allowed-hosts` (403 otherwise) | `-api-allowed-hosts '*'` turns the check off |
| Token or payment sniffed on the wire | `-tls-cert`/`-tls-key` serve HTTPS; the node warns when a public bind is plain HTTP | Certificate management is the operator's |
| Seeds over HTTP | `POST /wallet/hd` is token-only (403 with no token) and deprecated; the TUI and GUI derive HD keys locally (`dnas wallet hd`, mnemonic on stdin) | A token-holding client can still send a mnemonic to the node; do not |
| A retried payment paying twice | `Idempotency-Key` on `/send` and `/tx` replays the first answer for 24h | Keys are per node process: a restart forgets them (the nonce still prevents a double spend of the *same* signed tx) |
| Request flooding | Cost-weighted per-IP token bucket (IPv6 keyed by /64, client map capped at 65536), 429 + `Retry-After`; `/events` capped at 256 streams node-wide and 8 per client; HTTP read/header/idle timeouts | Ignores `X-Forwarded-For` on purpose; needs a proxy-side limit behind a proxy |
| Memory amplification | Paged reads; `http.MaxBytesReader` on every write endpoint (413) | — |
| Draining a public faucet (`-faucetlisten`) | The public listener is a separate server with its own four-route table (`/`, `/faucet`, `/faucet/challenge`, `/info`), so nothing that spends or reads the wallet is reachable through it, and the wallet API stays on loopback behind its token. A payout must clear four limits ([node/faucet.go](node/faucet.go)): a per-recipient cooldown; a per-requester cooldown keyed by the IPv4 /24 or IPv6 /48, not the exact address; a hashcash proof of work bound to the recipient and to a single-use, HMAC-authenticated, 10-minute challenge from this process (20 bits by default on testnet); and a global hourly budget (600 DNAS by default on testnet). Plus the API's per-IP request limit, JSON-only writes and same-origin rule | Worthless coin by construction: the limits bound the rate of drain, they do not make it impossible. Someone with many /24s and spare CPU takes up to the hourly budget and makes everyone else wait for it; that is the designed failure. Challenges are remembered only in memory, so a restart lets a solution made in the last 10 minutes be spent once more. A refusal for cooldown or budget hands the challenge back (one payout per solution still holds) |
| Disk amplification on an offloading node (`-offload`) | A cold body is one positioned read plus a decode behind a 64-entry cache, and a cold read is checked against the header's hash before it is served ([core/offload.go](core/offload.go)); reads, hits and failures are exported (`dnas_cold_*`) | Endpoints that walk many blocks (`/series`, a wide `/chainstats`, large `/chain` and `/cfilters` pages) read every cold block they cover and the limiter prices them by what was asked, not by whether it was cold, so a client within its rate limit can still make an offloading node do a lot of disk I/O. Run it behind a proxy limit if that matters |
| A snapshot of the wrong height | `/snapshot/{h}` refuses (410) any height below the undo history a pruning or offloading node still holds, instead of rolling back through logs it no longer has | — |
| Key theft at rest | New key files are **encrypted by default**: PBKDF2-HMAC-SHA256 × 600,000 + AES-256-GCM, passphrase from `DNAS_WALLET_PASSPHRASE` or an echo-off terminal prompt; with neither, the CLI refuses rather than writing plaintext. Key buffers are zeroed after use | PBKDF2 is not memory-hard (argon2id would need a non-stdlib dependency); a weak passphrase is still weak. Plaintext is an explicit opt-out (`DNAS_WALLET_PLAINTEXT`, `-plaintext-wallet`), and old plaintext files keep working unencrypted until re-encrypted |
| A torn write losing a key or a signed draft | Key files, backups and every CLI state file (escrow, invoices, anchors, multisig, sponsor, watch lists) are written temp file + fsync + rename at `0600` | — |
| A forged watch-only file | `spv wallet -key K export` signs the file; `import` verifies it and names the signer, and warns when a file is unsigned | The importer must check that the signer is who they expected |
| Secrets in `ps` | Passphrase and API token come from the environment, never flags | Environment is readable by the same user |
| Node identity leaking the operator's address | Identity is a separate key from the wallet (`-nodekey`, default `nodekey.json` beside the chain) | The daemon always uses one; only an embedded node given no identity falls back to the wallet key, with a warning |

### Light clients

| Threat | Defence | Assumption |
|---|---|---|
| Fake payment | Merkle inclusion proof against a PoW-verified header | Client verifies the header chain itself |
| A forged header chain at minimum difficulty | SPV, fastsync and the header cache require each header's `Bits` to equal the LWMA retarget (`core.ValidateHeaderDifficulty`), not merely to be met; the browser verifier does the same for every header its run holds the retarget window beneath (`core.ValidateHeaderRunDifficulty`) | The first 21 headers of a run anchored mid-chain cannot be checked; the result says how many were |
| A txid changed in relay | A transaction holds its keys, signatures and script witness as bytes (`core.HexBytes`), so a witness has no second spelling: upper-case hex decodes to the same bytes, the same txid and the same merkle root, at every height. `canonicalwitness` is a no-op kept for configuration | Only holds for the fields held as bytes; a chain whose txids were computed over upper-case hex before this change does not replay unchanged |
| Fake balance | State proof against the header's state root, bound to the queried address (`core.VerifyAccountProofFor`) — a valid proof about a *different* account is refused | — |
| **"You were never paid"** | An **absence proof** against the header's trie state root ([core/state.go](core/state.go)); compact filters additionally give probabilistic block-level non-inclusion | Both answers are trustless once `filtercommit` is active: the filter's header is in the proof-of-work preimage, so a forged filter does not fold to the committed value. Below that height the filter answer still rests on honest-node/multi-peer |
| Being lied to about which address a name points at | The name record is in the state trie, so a resolution — and the absence of a registration — is provable against a PoW-verified header ([core/name.go](core/name.go)) | The client actually checks, rather than reading `/name/{name}`. `dnas name resolve` proves by default; `-trust` opts out |
| Being shown a block that is not in the chain | An ancestry proof against the Merkle Mountain Range the later header commits ([core/mmr.go](core/mmr.go)) | `historyroot` is active at both heights; below it, ancestry still means holding every header in between |
| A client's own verifier being wrong | Every client runs the SAME code the node runs: WebAssembly in the browser, the `dnas` binary everywhere else | `make wasm` was run for the browser path; otherwise the explorer says its verifier is unavailable rather than guessing |
| A filter that hides an address | Each filter must fold onto the filter-header chain (committed in the header from `UpgradeFilterCommit`) AND be bound to its PoW-verified header — height, block hash and SipHash key (`core.CheckFilterBinding`), since the fold covers none of those three | The client holds the header chain. The browser bundle's `dnas.verifyCommittedFilter` takes the header and checks both (`core.VerifyFilterAgainstHeader`) |
| An API node withholding filters or blocks | With `-peers`, filters and matched block bodies are fetched from the peers, rotating, with a failing peer dropped ([cmd/dnas/spvpeers.go](cmd/dnas/spvpeers.go)); the API node is a stated fallback | At least one listed peer serves the range. Without `-peers` the API node is the only source |
| Being served a minority chain | Most-work rule + checkpoints. With `-peers`, a light client asks each peer where its chain leaves the API node's and refuses if any peer shows a heavier branch; the tip must be confirmed by `min(2, len(-peers))` of them ([cmd/dnas/crosscheck.go](cmd/dnas/crosscheck.go)) | The client is given `-peers`, and at least one honest peer is among them. A warning is printed when every confirming peer is in one /16 — one operator could be all of them |

## 4. Trust boundaries

Everything crossing these is hostile input until validated:

1. **P2P frame → node.** Attacker-controlled. Validated by consensus rules.
2. **HTTP request → node.** Possibly unauthenticated. Size-bounded, rate-limited;
   Host-checked and cross-site writes refused, so a browser is not a way in.
3. **DNS seed response → addrman.** Third-party controlled. Never dialed
   preferentially.
4. **Chain store file → node.** Trusted-ish; a foreign or corrupt file is
   refused rather than clobbered.
5. **Signed file between parties** (multisig, sponsorship, escrow). The
   counterparty is an adversary; the file records its network so a signature
   cannot be lifted onto another chain.
6. **Wallet file → process.** Trusted, but may be encrypted.

## 5. Explicitly out of scope

Being clear about this matters more than the list of defences, because an
unstated exclusion reads as a claim.

- **A majority of hashpower.** 51% can reorg, double-spend and censor.
  `MaxReorgDepth` bounds how far *this node* will follow, which converts a
  deep-reorg attack into a **network split** rather than preventing loss. The
  window that split opens in is now 1h40m rather than the ~8 minutes it was at a
  5-second block time (see `FinalityWindow`), and a refused reorg is counted,
  logged and surfaced by `/health` instead of being silent — so the failure is
  survivable and visible rather than routine and invisible. It is not *fixed*: a
  partition longer than the window still needs manual intervention, and no
  parameter choice makes a low-hashrate chain expensive to attack.
- **A new chain's hashrate economics.** A chain with little hashpower is cheap to
  attack outright. No amount of code quality changes that; the answers are merged
  mining, a different PoW, or leaning on checkpoints — none of them chosen yet.
- **Physical and host security.** A machine with an attacker on it is lost.
- **Side channels.** No constant-time review beyond the token compare; no
  attempt at timing or memory-access resistance.
- **Supply-chain integrity.** Release builds are reproducible (`make
  verify-reproducible`) and `SHA256SUMS` is GPG-signed only when `DNAS_SIGN_KEY`
  is set — unsigned by default — and there is no audit of the dependencies or
  the toolchain.
- **Legal and regulatory exposure** of running or distributing a token.

## 6. Known weaknesses, ranked by what an attacker would actually do

1. **Eclipse via /16 approximation.** The outbound diversity cap buckets by /16,
   not by ASN. An attacker with addresses across enough distinct /16s — cheap at
   cloud providers — still fills a node's outbound set. Raises cost; does not
   settle it.
2. **No MITM authentication on an unpinned handshake.** An attacker on the path
   can be any peer the operator did not pin. Pinning (`<pubkey>@host:port`)
   closes it for the peers named; everything else is still anonymous.
3. **Local clock trusted for timestamp rules.** The future-drift check uses the
   local clock adjusted by a median of peer offsets, capped at `MaxTimeOffset`
   (70 min), so a node with a badly skewed clock — or a hostile peer set within
   that cap — can still be fooled on it.
4. **Scheduled protections are inert until an operator schedules them.** The
   filter commitment, the history accumulator, the script VM, the name service
   and non-fungible assets are all height-activated, and every node on a
   network must set the SAME activation height. Until one is scheduled the old
   behaviour stands — block-level non-inclusion rests on honest-node/multi-peer
   without `filtercommit`, and coin sent to a script address is spendable by
   nobody without `script`. Two of them (`filtercommit`, `historyroot`) add a
   field to the proof-of-work preimage, so operators who disagree about the
   height disagree about block hashes.
5. **Recipient addresses are consensus-checked only once the upgrade is
   scheduled.** The `checkedaddresses` upgrade closes the burn-to-a-typo hole,
   but like every upgrade here it is inert until an operator sets an activation
   height — and every node on the network must set the same one. Until then the
   old behaviour stands.
6. **The script VM is new, and it is the newest attack surface here.** It is
   bounded by construction — no loops, no backward jumps, caps on length,
   stack, operations and signature checks, a witness that is never executed —
   but a predicate language is the kind of thing whose bugs are found by
   someone trying, not by the person who wrote it. It is the first thing an
   outside reviewer should attack (§7).
7. **One shared API token.** No per-user auth, no scopes, no revocation.
8. **Key encryption is PBKDF2, not a memory-hard KDF**, and pre-existing
   plaintext wallets stay plaintext until the operator runs `dnas wallet
   passphrase`. (Key files used to be unencrypted unless the operator opted in;
   encryption is now the default.)
9. **Mining shares are unauthenticated node-local accounting.** Fine between
   machines you control, and nothing more.
10. **Fee sponsorship depends on an account the sender does not control.** A
    sponsor that spends elsewhere invalidates outstanding sponsorships.

## 7. What an outside reviewer should attack first

Ordered by where the author's confidence most exceeds the evidence:

1. **The script VM** ([core/script.go](core/script.go)). It is the newest and
   least-exercised consensus code here. Find a witness that satisfies a
   predicate it should not; make the branch taken depend on the height
   (`OP_CHECKHEIGHTVERIFY` aborts rather than pushing precisely to stop that,
   so look for a way around it); get a witness item executed as an opcode;
   exceed a bound without tripping one of the caps; or find a script whose
   `VerifyOps` price is below what it actually costs a validator.
2. **The name key space.** Name records live in the same account map as
   balances under a NUL-prefixed key, and the trie hashes such a key under a
   different domain tag. Find a way to land an address on a name's trie slot,
   or a name on an address's.
3. **The canonical codec.** Every optional block is appended only when present
   and distinguished by a leading tag byte. Find two distinct transactions with
   the same canonical bytes, or a field value that can be mistaken for a tag.
   [core/testdata/consensus_vectors.json](core/testdata/consensus_vectors.json)
   pins the current behaviour; it does not prove no collision exists.
4. **Reorg and undo.** `applyUndo` reverses an undo log rather than recomputing
   state. Find a transaction shape whose undo is not exact — asset transfers,
   issuance, sponsorship and now name records all touch several accounts, and a
   released name is DELETED from state rather than zeroed.
5. **The incremental state commitment.** The retained node store is a cache and
   a miss is supposed to fall back to a full rebuild. Find a sequence where the
   incremental root and the rebuild disagree, or where eviction changes an
   answer rather than only its cost.
6. **The hand-rolled authorization shapes.** Multisig, HTLC and vault are three
   hand-rolled verifiers that still exist alongside the VM. Find a spend that
   satisfies one verifier's check while the address hash committed to something
   else — including one that crosses between a hard-coded shape and the script
   equivalent of it.
7. **Mempool admission vs block validity.** Anything the pool admits that a block
   must reject is a way to make a miner build invalid candidates. Package relay
   widened this: admission now lends against coin that is only in the pool, and
   `Select` must still never emit a child before its parent or two claims of
   one name.
8. **The trie's proof verifier.** Both directions: forge a membership proof, and
   forge an absence proof for a key that exists.
9. **The binary peer wire** ([node/wire.go](node/wire.go)). Every length is
   checked against the bytes remaining before it is used to allocate. Find one
   that is not, or a frame that makes a decoder panic rather than error.
10. **Sync and the finality guards.** Make two honest nodes permanently disagree
    using only legal messages — §5 says this is possible via partition, so find
    the cheaper versions.

---

*Written 2026-09-08 and revised 2026-10-08 and 2026-11-15 against the working
tree at the time. If the code has moved, this has not.*

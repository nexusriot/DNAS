# DNAS quickstart

Everything you need to build DNAS, mine coins, run a wallet, send a payment,
form a network, and verify transactions. It's a toy PoW cryptocurrency — a
friendly devnet, not money.

## Contents

Sections §0–§8 are the walkthrough: read them in order and you have a node, a
wallet, a payment and a second peer. Everything after §8 is a self-contained
recipe — dip in for the one you need. (The numbering grew by appending, so the
recipes are all suffixes of §8; the numbers are kept stable because the other
documents and some code comments cite them.)

**Getting started**
[0. Build](#0-build) ·
[1. Run a mining node](#1-run-a-mining-node-get-coins) ·
[2. Wallet management](#2-wallet-management) ·
[3. Send a payment](#3-send-a-payment) ·
[4. Inspect the chain](#4-inspect-the-chain-http-api) ·
[5. Form a network](#5-form-a-network) ·
[6. Web explorer](#6-web-explorer) ·
[7. Verify like a light client](#7-verify-a-payment-like-a-light-client-spv) ·
[8. See it all at once](#8-see-it-all-at-once)

**Light clients & sync**
[8b. Verify from the command line](#8b-verify-a-payment-from-the-command-line-light-client) ·
[8b2. Fast-sync from a snapshot](#8b2-fast-sync-from-a-snapshot-skip-replaying-history)

**Running a node**
[8c. Config file, metrics, shutdown](#8c-ops-config-file-metrics-clean-shutdown) ·
[8c2. Networks](#8c2-networks-mainnet-testnet-regtest) ·
[8d. Regtest: blocks on demand](#8d-regtest-mine-blocks-on-demand) ·
[8d2. External mining](#8d2-external-mining-with-long-polling-and-shares) ·
[8d7. Address history](#8d7-address-history-from-the-node) ·
[8d8. Chain-store tooling](#8d8-chain-store-tooling) ·
[8d9. Looking after a running node](#8d9-looking-after-a-running-node) ·
[8d9b. Webhooks](#8d9b-getting-told-about-a-payment-webhooks) ·
[8d9c. Pruning](#8d9c-running-a-node-that-does-not-grow-pruning) ·
[8d9d. Offloading bodies](#8d9d-keeping-history-without-keeping-it-in-memory-offloading) ·
[8d10. Identity vs wallet](#8d10-a-nodes-identity-is-not-its-wallet) ·
[8d19. One command that checks everything](#8d19-one-command-that-checks-everything-dnas-doctor) ·
[8d20. Dashboards and alerts](#8d20-dashboards-and-alerts) ·
[8d21. Running a mining pool](#8d21-running-a-mining-pool-stratum) ·
[8d22. Spending conditions as scripts](#8d22-spending-conditions-as-scripts) ·
[8d23. Names](#8d23-names) ·
[8d24. A unique token](#8d24-a-unique-token) ·
[8f. Lock down the API](#8f-lock-down-the-api)

**Money: assets, fees, contracts**
[8d3. Native assets](#8d3-native-assets-tokens) ·
[8d4. Faucet](#8d4-free-coins-on-a-throwaway-network-faucet) ·
[8d5. Someone else pays your fee](#8d5-someone-else-pays-your-fee) ·
[8d6. Time-delayed vaults](#8d6-time-delayed-vaults) ·
[8d11. Fee-bump / cancel](#8d11-fee-bumping-and-cancelling-a-stuck-payment) ·
[8d12. Spending from a multisig](#8d12-spending-from-a-multisig-account) ·
[8d13. Escrow](#8d13-escrow-a-2-of-3-with-names-on-the-members) ·
[8e. Atomic swaps (HTLCs)](#8e-hash-time-locked-contracts-atomic-swaps) ·
[8e2. Payment channels](#8e2-payment-channels-many-payments-one-transaction) ·
[8e3. Bidirectional channels](#8e3-bidirectional-channels) ·
[8z. Stealth, confidential amounts, FROST](#8z-stealth-addresses-confidential-amounts-and-frost)

**Getting paid, and proving things**
[8d14. Timestamping a file](#8d14-timestamping-a-file-on-the-chain-anchoring) ·
[8d15. Invoices](#8d15-asking-to-be-paid-and-verifying-that-you-were) ·
[8d16. Proving you control an address](#8d16-proving-you-control-an-address-without-spending) ·
[8d17. Passphrases and backup](#8d17-changing-a-passphrase-and-backing-up-what-cannot-be-re-synced) ·
[8d18. Reading a transaction first](#8d18-reading-a-transaction-before-agreeing-to-it)

**Clients & housekeeping**
[9. Desktop / terminal clients](#9-desktop--terminal-clients) ·
[10. Files, persistence, reset](#10-files-persistence-reset)

## 0. Build

The quickest way is `make` (stamps the version from the `VERSION` file plus git detail, writes to `bin/`):

```sh
cd DNAS                # your checkout
make build            # -> bin/dnas and bin/dnas-tui
./bin/dnas version
make help             # list all targets: test, dist, deb, install, …
```

The repo is a Go multi-module workspace, so you can also build the binary by
path (a bare `go build ./...` from the root won't match the sub-modules):

```sh
go build -o dnas ./cmd/dnas
./dnas help
```

Amounts: **1 DNAS = 100 000 000 base units**. The interactive console takes decimal
DNAS (`1.5`); the HTTP API takes integer base units (`150000000`).

## 1. Run a mining node (get coins)

```sh
mkdir -p ~/dnas-a && cd ~/dnas-a
dnas node -listen :3000 -mine        # the API is on 127.0.0.1:8080
```

On first run it creates `wallet.json` (your keys) and `chain.db` (the append-only
chain) in the current directory. **The key file is encrypted**: the node asks for
a new passphrase (twice) in the terminal, or takes it from
`DNAS_WALLET_PASSPHRASE`. Started with no terminal and no passphrase it refuses
to create an unencrypted key unless you opt out explicitly
(`DNAS_WALLET_PLAINTEXT=1` or `-plaintext-wallet` — fine for a throwaway regtest
node, not for coin you care about). A node started in the background (`dnas
node … &`, a service) has no terminal to ask on, so export
`DNAS_WALLET_PASSPHRASE` first — the examples below that end in `&` assume you
have.

> **Secure defaults (new in this release — a breaking change).** The HTTP API
> listens on **127.0.0.1:8080 only**. Binding it to another interface
> (`-api :8080`, `-api 0.0.0.0:8080`) is **refused** unless `DNAS_API_TOKEN` is
> set — anyone who can reach an open API can spend the node's wallet — or you
> pass `-insecure`. Write requests must be `Content-Type: application/json` and
> come from the same origin (no cross-site browser posts), and requests must name
> a loopback host, an IP, or a name listed with `-api-allowed-hosts` (DNS
> rebinding protection). `-tls-cert`/`-tls-key` serve the API over HTTPS. See §8f. `-mine` starts mining; the block reward
(50 DNAS, halving every 210 000 blocks) is paid to this node's wallet. A block
is targeted every 60 seconds, so a mainnet node climbs by 50 DNAS a minute. For
a chain that moves as fast as you can type, use `-regtest` and `POST /generate`
(§8d) rather than waiting on the real interval.

Each reward is **immature** until 3 more blocks are mined on top of it (coinbase
maturity), so it can't be spent immediately — `/balance` shows the full balance
while a brand-new reward is not yet spendable. This protects against spending a
reward that a reorg later removes.

Because you launched it in a terminal, you also get a console:

```
dnas> address
dnas> info                 # height, difficulty, base fee, mempool, peers, identity
dnas> balance              # your node wallet's coin, assets and nonce
dnas> help                 # everything it can answer (see §8d9)
```

Leave it running (mining continues) and use another terminal, or drive it over
the HTTP API below.

## 2. Wallet management

```sh
dnas wallet new -o alice.json          # create a key file, prints the address
dnas wallet address -o alice.json      # print an existing wallet's address
dnas wallet pubkey -o alice.json       # print its public key (to build multisig/HTLC scripts)
```

New key files are **encrypted at rest by default** (PBKDF2-HMAC-SHA256 with
600,000 rounds + AES-256-GCM). In a terminal you are asked for the passphrase
with echo off; for scripts set it in the environment (kept out of `ps`):

```sh
export DNAS_WALLET_PASSPHRASE='correct horse battery staple'
dnas wallet new -o alice.json          # written encrypted, no prompt
DNAS_WALLET_PLAINTEXT=1 dnas wallet new -o throwaway.json   # explicit opt-out
```

Older key files keep working: plaintext ones still open without a passphrase,
and ones encrypted under the old 200,000-round setting still decrypt — `dnas
wallet passphrase -o FILE` re-encrypts one under the current setting.

Addresses carry a checksum, so a mistyped recipient is rejected instead of
burning coins.

Back up a wallet as a BIP39 mnemonic (it derives many HD addresses), or build a
multisig address:

```sh
dnas wallet mnemonic -o alice.json     # create wallet + print a 12-word backup
echo "<phrase>" | dnas wallet addresses -n 5    # list the first 5 HD addresses
echo "<phrase>" | dnas wallet restore -o alice.json -index 0   # rebuild from backup

# an M-of-N multisig address (fund it like any address; spend via POST /tx)
dnas wallet multisig -threshold 2 -pubkeys <pk1>,<pk2>,<pk3>
```

HD derivation is done **locally** — a mnemonic is every key it derives and
should never travel to a server. `dnas wallet hd` is the stateless helper the TUI
and GUI use (a blank line mints a fresh phrase; nothing is written):

```sh
echo "" | dnas wallet hd -n 5           # new phrase + its first 5 addresses
echo "<phrase>" | dnas wallet hd -n 5   # restore: the same 5 addresses
```

(`POST /wallet/hd` still exists for compatibility but needs the API token and
answers 403 on a node without one.)

A running node exposes the address derivations that hold no secret as HTTP
helpers:

```sh
# derive a multisig address
curl -s -H 'Content-Type: application/json' -X POST localhost:8080/multisig/address \
  -d '{"threshold":2,"pubkeys":["<pk1>","<pk2>","<pk3>"]}'
```

## 3. Send a payment

**From the console** (amounts in decimal DNAS):

```
dnas> send <recipient-address> 3 0.1               # send 3 DNAS with a 0.1 fee
dnas> send <recipient-address> 3 fee=0.1 expiry=+20   # ...expiring 20 blocks from now
dnas> send <recipient-address> 3 memo="rent"       # a quoted memo keeps its spaces
dnas> mempool list                                 # pending transactions, with contents
```

**Over the HTTP API** (amounts in base units), signed by the node's wallet:

```sh
curl -s -H 'Content-Type: application/json' -X POST localhost:8080/send \
  -d '{"to":"dnas...","amount":300000000,"fee":10000000}'
```

Optional fields on `/send`:

- `"expiry": <height>` — drop the tx if not mined by this height.
- `"lock_until": <height>` — not valid before this height (time-lock).
- `"memo": "..."` — attach a short note (≤256 bytes).
- `"nonce": <n>` — override the auto nonce; **fee-bump** a stuck tx by resending
  at its nonce with a higher fee (replace-by-fee).

Send an `Idempotency-Key` header to make a retry safe: if the reply was lost, the
same request with the same key returns the first answer instead of paying again.

```sh
curl -s -H 'Content-Type: application/json' -H 'Idempotency-Key: order-1234' \
  -X POST localhost:8080/send -d '{"to":"dnas...","amount":300000000,"fee":10000000}'
```

Fees are priced **per byte** and have two layers. Every block carries a
**consensus base fee** (EIP-1559 style): each transaction must pay at least
`base fee × its size`, and that part is **burned** (removed from supply); the miner
keeps only the tip (`fee − base fee × size`). The base fee rises when blocks fill
and decays when idle, and a block is bounded by a byte budget. Separately, a node
won't *relay* a transaction paying below its **dynamic minimum relay fee**
(`-minrelayfee`, a per-byte rate, default 10, which also rises with mempool load).
See both in `/info` (`base_fee`, `min_relay_fee`, both per byte), or ask for a
recommended per-byte rate (multiply by your tx size):

```sh
curl -s 'localhost:8080/estimatefee?blocks=3'   # -> {base_fee, tip, fee} (per byte)
```

The transfer is signed, gossiped to peers, and confirmed when a miner includes
it in a block.

## 4. Inspect the chain (HTTP API)

```sh
curl -s localhost:8080/info                    # chain status
curl -s localhost:8080/balance/dnas...          # balance (raw + formatted)
curl -s localhost:8080/account/dnas...          # balance + nonce
curl -s localhost:8080/chain                    # full chain
curl -s localhost:8080/mempool                  # pending txs
curl -s localhost:8080/tx/<txhash>              # one tx: "pending" or "confirmed" + confirmations
curl -s localhost:8080/supply                   # minted / burned / circulating coin
curl -s localhost:8080/peers                    # connected peers
curl -s localhost:8080/estimatefee              # recommended fee (base fee + tip)
curl -s localhost:8080/stateproof/dnas...       # proof of an address's balance vs the state root
curl -sN localhost:8080/events                  # live stream (SSE): new blocks / reorgs / txs / paid
curl -sN 'localhost:8080/events?type=tx&address=dnas...'  # only txs touching one address
curl -sN -H 'Last-Event-ID: 41' localhost:8080/events      # resume: replay what came after id 41
curl -s 'localhost:8080/mempool?limit=50'       # list endpoints page: ?from= ?limit= ?last=
curl -s -H 'Content-Type: application/json' -X POST localhost:8080/invoice \
  -d '{"amount":250000000,"memo":"tea"}'        # payment request; a "paid" event fires on /events
curl -s -H 'Content-Type: application/json' -X POST localhost:8080/rpc \
  -d '{"jsonrpc":"2.0","method":"get_info","id":1}'   # JSON-RPC 2.0 (rpc.discover lists methods)
```

## 5. Form a network

Start a second node that connects to the first. By default the network is
**open/permissionless** (no `-netkey` needed); to run a *private* network instead,
give every node the same `-netkey`. Each node needs its own ports and data dir:

```sh
mkdir -p ~/dnas-b && cd ~/dnas-b
dnas node -listen :3001 -api 127.0.0.1:8081 -peers localhost:3000 -mine
```

The two nodes authenticate (encrypted, identity-signed handshake), sync
headers-first, and gossip blocks and transactions. Peer **discovery** means a
node seeded with just one peer learns the rest of the network automatically.
Coins mined or received on one node appear on all of them once they sync.

**Who a node connects OUT to** is chosen by an address manager, not first-come.
Addresses that have completed a handshake are preferred over ones merely
gossiped, and no more than two live outbound peers may share a network group
(a /16) — so filling a node's eight outbound slots takes addresses in four
distinct ranges rather than eight addresses from one. That is the outbound
eclipse defence; `curl -s localhost:8080/info | jq .addrs` shows how diverse
this node's connections currently are.

**Bootstrapping without knowing anyone** uses `-dnsseeds`: hostnames whose
A/AAAA records list nodes to try. They are consulted only when the node is
short of addresses of its own, and their results get no special standing — a
single seed that returned only its own nodes would be an eclipse, so give more
than one:

```sh
dnas node -dnsseeds seed1.example.org,seed2.example.org
```

There are no hosted DNAS seeds; run your own (any DNS zone will do) or keep
using `-peers`.

Useful node flags: `-network` (`mainnet`, `testnet` or `regtest` — separate
chains, see §8c2), `-advertise` (address peers should dial you at, for
multi-host), `-maxpeers`, `-mempool`, `-minrelayfee` (base relay fee in base units
**per byte**; 0 disables the floor), `-checkpoints height:hash,…` (pin finality
checkpoints), `-upgrades name:height,…` (schedule consensus upgrades — set the
same values on every node), `-addrindex` (serve address history), `-diskstate` (keep accounts in
`<db>.accounts` instead of RAM),
`-faucet` (hand out coin on a throwaway network), `-dnsseeds host,host` (bootstrap
from DNS when short of peers), `-wallet FILE`, `-db FILE`, `-netkey KEY`.

Peers must be on the **same network**: the network's id is part of the handshake,
so nodes on different ones disconnect immediately instead of trying (and failing)
to converge. Client commands (`dnas spv`, `htlc`, `vault`, `sponsor`, `miner`,
`fastsync`) read the network from the node they are pointed at, so they need no
flag — but they *do* need to reach the node, since a signature made for the wrong
network is invalid.

## 6. Web explorer

Every node serves a self-contained explorer at its API root — open it in a
browser:

```
http://localhost:8080/
```

Live status, blocks (click to expand transactions), the mempool, a send form for
the node wallet, and an in-browser **SPV verifier**: paste a transaction hash and
it fetches the proof, folds the merkle path, and checks the block header's PoW —
proving inclusion without downloading block bodies.

## 7. Verify a payment like a light client (SPV)

Given a transaction hash (returned by `/send`):

```sh
curl -s localhost:8080/proof/<txhash>     # merkle inclusion proof + block info
curl -s localhost:8080/header/<index>     # that block's header (trusted root)
curl -s localhost:8080/headers            # all headers (verify the PoW chain)
```

A light client verifies the header chain's proof-of-work, then folds the merkle
proof to the header's merkle root — no full node required. `scripts/demo.sh`
shows this end to end with `dnas spv verify` (§8b).

## 8. See it all at once

```sh
./scripts/demo.sh
```

Spins up a three-node network and demonstrates: rejecting a wrong-`netkey` node,
peer discovery, a signed transfer converging on every node, transaction expiry,
the dynamic fee floor, deriving a multisig address, generating an HD wallet, and
light-client SPV verification. `./scripts/htlc-demo.sh` is a focused companion
that settles one hash-time-locked contract via the claim (preimage) path and one
via the refund (timeout) path.

## 8b. Verify a payment from the command line (light client)

The bundled light client trusts only headers (which it PoW-verifies) — no full
node. Beyond proving a payment is *included*, it can prove *non*-inclusion (via
BIP158 compact filters) and prove an address's *balance* (via the header state
root):

```sh
dnas spv -api localhost:8080 sync             # verify the header chain, print tip + work
dnas spv -api localhost:8080 verify <txhash>  # prove a payment IS in the chain
dnas spv -api localhost:8080 scan <address>   # which blocks touch it (+ prove the rest don't)
dnas spv -api localhost:8080 balance <address># PROVE its balance against the state root
dnas spv -api localhost:8080 history <address># reconstruct its transactions (a real light wallet)

# The verified header chain is kept between runs, so a command downloads only
# what is new instead of re-fetching every header (tens of MB on a long chain).
dnas spv -api localhost:8080 -cache myheaders.json sync
dnas spv -api localhost:8080 -cache "" sync   # disable it and refetch everything
```

For a **persistent** light wallet that remembers what it watches and stays in
sync, use `dnas spv wallet` (state lives in `spvwallet.json`, or pass `-f FILE`):

```sh
dnas spv -api localhost:8080 wallet add <address>    # watch an address; scans + prints its history
dnas spv -api localhost:8080 wallet update           # incremental sync (only new flagged blocks)
dnas spv -api localhost:8080 wallet update -watch    # follow /events and re-sync on each block
dnas spv -api localhost:8080 wallet status           # print watched balances without syncing
dnas spv -api localhost:8080 wallet list | forget <address>
```

It downloads only the blocks a compact filter flags for a watched address,
authenticates each against its PoW-verified header, and detects reorgs — never
trusting a served balance or downloading the whole chain.

With a **key file** it becomes self-custodial — it signs locally (the key never
leaves the client) and submits only the signed transaction:

```sh
dnas spv -api localhost:8080 wallet -key lw.json new              # create + watch own address
dnas spv -api localhost:8080 wallet -key lw.json send <addr> 5    # prove balance/nonce, sign, submit
```

A payment can carry a memo and a height window — signed fields consensus has
always had and no client could set. An expiry is how a payment stops being an
open-ended liability: without one, a transaction signed today can be mined next
month at a nonce that has not moved, and the only way to take it back is to spend
that nonce on something else.

```sh
dnas spv -api localhost:8080 wallet -key lw.json \
    -memo "rent" -expire-in 20 -lock-for 1 send <addr> 1.5
#   -expire-in / -lock-for count blocks from the current tip; -expiry / -lock-until
#   take absolute heights. Both are resolved BEFORE signing, because a signature
#   has to commit to a specific window.
```

An expiry already in the past, an inverted window, or a memo over the consensus
limit are all refused before anything is signed — after signing, the wallet has
already advanced its own nonce and the node's answer is a bare rejection.

### Paying several people at once

One transaction can carry many recipients — one fee, one nonce, one signature
instead of N of each. Every address is checksum-validated before anything is
signed, so a typo in a batch of fifty fails loudly rather than sending coin
nowhere:

```sh
dnas spv -api localhost:8080 wallet -key lw.json sendmany \
    dnas<addr1>:1.5 dnas<addr2>:0.25 dnas<addr3>:2 [-fee 0.001]
```

Or over the API, with the node's own wallet signing:

```sh
curl -s -H 'Content-Type: application/json' -X POST localhost:8080/send -d '{"outputs":[
  {"to":"dnas<addr1>","amount":150000000},
  {"to":"dnas<addr2>","amount":25000000}],"fee":1000000}'
```

Multi-recipient transfers are a **height-activated consensus rule**, so start
every node on the network with the same activation height — otherwise the ones
that have it enabled will mine blocks the others reject:

```sh
dnas node -upgrades multioutput:1000     # accepted from block 1000 onwards
```

The same applies to every upgrade this build knows — `dustlimit`, `multioutput`,
`vault` (§8d6), `feesponsor` (§8d5), `checkedaddresses`, and the newer ones below
(`dnas node -h` lists the full set under `-upgrades`). Pass them together,
and identically, on every node:

```sh
dnas node -upgrades multioutput:1000,vault:1000,feesponsor:1000,checkedaddresses:1000

# the newer ones. filtercommit and historyroot are HEADER changes: they add a
# field to the proof-of-work preimage from their activation height, so every
# node must schedule them identically or they will disagree about block hashes.
dnas node -upgrades filtercommit:2000,historyroot:2000
dnas node -upgrades nonfungible:1000,nameservice:1000,script:1000
```

`checkedaddresses` is the one worth scheduling on any chain you care about: until
it activates, consensus checks only that an address is not absurdly long, so a
buggy client can burn coin to a typo that happens to be the right length. Once
active, every address a transaction names must carry a valid checksum. It cannot
recover coin already sent to a malformed address — only stop the next one.

A misspelled name is refused at startup rather than silently never activating —
which, on a network where the others did activate, would mean being forked off
it.

## 8b2. Fast-sync from a snapshot (skip replaying history)

A new node can bootstrap from a recent trusted point instead of replaying the
whole chain. It fetches the account state at a (checkpoint) height, verifies it
against that header's committed **state root** (and an optional pinned checkpoint),
then downloads and fully validates only the blocks above it — reaching the same
cumulative work, balances proven rather than trusted:

```sh
dnas fastsync -api localhost:8080 -checkpoint 20:<hash> <addr>   # trustless bootstrap + report balances
dnas fastsync -api localhost:8080                               # from the server's latest safe height
dnas fastsync -api localhost:8080 -peers peer1:3000,peer2:3000  # also require peers to agree on filter headers
```

After the bodies, `fastsync` fetches the filter-header chain and checks that
every block it validated links into it. With `-peers` (p2p addresses, plus
`-netkey` on a private net) each peer must serve the same chain byte for byte.
A failure there is printed as `✗ filter headers NOT verified` — the balances
are still reported, since they do not depend on it.

By default the verified chain is discarded when the command exits. With `-db` it
is **written to a block store** instead, and a node started on that store is a
fast-synced node — it comes up on the snapshot's chain, follows the network from
its tip, and keeps what it learned across restarts:

```sh
dnas fastsync -api localhost:8080 -db fast/chain.db      # verify, then persist
dnas node -network <same network> -db fast/chain.db -peers localhost:3000
```

The store must be fresh (a path that already holds a chain is refused, never
merged). It is header-only below the snapshot and keeps the recent bodies the
next block needs to validate exactly as every full node does, plus every body it
then downloaded; if the command is cut short, what was written is a valid,
shorter chain the node finishes by syncing. The filter-header chain *below* the
snapshot is checked but not stored, so that node serves filters only from just
above its snapshot (it answers 410 below, like any fast-synced node).

`dnas spv` takes `-peers` too, and uses it for two checks. Every spv command
first asks each peer where its chain leaves the API node's: a peer holding a
branch with more work makes the command refuse (the API node is serving a stale
or minority chain), and the tip must be confirmed by two peers (or by the one,
if you gave one). `scan` and `history` also need two or more to agree on the
filter-header chain before a non-match counts as "this address is absent".
With `-peers`, the filters and any block bodies a match needs are then fetched
from the peers rather than the API node; it is only asked for a range no peer
could serve, and the command prints a warning when that happens.

**Pinning a peer's identity.** Any `-peers` entry — for `dnas node` as well as
the light clients — may be written `<pubkey>@host:port`. The peer must then
prove that node key after the handshake, or the connection is dropped; without a
pin an attacker on the path can answer as anyone. A node's key is the `identity`
in its own `/info`; it also prints it at startup, already in pin form
(`node identity … pin=<identity>@<advertise>`). The same form works when adding a
peer at runtime:

```sh
curl -s localhost:8080/info | jq -r .identity     # what others pin THIS node by
dnas node -peers 3f2a…c901@seed.example:3000,other.example:3000
dnas spv -api localhost:8080 -peers 3f2a…c901@seed.example:3000 sync
dnas peers add 3f2a…c901@seed.example:3000          # or POST /addpeer
```

A pin that no longer matches (the operator rotated the key) is logged as
`peer rejected … identity does not match the pinned key` and retried with a
growing backoff, not every few seconds.

**Tor and NAT.** A node behind a home router can ask the gateway to forward
its P2P port (`-upnp` or `-natpmp`); if you did not set `-advertise`, a
successful mapping becomes the address peers are told to dial. A node that
runs a Tor hidden service points `-onion` at Tor's `hostname` file. Dialling
an `.onion` peer needs `-proxy socks5://127.0.0.1:9050`; `-proxyall` sends
clearnet dials through the same proxy. Public peers may gossip `.onion`
addresses — a hidden-service name cannot be resolved onto this node's LAN —
and still may not gossip DNS names.

```sh
dnas node -listen 127.0.0.1:3000 -onion /var/lib/tor/dnas/hostname \
    -proxy socks5://127.0.0.1:9050
dnas node -listen :3000 -upnp -natpmp
dnas spv -api localhost:8080 -peers abc...onion:3000 \
    -proxy socks5://127.0.0.1:9050 sync
```

## 8c. Ops: config file, metrics, clean shutdown

```sh
dnas node -config node.json            # JSON config seeds flags; flags still override
curl -s localhost:8080/metrics         # Prometheus-format node metrics
dnas supply -api localhost:8080        # minted / burned / circulating + conservation check
# Ctrl-C / SIGTERM stops mining, closes peers, and flushes the store cleanly.
```

`dnas supply` is the audit view of issuance: coin is created only by block
subsidies and destroyed only by the burned base fee, so `minted − burned` must
equal what accounts actually hold. A `conservation BROKEN` line would mean coin
appeared or vanished some other way.

`node.json` keys mirror the flags, e.g. `{"listen":":3000","api":":8080","mine":true,"maxpeers":8}`.

`/metrics` is a plain Prometheus scrape target — 63 gauges and counters covering
the chain (height, difficulty, hashrate, block intervals), the mempool (count and
bytes), peers (count, ban scores, the threshold), the reorgs and orphans this node
has seen, supply, tip age and blocks-behind, the share ledger, and webhook
delivery. The ones worth alerting on first:

```sh
curl -s localhost:8080/metrics | grep -E 'dnas_(tip_age_seconds|blocks_behind|peers|reorgs_total)'
```

A rising `dnas_tip_age_seconds` with `dnas_peers 0` is a node that has fallen off
the network; `dnas_reorgs_total` climbing steadily means it is not agreeing with
its peers about the chain.

## 8c2. Networks: mainnet, testnet, regtest

A node runs on exactly one network, and they are genuinely separate chains: the
network's id is baked into the genesis block, into every signature, and into the
peer handshake. A testnet signature is not valid on mainnet, and two nodes on
different networks hang up on each other instead of failing to converge forever.

```sh
dnas node -network testnet -api 127.0.0.1:8080 -mine    # a throwaway public-style chain
dnas node -network regtest -api 127.0.0.1:8081          # local, blocks on demand
dnas node -api 127.0.0.1:8082                           # mainnet (the default)
curl -s localhost:8080/info | grep network
```

Give each network its own data directory (`-db`, `-wallet`): a store from one is
refused by a node on another.

## 8d. Regtest: mine blocks on demand

Waiting ~60 s per block is tedious for testing. `-regtest` (shorthand for
`-network regtest`) mines only when asked, holds difficulty at the easy floor,
defaults to an isolated network key, and accepts block timestamps up to 24 h
ahead (mainnet allows 120 s), so a burst of generated blocks is not refused:

```sh
dnas node -regtest -api 127.0.0.1:8080 &
curl -s -H 'Content-Type: application/json' -X POST localhost:8080/generate -d '{"n":10}'   # mine 10 blocks instantly (at most 10000 per call)
```

## 8d2. External mining (with long polling and shares)

Mining is decoupled from the node — point a separate miner at its API. The miner
fetches a block template, finds the winning nonce locally, and submits the block:

```sh
dnas node -api 127.0.0.1:8080 &                       # a node that doesn't mine itself
dnas miner -api localhost:8080 -address <your-address>          # mine continuously
dnas miner -api localhost:8080 -address <your-address> -once    # mine one block
```

By default the miner **long polls**: its next template request hangs until the tip
actually moves, so it never burns time hashing a candidate that is already dead.
Add `-shares` and it also reports the hashes that clear the node's easier *share*
target — proof it is working even when it has not found a block, which is what a
pool pays for:

```sh
dnas miner -api localhost:8080 -address <addr> -shares
curl -s localhost:8080/shares            # who has been submitting work, and how much
curl -s 'localhost:8080/blocktemplate?address=<addr>' | grep share_bits
```

Shares are pool accounting, not consensus: nothing is stored on chain, and a
share that happens to clear the real target is submitted as the block it is.

## 8d3. Native assets (tokens)

Issue and move a token; fees are always paid in coin, and balances are provable
against the state root like any coin balance:

```sh
# from a self-custodial light wallet with a funded key (see 8b):
dnas spv -api localhost:8080 wallet -key lw.json issue GOLD 1000      # mint 1000 GOLD
dnas spv -api localhost:8080 wallet -key lw.json -asset <id> send <addr> 250
dnas spv -api localhost:8080 balance <addr>                          # shows proven asset balances
curl -s localhost:8080/account/<addr>                                # includes an "assets" map
```

An asset id is a hash of (issuer, ticker, nonce), so a balance of `tok3f2a…`
tells you nothing on its own. The chain keeps a registry of what was issued:

```sh
dnas assets                        # every asset, with ticker, supply and issuer
dnas assets show <asset-id>        # one asset and who holds it, with percentages
dnas assets -ticker GOLD           # a LIST: anyone may issue "GOLD", so the id is
                                   # the identifier and the ticker is not
```

## 8d4. Free coins on a throwaway network (faucet)

A testnet or regtest node started with `-faucet` gives coin away from its own
wallet — so joining does not mean asking someone for a transfer. It is impossible
on mainnet by definition: the network's parameters, not a flag, decide whether a
faucet may exist.

```sh
dnas node -network testnet -api 127.0.0.1:8080 -mine -faucet &
dnas faucet -api localhost:8080 -address <your-address>
# or: curl -s -H 'Content-Type: application/json' -X POST localhost:8080/faucet -d '{"address":"dnas..."}'
```

One payout per address and per requesting client per cooldown (`-faucetcooldown`,
default 60 s); `-faucetamount` sets the size. `/faucet` is a write endpoint, so a
node with `DNAS_API_TOKEN` set wants the token — but `dnas faucet` sends it only
to a node on this machine, since the faucet is the command most often pointed
at someone else's node.

## 8d5. Someone else pays your fee

A transaction can name a **fee payer**: the sender signs who pays, that party
counter-signs the same bytes, and the fee comes out of *their* balance. An address
holding no coin at all can therefore make its first payment. It is a consensus
change, so it activates at a height:

```sh
dnas node -api 127.0.0.1:8080 -mine -upgrades feesponsor:0 &

# the sender builds and signs it, naming who will pay the fee
dnas sponsor request -api localhost:8080 -key broke.json \
  -to <recipient> -amount 0.5 -payer <payer-address> -o tx.json

# the payer reviews what they are agreeing to, counter-signs, and sends it
dnas sponsor pay -api localhost:8080 -wallet payer.json -in tx.json -submit
```

`tx.json` is not a bearer instrument: its sender, recipient, amount and nonce are
covered by the sender's signature, so the payer can only agree to it or not. The
sponsor spends no nonce of its own, so a sponsorship is bound to exactly one
transfer — it cannot be replayed or moved onto another payment.

## 8d6. Time-delayed vaults

A vault address has two keys: a **cold** key that can spend at any time, and a
**hot** key that can only spend from an unlock height on. Steal the hot key and
you must wait out the delay — long enough for the offline cold key to move the
coin somewhere safe.

```sh
dnas node -api 127.0.0.1:8080 -mine -upgrades vault:0 &
dnas wallet new -o hot.json  && dnas wallet pubkey -o hot.json    # HOT_PUB
dnas wallet new -o cold.json && dnas wallet pubkey -o cold.json   # COLD_PUB

dnas vault address -hot HOT_PUB -cold COLD_PUB -unlock 5000       # fund this address
dnas vault spend -wallet cold.json -hot HOT_PUB  -unlock 5000 -to <addr>   # works now
dnas vault spend -wallet hot.json  -cold COLD_PUB -unlock 5000 -to <addr>  # only from 5000
```

One wrinkle worth knowing: a hot-key spend more than `MaxMempoolLockAhead` (24)
blocks before the unlock height is *refused* by the mempool outright, so a thief
cannot park one at the vault's nonce. One closer to the unlock is queued but not
mined until then, and a cold-key rescue displaces it for free — a mineable
transaction always takes the slot of one that cannot go in the next block.

## 8d7. Address history from the node

With `-addrindex` a node keeps an index from address to the transactions that
touched it (as sender, recipient, or fee payer), so a wallet or explorer does not
have to reconstruct history from compact filters:

```sh
dnas node -api 127.0.0.1:8080 -mine -addrindex &
curl -s 'localhost:8080/address/<addr>/history?limit=20'
curl -s localhost:8080/mempool/stats          # what the pending queue is paying, by fee rate
```

It is opt-in: its size grows with an address's usage rather than with the chain.
It lives in `chain.db.addridx`, so a restart reuses it instead of rebuilding;
a query reads only that address's records and does not block block connection.

## 8d8. Chain-store tooling

Inspect, check and move a chain file without a running node:

```sh
dnas db info   -db chain.db -network regtest   # size, height, tip, genesis check
dnas db verify -db chain.db -network regtest   # full replay; names the first bad block
dnas db export -db chain.db -network regtest -o chain.json
dnas db import -db restored.db -network regtest -in chain.json
```

`info` and `verify` open the file **read-only**, so they are safe to run against a
node that is still going: they *report* a torn trailing record rather than
repairing it, because repairing is the owning node's job and doing it from a tool
would destroy a block the node had just appended. `export` and `import` do open
the store for writing, so **stop the node first** — there is no lock file to stop
you.

`-network` matters here: a store's validity depends on it, and reading a regtest
chain as mainnet correctly reports a genesis mismatch.

## 8d9. Looking after a running node

A node knows a great deal about itself that used to be unreachable. These read
its own API, so they work against a local or a remote node:

```sh
dnas peers                       # every connection: identity, version, caps, direction, uptime, ban score
dnas peers bans                  # who is scored and how close to the cut-off
dnas peers unban <identity|ip>   # clear a score (previously impossible without a restart)
dnas peers add [<pubkey>@]<host:port>   # dial now, no restart (a pubkey pins it, §8b2)
dnas peers drop <addr|identity>  # close a wedged connection (an outbound peer is redialed)

dnas stats [-window N]           # estimated hashrate, block timing vs the target, fee flow, miners
dnas reorgs                      # the chain switches this node has lived through
dnas health                      # "can I rely on this node?" — exits non-zero if not
```

`dnas health` is the one to script: `/info` answers 200 while a node is syncing,
un-peered, or sitting on a tip that stopped moving hours ago, so it cannot be a
readiness check. `health` reports 503 with the reasons and the CLI exits
non-zero, which is what a supervisor or a CI step needs.

Logging has a volume control and a machine-readable form:

```sh
dnas node -loglevel warn                 # quieter: misbehaviour and errors only
dnas node -logjson | jq 'select(.event=="accepted block")'
dnas node -printconfig                   # the effective settings, then exit
```

`-printconfig` matters because settings arrive from a config file AND flags, and
several are then resolved by the node (`-regtest` rewrites the network, a network
supplies a default netkey, an unset `-nodekey` becomes a path beside the chain).
It prints the merged result without starting anything.

A node started in a terminal also drops into a console, which is the only way to
look at one whose HTTP API is unreachable — and `-console` forces it on so a
script can drive it:

```sh
printf 'info\nsupply\nprune\nhealth\nquit\n' | dnas node -console -db chain.db
```

It covers the same ground the API does, read straight out of the running node:
`info`, `balance`, `peers`, `mempool [list]`, `tx <hash>`, `assets [id]`,
`supply`, `stats`, `health`, `reorgs`, `prune`, `webhooks`, `mine [on|off]`,
`generate [n]`, and a `send` that takes the options the API takes:

```
dnas> send dnasabc… 2.5 fee=0.001 expiry=+20 memo="two coffees"
```

## 8d9b. Getting told about a payment (webhooks)

`/events` streams blocks and transactions to anything holding a connection open.
A service that wants to be *called* instead — a shop backend, a bot, a cron job —
gives the node a URL:

```sh
dnas node -webhook https://shop.example/dnas-hook -api 127.0.0.1:8080 &
curl -s localhost:8080/webhooks     # sent / failed / dropped / queued
```

Every delivery is a POST carrying the event plus the network and the node's
height, so a receiver can tell a regtest event from a mainnet one and can notice
a gap. Delivery never blocks the node: a failed POST is retried a few times with
a growing delay, and a receiver far enough behind to fill the queue loses events
rather than the node growing a backlog for it. Anything that must not miss a
payment should reconcile against `/chain` or `/address/{addr}/history` rather
than trust the stream.

## 8d9c. Running a node that does not grow (pruning)

A node keeps its blocks in memory, so a long chain costs its whole size in RAM.
Everything needed to validate the next block is the account state, the headers,
and the last few bodies:

```sh
dnas node -prune 1000 -api 127.0.0.1:8080 &      # keep 1000 recent bodies
curl -s localhost:8080/info | jq '{pruned, body_height, store}'
```

Pruning bounds **disk** as well as memory: the on-disk log is rewritten in the
background to match the pruned chain, and `store.bytes` / `store.bytes_saved` in
`/info` (or `dnas_store_bytes` in `/metrics`) show it happening. To reclaim space
on a store that has already grown, do it offline with the node stopped:

```sh
dnas db compact -db chain.db -keep 1000
```

Two things are worth knowing about what that leaves behind. Pruned heights keep a
**header-only** record rather than disappearing — linkage, median-time-past and
the difficulty retarget all read those headers — so the space reclaimed is the
size of the transaction bodies, which on a chain of empty blocks is close to
nothing. And because the bodies are gone, the balances cannot be recomputed from
headers, so a verified **state snapshot** is written beside the store
(`chain.db.state`). Keep the two together: the snapshot is checked against the
state root committed in a proof-of-work header when the node restarts, and
without it a pruned store will refuse to open rather than guess.

`dnas db verify` on a pruned store says which heights it could actually re-check
rather than claiming a clean bill on blocks it cannot read.

The floor is 132 — above `MaxReorgDepth`, because a reorg replays the bodies it
disconnects, and a node that cannot reorg is not a node. A smaller `-prune` is
raised to it and says so.

What a pruning node gives up is serving what it no longer holds, and it is
explicit about that rather than answering "not found":

```sh
curl -si localhost:8080/block/1   | head -1   # HTTP/1.1 410 Gone
curl -si localhost:8080/cfilter/1 | head -1   # HTTP/1.1 410 Gone
```

That second one matters most: a compact filter built from a missing body is a
valid *empty* filter, and an empty filter is a proof of **absence** — serving one
would tell a light client its address is provably not in a block the node cannot
even read. The filter-*header* chain is cached as blocks connect, so a node that
followed the chain from genesis keeps serving all of it even after pruning.

## 8d9d. Keeping history without keeping it in memory (offloading)

Pruning (above) bounds memory by *discarding* old bodies, so a pruned node can no
longer serve them. If the node must keep serving history — an explorer, an
archive, a node backing a wallet service — offload instead:

```sh
dnas node -offload 1000 -api 127.0.0.1:8080 &    # 1000 recent bodies in memory, the rest in chain.db
curl -s localhost:8080/info | jq '{body_height, offload}'
```

Old bodies stay in the block log and are read back on demand, so
`/block/{i}`, `/proof/{txhash}`, `/tx/{hash}`, `/cfilter/{i}` and
`/address/{addr}/history` keep answering for any height — `body_height` stays 1,
and nothing answers 410. What stays in memory is every header and one
transaction-index entry per transaction; the transactions of old blocks do not.
Startup replays the log one block at a time, so the peak memory is the window,
not the chain.

`/info`'s `offload` object and the `dnas_cold_reads_total`, `dnas_cold_cache_hits_total` and
`dnas_cold_read_errors_total` series in `/metrics` show how often a request had to go to
disk: reads climbing while cache hits do not means the window is too small for
what the node serves. Endpoints that walk many blocks (`/series`, a wide
`/chainstats`, large `/chain` pages) read every cold block they cover, so they are
the ones to watch.

Three rules:

- **`-offload` and `-prune` are exclusive.** Pruning rewrites the log down to
  header-only records, which is what a cold read depends on; the node refuses
  both together at startup.
- **The window has a floor of 132**, above `MaxReorgDepth`, like `-prune`'s — a
  reorg replays the bodies it disconnects, so those must be in memory.
- **A snapshot below the window is refused (410).** The undo history needed to
  rebuild the state at an old height is not kept, and `/snapshot/{h}` says so
  rather than returning the state of some other height.

It works with `-diskstate` (accounts in a file as well) and with a store a node
fast-synced into (the header-only prefix stays header-only; only bodies that exist
are read back).

## 8d10. A node's identity is not its wallet

A node proves itself to peers with an Ed25519 key and sends the **public** key in
the handshake — and a DNAS address is a hash of a public key. So a node that used
its wallet key for both would hand every peer the address holding its coin.

The identity therefore lives in its own file, created on first run:

```sh
dnas node -api 127.0.0.1:8080 -mine          # creates nodekey.json beside chain.db
dnas wallet address -o nodekey.json # a different address from the wallet's
dnas node -nodekey /secure/id.json  # or put it where you like
```

It holds no coin and needs no backup: losing it costs the node its accumulated
peer reputation and nothing else.

## 8d11. Fee-bumping and cancelling a stuck payment

Replace-by-fee is a consensus rule, and now the light wallet can use it. Both
operations reuse the original's **nonce** — that is what makes them a replacement
rather than a second payment:

```sh
dnas spv -api localhost:8080 wallet -key lw.json bump   <txhash> [fee]
dnas spv -api localhost:8080 wallet -key lw.json cancel <txhash> [fee]
```

`bump` re-sends the same transfer at a higher fee. `cancel` replaces it with a
payment to yourself, spending the nonce so the original can never be mined —
there is no "delete a transaction" in an account ledger; the nonce is the slot.
Both refuse if the transaction has already confirmed, rather than paying the
recipient twice.

## 8d12. Spending FROM a multisig account

M-of-N multisig has been in consensus from early on, and four separate surfaces
would derive an address for you. Nothing could spend one — so a funded 2-of-3
address was a hole to put money in. The spend travels between the members as a
file, gaining one signature per stop:

```sh
dnas wallet pubkey -o m1.json        # each member's public key
dnas multisig address -threshold 2 -pubkeys $A,$B,$C     # the address to fund

dnas multisig propose -threshold 2 -pubkeys $A,$B,$C \
    -to <addr> -amount all -o spend.json                 # "all" sweeps it
dnas multisig sign -wallet m1.json -in spend.json        # member 1
dnas multisig sign -wallet m3.json -in spend.json        # member 3 — now complete
dnas multisig inspect -in spend.json                     # who has signed, and what it does
dnas multisig submit -in spend.json
```

The file is not a bearer instrument at any stage: the recipient, the amount and
the nonce are covered by every signature already on it, so a later signer can
only agree to the same transfer or refuse. Signing is entirely **offline** — the
file records which network it is for, because a signature commits to the network
id and a member signing on the wrong chain produces one that is worthless.

The two mistakes the tool catches before the node does, because at the node they
both look like "not enough signatures": a non-member signing, and the same member
signing twice (consensus counts M *distinct* members).

## 8d13. Escrow: a 2-of-3 with names on the members

The oldest use of multisig, and the reason plain 2-of-3 is worth having. A buyer
pays into an account that needs two of {buyer, seller, arbiter}:

```sh
dnas escrow new -buyer $B -seller $S -arbiter $A -terms "one bicycle"
#   → the address to fund, recorded with which key is whose role

dnas escrow release -in escrow.json -o payout.json   # a spend paying the SELLER
dnas escrow refund  -in escrow.json -o refund.json   # a spend paying the BUYER
dnas multisig sign -wallet buyer.json -in payout.json
dnas multisig sign -wallet seller.json -in payout.json
dnas multisig submit -in payout.json
```

The happy path is buyer + seller and the arbiter never appears; a delivery that
never happened is buyer + arbiter; a buyer who will not release is seller +
arbiter. **No party can move the coin alone, including the arbiter** — whose
power is only to break a tie. Two roles sharing a key would quietly make it a
1-of-2, so that is refused.

## 8d14. Timestamping a file on the chain (anchoring)

A chain with proof of work is a timestamp service, and that is useful for things
with nothing to do with money — a contract draft, a dataset, a build artifact:

```sh
dnas anchor add    -file report.pdf -key wallet.json   # publishes sha256(file)
dnas anchor verify -file report.pdf                    # re-hashes, then proves it
```

`verify` proves the file's hash is in a specific block of a proof-of-work chain
the client checked itself, so the file cannot have been written after that block.
It says nothing about *who* made it, and a chain's timestamps are only as good as
the network's — the honest reading is "before block N".

Change one byte and the claim collapses, which is the point.

## 8d15. Asking to be paid, and verifying that you were

```sh
dnas invoice new   -amount 2.5 -memo "two coffees" -key shop.json
#   → invoice.json plus a dnas:ADDRESS?amount=…&memo=… URI to hand to the payer
dnas invoice watch -in invoice.json -wait     # exits 0 when it is settled
dnas invoice pay   -in invoice.json -key mine.json    # the payer's side
```

`invoice pay` shows the amount, the fee and the total before it asks, and the
fee it shows is the one it signs: the node's estimate (capped), or `-fee`.

**Paying a pasted URI.** The payer usually gets the URI, not the file. Every
client reads one, so nothing has to be retyped — which matters most for the
address, because consensus does not check recipient checksums and a typo that
keeps the length burns the coin:

```sh
# the CLI, with no invoice file at all
dnas invoice pay -uri 'dnas:dnasABC…?amount=2.5&memo=two+coffees' -key mine.json

# or through the light wallet, which signs locally
dnas spv -api localhost:8080 wallet -key mine.json send 'dnas:dnasABC…?amount=2.5'
```

The URI carries the amount and the memo, so both are filled in for you. Typing an
amount that disagrees with the one the URI asks for is refused rather than
silently overridden: the payee matches on (address, amount), so paying a
different amount is the same as not paying. The TUI's send prompt, the web
explorer's send form and the PyQt client all accept a pasted URI in the
recipient field too.

`watch` is the part worth being careful about, because it is where money is at
stake: it verifies the header chain's proof of work itself, uses compact filters
to find the blocks touching the address, authenticates those bodies against their
headers, and only then counts what arrived. It waits for confirmations before
saying yes — a payment in the tip block alone can still be reorganized away, and
a merchant shipping on one confirmation has been paid reversibly.

The limitation it states out loud: an address can be paid more than once, so two
invoices for the same amount at the same address cannot be told apart. Use a
fresh key per invoice.

## 8d16. Proving you control an address, without spending

```sh
dnas wallet sign   -o mine.json -m "I control this address" -out sig.json
dnas wallet verify -in sig.json -address <addr>
dnas wallet sign   -o mine.json -file report.pdf -out fsig.json   # or over a file
```

Message signatures are **domain-separated** from transaction signatures. That is
not decoration: a wallet that signs whatever bytes it is handed can be asked to
"just sign this to prove it's you" with the serialization of a transaction, and
the answer is a valid transfer. Neither form can be replayed as the other.

`verify` checks the address the signature *proves* against the one the file
*claims* — a file claiming an address whose key did not sign it is exactly what a
forgery looks like, and reporting the claim would endorse it.

## 8d17. Changing a passphrase, and backing up what cannot be re-synced

Encryption at rest used to be one-way: `DNAS_WALLET_PASSPHRASE` decided how a
file was written when it was created and there was no way to change it, so a
passphrase that had been somewhere it should not could never be replaced.

```sh
DNAS_WALLET_PASSPHRASE=old dnas wallet passphrase -o wallet.json   # asks for the new one twice
DNAS_WALLET_PASSPHRASE=old dnas wallet passphrase -o wallet.json -remove   # back to plaintext
```

It writes, then reopens and compares the address before reporting success: this
rewrites the only copy of a key, and a re-encryption that silently produced an
unopenable file would destroy it.

```sh
export DNAS_BACKUP_PASSPHRASE='…'
dnas backup save -o bundle.json          # wallet.json, nodekey.json, spvwallet.json, escrow.json
dnas backup list    -in bundle.json
dnas backup restore -in bundle.json -d ./restored
```

The chain is deliberately **not** in the bundle: it is public, every peer has it,
and a node re-downloads it. What cannot be re-derived is a few kilobytes of key
material and local records — which is why this is one encrypted file rather than
an archive format. A restore refuses to overwrite anything unless told to, and
restored key files come back `0600`.

Key files are also found by *content*, not only by the default names: `-wallet
mine.json` is perfectly ordinary, and a backup that quietly omitted somebody's
actual wallet would be worse than no backup, because it would be trusted.

## 8d18. Reading a transaction before agreeing to it

Half of this tooling passes transactions around as JSON files, and every one of
them is something a person is being asked to agree to:

```sh
dnas tx inspect -in spend.json      # or -hash <txhash> for one the node knows
dnas tx verify  -in spend.json      # exits non-zero if it would be refused
```

It reports what the JSON does not: whether the signatures actually hold, the fee
*rate* against the relay floor, which of the three silent rejections applies (an
expired window, a spent nonce, a fee under the floor), what kind of account it
spends from, and for a multisig file which members have signed.

## 8d19. One command that checks everything (`dnas doctor`)

Every number below is already somewhere in `/info`, `/health`, `/metrics` or
`/reorgs`. What those do not tell you is which numbers MATTER, or what a bad one
means.

```sh
dnas doctor -api localhost:8080
```

```
ok    fork-choice        no refused reorgs
FAIL  peers              no peers connected — this node sees no network at all
                         fix: check -peers/-dnsseeds and that the listen port is reachable
WARN  liveness           not ready: no peers connected
NOTE  api-auth           no API token set (loopback only)

PROBLEMS FOUND on regtest at height 57
```

It exits non-zero when something is wrong, so it works from cron. The check to
read first is **fork-choice**: a node whose reorg was refused may have stopped
following the network's chain, permanently, and nothing else would notice —
a diverged node has peers, a fresh tip, and by its own reckoning is not behind.

Use `-quiet` to print only the findings.

## 8d20. Dashboards and alerts

`GET /metrics` exports 67 Prometheus series. A dashboard with sixty series and no
alerting is a dashboard nobody opens, so [scripts/monitoring/](scripts/monitoring/)
ships both.

```sh
# prometheus.yml
#   scrape_configs:
#     - job_name: dnas
#       static_configs: [{targets: ["127.0.0.1:8080"]}]
#   rule_files: ["prometheus-alerts.yml"]

# Grafana → Dashboards → Import → scripts/monitoring/grafana-dashboard.json
```

The 16 alert rules are failure modes this project actually hit rather than
imagined — `DnasReorgRefused`, `DnasSupplyNotConserved`,
`DnasOutboundConcentrated` (all outbound peers in one /16, which a peer *count*
cannot tell you), `DnasWebhookEventsDropped`.

## 8d21. Running a mining pool (Stratum)

```sh
dnas node -api 127.0.0.1:8080 -stratum :3333 -mine=false
```

Miners connect over one long TCP connection and are pushed a fresh job the moment
the tip moves, instead of polling `/blocktemplate` and mining a template that is
already dead.

```
-> {"id":1,"method":"mining.subscribe","params":["my-miner/1.0"]}
<- {"id":1,"result":[[["mining.set_difficulty","3f2a1b7c"],["mining.notify","3f2a1b7c"]],"3f2a1b7c",0],"error":null}
-> {"id":2,"method":"mining.authorize","params":["dnas…your-address.rig1","x"]}
<- {"id":2,"result":true,"error":null}
<- {"id":null,"method":"mining.set_difficulty","params":[256]}
<- {"id":null,"method":"mining.notify","params":["<job>", {…block…}, <share bits>, true]}
-> {"id":3,"method":"mining.submit","params":["dnas…rig1","<job>","1f3a"]}
```

It is **not** Bitcoin-compatible, and does not pretend to be: Stratum V1's job
encoding is built around Bitcoin's 80-byte header, so a cgminer pointed at this
port would hash the wrong bytes. The framing and method names are Stratum's; the
job carries a DNAS block, and the miner searches its `nonce`.

Each connection gets its own extranonce (written into the coinbase memo, so two
miners on one tip search different spaces) and its own difficulty, retuned toward
one share every ten seconds. Shares are weighted by their own difficulty and paid
PPLNS:

```sh
curl -s localhost:8080/pool | jq
```

```json
{"window": 412, "reward": 5000000000, "payouts": [
  {"address": "dnas…", "shares": 300, "percent": 72.8, "amount_fmt": "36.40000000 DNAS"},
  {"address": "dnas…", "shares": 112, "percent": 27.2, "amount_fmt": "13.60000000 DNAS"}]}
```

The pool's coinbase pays the NODE's wallet; the addresses above are what it owes.
Paying them out is left to the operator — this tells you what is owed, not how to
send it.

## 8d22. Spending conditions as scripts

The four built-in shapes — single key, multisig, HTLC, time-delayed vault —
are now also expressible in a small stack language, and a script address is
funded and spent like any other address. Schedule it first
(`-upgrades script:HEIGHT`); until then a script spend is refused, which means
coin in a script address is spendable by nobody.

```sh
# build a predicate and see what it says BEFORE funding it
dnas script new -type timelock -api localhost:8080 \
    -pubkey "$(dnas wallet pubkey -o alice.json)" -height 1000 -o tl.json
dnas script inspect -in tl.json
#   address dnas0c08ce…
#       PUSH 03e8
#       CHECKHEIGHTVERIFY
#       PUSH df1ba923…
#       CHECKSIG

# fund it like any address
dnas spv -api localhost:8080 wallet -key funder.json send dnas0c08ce… 10

# spend it. Below the height the node accepts the transaction and holds it in
# the mempool until the chain reaches it — the command says so rather than
# letting you wonder.
dnas script spend -in tl.json -api localhost:8080 -to <addr> -amount 3 -key alice.json
```

The witness is assembled bottom-of-stack first: signatures (`-key`, repeatable
as a comma-separated list), then any `-preimage`, then `-branch` on top. Each
constructor documents the order its predicate consumes; getting it backwards
makes a perfectly good signature fail as a hash mismatch, which is why
`script spend` runs the predicate locally and tells you which check failed
before it broadcasts anything.

Two things worth knowing before you use one for anything. A script address is
spendable by **whoever can satisfy the predicate** — for a `hashlock` that
includes whoever sees your witness in the mempool first. And the script file
records its **network**, because the network id is in the signing preimage: a
witness signed against the wrong chain fails at submit, with the coin already
in the address.

## 8d23. Names

A name resolves to an address, and the resolution is *provable* — the record
lives in the state trie, so a light client checks it against a header whose
proof of work it verified itself. Schedule with `-upgrades nameservice:HEIGHT`.

```sh
dnas name register alice-shop -key alice.json -api localhost:8080
dnas name resolve alice-shop
#   alice-shop resolves to dnas1f85df… (PROVEN against a proof-of-work-verified header)
#     lease until block 100011

dnas name list
dnas name transfer alice-shop -to <addr> -key alice.json
dnas name renew alice-shop -periods 3 -key alice.json
```

Registration is a **lease**. An expired name is claimable by anyone, which is
deliberate — a namespace nobody can reclaim is squatted once and then dead —
and it means `resolve` distinguishes three answers, not two: UNREGISTERED,
LAPSED (with the address it used to point at, and a warning not to pay it),
and held. `-trust` skips the proof and takes the node's word; the default does
not, because a name service you have to trust a server about is a phishing
surface with extra steps.

## 8d24. A unique token

An issuance that carries a sha256 commitment is non-fungible: its supply is
exactly one and no mint or burn can ever change it. Schedule with
`-upgrades nonfungible:HEIGHT`.

```sh
dnas spv -api localhost:8080 wallet -key alice.json issue DUCK 1 -file duck.png
#   issued the unique token DUCK — asset id nft03409fc4…
#     committed to 5e0347d2…
#     supply is 1 and permanently fixed: no mint or burn can name this id
```

`-file` hashes the file for you, which is the form worth using: a commitment
typed by hand is one nobody checked, and the whole value of the field is that
someone can hash the bytes again later and get the same answer. What the chain
can say is that the token is unique, that its supply is permanently one, and
that it commits to this digest. What it cannot say is whether those bytes still
exist anywhere.

The immutability needs no registry lookup: a non-fungible id is derived under
its own domain tag, so a mint or burn naming it cannot reproduce the id and
fails authority by construction.

## 8e. Hash-time-locked contracts (atomic swaps)

An HTLC address is spendable two ways: by the recipient revealing a preimage
(claim, any time) or by the sender after a timeout height (refund) — the building
block of cross-chain atomic swaps. Revealing the preimage on-chain is what lets a
counterparty claim the mirror on another chain.

```sh
dnas htlc new                                                 # mint a preimage + its hash
dnas htlc address -hash H -recipient R -sender S -timeout T   # derive the contract address
dnas htlc address -hash H -recipient R -sender S -delay 20    # relative refund (needs csv)
# fund the address with a normal /send, then spend one branch:
dnas htlc claim  -wallet alice.json -hash H -sender S    -timeout T -preimage P -to <addr>
dnas htlc refund -wallet bob.json   -hash H -recipient R -timeout T            -to <addr>
```

Run `./scripts/htlc-demo.sh` to watch both branches settle.

A contract can hold a **native asset** as happily as coin, which is enough for an
on-chain asset-for-coin trade: two contracts sharing one hash, with the parties
swapped and the coin leg timing out first. `dnas htlc swap` derives both legs and
prints the steps in order, so neither side has to get that right by hand:

```sh
dnas htlc swap -hash H -asset-owner ALICE_PUB -coin-owner BOB_PUB \
  -asset <asset-id> -asset-amount 500 -coin-amount 10 \
  -coin-timeout 100 -asset-timeout 200
```

Both parties should derive the addresses themselves and check they match before
funding anything. Fees are always paid in coin, so an asset contract must be
funded with a little coin too or nobody can spend it — the printed plan does that.
Run `./scripts/swap-demo.sh` to watch a full swap settle.

## 8e2. Payment channels: many payments, one transaction

Paying someone a hundred times costs a hundred fees and a hundred block
intervals. A channel settles all of it with ONE transaction: lock funds in a
2-of-2, pass signed-but-unbroadcast settlements between yourselves, publish only
the last.

Nothing here is a consensus feature — it is a protocol over a multisig address,
`LockUntil`, multi-output transfers and the partial-signature envelope, all of
which already existed.

**Alice opens, and hands Bob a refund to countersign:**

```sh
BOBPUB=$(dnas wallet pubkey -o bob.json)
dnas channel open -api localhost:8080 -key alice.json \
    -peer-pubkey $BOBPUB -amount 10 -expire-in 720
# writes channel.json and refund-request.json
```

**Bob countersigns it** (and gets his own view of the channel out of it — the
refund carries the script, the amount and the expiry, so he cannot be told a
different version of any of them):

```sh
dnas channel countersign -in refund-request.json -key bob.json \
    -o signed-refund.json -channel-out bob-channel.json
```

**Alice arms it and only then funds.** This order is the one rule that cannot be
relaxed, and the tool enforces it:

```sh
dnas channel fund -in channel.json -key alice.json
# refusing to fund: no countersigned refund.
# Without it the capacity can only be spent with the receiver's cooperation, and
# a receiver who vanishes keeps it forever.

dnas channel arm  -in channel.json -refund signed-refund.json
dnas channel fund -in channel.json -key alice.json    # now it goes through
```

**Then pay, as often as you like. None of this touches the chain:**

```sh
dnas channel pay    -in channel.json -key alice.json -add 0.5 -o settle.json
dnas channel accept -in bob-channel.json -settlement settle.json
# accepted: +0.50000000 DNAS, running total 0.50000000 DNAS
```

**Bob banks it when he likes — one transaction for the lot:**

```sh
dnas channel close -in bob-channel.json -key bob.json
# closed: 2.50000000 DNAS to the receiver, 7.49900000 DNAS back to the funder
```

**Why an old settlement is harmless.** Every transaction that can spend the
channel uses the same nonce, and an account's nonce advances exactly once — so of
all the alternatives, at most one can ever confirm. Try replaying an earlier one
after the close and the chain says so:

```
submit: 400 Bad Request: nonce 0 already used (account is at 1)
```

The same rule is why Alice cannot claw the payment back with the refund once Bob
has closed. And because the balance only moves one way, the newest settlement is
also the one paying Bob most, and only Bob can complete it — so no revocation or
penalty machinery is needed. A channel that can pay either way is
[§8e3](#8e3-bidirectional-channels).

**If Bob vanishes**, Alice waits out the expiry and takes it back:

```sh
dnas channel status -in channel.json    # says how many blocks remain
dnas channel refund -in channel.json -key alice.json
```

Bob must close before that height. `channel status` warns him as it approaches.

## 8e3. Bidirectional channels

Once either party can be paid, an old state can pay its holder *more* than the
current one. The channel therefore uses two closes per state. The party who
broadcasts pays the other immediately and puts their own balance in an HTLC
they reclaim after a delay; the other party can take that HTLC at once by
revealing the closer's revocation preimage for that state. Moving to the next
state reveals the previous preimage. `multioutput` must be active, as for the
unidirectional channel.

Each party holds the *other* party's signature on their own close, and adds
their own only when they broadcast. Funding is refused until that signature is
on disk.

```sh
BOBPUB=$(dnas wallet pubkey -o bob.json)
dnas channel open -bidirectional -api localhost:8080 -key alice.json \
    -peer-pubkey $BOBPUB -amount 5 -peer-amount 5 -delay 20 \
    -o alice-bi.json -offer-out bi-offer.json
dnas channel countersign -bidirectional -in bi-offer.json -key bob.json \
    -o bi-accept.json -channel-out bob-bi.json
dnas channel arm -in alice-bi.json -key alice.json -accept bi-accept.json
dnas channel arm -in bob-bi.json -key bob.json -ack channel-arm-ack.json
dnas channel fund -in alice-bi.json -key alice.json
dnas channel fund -in bob-bi.json -key bob.json
```

Then either party can pay, and the revoke handshake has to finish before the
new state is the one both sides can punish:

```sh
dnas channel pay    -in alice-bi.json -key alice.json -amount 1 -o upd.json
dnas channel accept -in bob-bi.json -key bob.json -update upd.json -o upd-acc.json
dnas channel commit -in alice-bi.json -key alice.json -accept upd-acc.json -o rev.json
dnas channel finish -in bob-bi.json -revoke rev.json -o ack.json
dnas channel done   -in alice-bi.json -ack ack.json
```

Either party force-closes with the latest settled state. The closer's output
unlocks after `-delay` blocks; `channel watch` claims it, and also sweeps a
revoked close if the other party published one. The delay is an absolute
height chosen when the state was signed, so a channel that stays open past
that height must `channel pay -refresh` or a later force-close can be refunded
immediately. `-relative` (needs the `csv` upgrade) measures the delay from the
close's confirmation instead, so a long-lived channel does not have to refresh.

A cooperative close pays both balances immediately, with no delay:

```sh
dnas channel settle -in alice-bi.json -key alice.json -o settle.json
dnas channel settle -in bob-bi.json   -key bob.json   -accept settle.json
```

A watchtower holds pre-signed justice claims, not a spend key. Re-export after
every settled update.

```sh
dnas channel close  -in alice-bi.json -key alice.json
dnas channel watch  -in alice-bi.json -key alice.json
dnas channel watch  -in bob-bi.json   -key bob.json -once
dnas channel tower-export -in bob-bi.json -key bob.json -o bob-tower.json
dnas channel tower-watch  -in bob-tower.json
```

## 8f. Lock down the API

By default the API listens on **loopback only** with no token, and refuses
browser cross-site writes and foreign Host names. To reach it from another
machine, set a token: it is then required on the **write** endpoints (`/send`,
`/tx`, `/mine`, `/generate`, `/submitblock`, `/faucet`, `/invoice`, …); reads stay
open (except `/audit`, which is O(ledger)), and all bundled clients send it
automatically from the same env var. A public bind without a token is refused
unless you pass `-insecure`:

```sh
export DNAS_API_TOKEN='a-long-random-secret'
dnas node -api 0.0.0.0:8080 -api-allowed-hosts node.example.org \
  -tls-cert cert.pem -tls-key key.pem -mine
curl -s -H "Authorization: Bearer $DNAS_API_TOKEN" -H 'Content-Type: application/json' \
  -X POST https://node.example.org:8080/mine -d '{"on":false}'
```

Without `-tls-cert` the token travels in the clear; the node warns about that.
The web explorer asks for the token (kept in the tab's `sessionStorage`) and keeps
its Send button disabled until it has one.

## 9. Desktop / terminal clients

Prefer a UI over curl? Two clients wrap the same API (status, balance, send, SPV
verify, mining toggle), and each can launch a local node so mining is turnkey:

```sh
# Terminal UI (Go / bubbletea)
cd tui && go build -o dnas-tui . && ./dnas-tui -api localhost:8080
#   keys: s=send  v=verify  w=watch a tx  m=toggle mining  x=multisig  h=HD wallet
#         c=stop watching  r=refresh  q=quit
#   it also draws a fee-rate histogram of the mempool, so you can see what the
#   queue is actually paying before choosing a fee
#   or: ./dnas-tui -spawn      # launches a local node for you

# Desktop GUI (Python / PyQt6)
python3 gui/dnas_gui.py --api localhost:8080
#   includes a "Wallet tools" panel for multisig addresses and HD/BIP39 wallets
```

Both surface the multisig and HD/BIP39 wallet helpers (previously CLI/API-only).

By default a payment from either client is `POST /send` — the *node* signs with
the *node's* wallet. Pass a key file and they sign locally instead, so the node
only ever receives a signed transaction:

```sh
./dnas-tui -api localhost:8080 -key mine.json -dnas ./dnas
python3 gui/dnas_gui.py --api localhost:8080 --key mine.json --dnas ./dnas
```

Both delegate the signing to the `dnas` binary rather than implementing the
transaction encoding a second (and third) time — that encoding is what
signatures cover, and a hand-written copy of it in a UI is how a client comes to
produce signatures a node rejects.

## 10. Files, persistence, reset

**Key material — the only files that cannot be re-derived.**

- `wallet.json` — your Ed25519 keys (encrypt with `DNAS_WALLET_PASSPHRASE`, and
  change that passphrase later with `dnas wallet passphrase`).
- `nodekey.json` — the node's **network identity** key, created on first run
  beside `-db`. It holds no coin, but it is still a private key: peers are sent
  its public half, and an address is a hash of a public key (§8d10).
- `dnas-backup.json` — whatever `dnas backup save` wrote: an encrypted bundle of
  the two above plus the light wallet's state (§8d17).
- the invoice seed (`dnas invoice new -seed S.json`) — one BIP39 phrase from
  which every address handed out to a payer is derived. It is written 0600 and
  the command prints it once, at creation. Lose it and the coin paid to those
  addresses is gone; the invoices themselves are re-derivable from it.

**Chain and derived state — all of it re-obtainable.**

- `chain.db` — the append-only chain; it survives restarts, and a node re-syncs
  anything it's missing from peers.
- side files beside `chain.db`, each derived from it: `chain.db.accounts`
  (the account ledger with `-diskstate`, rebuilt by replay on every start),
  `chain.db.addridx` (the address index with `-addrindex`, reused when it
  matches the tip and rebuilt when it does not), `chain.db.state` (the state
  snapshot a pruned store reopens from) and, only while a reorg is being
  written, `chain.db.reorg` + `chain.db.reorg.commit` — leave those two alone:
  the next start uses them to finish the reorg. `chain.db.trie` (the
  `-triecache` file) and `chain.db.compact` (a compaction being staged) are the
  other two; both are derived and safe to delete with the node stopped.
- `peers.json`, `addrs.json`, `bans.json`, `mempool.json`, `reorgs.json`,
  `shares.json`, `pool.json` — soft state written beside `chain.db` on graceful shutdown and
  reloaded on start, so a restart resumes warm. The chain
  stays authoritative; these are conveniences (re-learned from peers if lost).
- `spvwallet.json` and `spvheaders.json` / `<wallet>.headers` — a light wallet's
  scanned state and its verified header cache. Deleting them costs a rescan, not
  money — though `spvwallet.json` also holds your private labels and notes, and
  is written in the clear.

**Working files the multi-party flows leave behind.** `multisig-spend.json`,
`escrow.json`, `escrow-spend.json`, `sponsored-tx.json`, `invoice.json` and the
`*.dnasanchor` receipts are local: a half-signed spend somebody is still
collecting signatures for, or a claim about a document. They are not secret, and
a half-signed spend is not a bearer instrument (§8d12), but they are nobody
else's business.

Everything on this page is in the repository's `.gitignore` (and
`.dockerignore`), including a catch-all for `*.json` at the checkout root —
because this guide walks you through creating key files *by name* in the
directory you cloned into, and a committed `nodekey.json` publishes the identity
your peers know you by. If you ever add a JSON file to the root that *should* be
tracked, add a `!name.json` exception rather than removing the rule.

## 8z. Stealth addresses, confidential amounts, and FROST

These need the matching upgrade scheduled (`-upgrades confidential:0` on a
fresh regtest chain; `issuefixed:0` for a sealed issuance). They are learning
features, not a privacy product.

```sh
# Publish a stealth meta-address, pay it, and let the holder find and spend it.
dnas stealth new -o stealth.json
dnas stealth pay -api localhost:8080 -key wallet.json -meta <dnass...> 1.5
dnas stealth scan -api localhost:8080 -keys stealth.json
dnas stealth spend -api localhost:8080 -keys stealth.json <to>

# Move public coin into a commitment, pay confidentially, and bring it back.
# The opening is kept in confidential.json — lose it and the balance cannot be spent.
dnas confidential shield -api localhost:8080 -key wallet.json 2
dnas confidential send -api localhost:8080 -key wallet.json -topub <recipient-pubkey-hex> <to> 1
dnas confidential unshield -api localhost:8080 -key wallet.json

# 2-of-3 FROST. The aggregate signature verifies as ordinary Ed25519.
dnas frost keygen -threshold 2 -n 3 -o frost
dnas frost sign -group frost/group.json -shares frost/share-1.json,frost/share-2.json -msg hello
```

To start clean, stop the node and delete `chain.db` (keep `wallet.json` to keep
your address). Different networks are separated by `-network` (§8c2). Note: the block
header format evolves as the project gains features, so a `chain.db` from an older
build may be rejected as incompatible — delete it to start a fresh chain.

# Configuring DNAS

How to configure a node, and the CLI and clients that talk to one: where
settings come from, every `dnas node` flag, the environment variables, the
files a node writes, and the per-network defaults. For how and why the pieces
work, see [DESIGN.md](DESIGN.md). For a guided first run, see
[QUICKSTART.md](../QUICKSTART.md).

## Where settings come from

A node takes its settings from three places, in this order of precedence:

1. **Command-line flags** (`dnas node -listen :3000 …`) override everything.
2. **A JSON config file** (`-config node.json`) supplies defaults for any flag
   not given on the command line. Its keys are the flag names without the dash:

   ```json
   {
     "network": "testnet",
     "listen": ":19100",
     "api": "127.0.0.1:19101",
     "mine": true,
     "faucet": true
   }
   ```

3. **Built-in defaults**, some of which depend on the network (see
   [Networks](#networks)).

Secrets go in **environment variables**, never in a flag or the config file,
where they would show in `ps` or end up in version control (see
[Environment variables](#environment-variables)).

`-printconfig` prints the effective configuration (flags merged over
`-config`, with the defaults filled in) and exits without starting anything:

```sh
dnas node -config node.json -mine -printconfig
```

## Networks

`-network` picks one of three networks. Each has its own genesis block and its
own signature domain, so a transaction signed for one cannot be replayed on
another, and peers on different networks refuse each other.

| | `mainnet` (default) | `testnet` | `regtest` (`-regtest`) |
|---|---|---|---|
| Difficulty | retargets | retargets | pinned to the genesis floor (instant mining) |
| Blocks | mined at the target time (60s) | mined at the target time (60s) | on demand via `POST /generate`, or `-mine` |
| Network key | none (open) | none (open) | built in (`dnas-regtest`): a private network |
| Faucet (`-faucet`) | not allowed | allowed: 20-bit proof of work and 600 DNAS/hour by default | allowed, no proof of work, no budget |
| Timestamp drift allowed | standard | standard | 24 hours |
| Built-in seeds | none | none | none |

Running a public testnet is covered in [TESTNET.md](../TESTNET.md).

## Node flags

Every flag of `dnas node`, grouped. `dnas node -h` prints the same list.
Flags that take a list take it comma-separated.

### Network and peers

| Flag | Default | Meaning |
|---|---|---|
| `-network` | `mainnet` | `mainnet`, `testnet` or `regtest` |
| `-regtest` | off | shorthand for `-network regtest`, with on-demand blocks via `POST /generate` |
| `-listen` | `:3000` | P2P listen address |
| `-advertise` | `-listen` | the address peers should dial this node at |
| `-proxy` | none | SOCKS5 proxy for outbound dials (`socks5://127.0.0.1:9050` for Tor). `.onion` peers always use it; other dials use it only with `-proxyall` |
| `-proxyall` | off | send every outbound dial through `-proxy`, not only `.onion` addresses |
| `-onion` | none | Tor hidden-service hostname file (`HiddenServiceDir/hostname`); the `.onion` address is advertised so peers with a proxy can dial this node |
| `-upnp` | off | ask the local gateway via UPnP to forward the P2P port, and advertise the mapped address if `-advertise` was not set |
| `-natpmp` | off | ask the local gateway via NAT-PMP to forward the P2P port, with the same advertise rule |
| `-peers` | none | peers to dial; `<pubkey>@host:port` pins the node identity the peer must prove |
| `-dnsseeds` | none | DNS seed host names to bootstrap from when short of peers |
| `-seeds` | the network's list | static `host:port` seeds to fall back on when short of addresses; the built-in list applies only with no `-peers`/`-dnsseeds` |
| `-maxpeers` | `8` | maximum outbound connections |
| `-netkey` | none (open) | pre-shared key for a **private** network; peers without it fail the handshake. Empty means open and permissionless |
| `-nodekey` | `nodekey.json` beside `-db` | the node's network identity key. **Not** the wallet: it holds no coin |
| `-dandelion` | on | relay new transactions via Dandelion++ stem and fluff (origin privacy) |

### Storage

| Flag | Default | Meaning |
|---|---|---|
| `-db` | `chain.db` | append-only chain store |
| `-wallet` | `wallet.json` | the node's wallet key file, created if missing |
| `-plaintext-wallet` | off | allow creating the wallet and node key **unencrypted** when no passphrase is set (same as `DNAS_WALLET_PLAINTEXT=1`) |
| `-prune` | off | keep only this many recent block bodies and **discard** the rest (minimum 132, above the reorg depth) |
| `-offload` | off | keep only this many recent block bodies in **memory** and read older ones back from the block log (minimum 132; not with `-prune`) |
| `-diskstate` | off | keep the account ledger in `<db>.accounts` instead of RAM, rebuilt from the block log on start |
| `-addrindex` | off | index address → transactions in `<db>.addridx`, serving `/address/{addr}/history` |
| `-triecache` | `0` | keep the state-trie cache in `<db>.trie` with this many 512-byte slots (`0` = in memory, 250,000 nodes). Use it when `dnas_trie_rebuilds_total` keeps climbing |
| `-audit` | `0` | re-derive and verify the ledger every N blocks (`0` = never; see `GET /audit`) |

### HTTP API

| Flag | Default | Meaning |
|---|---|---|
| `-api` | `127.0.0.1:8080` | API address. A non-loopback address needs `DNAS_API_TOKEN` or `-insecure` |
| `-insecure` | off | serve a non-loopback API **without** a token. Anyone who reaches it can spend the wallet |
| `-api-allowed-hosts` | none | host names the API answers to besides loopback names and IP literals (DNS-rebinding protection; `*` = any) |
| `-tls-cert` | none | serve the API over HTTPS with this certificate (with `-tls-key`) |
| `-tls-key` | none | private key for `-tls-cert` |
| `-apirate` | `20` | sustained requests per second per client IP (`0` disables) |
| `-apiburst` | `60` | requests allowed back to back per client IP |
| `-webhook` | none | URLs to POST every block and transaction event to |
| `-webhooksecret` | none | HMAC-SHA256 secret signing each webhook delivery; prefer `DNAS_WEBHOOK_SECRET` |

The API rate limit keys on the client IP and ignores `X-Forwarded-For`, so a
node behind a proxy needs the limit at the proxy.

### Mining and mempool

| Flag | Default | Meaning |
|---|---|---|
| `-mine` | off | mine blocks |
| `-emptyinterval` | `0` | seconds the miner idles before minting an **empty** block (`0` = one target block time) |
| `-stratum` | none | listen for pool miners on this address (for example `:3333`) |
| `-sharefactor` | `256` | how many times easier a mining share is than a block |
| `-mempool` | `5000` | maximum pending transactions |
| `-minrelayfee` | `10` | base minimum relay fee, in base units per byte; rises with mempool load (`0` disables). Local policy, not consensus |

### Faucet (testnet and regtest only)

| Flag | Default | Meaning |
|---|---|---|
| `-faucet` | off | give coin away via `POST /faucet` |
| `-faucetamount` | `10` | payout in DNAS |
| `-faucetcooldown` | `60` | seconds between payouts to one address, and to one requester network (/24 for IPv4, /48 for IPv6) |
| `-faucetpow` | the network's | proof-of-work bits a request must carry (`0` = the network's default: 20 on testnet, none on regtest; `-1` = off) |
| `-faucetbudget` | the network's | most paid out per hour across all requesters, in DNAS (`unlimited` = no cap) |
| `-faucetlisten` | none | serve a **public** faucet page and API on this address, with no token. It exposes only `/`, `/faucet`, `/faucet/challenge` and `/info`. Needs `-faucet` |

### Consensus and finality

| Flag | Default | Meaning |
|---|---|---|
| `-checkpoints` | none | finality checkpoints as `height:hash` pairs; a reorg below one is refused |
| `-upgrades` | none | consensus upgrade activations as `name:height` pairs. Known names: `dustlimit`, `multioutput`, `vault`, `feesponsor`, `checkedaddresses`, `uniquecoinbase`, `assetops`, `filtercommit`, `historyroot`, `nonfungible`, `nameservice`, `script`, `bytebasefee`, `canonicalwitness`, `filterfeepayer`, `assetsupply`, `csv`, `issuefixed`, `confidential` |
| `-deployments` | none | BIP9 miner votes as `name:bit:start:timeout:window:threshold` |
| `-signalbits` | none | version bits this node's miner signals (for example `0,2`) |

### Operation

| Flag | Default | Meaning |
|---|---|---|
| `-config` | none | JSON config file; flags override its values |
| `-printconfig` | off | print the effective configuration and exit |
| `-console` | off | run the interactive console even when stdin is not a terminal |
| `-loglevel` | `info` | `error`, `warn`, `info` or `debug` |
| `-logjson` | off | one JSON object per log line |

## Environment variables

| Variable | Read by | Meaning |
|---|---|---|
| `DNAS_API_TOKEN` | the node; the CLI, TUI and GUI | On the node: require `Authorization: Bearer <token>` on every write endpoint and on `/audit`. It is required to serve the API beyond loopback (or pass `-insecure`). On a client: the token to send |
| `DNAS_WALLET_PASSPHRASE` | the node and the CLI | passphrase for encrypted key files. Without it, a terminal is prompted |
| `DNAS_WALLET_PLAINTEXT` | the node and the CLI | `1` allows creating key files **unencrypted** when no passphrase is set (a throwaway node) |
| `DNAS_NEW_WALLET_PASSPHRASE` | `dnas wallet passphrase` | the new passphrase when changing (or removing) a key file's passphrase |
| `DNAS_BACKUP_PASSPHRASE` | `dnas backup` | passphrase for the encrypted backup file |
| `DNAS_WEBHOOK_SECRET` | the node | HMAC-SHA256 secret signing webhook deliveries (`X-DNAS-Timestamp`, `X-DNAS-Signature`) |

## Files a node writes

Everything lands beside `-db` unless a flag says otherwise:

| File | What it is |
|---|---|
| `chain.db` | the append-only block log, the authoritative state |
| `wallet.json` | the node's wallet key (encrypted by default). **Back it up** |
| `nodekey.json` | the node's network identity. A private key, but it holds no coin |
| `peers.json`, `addrs.json` | known peers, and the address manager's tried and new tables |
| `bans.json` | ban scores |
| `mempool.json` | pending transactions |
| `reorgs.json` | the reorg log (operator telemetry) |
| `shares.json`, `pool.json` | the pool's share ledger and payout window (with `-stratum`) |
| `chain.db.state`, `.accounts`, `.addridx`, `.trie`, `.compact`, `.reorg` | side files of the pruned state, `-diskstate`, `-addrindex`, `-triecache`, a compaction being staged, and an in-flight reorg |

The soft state (peers, bans, mempool, the reorg log, the share ledger) is
restored on the next start, so a graceful restart resumes warm. All of these
files, key files included, are in `.gitignore`.
[QUICKSTART.md §10](../QUICKSTART.md) says which of them can be deleted for free.

## Examples

```sh
# a mining node; creates an ENCRYPTED wallet.json (asks for a passphrase)
dnas node -listen :3000 -mine

# no terminal (a script, a service): give the passphrase in the environment...
DNAS_WALLET_PASSPHRASE='correct horse battery staple' dnas node -mine
# ...or opt out of encryption explicitly for a throwaway node
DNAS_WALLET_PLAINTEXT=1 dnas node -regtest

# an API reachable from the LAN: a token, an allowed host name, and HTTPS
DNAS_API_TOKEN='a-long-random-secret' \
  dnas node -api 0.0.0.0:8080 -api-allowed-hosts node.lan -tls-cert c.pem -tls-key k.pem

# a second node on the same machine: distinct ports, files, and a peer
dnas node -listen :3001 -api 127.0.0.1:8081 -peers localhost:3000 -mine \
  -wallet w2.json -db chain2.db

# serve pool miners (Stratum-shaped; per-miner difficulty, PPLNS payouts)
dnas node -stratum :3333

# put a rule change to a miner vote instead of a hand-configured flag day
dnas node -deployments uniquecoinbase:0:1000:5000:144:108 -signalbits 0

# a testnet faucet with a public page
dnas node -network testnet -mine -faucet -faucetlisten :19180
```

## The node console

A node shuts down cleanly on `SIGINT` or `SIGTERM` (stops mining, closes peers,
flushes the store). When stdin is a terminal, or with `-console`, it also runs
a console that covers the same ground as the HTTP API:

```
dnas> send <address> <amount> [fee=A] [expiry=N|+N] [lock=N|+N] [memo=TEXT]
dnas> balance [address]        coin, assets and nonce
dnas> address | info | peers   this node, its chain, its connections
dnas> mempool [list]           the pending queue, with contents
dnas> tx <hash>                one transaction, confirmed or pending
dnas> assets [id]              issued assets, and who holds one
dnas> supply | stats | health  minted/burned, hashrate, readiness
dnas> reorgs | prune | webhooks   what this node has lived through and can serve
dnas> mine [on|off] | generate [n]
dnas> help | quit
```

## Clients

The CLI commands that talk to a node take `-api host:port` (default
`localhost:8080`) and send `DNAS_API_TOKEN` when it is set. `dnas spv` and
`dnas fastsync` also take `-proxy` / `-proxyall`, the same SOCKS5 settings a
node uses, so a light client can dial `.onion` peers. The standalone
clients take the same settings:

```sh
./dnas-tui -api localhost:8080                       # terminal UI
python3 gui/dnas_gui.py --api localhost:8080         # desktop GUI

# sign with YOUR key locally instead of asking the node to sign with its wallet
./dnas-tui -api localhost:8080 -key mine.json -dnas ./dnas
python3 gui/dnas_gui.py --api localhost:8080 --key mine.json --dnas ./dnas
```

Both can also launch a local node so mining works out of the box: the TUI with
`-spawn`, the GUI from its **Launch local node** button.

## Build and tooling variables

| Variable | Used by | Meaning |
|---|---|---|
| `VERSION` | `make`, `scripts/build*.sh` | the version to stamp instead of deriving it from the [VERSION](../VERSION) file and git |
| `PLATFORMS` | `make dist`, `scripts/build.sh` | targets to cross-compile, for example `"linux/amd64 linux/arm64"` |
| `ARCHES` | `make deb`, `scripts/build-deb.sh` | Debian architectures, for example `"amd64 arm64"` |
| `BENCHTIME`, `BENCHTIMEOUT`, `THRESHOLD`, `BASELINE` | `scripts/bench.sh` | iterations per benchmark (`50x`), the run's time limit (`60m`), the regression ratio (`2.5`), the baseline file |
| `FUZZTIME` | `make fuzz` | time per fuzz target (default `30s`) |
| `DNAS_SOAK`, `DNAS_SOAK_SEED` | the node tests | run the adversarial soak for this long, and replay a given seed |
| `DNAS_BIN` | the e2e suite | use this prebuilt `dnas` instead of building one |

# The DNAS public testnet

`testnet` is a separate DNAS chain for trying things with other people: its own
genesis, its own signing domain (a testnet signature is invalid on mainnet and
the reverse), peers that disconnect anyone on another network, and coin that is
worthless by construction. Unlike regtest it retargets difficulty like mainnet,
so blocks arrive on the real schedule, and unlike mainnet it may have a faucet.

DNAS is a learning project, not money. The testnet is for testing.

## Joining

A node needs one peer to start with. Ask whoever runs a seed for its address, or
use one printed by `scripts/testnet/deploy.sh` (below):

```bash
dnas node -network testnet -seeds SEED_IP:19100,SEED_IP:19200
```

`-seeds` gives static fallback addresses. They are consulted only while the node
knows fewer than eight addresses, and go into the address manager as ordinary
`new` entries, so they get no more trust than any gossiped address: every peer
still completes the handshake, every block is still checked against proof of
work, and once the node has learned addresses of its own it never asks a seed
again. `-dnsseeds HOST` does the same from a DNS name's A/AAAA records.

To insist on a specific seed *identity* (so an impostor on that address is
refused), pin it with `-peers IDENTITY@SEED_IP:PORT`. The deploy script prints
the pinned form.

Built-in seeds: the source tree ships with none. A distribution that hosts seeds
adds them to the `testnet` entry in [core/network.go](core/network.go) (`Seeds`
and `DNSSeeds`), or calls `core.SetNetworkSeeds`. Built-in seeds are used only
when the operator gave neither `-peers` nor `-dnsseeds`, so a private deployment
never starts dialing a public seed behind its operator's back.

## Getting coin

From the command line, against the public faucet:

```bash
dnas wallet new
```

```bash
dnas faucet -api SEED_IP:19180 -address YOUR_ADDRESS
```

or open `http://SEED_IP:19180/` in a browser and paste the address. Either way
the request first solves a small proof of work (below), which takes well under a
second for the CLI and a few seconds in a browser.

The payout appears in the faucet node's mempool at once and in a block at the
next one (about a minute on the testnet's schedule).

## How the faucet protects itself

A public faucet is found and scripted against sooner or later; one script that
empties it leaves the testnet useless for everyone else. So a payout must clear
four independent limits ([node/faucet.go](node/faucet.go)):

| Limit | Default on testnet | What it costs an abuser |
|---|---|---|
| Per-recipient cooldown | one payout per address per 60 s (`-faucetcooldown`) | a new address per request |
| Per-requester cooldown | one payout per IPv4 /24 or IPv6 /48 per 60 s | a new network per request, not just a new IP |
| Proof of work | 20 bits (`-faucetpow`; `-1` = off) | about a million SHA-256 hashes per request |
| Hourly budget | 600 DNAS across everyone (`-faucetbudget`; `unlimited`) | nothing: it is the ceiling on what anyone can take |

The proof of work: `GET /faucet/challenge` returns
`{"challenge", "bits", "expires"}`. The client finds a `nonce` such that
`sha256(challenge + address + nonce)` (the three as strings, concatenated) starts
with `bits` zero bits, and sends all three to `POST /faucet`. The challenge is
issued statelessly (authenticated with a per-process secret, so it cannot be
forged or precomputed), expires after ten minutes, and is spent by a successful
payout. The address is inside the hash, so a solution cannot be taken off the
wire and redirected. A claim refused for a cooldown or the budget hands the
challenge back, so the work is not wasted, and the refusal carries a
`Retry-After`.

These bound how fast the faucet can be drained, not whether: someone with many
networks and spare CPU can take the hourly budget and make everyone else wait an
hour. Raise the bits or lower the budget if that starts happening. See
[THREAT-MODEL.md](THREAT-MODEL.md).

## Running a public faucet

`-faucetlisten ADDR` serves the faucet on its own listener: a self-contained
page at `/`, plus `/faucet/challenge`, `/faucet` and `/info` — and nothing else.
It needs no API token, whatever the main API's is, so the wallet API (which
can spend) stays on loopback behind its token while the faucet faces the
internet:

```bash
DNAS_API_TOKEN=... DNAS_WALLET_PASSPHRASE=... dnas node -network testnet -mine \
  -listen 0.0.0.0:19100 -advertise PUBLIC_IP:19100 \
  -faucet -faucetlisten 0.0.0.0:19180
```

It refuses to start without `-faucet`, and so never on mainnet. Serve it behind
an HTTPS reverse proxy if you can: the page then uses the browser's native
SHA-256, and the per-client limits see real addresses only if the proxy is not
collapsing everyone into one (the node never trusts `X-Forwarded-For`, so behind
a proxy the per-requester cooldown applies to the proxy, and the limits that
still bind are the proof of work and the budget).

## Hosting seeds: `scripts/testnet/`

Three scripts stand up and run a two-node testnet on one Linux host with systemd,
over ssh (root or passwordless sudo):

```bash
scripts/testnet/deploy.sh root@HOST
```

```bash
scripts/testnet/status.sh root@HOST
```

```bash
scripts/testnet/teardown.sh root@HOST
```

`deploy.sh` cross-compiles the binary for the host, installs it at
`/opt/dnas-testnet/bin/dnas`, and runs two services as an unprivileged
`dnas-testnet` user:

| Service | Role | Public | Loopback |
|---|---|---|---|
| `dnas-testnet-seed1` | mines; runs the faucet | P2P `19100`, faucet `19180` | API `19101` |
| `dnas-testnet-seed2` | relays | P2P `19200` | API `19201` |

Each node's API token and wallet passphrase are generated once into
`/etc/dnas-testnet/seedN.env` (mode 0600) and kept across re-deploys, along with
the chains, wallets and node keys in `/var/lib/dnas-testnet/seedN/`. Node flags
are in `/etc/dnas-testnet/seedN.json`. If `ufw` or `firewalld` is active, exactly
the three public ports are opened. Re-running `deploy.sh` is how you upgrade: the
binary, config and units are replaced and the services restarted. Ports are
overridable (`SEED1_P2P`, `SEED2_P2P`, `FAUCET_PORT`, `SEED1_API`, `SEED2_API`),
`PUBLIC_IP` sets the advertised address when the ssh host is an alias, and
`FAUCET_ARGS` passes extra flags to seed1 (e.g. `-faucetpow 22`).

`status.sh` shows each service's state, height, peers and recent log, and fetches
the faucet's `/info` and probes both P2P ports from your machine — so it also
tells you whether the ports are actually reachable. `teardown.sh` removes the
services, binary and firewall openings and keeps the data; `--purge` deletes the
data, secrets and service user too.

The faucet's wallet starts empty: seed1 mines into it, and coinbase needs
`CoinbaseMaturity` blocks to mature, so the faucet answers "faucet is dry" for
the first few minutes.

## Checking a remote host end to end

`scripts/remote-e2e.sh HOST` is the two-host check: it runs the whole black-box
e2e suite on the remote machine, then peers a remote node with a local one over
the internet and checks the API's security defaults, sync, relay, proofs, SSE,
signed webhooks, stratum, metrics and reconnection after a seed restart. See
[scripts/README.md](scripts/README.md).

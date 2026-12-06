# DNAS

**DNAS** (Definitely Not A Scam) is a small but *working* proof-of-work
cryptocurrency in Go: signed ownership, real issuance and fee burning, most-work
consensus with reorgs, an authenticated peer-to-peer network, and light clients
that prove payments and balances against the header chain. A web explorer that
verifies transactions in your browser is built in.

It is a learning project, not money. Do not point it at the internet.

![The DNAS explorer: chain status, the node's wallet, and a transaction verified in the browser with WebAssembly](docs/screenshots/explorer.png)

## Quick start

Needs Go 1.27+.

```sh
make build                                          # bin/dnas, bin/dnas-tui, the wasm verifier
DNAS_WALLET_PLAINTEXT=1 ./bin/dnas node -regtest    # a throwaway local chain
```

Open <http://127.0.0.1:8080> for the explorer, then mine some blocks and pay
someone from the node's console:

```text
dnas> generate 110
dnas> send <address> 1.5 fee=0.001
```

[QUICKSTART.md](QUICKSTART.md) walks through wallets, payments, a multi-node
network and light-client verification step by step.

## Clients

- **`dnas`**: node, wallet and light client in one binary; `dnas -h` lists the commands.
- **Web explorer**: served by every node at its API address.
- **Terminal UI**: [`tui/`](tui/), `./bin/dnas-tui -api localhost:8080`
- **Desktop GUI**: [`gui/`](gui/), `python3 gui/dnas_gui.py --api localhost:8080`

## Build and test

```sh
make test      # unit tests, every module
make e2e       # end-to-end suite against the real binary
make lint      # golangci-lint
make help      # everything else: race, bench, fuzz, dist, deb, ...
```

## Documentation

| Document | What it covers |
|---|---|
| [QUICKSTART.md](QUICKSTART.md) | build, mine, pay, form a network, verify |
| [docs/CONFIGURATION.md](docs/CONFIGURATION.md) | every node flag, environment variable, file and network |
| [docs/DESIGN.md](docs/DESIGN.md) | how and why it works: features, API, CLI, consensus, networking, limitations |
| [TESTNET.md](TESTNET.md) | running and joining the public testnet |
| [THREAT-MODEL.md](THREAT-MODEL.md) | what it defends against, and what it doesn't |
| [ROADMAP.md](ROADMAP.md) | what it deliberately doesn't do yet |
| [CHANGELOG.md](CHANGELOG.md) | what changed in each release |

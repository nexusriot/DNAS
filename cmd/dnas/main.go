// Command dnas runs a node of the DNAS toy cryptocurrency, or manages wallets.
//
//	dnas node   [flags]      run a full node (default if no subcommand)
//	dnas wallet new   [-o]   create a new wallet key file
//	dnas wallet address [-o] print the address of a wallet key file
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/nexusriot/DNAS/api"
	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/node"
	"github.com/nexusriot/DNAS/wallet"
)

// version is the build version, injected at link time with
// -ldflags "-X main.version=...". It defaults to "dev" for plain `go build`.
var version = "dev"

// printVersion writes the binary's version line.
func printVersion(w io.Writer) { fmt.Fprintf(w, "dnas %s\n", version) }

func main() {
	log.SetFlags(log.Ltime)
	args := os.Args[1:]
	if len(args) == 0 {
		runNode(nil)
		return
	}
	switch args[0] {
	case "node":
		runNode(args[1:])
	case "wallet":
		runWallet(args[1:])
	case "spv":
		runSPV(args[1:])
	case "fastsync":
		runFastSync(args[1:])
	case "miner":
		runMiner(args[1:])
	case "htlc":
		runHTLC(args[1:])
	case "supply":
		runSupply(args[1:])
	case "db":
		runDB(args[1:])
	case "vault":
		runVault(args[1:])
	case "faucet":
		runFaucet(args[1:])
	case "sponsor":
		runSponsor(args[1:])
	case "multisig":
		runMultisig(args[1:])
	case "anchor":
		runAnchor(args[1:])
	case "channel":
		runChannel(args[1:])
	case "escrow":
		runEscrow(args[1:])
	case "backup":
		runBackup(args[1:])
	case "tx":
		runTx(args[1:])
	case "assets":
		runAssets(args[1:])
	case "invoice":
		runInvoice(args[1:])
	case "peers":
		runPeers(args[1:])
	case "stats":
		runStats(args[1:])
	case "reorgs":
		runReorgs(args[1:])
	case "name":
		runName(os.Args[2:])
	case "script":
		runScript(os.Args[2:])
	case "stealth":
		runStealth(args[1:])
	case "confidential":
		runConfidential(args[1:])
	case "frost":
		runFrost(args[1:])
	case "doctor":
		runDoctor(args[1:])
	case "health":
		runHealth(args[1:])
	case "help", "-h", "--help":
		usage()
	case "version", "-v", "--version":
		printVersion(os.Stdout)
	default:
		// Bare flags (e.g. `dnas -mine`) are treated as node flags.
		runNode(args)
	}
}

func usage() { usageTo(os.Stdout) }

// usageTo writes the help text to w, so a test can check it against what the
// binary actually accepts rather than trusting it to have been kept up to date.
func usageTo(w io.Writer) {
	fmt.Fprintln(w, `dnas - a small proof-of-work cryptocurrency

Usage:
  dnas node [flags]              run a node (default)
  dnas wallet new [-o FILE] [-force]   create a wallet
  dnas wallet address|pubkey [-o FILE]
  dnas wallet mnemonic|restore|addresses      BIP39 backup + HD addresses
  dnas wallet bech32 <address>        convert an address between its two spellings
  dnas wallet multisig -threshold M -pubkeys a,b,c   M-of-N multisig address
  dnas spv [-api URL] [-peers LIST] [-netkey KEY] sync
                                      verify the header chain (light client)
  dnas spv [-api URL] verify <txhash> prove a payment is in the chain
  dnas spv [-api URL] [-peers LIST] scan <address>
                                      find/prove non-inclusion of an address
  dnas spv [-api URL] balance <addr>  prove an address's balance (state proof)
  dnas spv [-api URL] [-peers LIST] history <addr>
                                      reconstruct an address's history (light wallet)
  dnas spv [-api URL] wallet ...      persistent light wallet (add/update/status/list; -watch follows new blocks)
  dnas spv [-api URL] wallet -key F new|send <to> <amount>   self-custodial light wallet (signs locally)
  dnas spv [-api URL] wallet -key F sendmany <addr:amt>...    pay many addresses in one transaction
  dnas fastsync [-api URL] [-db PATH] [-peers LIST] [-netkey KEY] [-checkpoint H:HASH]
                                      bootstrap state from a verified snapshot; with -db,
                                      write it to a block store that
                                      'dnas node -db PATH' opens
  dnas miner -api URL -address ADDR   external miner (get template, mine, submit)
  dnas htlc new                       mint a preimage + hash for an atomic swap
  dnas htlc <address|claim|refund>    build hash-time-locked contract spends
  dnas htlc swap ...                  plan a coin-for-asset atomic swap (both legs)
  dnas vault <address|spend>          time-delayed vault: hot key after N, cold key now
  dnas supply [-api URL]              coin supply: minted, burned, circulating
  dnas faucet -address ADDR           ask a testnet/regtest node for coin
  dnas sponsor request|pay            have someone else pay a transaction's fee
  dnas multisig propose|sign|submit   spend FROM an M-of-N multisig account
  dnas multisig address|inspect       derive the address / show who has signed a spend file
  dnas anchor hash|add|verify         timestamp a file's hash on the chain
  dnas escrow new|show|release|refund 2-of-3 buyer/seller/arbiter escrow
  dnas wallet sign|verify             prove you control an address, off-chain
  dnas wallet passphrase              change (or remove) a key file's passphrase
  dnas backup save|list|restore|verify  encrypt the files a re-sync cannot replace
  dnas tx inspect|verify              decode and check a transaction before submitting
  dnas tx export -address A [-o F]    an address's history as CSV or JSON
  dnas assets [show ID]               what assets exist, and who holds them
  dnas stealth new|pay|scan|spend     one-time stealth addresses
  dnas confidential shield|send|unshield  Pedersen confidential amounts
  dnas frost keygen|sign|address      FROST threshold Ed25519
  dnas script new -type TYPE          build a spending condition and its address
  dnas script inspect|spend           disassemble a script / spend from its address
  dnas name resolve NAME              resolve a name, proving it against the chain
  dnas name register NAME -key W      claim a name (register|renew|transfer|release|list)
  dnas invoice new|show|watch|pay     ask to be paid, and verify that you were
  dnas invoice serve -dir D           watch a directory of invoices, settle each once
  dnas db <info|verify|export|import|compact>  inspect, check, move and shrink a chain store
  dnas peers [list|bans|unban|add|drop]  inspect and manage peers and bans
  dnas stats [-window N]              hashrate, block timing, fee flow, miners
  dnas reorgs                         chain switches this node has lived through
  dnas health                         is this node ready to be relied on?
  dnas doctor                         run every operational check, and say what to fix
  dnas channel <cmd>                  unidirectional payment channels (off-chain payments)
  dnas version                        print the build version

A node started in a terminal also drops into an interactive console (type "help"
at its prompt); -console forces it on when stdin is a pipe, so a script can drive
it. It reads the running node directly, so it works with no HTTP API reachable.

Node flags:
  -listen ADDR    p2p listen address (default ":3000")
  -advertise ADDR address peers should dial us at (default: -listen)
  -api ADDR       HTTP API address (default "127.0.0.1:8080"). A non-loopback
                  address is REFUSED unless DNAS_API_TOKEN is set or -insecure
  -insecure       serve a non-loopback API with no token (anyone can spend)
  -api-allowed-hosts LIST  host names the API answers to besides loopback
                  names and IP literals (DNS-rebinding protection; * = any)
  -tls-cert FILE  serve the API over HTTPS (with -tls-key)
  -tls-key FILE   private key for -tls-cert
  -plaintext-wallet  allow creating the wallet / node key UNENCRYPTED when no
                  passphrase is available (also DNAS_WALLET_PLAINTEXT=1)
  -proxy URL      SOCKS5 proxy (socks5://127.0.0.1:9050 for Tor); .onion peers always use it
  -proxyall       send every outbound dial through -proxy, not only .onion
  -onion FILE     Tor hidden-service hostname file to advertise
  -upnp           ask the gateway via UPnP to forward the P2P port
  -natpmp         ask the gateway via NAT-PMP to forward the P2P port
  -peers LIST     comma-separated seed peer addresses
  -dnsseeds LIST  DNS seed hostnames to bootstrap from when short of peers
  -wallet FILE    wallet key file, created if missing (default "wallet.json")
  -db FILE        blockchain append-only store file (default "chain.db")
  -netkey KEY     pre-shared key for a PRIVATE net; empty (default) = open/permissionless
  -maxpeers N     maximum outbound peer connections (default 8)
  -mempool N      max pending transactions (default 5000)
  -minrelayfee N  base min relay fee, base units per byte; rises with load (default 10)
  -prune N        keep only the N most recent block bodies and DISCARD the rest
                  (0 = keep all; old bodies, proofs and filters stop being served)
  -offload N      keep only the N most recent block bodies in MEMORY and read
                  older ones back from the block log on demand (0 = all in
                  memory); history stays served. Exclusive with -prune.
  -audit N        re-derive and verify this node's whole ledger every N blocks
                  (0 = never; costs O(ledger), see GET /audit)
  -triecache N    hold the state-trie cache in a file of N slots instead of RAM
                  (0 = in memory; 512 bytes per slot, survives restarts)
  -diskstate      keep accounts in <db>.accounts instead of RAM
                  (replayed from the block log on start)
  -webhook LIST   comma-separated URLs to POST every block/tx event to
  -webhooksecret S  HMAC-SHA256 secret signing each webhook delivery
                  (prefer env DNAS_WEBHOOK_SECRET; X-DNAS-Signature header)
  -emptyinterval N  seconds the miner idles before minting an EMPTY block
                  (default 0 = one target block time, currently 60s)
  -apirate N      sustained HTTP API requests per second per client (default 20; 0 = off)
  -apiburst N     HTTP API requests allowed back to back per client (default 60)
  -console        run the interactive console even when stdin is not a terminal
  -mine           enable mining
  -regtest        regtest mode: mine blocks on demand via POST /generate
  -network NAME   mainnet (default), testnet or regtest — separate chains
  -addrindex      index address -> transactions (serves /address/{a}/history)
  -faucet         give coin away via POST /faucet (testnet/regtest only)
  -faucetamount A faucet payout in DNAS (default 10)
  -faucetcooldown N  seconds between payouts to one address or requester (default 60)
  -faucetpow N    proof-of-work bits a faucet request must carry (default: the
                  network's — 20 on testnet, 0 on regtest; -1 = off)
  -faucetbudget A most the faucet pays out per hour, in DNAS, across everyone
                  (default: the network's — 600 on testnet; "unlimited" = no cap)
  -faucetlisten ADDR  serve a PUBLIC faucet page and API (only /, /faucet,
                  /faucet/challenge, /info) on ADDR, with no token; needs -faucet
  -seeds LIST     static host:port seeds to fall back on when short of
                  addresses (default: the network's built-in list, if any)
  -sharefactor N  how many times easier a mining share is than a block
  -nodekey FILE   network identity key (default nodekey.json beside -db)
  -loglevel LVL   error | warn | info (default) | debug
  -logjson        one JSON object per log line
  -printconfig    print the effective configuration and exit
  -dandelion      Dandelion++ stem/fluff relay for origin privacy (default true)
  -checkpoints L  finality checkpoints, comma-separated height:hash pairs
  -upgrades L     consensus upgrade activations, comma-separated name:height pairs
  -deployments L  BIP9 miner votes, name:bit:start:timeout:window:threshold
  -signalbits L   version bits this node's miner signals, comma-separated
  -stratum A      serve pool miners on this address (e.g. :3333)
  -config FILE    JSON config file (flags override its values)`)
}

// walletPassphrase reads the optional at-rest encryption passphrase from the
// environment (kept out of flags so it doesn't leak into `ps`).
func walletPassphrase() string { return os.Getenv("DNAS_WALLET_PASSPHRASE") }

func runWallet(args []string) {
	if len(args) == 0 {
		fmt.Println(`usage: dnas wallet <cmd> [-o FILE] [flags]
new key files are ENCRYPTED: the passphrase comes from DNAS_WALLET_PASSPHRASE or is
asked for on the terminal; -plaintext (or DNAS_WALLET_PLAINTEXT=1) opts out
  new                       create a random wallet
  bech32    <address>       convert an address between its two spellings
  address                   print a wallet file's address
  pubkey                    print a wallet file's public key (for multisig/HTLC)
  mnemonic                  create an HD wallet, print its BIP39 backup phrase
  restore   [-index N]      rebuild a wallet file from a mnemonic (read from stdin)
  addresses [-n N]          print the first N HD addresses for a mnemonic (stdin)
  hd        [-n N]          like addresses, but a blank stdin mints a fresh mnemonic
                            (stateless; what the TUI and GUI use instead of POST /wallet/hd)
  multisig  -threshold M -pubkeys a,b,c   print an M-of-N multisig address
  sign      -m TEXT | -file F   sign a message, proving you hold the address
  verify    -in SIG [-address A]          check such a signature
  passphrase [-remove]      re-encrypt this key file under a new passphrase
new, mnemonic and restore refuse to overwrite a key file holding a DIFFERENT key
unless -force is given; -index and -account must be below 2^31.`)
		return
	}
	// The subcommands that take flags of their own are dispatched before the
	// shared flag set, which knows nothing about them and would reject them. They
	// still honour -o, pulled out of the arguments by hand (see extractFlag).
	switch args[0] {
	case "sign", "verify", "passphrase":
		path, rest := extractFlag(args[1:], "o", "wallet.json")
		switch args[0] {
		case "sign":
			w, err := loadKeyFile(path)
			if err != nil {
				log.Fatal(err)
			}
			walletSign(w, rest)
		case "verify":
			// Verification needs no key, so it never opens the wallet file.
			walletVerify(rest)
		case "passphrase":
			walletPassphraseCmd(path, rest)
		}
		return
	}

	fs := flag.NewFlagSet("wallet", flag.ExitOnError)
	out := fs.String("o", "wallet.json", "wallet key file")
	index := fs.Uint("index", 0, "HD address index")
	account := fs.Uint("account", 0, "HD account number (SLIP-0010 m/44'/coin'/ACCOUNT'/0'/index')")
	legacy := fs.Bool("legacy", false, "derive with the pre-SLIP-0010 scheme, to reach coin held under an old mnemonic")
	bech := fs.Bool("bech32", false, "print addresses in their bech32m spelling")
	count := fs.Int("n", 5, "number of HD addresses to list")
	threshold := fs.Int("threshold", 2, "multisig signature threshold (M)")
	pubkeys := fs.String("pubkeys", "", "comma-separated member public keys (hex) for multisig")
	force := fs.Bool("force", false, "with new|mnemonic|restore: overwrite an existing key file holding a DIFFERENT key")
	plaintext := fs.Bool("plaintext", false, "with new|mnemonic|restore: write the key UNENCRYPTED when no passphrase is set")
	_ = fs.Parse(args[1:])
	plaintextKeysFlag = plaintextKeysFlag || *plaintext
	// Commands that only READ a mnemonic from stdin touch no key file, so they
	// must not ask for a passphrase either.
	var pass string
	switch args[0] {
	case "new", "mnemonic", "restore", "address", "pubkey":
		p, err := keyPassphrase(*out)
		if err != nil {
			log.Fatal(err)
		}
		pass = p
	}
	// Every level of SLIP-0010 derivation is hardened, which takes the top bit;
	// a value at or past 2^31 would wrap onto a lower index rather than fail.
	if *index >= 1<<31 || *account >= 1<<31 {
		log.Fatal("-index and -account must be below 2147483648")
	}

	// loadFile opens the existing wallet key file, honouring the passphrase.
	loadFile := func() *wallet.Wallet {
		w, _, err := openKeyFileWith(*out, pass)
		if err != nil {
			log.Fatal(err)
		}
		return w
	}

	save := func(w *wallet.Wallet) {
		// -o defaults to wallet.json, the same file a node mines to. Writing a
		// fresh key over it destroys the only copy of a funded key, so an existing
		// file is replaced only when it already holds THIS key (re-running a
		// restore is harmless) or with -force.
		if _, statErr := os.Stat(*out); statErr == nil && !*force {
			existing, _, lerr := openKeyFileWith(*out, pass)
			if lerr != nil || existing.Address() != w.Address() {
				log.Fatalf("%s already exists and holds a different key; refusing to overwrite it "+
					"(choose another -o, or pass -force if that key is backed up or empty)", *out)
			}
		}
		var err error
		if pass != "" {
			err = w.SaveEncrypted(*out, pass)
		} else {
			err = w.Save(*out)
		}
		if err != nil {
			log.Fatal(err)
		}
	}
	suffix := ""
	if pass != "" {
		suffix = " (encrypted)"
	}

	switch args[0] {
	case "new":
		w, err := wallet.New()
		if err != nil {
			log.Fatal(err)
		}
		save(w)
		fmt.Printf("wrote %s%s\naddress: %s\n", *out, suffix, w.Address())

	case "address":
		fmt.Println(showAddress(loadFile().Address(), *bech))

	case "bech32":
		// Convert an address between its two spellings, in whichever direction it
		// is not already in. The checksum is verified on the way through, so this
		// doubles as "is this address real".
		if len(args) < 2 {
			log.Fatal("usage: dnas wallet bech32 <address>")
		}
		canonical, err := wallet.NormalizeAddress(args[1])
		if err != nil {
			log.Fatal(err)
		}
		b32, err := wallet.ToBech32(canonical)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("canonical: %s\nbech32:    %s\n", canonical, b32)

	case "pubkey":
		// The public key is shared with counterparties to build multisig and HTLC
		// scripts (which are addressed by a hash of the member public keys).
		fmt.Println(loadFile().PublicKeyHex())

	case "mnemonic":
		m, hd, err := wallet.NewHD(128, "")
		if err != nil {
			log.Fatal(err)
		}
		w := hd.DeriveAccount(uint32(*account), 0)
		save(w)
		fmt.Printf("wrote %s%s\naddress (index 0): %s\npath: %s\n\n",
			*out, suffix, showAddress(w.Address(), *bech), wallet.AccountPath(uint32(*account), 0))
		fmt.Println("BIP39 backup phrase — write it down, it restores every derived address:")
		fmt.Println("  " + m)

	case "restore":
		m := readMnemonic()
		hd, err := wallet.HDFromMnemonic(m, "")
		if err != nil {
			log.Fatal(err)
		}
		w := deriveAt(hd, uint32(*account), uint32(*index), *legacy)
		save(w)
		fmt.Printf("restored index %d to %s%s\naddress: %s\npath: %s\n",
			*index, *out, suffix, showAddress(w.Address(), *bech), derivationLabel(uint32(*account), uint32(*index), *legacy))

	case "addresses":
		m := readMnemonic()
		hd, err := wallet.HDFromMnemonic(m, "")
		if err != nil {
			log.Fatal(err)
		}
		defer hd.Wipe()
		fmt.Printf("%s\n", derivationLabel(uint32(*account), 0, *legacy))
		for i := 0; i < *count; i++ {
			w := deriveAt(hd, uint32(*account), uint32(i), *legacy)
			fmt.Printf("  [%d] %s\n", i, showAddress(w.Address(), *bech))
			w.Wipe()
		}

	case "hd":
		// The stateless HD helper the TUI and GUI call instead of POST
		// /wallet/hd: a mnemonic is every key it derives, so it is read from
		// stdin and never leaves this process. A blank line (or no input) mints
		// a fresh one. Nothing is written to disk.
		m := ""
		if stdinIsTTY() {
			fmt.Fprint(os.Stderr, "mnemonic to restore (blank = generate): ")
		}
		if sc := bufio.NewScanner(os.Stdin); sc.Scan() {
			m = strings.TrimSpace(sc.Text())
		}
		var hd *wallet.HDWallet
		var err error
		if m == "" {
			m, hd, err = wallet.NewHD(128, "")
		} else {
			hd, err = wallet.HDFromMnemonic(m, "")
		}
		if err != nil {
			log.Fatal(err)
		}
		defer hd.Wipe()
		fmt.Printf("mnemonic: %s\n", m)
		fmt.Printf("%s\n", derivationLabel(uint32(*account), 0, *legacy))
		for i := 0; i < *count; i++ {
			w := deriveAt(hd, uint32(*account), uint32(i), *legacy)
			fmt.Printf("  [%d] %s\n", i, showAddress(w.Address(), *bech))
			w.Wipe()
		}

	case "multisig":
		addr, err := wallet.MultisigAddress(*threshold, parsePeers(*pubkeys))
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%d-of-%d multisig address: %s\n", *threshold, len(parsePeers(*pubkeys)), addr)
		fmt.Println("(fund it like any address; spend by submitting a signed multisig tx to POST /tx)")

	default:
		fmt.Println("unknown wallet command:", args[0])
	}
}

// readMnemonic reads a BIP39 mnemonic from stdin (so it doesn't land in shell
// history or `ps`).
func readMnemonic() string {
	fmt.Print("enter mnemonic: ")
	sc := bufio.NewScanner(os.Stdin)
	if !sc.Scan() {
		log.Fatal("no mnemonic provided")
	}
	return strings.TrimSpace(sc.Text())
}

// nodeConfig holds optional JSON config values (all fields optional). It maps
// each node flag to a key; a value present here becomes that flag's default.
type nodeConfig map[string]any

func (c nodeConfig) str(key, def string) string {
	if v, ok := c[key].(string); ok {
		return v
	}
	return def
}
func (c nodeConfig) integer(key string, def int) int {
	if v, ok := c[key].(float64); ok { // JSON numbers decode as float64
		return int(v)
	}
	return def
}
func (c nodeConfig) boolean(key string, def bool) bool {
	if v, ok := c[key].(bool); ok {
		return v
	}
	return def
}

// scanConfigPath finds the value of -config / --config in args (before the main
// flagset is built), so the config file can seed flag defaults.
func scanConfigPath(args []string) string {
	for i, a := range args {
		switch {
		case a == "-config" || a == "--config":
			if i+1 < len(args) {
				return args[i+1]
			}
		case strings.HasPrefix(a, "-config="):
			return strings.TrimPrefix(a, "-config=")
		case strings.HasPrefix(a, "--config="):
			return strings.TrimPrefix(a, "--config=")
		}
	}
	return ""
}

// loadNodeConfig reads a JSON config file (empty path -> empty config).
func loadNodeConfig(path string) nodeConfig {
	if path == "" {
		return nodeConfig{}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	var c nodeConfig
	if err := json.Unmarshal(data, &c); err != nil {
		log.Fatalf("config %s: %v", path, err)
	}
	return c
}

func runNode(args []string) {
	// A JSON config file supplies defaults; any flag given on the command line
	// overrides its value. -config is pre-scanned so it can seed the defaults.
	cfg := loadNodeConfig(scanConfigPath(args))
	fs := flag.NewFlagSet("node", flag.ExitOnError)
	_ = fs.String("config", "", "JSON config file (flags override its values)")
	listen := fs.String("listen", cfg.str("listen", ":3000"), "p2p listen address")
	advertise := fs.String("advertise", cfg.str("advertise", ""), "address peers should dial us at (default: -listen)")
	apiAddr := fs.String("api", cfg.str("api", api.DefaultAPIAddr), "HTTP API address (loopback by default; a public address needs DNAS_API_TOKEN or -insecure)")
	insecure := fs.Bool("insecure", cfg.boolean("insecure", false), "allow serving the API on a non-loopback address WITHOUT a token (anyone who reaches it can spend the wallet)")
	apiHosts := fs.String("api-allowed-hosts", cfg.str("api-allowed-hosts", ""), "comma-separated host names the API answers to besides loopback names and IP literals (DNS-rebinding protection; * = any)")
	tlsCert := fs.String("tls-cert", cfg.str("tls-cert", ""), "serve the API over HTTPS with this certificate file (with -tls-key)")
	tlsKey := fs.String("tls-key", cfg.str("tls-key", ""), "private key file for -tls-cert")
	plaintextWallet := fs.Bool("plaintext-wallet", cfg.boolean("plaintext-wallet", false), "allow creating the wallet and node key UNENCRYPTED when no passphrase is set (also DNAS_WALLET_PLAINTEXT=1)")
	peersStr := fs.String("peers", cfg.str("peers", ""), "comma-separated seed peer addresses; <pubkey>@host:port pins the node identity the peer must prove")
	dnsSeeds := fs.String("dnsseeds", cfg.str("dnsseeds", ""), "comma-separated DNS seed hostnames to bootstrap from when short of peers")
	walletPath := fs.String("wallet", cfg.str("wallet", "wallet.json"), "wallet key file (created if missing)")
	dbPath := fs.String("db", cfg.str("db", "chain.db"), "blockchain append-only store file")
	netKey := fs.String("netkey", cfg.str("netkey", ""), "pre-shared network key for a PRIVATE net (peers must match); empty = open/permissionless")
	maxPeers := fs.Int("maxpeers", cfg.integer("maxpeers", node.DefaultMaxPeers), "maximum outbound peer connections")
	mempoolMax := fs.Int("mempool", cfg.integer("mempool", core.DefaultMempoolSize), "max pending transactions")
	minRelayFee := fs.Int("minrelayfee", cfg.integer("minrelayfee", int(core.DefaultMinRelayFee)), "base minimum relay fee in base units (rises with mempool load; 0 disables)")
	console := fs.Bool("console", cfg.boolean("console", false), "run the interactive console even when stdin is not a terminal (for scripts)")
	prune := fs.Int("prune", cfg.integer("prune", 0), "keep only this many recent block bodies and discard the rest (0 = keep all; minimum "+strconv.Itoa(core.MinPruneKeep)+")")
	offload := fs.Int("offload", cfg.integer("offload", 0), "keep only this many recent block bodies in memory and read older ones back from the block log (0 = all in memory; minimum "+strconv.Itoa(core.MinPruneKeep)+"; exclusive with -prune)")
	// Off by default: the check is O(ledger) and holds the chain's read lock for
	// its duration, so it is a cost an operator opts into, not one every node
	// pays. Worth it where being silently wrong is worst — an archival node, or
	// one backing something that pays out.
	audit := fs.Int("audit", cfg.integer("audit", 0), "re-derive and verify the ledger every N blocks (0 = never; see GET /audit)")
	// The trie cache holds the nodes the state root is committed through. In
	// memory it is bounded by node COUNT and thrown away at every restart; on
	// disk it is bounded by a file size, costs almost no RAM, and survives — so
	// the first block, state proof and reorg after a restart are not each a full
	// rebuild. Opt-in because a memory cache is faster per lookup, which is what
	// a small chain wants.
	trieCache := fs.Int("triecache", cfg.integer("triecache", 0), "keep the state-trie cache in a file of this many slots (0 = in memory; 512 bytes per slot)")
	// Accounts are a map unless this is set. The file is named beside the block
	// log so it cannot be pointed at the chain itself, and it is rebuilt by
	// replaying that log: a crash cannot leave a half-applied ledger that the
	// next start would apply again.
	diskState := fs.Bool("diskstate", cfg.boolean("diskstate", false), "keep the account ledger in a file beside -db instead of RAM")
	webhooks := fs.String("webhook", cfg.str("webhook", ""), "comma-separated URLs to POST every block/tx event to")
	// The signing secret is best given through the environment, which keeps it
	// out of `ps`; the flag and config key exist for completeness and override it.
	webhookSecret := fs.String("webhooksecret", cfg.str("webhooksecret", os.Getenv("DNAS_WEBHOOK_SECRET")),
		"HMAC-SHA256 secret signing every webhook delivery (prefer env DNAS_WEBHOOK_SECRET)")
	emptyInterval := fs.Int("emptyinterval", cfg.integer("emptyinterval", 0), "seconds the miner idles before minting an EMPTY block (0 = one target block time)")
	apiRate := fs.Int("apirate", cfg.integer("apirate", int(api.DefaultAPIRate)), "sustained HTTP API requests per second per client (0 disables the limit)")
	apiBurst := fs.Int("apiburst", cfg.integer("apiburst", int(api.DefaultAPIBurst)), "HTTP API requests allowed back to back per client")
	mine := fs.Bool("mine", cfg.boolean("mine", false), "enable mining")
	regtest := fs.Bool("regtest", cfg.boolean("regtest", false), "regtest mode: enable on-demand block generation (POST /generate)")
	network := fs.String("network", cfg.str("network", ""), "network to run on: mainnet, testnet or regtest (default mainnet; -regtest implies regtest)")
	addrIndex := fs.Bool("addrindex", cfg.boolean("addrindex", false), "maintain an address -> transactions index (serves /address/{addr}/history)")
	faucet := fs.Bool("faucet", cfg.boolean("faucet", false), "give coin away via POST /faucet (testnet/regtest only)")
	faucetAmount := fs.String("faucetamount", cfg.str("faucetamount", ""), "faucet payout in DNAS (default 10)")
	faucetCooldown := fs.Int("faucetcooldown", cfg.integer("faucetcooldown", 0), "seconds between faucet payouts to one address or requester (default 60)")
	faucetPoW := fs.Int("faucetpow", cfg.integer("faucetpow", 0), "proof-of-work bits a faucet request must carry (0 = the network's default: 20 on testnet, none on regtest; -1 = off)")
	faucetBudget := fs.String("faucetbudget", cfg.str("faucetbudget", ""), "most the faucet pays out per hour across all requesters, in DNAS (default: the network's; \"unlimited\" = no cap)")
	faucetListen := fs.String("faucetlisten", cfg.str("faucetlisten", ""), "serve a public faucet page and API on this address, with no token (needs -faucet; testnet/regtest only)")
	seedsStr := fs.String("seeds", cfg.str("seeds", ""), "comma-separated static host:port seeds to fall back on when short of addresses (default: the network's built-in list)")
	shareFactor := fs.Int("sharefactor", cfg.integer("sharefactor", 0), "how many times easier a mining share is than a block (default 256)")
	nodeKey := fs.String("nodekey", cfg.str("nodekey", ""), "network identity key file (default: nodekey.json beside -db); NOT the wallet")
	logLevelName := fs.String("loglevel", cfg.str("loglevel", "info"), "log verbosity: error, warn, info or debug")
	logJSON := fs.Bool("logjson", cfg.boolean("logjson", false), "emit one JSON object per log line instead of prose")
	printConfig := fs.Bool("printconfig", false, "print the effective configuration (flags merged over -config) and exit")
	dandelion := fs.Bool("dandelion", cfg.boolean("dandelion", true), "relay new transactions via Dandelion++ stem/fluff (origin privacy)")
	checkpoints := fs.String("checkpoints", cfg.str("checkpoints", ""), "finality checkpoints as comma-separated height:hash pairs")
	upgrades := fs.String("upgrades", cfg.str("upgrades", ""), "consensus upgrade activations as comma-separated name:height pairs (e.g. multioutput:1000)")
	deployments := fs.String("deployments", cfg.str("deployments", ""), "BIP9 miner votes as comma-separated name:bit:start:timeout:window:threshold")
	signalBits := fs.String("signalbits", cfg.str("signalbits", ""), "version bits this node's miner signals, comma-separated (e.g. 0,2)")
	stratumAddr := fs.String("stratum", cfg.str("stratum", ""), "listen for pool miners on this address (e.g. :3333); empty disables it")
	proxyURL := fs.String("proxy", cfg.str("proxy", ""), "SOCKS5 proxy for outbound peer dials (socks5://127.0.0.1:9050 for Tor); .onion peers always use it")
	proxyAll := fs.Bool("proxyall", cfg.boolean("proxyall", false), "send every outbound peer dial through -proxy, not only .onion addresses")
	onionFile := fs.String("onion", cfg.str("onion", ""), "Tor hidden-service hostname file (HiddenServiceDir/hostname); advertised so peers with a proxy can dial this node")
	upnp := fs.Bool("upnp", cfg.boolean("upnp", false), "ask the local gateway via UPnP to forward the P2P port")
	natpmp := fs.Bool("natpmp", cfg.boolean("natpmp", false), "ask the local gateway via NAT-PMP to forward the P2P port")
	_ = fs.Parse(args)
	plaintextKeysFlag = plaintextKeysFlag || *plaintextWallet
	if *proxyURL != "" {
		if _, err := node.ParseProxy(*proxyURL); err != nil {
			log.Fatalf("proxy: %v", err)
		}
	}
	if *proxyAll && *proxyURL == "" {
		log.Fatal("-proxyall needs -proxy")
	}

	// Refuse an API that anyone on the network could spend from, before any
	// state is created: a node that would serve its wallet to the LAN must not
	// get as far as making one.
	apiToken := os.Getenv("DNAS_API_TOKEN")
	if err := api.CheckBind(*apiAddr, apiToken != "", *insecure); err != nil && !*printConfig {
		log.Fatal(err)
	}
	if (*tlsCert == "") != (*tlsKey == "") {
		log.Fatal("-tls-cert and -tls-key must be given together")
	}

	// Pin any finality checkpoints before syncing, so a block at a checkpointed
	// height must match and no reorg may fork below it.
	for _, cp := range parsePeers(*checkpoints) {
		height, hash, ok := strings.Cut(cp, ":")
		h, err := strconv.ParseUint(strings.TrimSpace(height), 10, 64)
		if !ok || err != nil || strings.TrimSpace(hash) == "" {
			log.Fatalf("bad -checkpoints entry %q (want height:hash)", cp)
		}
		core.AddCheckpoint(h, strings.TrimSpace(hash))
		node.Infof("checkpoint pinned", "height", h)
	}

	// Schedule consensus upgrades before syncing. Every node on a network must be
	// given the same values: an upgrade activates at a fixed height (a flag day), so
	// nodes that disagree about the height disagree about whether a block is valid.
	for _, u := range parsePeers(*upgrades) {
		name, heightStr, ok := strings.Cut(u, ":")
		h, err := strconv.ParseUint(strings.TrimSpace(heightStr), 10, 64)
		name = strings.TrimSpace(name)
		if !ok || err != nil || name == "" {
			log.Fatalf("bad -upgrades entry %q (want name:height)", u)
		}
		if !core.KnownUpgrade(name) {
			log.Fatalf("unknown upgrade %q (known: %s)", name, strings.Join(core.Upgrades(), ", "))
		}
		core.SetUpgradeHeight(name, h)
		node.Infof("consensus upgrade scheduled", "name", name, "height", h)
	}

	// Put rule changes to a miner vote instead of a flag day. These terms are
	// consensus exactly as an activation height is — a node given different
	// numbers computes a different activation and forks — so they are configured
	// here alongside the upgrades, before anything opens the chain.
	for _, d := range parsePeers(*deployments) {
		dep, err := parseDeployment(d)
		if err != nil {
			log.Fatalf("bad -deployments entry %q: %v", d, err)
		}
		if err := core.RegisterDeployment(dep); err != nil {
			log.Fatalf("deployment %q: %v", d, err)
		}
		node.Infof("deployment registered", "name", dep.Name, "bit", dep.Bit,
			"start", dep.Start, "timeout", dep.Timeout,
			"threshold", fmt.Sprintf("%d/%d", dep.Threshold, dep.Window))
	}

	bits, err := parseSignalBits(*signalBits)
	if err != nil {
		log.Fatalf("bad -signalbits: %v", err)
	}
	if len(bits) > 0 {
		node.Infof("miner will signal version bits", "bits", *signalBits)
	}

	// Logging first, so everything below is emitted at the requested verbosity and
	// in the requested format.
	level, err := node.ParseLevel(*logLevelName)
	if err != nil {
		log.Fatal(err)
	}
	node.SetLogLevel(level)
	node.SetLogJSON(*logJSON)

	// Select the network before anything reads the genesis block or signs
	// anything: the network id is bound into both (see core/network.go). -regtest
	// is kept as the shorthand it has always been.
	netName := *network
	if netName == "" {
		netName = core.MainNet
	}
	if *regtest {
		if netName != core.MainNet && netName != core.RegTest {
			log.Fatalf("-regtest conflicts with -network %s", netName)
		}
		netName = core.RegTest
	}
	if err := core.SetNetwork(netName); err != nil {
		log.Fatal(err)
	}
	*regtest = netName == core.RegTest // on-demand generation follows the network
	node.Infof("network selected", "network", core.NetworkName())
	// A network may isolate itself with a default pre-shared key (regtest does),
	// so a local test node can't accidentally peer with a devnet. An explicit
	// -netkey always wins.
	if *netKey == "" {
		*netKey = core.Network().DefaultNetKey
	}
	if *netKey == "" {
		node.Infof("network is open/permissionless", "note", "encrypted, no shared key; set -netkey for a private net")
	} else {
		node.Infof("network is private", "note", "authenticated by the shared -netkey")
	}

	var relayFloor uint64
	if *minRelayFee > 0 {
		relayFloor = uint64(*minRelayFee)
	}

	identityPath := *nodeKey
	if identityPath == "" {
		identityPath = filepath.Join(filepath.Dir(*dbPath), node.IdentityFile)
	}

	// -printconfig reports and exits, so it runs before anything is created:
	// asking what a node would do must not leave a fresh wallet or identity key
	// behind (or fail because -db names a directory that does not exist yet).
	if *printConfig {
		printEffectiveConfig(effectiveConfig{
			Network: core.NetworkName(), Listen: *listen, Advertise: *advertise, API: *apiAddr,
			Peers: parsePeers(*peersStr), DNSSeeds: parsePeers(*dnsSeeds), Seeds: parsePeers(*seedsStr),
			NetKey: *netKey, MaxPeers: *maxPeers,
			Wallet: *walletPath, DB: *dbPath, NodeKey: identityPath,
			DiskState: diskStateLabel(*diskState, *dbPath),
			Mine:      *mine, Regtest: *regtest, Dandelion: *dandelion,
			AddrIndex: *addrIndex, Faucet: *faucet, FaucetListen: *faucetListen, ShareFactor: *shareFactor,
			MempoolMax: *mempoolMax, MinRelayFee: *minRelayFee,
			APIRate: *apiRate, APIBurst: *apiBurst, Webhooks: parsePeers(*webhooks),
			Prune: *prune, Offload: *offload,
			LogLevel: level.String(), LogJSON: *logJSON,
			Checkpoints: parsePeers(*checkpoints), Upgrades: parsePeers(*upgrades),
			Deployments: parsePeers(*deployments), SignalBits: *signalBits,
			Stratum: *stratumAddr,
			APIAuth: os.Getenv("DNAS_API_TOKEN") != "",
			Proxy:   *proxyURL, ProxyAll: *proxyAll, Onion: *onionFile,
			UPnP: *upnp, NATPMP: *natpmp,
		})
		return
	}

	// One passphrase covers the wallet and the node identity; it is asked for
	// once, and a new file of either kind is encrypted with it (keys.go).
	keyPass, err := keyPassphrase(*walletPath, identityPath)
	if err != nil {
		log.Fatalf("wallet: %v", err)
	}
	w, created, err := openKeyFileWith(*walletPath, keyPass)
	if err != nil {
		log.Fatalf("wallet: %v", err)
	}
	if created {
		node.Infof("created wallet", "file", *walletPath)
	}
	node.Infof("wallet address", "address", w.Address())

	// The node's NETWORK identity is a separate key from the wallet on purpose:
	// its public key goes to every peer, and a DNAS address is a hash of a public
	// key, so sharing the wallet key hands every peer the address holding the coin
	// (see node/identity.go). It defaults to a file beside the chain.
	idPass := keyPass
	if enc, _, err := wallet.IsEncryptedFile(identityPath); err == nil && !enc {
		idPass = "" // an existing plaintext identity opens as what it is
	}
	identity, idCreated, err := node.LoadOrCreateIdentity(identityPath, idPass)
	if err != nil {
		log.Fatal(err)
	}
	if idCreated {
		node.Infof("created node identity", "file", identityPath)
	}

	if *offload < 0 || *prune < 0 {
		log.Fatal("-offload and -prune must not be negative")
	}
	if *offload > 0 && *prune > 0 {
		log.Fatal("-offload and -prune are exclusive: pruning discards the bodies that offloading reads back from the block log")
	}
	opts := core.OpenOptions{Offload: uint64(*offload)}
	if *diskState {
		opts.StatePath = *dbPath + ".accounts"
	}
	chain, err := core.OpenWith(*dbPath, opts)
	if err != nil {
		log.Fatalf("open chain %s: %v", *dbPath, err)
	}
	node.Infof("chain opened", "height", chain.Height(), "db", *dbPath, "accounts", opts.StatePath)
	if *offload > 0 {
		node.Infof("body offloading enabled", "resident_bodies", chain.OffloadKeep(),
			"note", "older bodies are read back from the block log on demand; startup streamed the log")
		if uint64(*offload) != chain.OffloadKeep() {
			node.Warnf("offload raised to the minimum", "asked", *offload, "using", chain.OffloadKeep(),
				"why", "a node must keep the bodies a reorg can reach")
		}
	}
	if *addrIndex {
		chain.EnableAddressIndex() // built once here, maintained as blocks connect
		node.Infof("address index enabled", "serves", "/address/{addr}/history")
	}
	if *prune > 0 {
		keep := chain.EnablePruning(uint64(*prune))
		node.Infof("pruning enabled", "keep_bodies", keep,
			"note", "old bodies, their inclusion proofs and their filters cannot be served")
		if keep != uint64(*prune) {
			node.Warnf("prune raised to the minimum", "asked", *prune, "using", keep,
				"why", "a node must keep the bodies a reorg can reach")
		}
	}

	mp := core.NewMempoolWithPolicy(*mempoolMax, relayFloor)
	if relayFloor > 0 {
		node.Infof("min relay fee set", "per_byte", relayFloor, "note", "base; rises with mempool load")
	}
	n := node.New(node.Config{
		ListenAddr:     *listen,
		AdvertiseAddr:  *advertise,
		Peers:          parsePeers(*peersStr),
		DNSSeeds:       parsePeers(*dnsSeeds),
		Seeds:          parsePeers(*seedsStr),
		NetKey:         *netKey,
		MaxPeers:       *maxPeers,
		Mine:           *mine,
		Identity:       identity,              // network identity, separate from the wallet
		StateDir:       filepath.Dir(*dbPath), // persist peers/bans/mempool beside the chain
		Regtest:        *regtest,
		Dandelion:      *dandelion,
		ShareFactor:    uint32(*shareFactor),
		Faucet:         *faucet,
		FaucetAmount:   faucetPayout(*faucetAmount),
		FaucetCooldown: time.Duration(*faucetCooldown) * time.Second,
		FaucetPoW:      *faucetPoW,
		FaucetBudget:   faucetBudgetFlag(*faucetBudget),
		Webhooks:       parsePeers(*webhooks),
		WebhookSecret:  *webhookSecret,
		SignalBits:     bits,
		// How long the miner waits before minting a block with nothing in it.
		// The default is one target block time, which is right for a real
		// network and far too slow for a demo or a test harness that wants a
		// chain to exist within a few seconds.
		EmptyBlockInterval: time.Duration(*emptyInterval) * time.Second,
		AuditEvery:         uint64(max(0, *audit)),
		Proxy:              *proxyURL,
		ProxyAll:           *proxyAll,
		OnionFile:          *onionFile,
		UPnP:               *upnp,
		NATPMP:             *natpmp,
	}, chain, mp, w)
	if *proxyURL != "" {
		if err := node.SetDialProxy(*proxyURL, *proxyAll); err != nil {
			log.Fatalf("proxy: %v", err)
		}
	}
	if *audit > 0 {
		log.Printf("ledger self-audit enabled: every %d blocks (GET /audit to run one now)", *audit)
	}
	if *trieCache > 0 {
		path := core.DiskTrieCachePath(*dbPath)
		if err := chain.UseDiskTrieCache(path, *trieCache); err != nil {
			// Not fatal: the trie cache is a cache. Falling back to the
			// in-memory one costs speed, and refusing to start a node because a
			// cache file could not be opened would cost availability.
			log.Printf("could not open the disk trie cache at %s (%v); staying in memory", path, err)
		} else {
			log.Printf("state-trie cache on disk: %s, %d slots (%d MiB)",
				path, *trieCache, int64(*trieCache)*512/(1<<20))
		}
	}
	if *faucet {
		if n.FaucetEnabled() {
			log.Printf("faucet enabled: %s per request, one per %s", core.FormatAmount(n.FaucetAmount()), n.FaucetCooldown())
			budget := "no hourly budget"
			if b := n.FaucetBudget(); b != node.FaucetUnlimited {
				budget = "budget " + core.FormatAmount(b) + "/hour"
			}
			log.Printf("faucet limits: proof of work %d bits, %s, cooldown per /24 or /48", n.FaucetPoWBits(), budget)
		} else {
			log.Printf("faucet requested but unavailable on %s", core.NetworkName())
		}
	}
	n.Start()
	// The pool server comes up after the node, because its first act is to build a
	// job from the current tip.
	if *stratumAddr != "" {
		if err := n.StartStratum(*stratumAddr); err != nil {
			log.Fatalf("stratum: %v", err)
		}
	}

	srv := api.NewWithToken(n, apiToken)
	srv.SetRateLimit(float64(*apiRate), float64(*apiBurst))
	srv.SetAllowedHosts(parsePeers(*apiHosts))
	if !api.BindIsLoopback(*apiAddr) {
		if apiToken == "" {
			node.Warnf("API is reachable from the network with NO token (-insecure)",
				"addr", *apiAddr, "impact", "anyone who can reach it can spend this node's wallet")
		} else if *tlsCert == "" {
			node.Warnf("API is reachable from the network over plain HTTP",
				"addr", *apiAddr, "impact", "the bearer token travels in the clear; consider -tls-cert/-tls-key")
		}
	}
	if *apiRate <= 0 {
		node.Infof("API rate limit disabled", "note", "any client may make unlimited requests")
	}
	if srv.AuthEnabled() {
		node.Infof("API writes require a bearer token", "env", "DNAS_API_TOKEN")
	}
	go srv.StartTLS(*apiAddr, *tlsCert, *tlsKey)

	// The hosted faucet is a separate listener with its own four routes, so it
	// can face the internet while the wallet API stays on loopback.
	if *faucetListen != "" {
		site, err := api.NewFaucetSite(n)
		if err != nil {
			log.Fatalf("faucet: %v", err)
		}
		node.Infof("public faucet listening", "addr", *faucetListen, "routes", "/ /faucet /faucet/challenge /info")
		go func() {
			if err := site.HTTPServer(*faucetListen).ListenAndServe(); err != nil {
				log.Fatalf("faucet listener: %v", err)
			}
		}()
	}

	// Clean shutdown: stop mining, close peers, flush the chain store.
	var once sync.Once
	shutdown := func() {
		once.Do(func() {
			node.Infof("shutting down")
			n.Shutdown()
			if err := chain.Close(); err != nil {
				node.Errorf("close chain", "err", err)
			}
		})
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sig
		shutdown()
		os.Exit(0)
	}()

	// The console runs when there is somebody to type at it. -console forces it
	// on anyway, which is what makes it drivable by a script (and testable): a
	// pipe is not a terminal, so the auto-detection alone leaves the console
	// unreachable to anything but a human.
	if *console || stdinIsTTY() {
		repl(n)
		shutdown() // "quit" from the console, or stdin ran out
	} else {
		select {} // no terminal (e.g. background/demo); wait for a signal
	}
}

// diskStateLabel is what -printconfig shows for the account ledger: the file
// it will live in, or the memory default.
func diskStateLabel(on bool, dbPath string) string {
	if !on {
		return ""
	}
	return dbPath + ".accounts"
}

func faucetPayout(s string) uint64 {
	if strings.TrimSpace(s) == "" {
		return 0
	}
	amount, err := core.ParseAmount(s)
	if err != nil {
		log.Fatalf("bad -faucetamount: %v", err)
	}
	return amount
}

// faucetBudgetFlag parses -faucetbudget: an amount in DNAS, "unlimited", or
// empty for the network's default.
func faucetBudgetFlag(s string) uint64 {
	s = strings.TrimSpace(s)
	switch strings.ToLower(s) {
	case "":
		return 0
	case "unlimited", "none", "off":
		return node.FaucetUnlimited
	}
	amount, err := core.ParseAmount(s)
	if err != nil || amount == 0 {
		log.Fatalf("bad -faucetbudget %q: want an amount in DNAS or \"unlimited\"", s)
	}
	return amount
}

func parsePeers(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// stdinIsTTY reports whether stdin is an interactive terminal. It uses the
// TCGETS ioctl (the classic isatty) rather than os.ModeCharDevice, which would
// wrongly treat /dev/null and other char devices as terminals.
func stdinIsTTY() bool {
	var termios syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdin.Fd(),
		syscall.TCGETS, uintptr(unsafe.Pointer(&termios)))
	return errno == 0
}

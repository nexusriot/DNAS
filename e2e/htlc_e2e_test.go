//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// Hash-time-locked contracts and the asset-for-coin swap built from them, driven
// through `dnas htlc` exactly as scripts/htlc-demo.sh and scripts/swap-demo.sh
// do by hand — but on regtest, with every height mined on demand, so the
// timeouts are deterministic instead of a wait on a background miner.

// noAPILimit lifts the per-client API rate limit. The light-wallet commands
// these flows drive (spv wallet issue/send, proven account reads) fetch headers
// and proofs on every call, and a burst of them plus the test's own /generate
// calls can exceed the default budget — the harness's generate does not retry a
// 429 the way the CLI does. Rate limiting has its own test (TestCLIHonoursTheAPIRateLimit).
var noAPILimit = []string{"-apirate", "0"}

// pubkeyOf prints a wallet file's public key (hex).
func pubkeyOf(t *testing.T, dir, file string) string {
	t.Helper()
	pk := strings.TrimSpace(runCLI(t, dir, "wallet", "pubkey", "-o", file))
	if len(pk) < 64 || strings.ContainsAny(pk, " \n") {
		t.Fatalf("wallet pubkey -o %s printed %q, want a hex key", file, pk)
	}
	return pk
}

// htlcSecret mints a preimage/hash pair with `dnas htlc new`.
func htlcSecret(t *testing.T, n *node) (preimage, hash string) {
	t.Helper()
	out := n.cli("htlc", "new")
	for _, line := range strings.Split(out, "\n") {
		_, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch {
		case strings.HasPrefix(line, "preimage"):
			preimage = v
		case strings.HasPrefix(line, "hash"):
			hash = v
		}
	}
	if len(preimage) != 64 || len(hash) != 64 {
		t.Fatalf("htlc new: could not read a preimage and hash from:\n%s", out)
	}
	return preimage, hash
}

// htlcAddress derives a contract address offline with `dnas htlc address`.
func htlcAddress(t *testing.T, n *node, hash, recipientPub, senderPub string, timeout uint64) string {
	t.Helper()
	out := n.cli("htlc", "address", "-hash", hash, "-recipient", recipientPub,
		"-sender", senderPub, "-timeout", itoa(timeout))
	addr := scanAddress(out)
	if addr == "" {
		t.Fatalf("htlc address printed no address:\n%s", out)
	}
	return addr
}

// accountOf reads GET /account/{addr}: coin balance, nonce and asset holdings.
type accountView struct {
	Balance uint64            `json:"balance"`
	Nonce   uint64            `json:"nonce"`
	Assets  map[string]uint64 `json:"assets"`
}

func (n *node) account(addr string) accountView {
	n.t.Helper()
	var a accountView
	n.getJSON("/account/"+addr, &a)
	return a
}

// mempoolSize reads the pending-transaction count from /info.
func (n *node) mempoolSize() int {
	n.t.Helper()
	var info struct {
		Mempool int `json:"mempool"`
	}
	n.getJSON("/info", &info)
	return info.Mempool
}

// TestHTLCClaimAndRefund covers both spend paths of one contract shape: the
// recipient claims by revealing the preimage, and the sender refunds — but only
// once the timeout height is reached. A refund submitted early must wait rather
// than be mined, and a claim with the wrong preimage must not move anything.
func TestHTLCClaimAndRefund(t *testing.T) {
	n := startNode(t, nodeOpts{name: "htlc", extra: noAPILimit})
	fundNode(t, n)

	alice := newWallet(t, n.dir, "alice.json") // recipient: claims with the preimage
	bob := newWallet(t, n.dir, "bob.json")     // sender: refunds after the timeout
	alicePub := pubkeyOf(t, n.dir, "alice.json")
	bobPub := pubkeyOf(t, n.dir, "bob.json")

	// ---- claim path: a far-future timeout, so only the hashlock can open it ----
	pre, hash := htlcSecret(t, n)
	tc := n.height() + 1000
	claimable := htlcAddress(t, n, hash, alicePub, bobPub, tc)

	n.send(claimable, 10*Coin, testFee)
	n.generate(1)
	if bal := n.balance(claimable); bal != 10*Coin {
		t.Fatalf("contract holds %d after funding, want %d", bal, 10*Coin)
	}

	// The wrong preimage: the CLI checks the spend locally and refuses to submit.
	wrong := strings.Repeat("00", 32)
	bad := n.cliAllowFail("htlc", "claim", "-api", n.apiAddr, "-wallet", "alice.json",
		"-hash", hash, "-sender", bobPub, "-timeout", itoa(tc),
		"-preimage", wrong, "-to", alice, "-fee", itoa(testFee))
	if bad.err == nil {
		t.Fatalf("a claim with the wrong preimage succeeded:\n%s", bad.out)
	}

	claim := n.cli("htlc", "claim", "-api", n.apiAddr, "-wallet", "alice.json",
		"-hash", hash, "-sender", bobPub, "-timeout", itoa(tc),
		"-preimage", pre, "-to", alice, "-fee", itoa(testFee))
	mustContain(t, claim, "submitted claim", "htlc claim")
	n.generate(1)
	if bal := n.balance(alice); bal != 10*Coin-testFee {
		t.Fatalf("alice holds %d after claiming, want %d", bal, 10*Coin-testFee)
	}
	if bal := n.balance(claimable); bal != 0 {
		t.Fatalf("contract still holds %d after the claim swept it", bal)
	}

	// ---- refund path: the timeout is a few blocks away ----
	_, hash2 := htlcSecret(t, n)
	tr := n.height() + 4
	refundable := htlcAddress(t, n, hash2, alicePub, bobPub, tr)
	n.send(refundable, 8*Coin, testFee)
	n.generate(1)
	if bal := n.balance(refundable); bal != 8*Coin {
		t.Fatalf("contract holds %d after funding, want %d", bal, 8*Coin)
	}

	// Submitted before the timeout, the refund is accepted to wait — and must not
	// be mined until the chain reaches the timeout height.
	refund := n.cli("htlc", "refund", "-api", n.apiAddr, "-wallet", "bob.json",
		"-hash", hash2, "-recipient", alicePub, "-timeout", itoa(tr),
		"-to", bob, "-fee", itoa(testFee))
	mustContain(t, refund, "submitted refund", "htlc refund")
	for n.height()+1 < tr {
		n.generate(1)
		if bal := n.balance(bob); bal != 0 {
			t.Fatalf("refund was mined at height %d, before the timeout %d", n.height(), tr)
		}
	}
	if n.mempoolSize() == 0 {
		t.Fatal("the early refund was dropped instead of waiting for its timeout")
	}
	// The next block is at the timeout height, where the refund branch opens.
	n.generate(1)
	waitFor(t, syncTimeout, "the refund to confirm once the timeout is reached", func() bool {
		if n.balance(bob) == 8*Coin-testFee {
			return true
		}
		n.generate(1)
		return false
	})
	if bal := n.balance(refundable); bal != 0 {
		t.Fatalf("contract still holds %d after the refund", bal)
	}
}

// TestAssetForCoinSwap settles an asset-for-coin atomic swap: two HTLC legs that
// share one hash, the asset leg outliving the coin leg. Alice's claim of the coin
// publishes the preimage; Bob reads it from that transaction — not from Alice —
// and claims the asset.
func TestAssetForCoinSwap(t *testing.T) {
	n := startNode(t, nodeOpts{name: "swap", extra: noAPILimit})
	fundNode(t, n)

	alice := newWallet(t, n.dir, "alice.json") // has the asset, wants coin
	bob := newWallet(t, n.dir, "bob.json")     // has coin, wants the asset
	alicePub := pubkeyOf(t, n.dir, "alice.json")
	bobPub := pubkeyOf(t, n.dir, "bob.json")

	n.send(alice, 20*Coin, testFee)
	n.send(bob, 20*Coin, testFee)
	n.generate(1)

	// Alice issues the asset through the light wallet.
	issue := n.cli("spv", "-api", n.apiAddr, "wallet", "-f", "alice-spv.json",
		"-key", "alice.json", "issue", "GOLD", "500")
	n.generate(1)
	var asset string
	for id, amt := range n.account(alice).Assets {
		if amt == 500 {
			asset = id
		}
	}
	if asset == "" {
		t.Fatalf("alice holds no 500-unit asset after issuing:\n%s", issue)
	}

	pre, hash := htlcSecret(t, n)
	coinTO := n.height() + 500
	assetTO := coinTO + 500

	// The planner refuses the unsafe ordering outright...
	unsafe := n.cliAllowFail("htlc", "swap", "-hash", hash, "-asset-owner", alicePub,
		"-coin-owner", bobPub, "-asset", asset, "-asset-amount", "500", "-coin-amount", "10",
		"-coin-timeout", itoa(assetTO), "-asset-timeout", itoa(coinTO))
	if unsafe.err == nil || !strings.Contains(unsafe.out, "BEFORE") {
		t.Fatalf("htlc swap accepted a coin leg that outlives the asset leg:\n%s", unsafe.out)
	}
	// ...and for the safe one prints the same addresses `htlc address` derives.
	plan := n.cli("htlc", "swap", "-hash", hash, "-asset-owner", alicePub,
		"-coin-owner", bobPub, "-asset", asset, "-asset-amount", "500", "-coin-amount", "10",
		"-coin-timeout", itoa(coinTO), "-asset-timeout", itoa(assetTO))
	assetLeg := htlcAddress(t, n, hash, bobPub, alicePub, assetTO)
	coinLeg := htlcAddress(t, n, hash, alicePub, bobPub, coinTO)
	mustContain(t, plan, "asset leg  "+assetLeg, "swap plan")
	mustContain(t, plan, "coin leg   "+coinLeg, "swap plan")

	// Funding. The asset leg also needs coin of its own: fees are paid in coin.
	spv := func(who string, args ...string) string {
		base := []string{"spv", "-api", n.apiAddr, "wallet", "-f", who + "-spv.json", "-key", who + ".json"}
		return n.cli(append(base, args...)...)
	}
	spv("alice", "-asset", asset, "send", assetLeg, "500")
	n.generate(1)
	spv("alice", "send", assetLeg, "1")
	n.generate(1)
	spv("bob", "send", coinLeg, "11")
	n.generate(1)
	if got := n.account(assetLeg).Assets[asset]; got != 500 {
		t.Fatalf("asset leg holds %d of the asset, want 500", got)
	}
	if bal := n.balance(coinLeg); bal != 11*Coin {
		t.Fatalf("coin leg holds %d, want %d", bal, 11*Coin)
	}

	// Alice claims the coin, revealing the preimage on-chain.
	aliceBefore := n.balance(alice)
	claim := n.cli("htlc", "claim", "-api", n.apiAddr, "-wallet", "alice.json",
		"-hash", hash, "-sender", bobPub, "-timeout", itoa(coinTO),
		"-preimage", pre, "-to", alice, "-fee", itoa(testFee))
	mustContain(t, claim, "submitted claim", "alice claims the coin leg")
	n.generate(1)
	if got := n.balance(alice) - aliceBefore; got != 11*Coin-testFee {
		t.Fatalf("alice gained %d from the coin leg, want %d", got, 11*Coin-testFee)
	}

	// Bob learns the preimage from the chain: the claim that swept the coin leg
	// carries it. Find that transaction in the coin leg's history and read it.
	revealed := revealedPreimage(t, n, coinLeg)
	if revealed != pre {
		t.Fatalf("the preimage read off the chain is %q, want %q", revealed, pre)
	}

	claimAsset := n.cli("htlc", "claim", "-api", n.apiAddr, "-wallet", "bob.json",
		"-hash", hash, "-sender", alicePub, "-timeout", itoa(assetTO),
		"-preimage", revealed, "-asset", asset, "-to", bob, "-fee", itoa(testFee))
	mustContain(t, claimAsset, "submitted claim", "bob claims the asset leg")
	n.generate(1)
	if got := n.account(bob).Assets[asset]; got != 500 {
		t.Fatalf("bob holds %d of the asset after the swap, want 500", got)
	}
	if got := n.account(alice).Assets[asset]; got != 0 {
		t.Fatalf("alice still holds %d of the asset after trading it away", got)
	}
}

// revealedPreimage scans the blocks for the transaction spending from contract
// and returns the preimage its HTLC claim carries. Any observer can do this,
// which is the whole reason the swap needs no trust.
func revealedPreimage(t *testing.T, n *node, contract string) string {
	t.Helper()
	for h := n.height(); h > 0; h-- {
		var blk struct {
			Transactions []map[string]any `json:"transactions"`
		}
		n.getJSON("/block/"+itoa(h), &blk)
		for _, tx := range blk.Transactions {
			if tx["from"] != contract {
				continue
			}
			if _, isHTLC := tx["htlc"].(map[string]any); !isHTLC {
				continue
			}
			if p, _ := tx["preimage"].(string); p != "" {
				return p
			}
			t.Fatalf("the spend from %s carries no preimage: %v", contract, tx)
		}
	}
	t.Fatalf("no transaction spending from %s was found on chain", contract)
	return ""
}

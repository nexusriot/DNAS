//go:build e2e

package e2e

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A fast-synced node used to be thrown away: fastsync verified a snapshot,
// validated the blocks above it, printed the balances, and kept none of it.
// With -db it writes the store, and a node started on that store is a node.
func TestFastSyncPersistsAStoreANodeCanRunOn(t *testing.T) {
	a := startNode(t, nodeOpts{name: "fs-a"})
	miner := fundNode(t, a)
	a.generate(5) // tip 10: past coinbase maturity, so there is a snapshot to take

	bDir := filepath.Join(t.TempDir(), "fs-b")
	if err := os.MkdirAll(bDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(bDir, "chain.db")
	out := runCLI(t, bDir, "fastsync", "-api", a.apiAddr, "-db", store)
	mustContain(t, out, "✓ snapshot at height", "fastsync verified a snapshot")
	mustContain(t, out, "✓ persisted to", "fastsync wrote the store")

	// A second run into the same store is refused rather than merged.
	again := runCLI(t, bDir, "fastsync", "-api", a.apiAddr, "-db", store)
	mustContain(t, again, "already holds a chain", "fastsync into an occupied store")

	// A node started on that store comes up on the fast-synced chain...
	b := startNode(t, nodeOpts{name: "fs-b", dir: bDir, peers: []string{a.p2pAddr}})
	if b.height() != a.height() || b.tip() != a.tip() {
		t.Fatalf("node on the persisted store is at %d/%s, want %d/%s", b.height(), b.tip(), a.height(), a.tip())
	}
	if got, want := b.balance(miner), a.balance(miner); got != want {
		t.Fatalf("balance %d on the fast-synced node, want %d", got, want)
	}
	var info struct {
		BodyHeight uint64 `json:"body_height"`
		Pruned     bool   `json:"pruned"`
	}
	b.getJSON("/info", &info)
	if info.BodyHeight <= 1 {
		t.Fatalf("body_height = %d: a fast-synced store has no bodies below its snapshot", info.BodyHeight)
	}

	// ...follows the network from there...
	a.generate(3)
	waitFor(t, syncTimeout, "the fast-synced node to follow new blocks", func() bool {
		return b.height() == a.height() && b.tip() == a.tip()
	})

	// ...and keeps what it learned across a restart.
	wantTip := b.tip()
	b.stop()
	b = startNode(t, nodeOpts{name: "fs-b", dir: bDir})
	if b.tip() != wantTip {
		t.Fatalf("tip %s after restart, want %s", b.tip(), wantTip)
	}
}

// -offload keeps recent bodies in memory and the rest in the block log. What
// must not change is what the node can SERVE: a body, an inclusion proof and a
// transaction lookup deep below the window, before and after a restart (which
// replays the log through the streaming open).
func TestOffloadedNodeServesColdBodiesAcrossARestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "offload")
	const window = "132" // core.MinPruneKeep, the smallest window the node accepts
	n := startNode(t, nodeOpts{name: "offload", dir: dir, extra: []string{"-offload", window}})
	fundNode(t, n)
	bob := newWallet(t, dir, "bob.json")
	hash := n.send(bob, 3*Coin, testFee)
	n.generate(1) // the payment confirms at height 6
	for i := 0; i < 4; i++ {
		n.generate(40) // push it well below the window
	}

	var info struct {
		Offload struct {
			Keep   uint64 `json:"keep"`
			ColdTo uint64 `json:"cold_to"`
		} `json:"offload"`
		BodyHeight uint64 `json:"body_height"`
	}
	n.getJSON("/info", &info)
	if info.Offload.Keep != 132 || info.Offload.ColdTo < 20 {
		t.Fatalf("offload = %+v: expected a 132-block window with a cold region", info.Offload)
	}
	if info.BodyHeight != 1 {
		t.Fatalf("body_height = %d, want 1: cold bodies are still available", info.BodyHeight)
	}

	status, block6 := n.get("/block/6")
	// A block body carries its transactions in full and no txid field, so the
	// payment is recognised by its recipient.
	if status != 200 || !strings.Contains(block6, bob) {
		t.Fatalf("a cold block did not come back whole: %d %.200s", status, block6)
	}
	assertColdProof := func(n *node) {
		t.Helper()
		var proof struct {
			Found bool `json:"found"`
		}
		code, body := n.get("/proof/" + hash)
		if code != 200 || json.Unmarshal([]byte(body), &proof) != nil || !proof.Found {
			t.Fatalf("inclusion proof for a cold transaction: %d %.200s", code, body)
		}
		var tx struct {
			Status string `json:"status"`
		}
		n.getJSON("/tx/"+hash, &tx)
		if tx.Status != "confirmed" {
			t.Fatalf("cold transaction reported %q", tx.Status)
		}
	}
	assertColdProof(n)

	_, metrics := n.get("/metrics")
	if !strings.Contains(metrics, "dnas_cold_reads_total") || strings.Contains(metrics, "dnas_cold_reads_total 0\n") {
		t.Fatalf("cold reads were not counted:\n%s", grepLines(metrics, "dnas_cold"))
	}

	wantHeight, wantTip, wantBob := n.height(), n.tip(), n.balance(bob)
	n.stop()

	r := startNode(t, nodeOpts{name: "offload", dir: dir, extra: []string{"-offload", window}})
	if r.height() != wantHeight || r.tip() != wantTip || r.balance(bob) != wantBob {
		t.Fatalf("restart on the same log: %d/%s bob=%d, want %d/%s bob=%d",
			r.height(), r.tip(), r.balance(bob), wantHeight, wantTip, wantBob)
	}
	if status, again := r.get("/block/6"); status != 200 || again != block6 {
		t.Fatalf("block 6 changed across the restart (status %d)", status)
	}
	assertColdProof(r)
	r.generate(2) // and it still extends and persists
	if r.height() != wantHeight+2 {
		t.Fatalf("height %d after mining on the reopened node", r.height())
	}

	// The flags are exclusive, and say why.
	bad := r.cliAllowFail("node", "-regtest", "-db", filepath.Join(dir, "x.db"), "-offload", "132", "-prune", "132")
	if bad.err == nil || !strings.Contains(bad.out, "exclusive") {
		t.Fatalf("-offload with -prune was not refused (err %v):\n%s", bad.err, bad.out)
	}
}

// A fork longer than one download batch (256 blocks) is resolved by ranges, and
// the node that loses it ends on the winner's tip. Nothing asks a peer for its
// whole chain any more, so this is the path every long reorg takes.
func TestLongForkIsResolvedByRanges(t *testing.T) {
	a := startNode(t, nodeOpts{name: "long-a"})
	fundNode(t, a)

	b := startNode(t, nodeOpts{name: "long-b", peers: []string{a.p2pAddr}})
	waitFor(t, syncTimeout, "b to copy a's prefix", func() bool {
		return b.height() == a.height() && b.tip() == a.tip()
	})
	bDir := b.dir
	b.stop()
	b.forgetPeers()

	a.generate(5) // a's own short branch
	b = startNode(t, nodeOpts{name: "long-b", dir: bDir})
	b.generate(300) // b's branch: well past one 256-block batch
	if b.height() <= a.height() {
		t.Fatalf("b (%d) must outweigh a (%d)", b.height(), a.height())
	}
	heavy := b.tip()

	b.stop()
	b = startNode(t, nodeOpts{name: "long-b", dir: bDir, peers: []string{a.p2pAddr}})
	waitFor(t, 3*syncTimeout, "a to reorg onto a 300-block branch by ranges", func() bool {
		return a.tip() == heavy
	})
	if a.height() != b.height() {
		t.Fatalf("heights differ after the reorg: a=%d b=%d", a.height(), b.height())
	}
	var rs struct {
		Refused uint64 `json:"refused"`
	}
	a.getJSON("/reorgs", &rs)
	if rs.Refused != 0 {
		t.Fatalf("the reorg was counted as refused (%d)", rs.Refused)
	}
}

func grepLines(s, sub string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

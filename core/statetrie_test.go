package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"sync/atomic"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

// The incremental committer and the whole-ledger rebuild must agree on every
// root, always. If they ever disagree, a node that mined a block would reject
// its own block — and two nodes running different cache states would split the
// chain. This is the property the whole optimisation rests on.
func TestIncrementalRootMatchesFullRebuild(t *testing.T) {
	bc := NewBlockchain()
	miner, _ := wallet.New()
	alice, _ := wallet.New()
	bob, _ := wallet.New()

	mustAdd(t, bc, mineOn(t, bc, miner.Address(), nil))
	matureCoinbase(t, bc)

	nonce := uint64(0)
	for round := 0; round < 6; round++ {
		txs := []Transaction{
			signedTx(t, miner, alice.Address(), 5*Coin, testFee, nonce),
			signedTx(t, miner, bob.Address(), 3*Coin, testFee, nonce+1),
		}
		nonce += 2
		mustAdd(t, bc, mineOn(t, bc, miner.Address(), txs))

		// AddBlock accepted the block, which means the INCREMENTAL root matched
		// the one the miner committed. Check that root is also what a rebuild
		// over the whole account set produces.
		want := stateRoot(bc.state)
		if got := bc.Tip().StateRoot; got != want {
			t.Fatalf("round %d: committed root %s, full rebuild %s", round, short12(got), short12(want))
		}
	}
}

// A reorg positions the committer at a historical root. Rolling back and
// replaying a different suffix must land on the same root a rebuild gives.
func TestIncrementalRootSurvivesReorg(t *testing.T) {
	bc := NewBlockchain()
	miner, _ := wallet.New()
	alice, _ := wallet.New()

	mustAdd(t, bc, mineOn(t, bc, miner.Address(), nil))
	matureCoinbase(t, bc)
	forkTip := bc.Tip()
	forkHeight := int(forkTip.Index)

	// Branch X: one block, extending the live chain.
	mustAdd(t, bc, mineOn(t, bc, miner.Address(), []Transaction{
		signedTx(t, miner, alice.Address(), 7*Coin, testFee, 0),
	}))
	rootX := bc.Tip().StateRoot

	// Branch Y: two blocks from the same fork point, so it carries more work and
	// replaces X. Built on a separate chain that replayed the identical prefix.
	alt := NewBlockchain()
	for i := 1; i <= forkHeight; i++ {
		mustAdd(t, alt, bc.blocks[i])
	}
	var suffix []Block
	for i := 0; i < 2; i++ {
		b := mineOn(t, alt, miner.Address(), nil)
		mustAdd(t, alt, b)
		suffix = append(suffix, b)
	}

	replaced, _, err := bc.ReorgFrom(uint64(forkHeight), suffix)
	if err != nil {
		t.Fatalf("reorg: %v", err)
	}
	if !replaced {
		t.Fatal("heavier branch did not replace the tip")
	}
	if bc.Tip().StateRoot == rootX {
		t.Fatal("reorg left the old branch's state root")
	}
	if got, want := bc.Tip().StateRoot, stateRoot(bc.state); got != want {
		t.Fatalf("after reorg: committed root %s, full rebuild %s", short12(got), short12(want))
	}
}

// The node store is a cache, so eviction must cost speed and nothing else. A
// store with room for almost nothing forces the fallback on essentially every
// block; the chain must still build and commit the same roots.
func TestIncrementalRootCorrectUnderCacheEviction(t *testing.T) {
	bc := NewBlockchain()
	bc.nodes = NewBoundedNodeStore(1) // one node: every lookup past the root misses
	miner, _ := wallet.New()
	alice, _ := wallet.New()

	mustAdd(t, bc, mineOn(t, bc, miner.Address(), nil))
	matureCoinbase(t, bc)
	for i := 0; i < 3; i++ {
		mustAdd(t, bc, mineOn(t, bc, miner.Address(), []Transaction{
			signedTx(t, miner, alice.Address(), 2*Coin, testFee, uint64(i)),
		}))
	}
	if got, want := bc.Tip().StateRoot, stateRoot(bc.state); got != want {
		t.Fatalf("with a 1-node cache: committed %s, rebuild %s", short12(got), short12(want))
	}
}

// An account that is emptied is DELETED from the state map, which in the trie
// is an Update to the empty value. Getting that wrong leaves a stale leaf and a
// root that no honest node reproduces.
func TestCommitterDeletesEmptiedAccounts(t *testing.T) {
	store := NewBoundedNodeStore(0)
	state := map[string]Account{
		"dnasaaa": {Balance: 10},
		"dnasbbb": {Balance: 20},
	}
	sc := &stateCommitter{store: store, root: stateRootInto(store, memStateOf(state))}

	delete(state, "dnasbbb")
	undo := []undoEntry{{addr: "dnasbbb", prev: Account{Balance: 20}, existed: true}}
	got := sc.rootAfter(memStateOf(state), undo)

	if want := stateRoot(memStateOf(state)); got != want {
		t.Fatalf("after deletion: incremental %s, rebuild %s", short12(got), short12(want))
	}
}

// touchedAddrs feeds the committer. A repeated address (a sender that is also
// the fee payer, say) must be updated once, and the order must be stable.
func TestTouchedAddrsDedupesAndSorts(t *testing.T) {
	undo := []undoEntry{{addr: "dnasc"}, {addr: "dnasa"}, {addr: "dnasc"}, {addr: "dnasb"}}
	got := touchedAddrs(undo)
	want := []string{"dnasa", "dnasb", "dnasc"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// A proof must verify against the tip's committed root whether it came from the
// retained trie or from the fallback rebuild — the two paths answer the same
// question and a client cannot tell which one served it.
func TestProveAccountVerifiesFromCacheAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cache int
	}{
		{"warm cache", DefaultTrieCacheNodes},
		{"evicted cache", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bc := NewBlockchain()
			miner, _ := wallet.New()
			mustAdd(t, bc, mineOn(t, bc, miner.Address(), nil))
			bc.nodes = NewBoundedNodeStore(tc.cache)

			proof, found := bc.ProveAccount(miner.Address())
			if !found {
				t.Fatal("miner should hold its coinbase")
			}
			valid, present := VerifyAccountProof(proof, bc.Tip().StateRoot)
			if !valid || !present {
				t.Fatalf("valid=%v present=%v, want both true", valid, present)
			}

			absent, found := bc.ProveAccount("dnasnobodyatall")
			if found {
				t.Fatal("unknown address reported as found")
			}
			valid, present = VerifyAccountProof(absent, bc.Tip().StateRoot)
			if !valid || present {
				t.Fatalf("absence proof: valid=%v present=%v, want true/false", valid, present)
			}
		})
	}
}

func TestBoundedNodeStoreEvictsLeastRecentlyUsed(t *testing.T) {
	s := NewBoundedNodeStore(2).(*boundedNodeStore)
	s.PutNode("a", []byte("A"))
	s.PutNode("b", []byte("B"))
	if _, ok := s.GetNode("a"); !ok { // makes "b" the least recently used
		t.Fatal("a should still be present")
	}
	s.PutNode("c", []byte("C"))
	if _, ok := s.GetNode("b"); ok {
		t.Fatal("b should have been evicted")
	}
	if _, ok := s.GetNode("a"); !ok {
		t.Fatal("a was used more recently than b and should survive")
	}
	if s.Len() != 2 {
		t.Fatalf("store holds %d nodes, want 2", s.Len())
	}
}

// The point of the exercise: committing a block must cost the accounts it
// touched, not the size of the ledger. This asserts the shape of the curve
// rather than a wall-clock number, so it does not go flaky on a loaded machine.
func TestCommitCostIsIndependentOfLedgerSize(t *testing.T) {
	measure := func(accounts int) int {
		store := NewBoundedNodeStore(0).(*boundedNodeStore)
		state := make(map[string]Account, accounts)
		for i := 0; i < accounts; i++ {
			state[fmt.Sprintf("dnas%040x", i)] = Account{Balance: uint64(i)}
		}
		sc := &stateCommitter{store: store, root: stateRootInto(store, memStateOf(state))}
		before := store.Len()

		addr := fmt.Sprintf("dnas%040x", 0)
		acc := state[addr]
		acc.Balance += 1
		state[addr] = acc
		sc.rootAfter(memStateOf(state), []undoEntry{{addr: addr, prev: Account{}, existed: true}})
		return store.Len() - before // nodes written by the one-account update
	}

	small, large := measure(64), measure(4096)
	// Depth grows logarithmically, so a 64x bigger ledger costs a handful more
	// nodes — not 64x more. Anything near proportional means the rebuild ran.
	if large > small*3 {
		t.Fatalf("one-account update wrote %d nodes at 4096 accounts vs %d at 64: cost is tracking ledger size", large, small)
	}
}

// A proof is untrusted input: an oversized sibling list must be refused, not
// index past the end of the key.
func TestVerifyTrieProofRejectsOversizedProofWithoutPanicking(t *testing.T) {
	sibs := make([]string, trieKeyBits+44)
	for i := range sibs {
		sibs[i] = emptyNodeHash
	}
	key := hexSum("dnasanything")
	for _, p := range []TrieProof{
		{Key: key, Siblings: sibs},
		{Key: key, Found: true, Value: "00", Siblings: sibs},
		{Key: key, OtherKey: hexSum("dnasother"), OtherValue: "00", Siblings: sibs},
	} {
		if valid, _ := VerifyTrieProof(p, emptyNodeHash); valid {
			t.Fatal("an oversized proof verified")
		}
	}
}

func hexSum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// Past its cap the store drops what a commit retired before anything live, in
// the order it was retired; a node written again is live again.
func TestBoundedNodeStoreEvictsRetiredFirst(t *testing.T) {
	s := NewBoundedNodeStore(3).(*boundedNodeStore)
	// Presence without GetNode, which would count as a use and reorder the LRU.
	has := func(h string) bool { _, ok := s.nodes[h]; return ok }
	s.PutNode("live", []byte("L"))
	s.PutNode("old1", []byte("1"))
	s.PutNode("old2", []byte("2"))
	s.Retire([]string{"old1", "old2", "never-stored"})
	s.GetNode("old1") // a read does not make a retired node live
	s.GetNode("old2")

	s.PutNode("new1", []byte("N")) // over the cap: old1, retired first, goes
	if has("old1") {
		t.Fatal("old1 was retired first and should have been evicted")
	}
	if !has("live") {
		t.Fatal("the least recently used node was evicted while retired ones remained")
	}

	s.PutNode("old2", []byte("2")) // written again: live
	s.PutNode("new2", []byte("N")) // nothing retired left: plain LRU, so "live" goes
	if !has("old2") {
		t.Fatal("a node written again after retirement was still treated as retired")
	}
	if has("live") {
		t.Fatal("with nothing retired, the least recently used node should go")
	}
	if s.Len() != 3 || s.retired.Len() != 0 || len(s.retiredAt) != 0 {
		t.Fatalf("len=%d retired=%d/%d, want 3 and an empty retired set", s.Len(), s.retired.Len(), len(s.retiredAt))
	}
}

// The regression: with LRU eviction, the old path versions every block writes
// looked recently used and the live nodes deep in the ledger looked stale, so
// a cache far larger than the live trie still evicted it, and a large share of
// blocks paid for a whole-ledger rebuild (39% at 10k accounts, 20 touched per
// block, with the default cap). Here the cache is a few times the live trie and
// far smaller than the history the blocks write; no commit may fall back, and
// every root must still be right.
func TestLiveTrieStaysCachedUnderChurn(t *testing.T) {
	const accounts, blocks, perBlock = 2000, 400, 10
	rng := rand.New(rand.NewSource(7))
	state := make(map[string]Account, accounts)
	addr := func(i int) string { return fmt.Sprintf("dnas%040x", i) }
	for i := 0; i < accounts; i++ {
		state[addr(i)] = Account{Balance: uint64(i)}
	}
	store := NewBoundedNodeStore(4 * 2 * accounts) // live trie is ~2 nodes per account
	var rebuilds atomic.Uint64
	c := &stateCommitter{store: store, root: stateRootInto(store, memStateOf(state)), rebuilds: &rebuilds}

	next := accounts
	for b := 0; b < blocks; b++ {
		undo := make([]undoEntry, 0, perBlock)
		for j := 0; j < perBlock; j++ {
			a := addr(rng.Intn(next))
			if j%2 == 0 {
				a = addr(next)
				next++
			}
			acc := state[a]
			acc.Balance++
			state[a] = acc
			undo = append(undo, undoEntry{addr: a})
		}
		got := c.rootAfter(memStateOf(state), undo)
		if b%50 == 49 {
			if want := stateRoot(memStateOf(state)); got != want {
				t.Fatalf("block %d: root %s, want %s", b, short12(got), short12(want))
			}
		}
	}
	if n := rebuilds.Load(); n != 0 {
		t.Fatalf("%d of %d commits fell back to a whole-ledger rebuild; the live trie was evicted", n, blocks)
	}
	if s := store.(*boundedNodeStore); s.Len() > s.max {
		t.Fatalf("store holds %d nodes, over its cap %d", s.Len(), s.max)
	}
}

// A delete can read a node and keep it unchanged (a neighbour's leaf, the child
// collapse folds up), so a commit that deletes must retire nothing: retiring a
// live node would cost the next block that reaches it a full rebuild.
func TestCommitThatDeletesRetiresNothing(t *testing.T) {
	state := map[string]Account{}
	for i := 0; i < 64; i++ {
		state[fmt.Sprintf("dnas%040x", i)] = Account{Balance: uint64(i + 1)}
	}
	store := NewBoundedNodeStore(1 << 16).(*boundedNodeStore)
	c := &stateCommitter{store: store, root: stateRootInto(store, memStateOf(state))}

	gone, kept := fmt.Sprintf("dnas%040x", 3), fmt.Sprintf("dnas%040x", 4)
	delete(state, gone)
	acc := state[kept]
	acc.Balance++
	state[kept] = acc
	got := c.rootAfter(memStateOf(state), []undoEntry{{addr: gone, existed: true}, {addr: kept, existed: true}})
	if want := stateRoot(memStateOf(state)); got != want {
		t.Fatalf("root %s, want %s", short12(got), short12(want))
	}
	if n := store.retired.Len(); n != 0 {
		t.Fatalf("a commit with a delete retired %d nodes, want none", n)
	}

	// An ordinary update afterwards retires again.
	acc.Balance++
	state[kept] = acc
	c.rootAfter(memStateOf(state), []undoEntry{{addr: kept, existed: true}})
	if store.retired.Len() == 0 {
		t.Fatal("an update without deletes retired nothing")
	}
}

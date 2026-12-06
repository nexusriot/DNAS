package core

import (
	"container/list"
	"sort"
	"sync"
	"sync/atomic"
)

// Incremental state commitment.
//
// The trie made absence provable (trie.go). It did not make the root cheap: a
// root was still built by inserting EVERY account into a throwaway store, so
// the cost of committing a block grew with the size of the ledger rather than
// with the size of the block. Measured on this machine, a 100k-account ledger
// cost 2.25s per root — paid once per block validated, once per block mined,
// and once per /stateproof served, which made an unauthenticated read endpoint
// the most expensive thing a node does.
//
// A content-addressed trie does not need any of that. A node is written once
// and named by its own hash, so an update rewrites only the path from the
// changed leaf to the root — O(depth) nodes — and every root that ever existed
// stays readable from the same store. The undo log already records exactly
// which accounts a block touched, so the set of keys to update is in hand
// before the root is asked for.
//
// Two properties make this safe to bolt onto the existing path:
//
//   - The account map remains the authoritative state. The trie is a
//     commitment over it, never the source of it. (Reading state THROUGH the
//     trie, and so letting it outgrow memory, is the separate ROADMAP §1 item.)
//   - The node store is a CACHE. Nodes are immutable and content-addressed, so
//     a store that has been evicted, or that has never been populated at all
//     (a freshly loaded chain), can only cause a miss — never a wrong answer. A
//     miss falls back to the full rebuild, which repopulates the store on its
//     way through. Correctness does not depend on the cache being warm; only
//     speed does.

// stateCommitter computes state roots incrementally against a shared node
// store. The zero value is not usable; see Blockchain.committerAt.
type stateCommitter struct {
	store NodeStore
	root  string
	// rebuilds, when set, counts the times a commit missed the cache and fell
	// back to the whole-ledger rebuild (Blockchain.TrieRebuilds).
	rebuilds *atomic.Uint64
}

// rootAfter returns the state root for `state` given that `undo` lists every
// account the block changed. It updates only those keys.
//
// On any store miss it falls back to building the trie from the whole account
// set, which is the old behaviour and always correct — the fallback is what
// lets the store be a bounded cache rather than a second source of truth.
func (c *stateCommitter) rootAfter(state StateDB, undo []undoEntry) string {
	touched := touchedAddrs(undo)
	// A store that can be told which nodes went stale gets told: see
	// nodeRetirer. Any other store is used as is.
	store := c.store
	var rec *recordingStore
	if r, ok := c.store.(nodeRetirer); ok && r.Evicts() {
		rec = &recordingStore{inner: c.store, lastRead: make(map[string]bool, len(touched)*32)}
		store = rec
	}
	t := NewTrie(store, c.root)
	deleted := false
	for _, addr := range touched {
		value := ""
		if acc, ok := state.Lookup(addr); ok {
			value = stateLeaf(addr, acc)
		} else {
			deleted = true
		}
		if _, err := t.Update(trieKeyFor(addr), value); err != nil {
			// A missing node (an evicted or never-populated cache) is the only
			// reachable error here; a key collision would be a sha256 collision.
			// Either way the whole-set rebuild is authoritative.
			//
			// The cursor MUST move to the rebuilt root, not stay where the
			// failed incremental attempt left it. A committer is reused across
			// a whole suffix (reorgLocked, and so whole-chain sync via
			// ReplaceChain), so a cursor left behind would have the NEXT block
			// apply its changes to the state of the block before last — a root
			// that is simply wrong, which rejects a valid chain and diverges
			// the node. The fallback is allowed to be slow; it is not allowed
			// to lose the position.
			if c.rebuilds != nil {
				c.rebuilds.Add(1)
			}
			c.root = stateRootInto(c.store, state)
			return c.root
		}
	}
	if rec != nil && !deleted {
		rec.retire()
	}
	c.root = t.Root()
	return c.root
}

// nodeRetirer is a node store that can be told which nodes a commit made
// obsolete, so it can drop those before anything still in use.
type nodeRetirer interface {
	Retire(hashes []string)
	// Evicts reports whether the store ever drops nodes. One that does not
	// (unbounded) gains nothing from being told, so the commit skips the work.
	Evicts() bool
}

// recordingStore notes, for every node an incremental update touched, whether
// the last thing done to it was a read or a write, so that afterwards the ones
// the new root no longer uses can be retired.
//
// That is the information an LRU cache lacks. Without it, the old versions
// written by recent blocks count as recently used, while the live nodes deep in
// a large ledger, which no recent block happened to read, count as stale, so
// they were evicted first. The next block that reached one missed and paid for
// a full rebuild. Measured with the default 250k-node cache, a 10k-account
// ledger touching 20 accounts per block fell back on 39% of blocks.
//
// An insert loads a node only to replace it: every node on the path is
// rewritten under a new hash. So a node whose LAST access in the commit was a
// read has been replaced, which covers both kinds of stale node: the old
// versions of the path nodes, and the intermediate versions a block writes when
// several of its accounts share path nodes (the second update reads, and
// replaces, what the first wrote near the root). Everything the new root uses
// was written last, including a leaf a split pushed down, which is saved again
// under the same hash, and a path rewritten with an unchanged value.
//
// Deletes break that rule: a delete can read a node and keep it as it is (a
// different key's leaf at the slot, the child collapse folds upward). A commit
// that deletes retires nothing; its stale nodes age out by LRU as before.
type recordingStore struct {
	inner    NodeStore
	lastRead map[string]bool // hash -> the last access was a read
}

func (r *recordingStore) GetNode(hash string) ([]byte, bool) {
	data, ok := r.inner.GetNode(hash)
	if ok {
		r.lastRead[hash] = true
	}
	return data, ok
}

func (r *recordingStore) PutNode(hash string, data []byte) error {
	r.lastRead[hash] = false
	return r.inner.PutNode(hash, data)
}

// retire hands the store the nodes this commit replaced.
func (r *recordingStore) retire() {
	stale := make([]string, 0, len(r.lastRead)/2)
	for h, read := range r.lastRead {
		if read {
			stale = append(stale, h)
		}
	}
	if len(stale) == 0 {
		return
	}
	sort.Strings(stale) // deterministic eviction order
	r.inner.(nodeRetirer).Retire(stale)
}

// commitCtx carries the incremental commitments a block's validation needs:
// the account trie's position, and the history accumulator over the block
// hashes below it. Both are maintained as the chain advances rather than
// rebuilt per block, which is the difference between a cost that tracks the
// block and one that tracks the chain.
//
// A nil commitCtx — or a nil field within one — means "no incremental state
// available": the caller gets the from-scratch computation, which is always
// correct and is what the tests and any chainless caller run on.
type commitCtx struct {
	state   *stateCommitter
	history *MMR
}

// commitStateRoot is the root of `state` after a block whose changes `undo`
// records.
func commitStateRoot(cc *commitCtx, state StateDB, undo []undoEntry) string {
	if cc == nil || cc.state == nil {
		return stateRoot(state)
	}
	return cc.state.rootAfter(state, undo)
}

// expectedHistoryRoot is the MMR root a block at this position must commit,
// or "" when the accumulator is unavailable and the check must be skipped.
func (cc *commitCtx) expectedHistoryRoot() string {
	if cc == nil || cc.history == nil {
		return ""
	}
	return cc.history.Root()
}

// advance moves the context onto a block that has just validated, so the next
// block in a suffix is checked against the right position. The state
// committer advanced itself when it produced the root; only the append-only
// accumulator is left.
func (cc *commitCtx) advance(block Block) {
	if cc == nil || cc.history == nil {
		return
	}
	if inHistory(block.Index) {
		cc.history.Append(block.Hash)
	}
}

// inHistory reports whether the block at this height is one the accumulator
// covers. There are two ways to arrive at the range — appending block by block
// as the chain extends (advance), and rebuilding it to a fork point
// (historyUpTo) — plus a third that enumerates its leaves to build a proof
// (ProveAncestry). All three MUST agree on the membership rule, so there is one
// predicate rather than three copies of the condition.
//
// Genesis is never in it. It is the chain's axiom rather than a block anyone
// connects: advance only ever runs for a block being applied, so the
// incremental range cannot contain genesis however the schedule is set. A
// rebuild that included it would disagree with forward extension — and did,
// for any chain activating the accumulator at height 0, which made every reorg
// fail with "wrong history root" and so made the chain unable to reorg at all.
func inHistory(height uint64) bool {
	return height > 0 && IsUpgradeActive(UpgradeHistoryRoot, height)
}

// touchedAddrs is the deduplicated set of accounts a block's undo log mentions,
// in a deterministic order. The order does not affect the root (the trie is
// canonical) but it keeps the nodes written to the store reproducible.
func touchedAddrs(undo []undoEntry) []string {
	seen := make(map[string]struct{}, len(undo))
	out := make([]string, 0, len(undo))
	for _, u := range undo {
		if _, ok := seen[u.addr]; ok {
			continue
		}
		seen[u.addr] = struct{}{}
		out = append(out, u.addr)
	}
	sort.Strings(out)
	return out
}

// commitCtxAt returns the commitment context for building on the block at
// index `at`: the account trie positioned at that block's committed state
// root, and a private copy of the history accumulator as of that block.
//
// Any root the chain has ever committed is valid for the trie, which is what
// makes a reorg cost nothing there: rolling back to the fork point is just
// naming its root. The accumulator is append-only and so cannot be rewound the
// same way — a fork point below the tip gets a rebuild (see historyUpTo).
//
// Callers hold bc.mu.
func (bc *Blockchain) commitCtxAt(at int) *commitCtx {
	return &commitCtx{
		state:   &stateCommitter{store: bc.nodes, root: bc.blocks[at].StateRoot, rebuilds: &bc.trieRebuilds},
		history: bc.historyUpTo(at),
	}
}

// historyUpTo returns an accumulator over the block hashes at and below index
// `at`. At the tip that is the maintained range (cloned, so a speculative
// append cannot disturb it); below it the range is rebuilt, which only happens
// on a reorg and is bounded by the chain's length.
func (bc *Blockchain) historyUpTo(at int) *MMR {
	if at == len(bc.blocks)-1 && bc.history != nil {
		return bc.history.Clone()
	}
	return bc.rebuildHistoryTo(at)
}

// rebuildHistoryTo recomputes the accumulator from the block list, ignoring
// whatever bc.history holds.
//
// It is separate from historyUpTo because that function's fast path — "at the
// tip, the maintained range is already right" — is only true for a chain that
// built the range up block by block. A chain bootstrapped from a SNAPSHOT did
// not: it starts with header-only placeholders and an empty accumulator, and
// asking historyUpTo for the range at its tip handed back a clone of that
// empty one. The node then expected an empty-range root from every block it
// replayed, rejected all of them with "wrong history root", and could neither
// finish opening its own store nor follow the chain.
func (bc *Blockchain) rebuildHistoryTo(at int) *MMR {
	m := &MMR{}
	for i := 0; i <= at; i++ {
		if inHistory(bc.blocks[i].Index) {
			m.Append(bc.blocks[i].Hash)
		}
	}
	return m
}

// boundedNodeStore is a node store with a cap on how many nodes it retains.
// Past the cap it evicts nodes a commit RETIRED first, oldest retirement first
// (see recordingStore), and least-recently-used nodes only when nothing retired
// is left.
//
// The cap exists because the store accumulates every version of every node a
// chain has ever had: without eviction it is a memory leak shaped like a
// history. Eviction is safe precisely because the store is a cache (see the
// file comment) — the cost of evicting a node that is still referenced is one
// full rebuild, not a wrong root. Retired-first keeps that cost rare: the live
// trie stays cached as long as it fits, and the history kept is the most recent
// blocks', which is the part a reorg can reach back through. A ledger whose live
// trie does not fit at all is what -triecache (a disk cache) is for.
type boundedNodeStore struct {
	mu        sync.Mutex
	max       int
	nodes     map[string]*list.Element
	order     *list.List               // front = most recently used
	retired   *list.List               // of hashes; front = retired longest ago
	retiredAt map[string]*list.Element // hash -> its element in retired
}

type storedNode struct {
	hash string
	data []byte
}

// DefaultTrieCacheNodes is how many trie nodes a chain retains by default.
// A node is ~100 bytes, so this is a budget of roughly 25 MB. The live trie
// takes about 2.4 nodes per account, so this holds it for a ledger of up to
// ~100k accounts, with the room left over going to the most recent replaced
// nodes, the history a reorg can reach back through. A bigger ledger wants
// -triecache (see dnas_trie_rebuilds_total).
const DefaultTrieCacheNodes = 250_000

// NewBoundedNodeStore returns a node store retaining at most max nodes
// (max <= 0 means unbounded).
func NewBoundedNodeStore(max int) NodeStore {
	return &boundedNodeStore{
		max: max, nodes: map[string]*list.Element{}, order: list.New(),
		retired: list.New(), retiredAt: map[string]*list.Element{},
	}
}

func (s *boundedNodeStore) GetNode(hash string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	el, ok := s.nodes[hash]
	if !ok {
		return nil, false
	}
	s.order.MoveToFront(el)
	return el.Value.(*storedNode).data, true
}

func (s *boundedNodeStore) PutNode(hash string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.nodes[hash]; ok {
		s.order.MoveToFront(el)
		// Written again, so some trie (a reverted state, a rebuild) uses it:
		// it is live, whatever an earlier commit said.
		if r, ok := s.retiredAt[hash]; ok {
			s.retired.Remove(r)
			delete(s.retiredAt, hash)
		}
		return nil
	}
	s.nodes[hash] = s.order.PushFront(&storedNode{hash: hash, data: append([]byte(nil), data...)})
	if s.max > 0 {
		for s.order.Len() > s.max {
			s.evictOne()
		}
	}
	return nil
}

// evictOne drops the node retired longest ago, or, with none retired, the
// least recently used one. Callers hold s.mu.
func (s *boundedNodeStore) evictOne() {
	for s.retired.Len() > 0 {
		front := s.retired.Front()
		hash := front.Value.(string)
		s.retired.Remove(front)
		delete(s.retiredAt, hash)
		if el, ok := s.nodes[hash]; ok {
			s.order.Remove(el)
			delete(s.nodes, hash)
			return
		}
	}
	back := s.order.Back()
	hash := back.Value.(*storedNode).hash
	s.order.Remove(back)
	delete(s.nodes, hash)
}

// Evicts reports whether the store has a cap (see nodeRetirer).
func (s *boundedNodeStore) Evicts() bool { return s.max > 0 }

// Retire marks nodes a commit made obsolete as the first to go. Unknown hashes
// (already evicted) and nodes already retired are ignored.
func (s *boundedNodeStore) Retire(hashes []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range hashes {
		if _, ok := s.nodes[h]; !ok {
			continue
		}
		if _, ok := s.retiredAt[h]; ok {
			continue
		}
		s.retiredAt[h] = s.retired.PushBack(h)
	}
}

// Len reports how many nodes are retained. Used by the tests and by /metrics.
func (s *boundedNodeStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.order.Len()
}

// TrieRebuilds reports how many block commits since start missed the trie
// cache and rebuilt the state root from the whole ledger. A few after a restart
// or a deep reorg are expected; a count that climbs with every block means the
// live trie no longer fits the cache (see DefaultTrieCacheNodes, -triecache).
func (bc *Blockchain) TrieRebuilds() uint64 { return bc.trieRebuilds.Load() }

// TrieCacheSize reports how many trie nodes the chain currently retains, for
// operators watching the memory the commitment cache is allowed to use.
func (bc *Blockchain) TrieCacheSize() int {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if s, ok := bc.nodes.(*boundedNodeStore); ok {
		return s.Len()
	}
	return 0
}

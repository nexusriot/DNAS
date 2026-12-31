package core

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/nexusriot/DNAS/wallet"
)

// Account is the state tracked per address: a spendable coin balance, a nonce
// (the next expected transaction sequence number, which stops replay), and any
// native asset balances the address holds (asset id -> amount). Assets is
// omitempty, so a coin-only account serializes and hashes exactly as before.
type Account struct {
	Balance uint64            `json:"balance"`
	Nonce   uint64            `json:"nonce"`
	Assets  map[string]uint64 `json:"assets,omitempty"`
	// Owner and Expires are set only on a NAME RECORD — a state entry under the
	// reserved name prefix rather than an address (see name.go). They are
	// omitempty so an ordinary account's JSON, and its state leaf, are
	// byte-identical to before the name service existed.
	Owner   string `json:"owner,omitempty"`
	Expires uint64 `json:"expires,omitempty"`
	// Supply and Fixed are set only on an ASSET SUPPLY RECORD — a state entry
	// under the reserved asset prefix (see assetsupply.go), whose Owner is the
	// asset's issuer. omitempty for the same reason as the name fields: an
	// ordinary account's JSON and state leaf are unchanged by their existence.
	Supply uint64 `json:"supply,omitempty"`
	Fixed  bool   `json:"fixed,omitempty"`
	// CreditHeight is the block that first funded this account after its
	// balance last returned to zero, recorded only once UpgradeCSV is active.
	// A relative HTLC refund and OP_CHECKSEQUENCEVERIFY measure their delay
	// from it. Zero means "not recorded": either the upgrade was not active
	// when the coin arrived, or the account is empty.
	CreditHeight uint64 `json:"credit_height,omitempty"`
	// ConfCommit is the Pedersen commitment to this account's confidential
	// balance. Empty means the account holds no confidential coin. The value
	// itself is not on chain; the holder keeps the opening.
	ConfCommit HexBytes `json:"conf_commit,omitempty"`
}

// Blockchain is a thread-safe chain of blocks plus the account state derived by
// replaying every transaction. All exported methods take the lock, so it is
// safe to share one *Blockchain across the miner, P2P handlers and API.
type Blockchain struct {
	mu     sync.RWMutex
	closed bool // set by Close; the chain refuses further writes
	blocks []Block
	// byHash maps every block hash on the active chain to its height. It is
	// kept in step with blocks on every connect and reorg (and rebuilt by the
	// constructors), so "where is this block?" is one map lookup instead of a
	// walk of the chain — which a getheaders full of junk hashes used to force.
	// Placeholders keep their hash, so pruning does not touch it.
	byHash    map[string]uint64
	state     StateDB
	work      *big.Int      // cumulative proof-of-work of blocks
	undos     [][]undoEntry // undos[i] reverts blocks[i]'s state changes (undos[0] is nil)
	store     *blockStore   // append-only persistence (nil = in-memory only)
	storePath string        // where that store lives, so it can be compacted in place
	// storeCompactedTo is the highest height whose stored record is already
	// header-only. Compaction rewrites the whole file, so it is amortized rather
	// than run on every block (see maybeCompactStoreLocked).
	storeCompactedTo uint64
	// compactionDue is set when pruning has advanced far enough that the log is
	// worth rewriting. It is a FLAG rather than the work itself: the rewrite is
	// O(whole store) and must not run on the block-application path.
	compactionDue   bool
	storeCompactErr error            // last compaction failure, reported via PruneInfo
	storeBytesSaved int64            // bytes reclaimed by compaction so far
	txIndex         map[string]TxLoc // txid -> where it is confirmed (see txindex.go)
	// addrIndex maps an address to every transaction that touched it. Optional
	// (nil = disabled, the default) because its size is unbounded by the chain —
	// see addrindex.go. addrLog is the same index on disk, used when the chain
	// has a store path; the two are not both set.
	addrIndex map[string][]TxLoc
	addrLog   *addrLog
	// assets describes every asset the chain has issued (id -> ticker, issuer,
	// supply). Always on: it is bounded by the number of issuances, and without it
	// an asset balance is an opaque id (see assetindex.go).
	assets map[string]AssetInfo
	burned uint64 // cumulative base fee burned by connected blocks (see supply.go)
	// pruneKeep is how many recent block bodies to keep in memory; 0 keeps all of
	// them (the default). pruned counts the bodies discarded so far. See prune.go.
	pruneKeep uint64
	pruned    uint64
	// filterHeaders is the BIP157-style filter-header chain, cached as blocks
	// connect and covering heights filterBase..tip. It is cached rather than
	// recomputed because it is a running hash over block BODIES: once a body is
	// pruned its filter cannot be rebuilt, and folding over what remains would
	// produce a chain that disagrees with every other node's (see cfilter.go).
	filterHeaders []string
	filterBase    uint64
	// sigCache remembers which transactions have already had their authorization
	// verified, so a payment's signature is not re-checked when the block carrying
	// it arrives (see valcache.go). Shared with the mempool by the node.
	sigCache *ValidationCache
	// nodes retains the account trie's nodes so a state root costs the path to
	// the accounts a block touched rather than a rebuild over the whole ledger.
	// It is a bounded CACHE, never a source of truth — see statetrie.go.
	nodes NodeStore
	// trieRebuilds counts commits that missed nodes and rebuilt the root from
	// the whole ledger (TrieRebuilds).
	trieRebuilds atomic.Uint64
	// history accumulates the hash of every block from UpgradeHistoryRoot's
	// activation height onward, so a header can commit to the whole chain
	// behind it and ancestry becomes provable in O(log n). See mmr.go.
	history *MMR

	// Body offloading (offload.go). offloadKeep is the resident window (0 =
	// off); heights in [1, coldTo) have a header-only entry in blocks while their
	// body stays in the log, and heights in [1, goneBelow) have no body anywhere
	// (a fast-synced or pruned prefix). cold caches decoded cold reads.
	offloadKeep uint64
	coldTo      uint64
	goneBelow   uint64
	cold        *coldCache
	// Disk-state flush outcomes (see maybeFlushState / StateFlushStatus).
	flushOK               uint64
	flushFailures         uint64
	flushConsecutiveFails uint64
	flushLastErr          string

	// undoFloor is the highest height whose undo log has been discarded —
	// by pruning, by offloading, or because the chain was seeded from a
	// snapshot at that height. State cannot be rolled back to anything below it.
	undoFloor uint64
}

// ValidationCache returns the chain's signature-verification cache, so the
// mempool can share it: a transaction verified on admission is then free to
// apply when its block arrives.
func (bc *Blockchain) ValidationCache() *ValidationCache { return bc.sigCache }

// undoEntry records an account's prior value so a block's effect can be
// reversed during a reorg without replaying the chain from genesis.
type undoEntry struct {
	addr    string
	prev    Account
	existed bool
}

// GenesisBlock is fixed and identical on every node of a network; without this,
// two fresh nodes would compute different genesis hashes and never agree on a
// chain. It differs BETWEEN networks (the network id is bound into PrevHash, see
// network.go), so a testnet or regtest chain can never be mistaken for the real
// one — on mainnet the id is empty and the genesis hash is unchanged.
func GenesisBlock() Block {
	b := Block{
		Index:     0,
		Timestamp: GenesisTimestamp,
		PrevHash:  genesisPrevHash(),
		Bits:      GenesisBits,
	}
	b.MerkleRoot = MerkleRoot(b.Transactions)
	b.StateRoot = stateRoot(NewMemState()) // empty state at genesis
	b.BaseFee = InitialBaseFee
	b.Hash = b.ComputeHash()
	return b
}

// NewBlockchain returns a chain containing only the genesis block.
func NewBlockchain() *Blockchain {
	genesis := GenesisBlock()
	bc := &Blockchain{
		filterHeaders: FilterHeaderChain([]BlockFilter{BuildBlockFilter(genesis)}),
		blocks:        []Block{genesis},
		state:         NewMemState(),
		work:          BlockWork(genesis.Bits),
		undos:         [][]undoEntry{nil}, // genesis has no undo (it is never rolled back)
		txIndex:       map[string]TxLoc{}, // genesis carries no transactions
		assets:        map[string]AssetInfo{},
		sigCache:      NewValidationCache(DefaultValidationCacheSize),
		nodes:         NewBoundedNodeStore(DefaultTrieCacheNodes),
		history:       &MMR{},
		byHash:        map[string]uint64{genesis.Hash: 0},
	}
	bc.refreshDeploymentsLocked()
	return bc
}

// buildHashIndex maps each block's hash to its height.
func buildHashIndex(blocks []Block) map[string]uint64 {
	m := make(map[string]uint64, len(blocks))
	for i, b := range blocks {
		m[b.Hash] = uint64(i)
	}
	return m
}

// HeightOf returns the height of the block with this hash on the active chain.
func (bc *Blockchain) HeightOf(hash string) (uint64, bool) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	h, ok := bc.byHash[hash]
	return h, ok
}

func (bc *Blockchain) Tip() Block {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.blocks[len(bc.blocks)-1]
}

func (bc *Blockchain) Height() uint64 {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.blocks[len(bc.blocks)-1].Index
}

func (bc *Blockchain) Len() int {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return len(bc.blocks)
}

// Blocks returns a copy of the full chain, safe to hand to callers. On a node
// that offloads bodies this reads every cold body back from the log, so the
// result is the whole chain in memory — which is what the caller asked for, and
// is not something to call on a hot path.
func (bc *Blockchain) Blocks() []Block {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	out := make([]Block, len(bc.blocks))
	for i := range bc.blocks {
		out[i] = bc.bodyLocked(uint64(i))
	}
	return out
}

func (bc *Blockchain) Account(addr string) Account {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.state.Get(addr)
}

// StateReadError is the first disk-ledger read that failed, or nil. A node
// whose account file cannot be read must not answer as if accounts were empty.
func (bc *Blockchain) StateReadError() error {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return stateReadError(bc.state)
}

func (bc *Blockchain) Balance(addr string) uint64 { return bc.Account(addr).Balance }

// SpendableBalance is the balance minus any immature coinbase that cannot yet be
// spent in the next block.
func (bc *Blockchain) SpendableBalance(addr string) uint64 {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.spendableLocked(addr)
}

// spendableLocked is SpendableBalance for a caller already holding bc.mu.
func (bc *Blockchain) spendableLocked(addr string) uint64 {
	bal := bc.state.Get(addr).Balance
	imm := immatureCoinbase(bc.blocks, uint64(len(bc.blocks)), addr)
	if imm >= bal {
		return 0
	}
	return bal - imm
}

// Work returns the chain's cumulative proof-of-work.
func (bc *Blockchain) Work() *big.Int {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return new(big.Int).Set(bc.work)
}

// NextBits is the compact proof-of-work target the next mined block must satisfy.
func (bc *Blockchain) NextBits() uint32 {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return expectedBits(bc.blocks, uint64(len(bc.blocks)))
}

// Headers returns the header of every block, in order — enough for a light
// (SPV) client to verify proof-of-work and the hash chain.
func (bc *Blockchain) Headers() []Header {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	out := make([]Header, len(bc.blocks))
	for i, b := range bc.blocks {
		out[i] = b.Header()
	}
	return out
}

// HeaderAt returns the header at the given height.
func (bc *Blockchain) HeaderAt(height uint64) (Header, bool) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if height >= uint64(len(bc.blocks)) {
		return Header{}, false
	}
	return bc.blocks[height].Header(), true
}

// HeadersFrom returns up to max headers starting at the given height, for
// headers-first sync (a peer catches up by fetching headers in batches before
// downloading bodies).
func (bc *Blockchain) HeadersFrom(from uint64, max int) []Header {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if from >= uint64(len(bc.blocks)) || max <= 0 {
		return nil
	}
	end := from + uint64(max)
	if end > uint64(len(bc.blocks)) {
		end = uint64(len(bc.blocks))
	}
	out := make([]Header, 0, end-from)
	for i := from; i < end; i++ {
		out = append(out, bc.blocks[i].Header())
	}
	return out
}

// BlocksRange returns the block bodies in [from, to] (inclusive), capped at max,
// for ranged block download during sync. It stops at the first body that
// cannot be read back (see BlocksRangeErr), so a peer is never handed an empty
// placeholder in place of a block this node failed to read.
func (bc *Blockchain) BlocksRange(from, to uint64, max int) []Block {
	out, _ := bc.BlocksRangeErr(from, to, max)
	return out
}

// BlocksRangeErr is BlocksRange that also reports WHY a range came back short:
// the blocks before the first unreadable body are returned together with an
// error wrapping ErrBodyUnavailable. Pruned heights (no body by design) still
// come back as header-only placeholders, as they always have; a caller that
// must distinguish them checks IsPlaceholder.
func (bc *Blockchain) BlocksRangeErr(from, to uint64, max int) ([]Block, error) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if from >= uint64(len(bc.blocks)) || to < from || max <= 0 {
		return nil, nil
	}
	if to >= uint64(len(bc.blocks)) {
		to = uint64(len(bc.blocks)) - 1
	}
	if to-from+1 > uint64(max) {
		to = from + uint64(max) - 1
	}
	out := make([]Block, 0, to-from+1)
	for i := from; i <= to; i++ {
		b, err := bc.bodyLockedErr(i)
		if err != nil {
			return out, err
		}
		out = append(out, b)
	}
	return out, nil
}

// BlockAt returns the block body at the given height. On a node that offloads
// bodies (offload.go) a cold height is read back from the log.
func (bc *Blockchain) BlockAt(height uint64) (Block, bool) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if height >= uint64(len(bc.blocks)) {
		return Block{}, false
	}
	return bc.bodyLocked(height), true
}

// TxProof is a transaction-inclusion proof for a light client: the block it was
// mined into, that block's merkle root, and the merkle path from the
// transaction up to the root. A client verifies it with VerifyMerkleProof
// against the merkle root in the (already PoW-verified) block header.
type TxProof struct {
	Found         bool              `json:"found"`
	BlockIndex    uint64            `json:"block_index"`
	BlockHash     string            `json:"block_hash"`
	MerkleRoot    string            `json:"merkle_root"`
	Confirmations uint64            `json:"confirmations"`
	Tx            Transaction       `json:"tx"`
	Proof         []MerkleProofStep `json:"proof"`
}

// FindTxProof locates a confirmed transaction by hash and builds its inclusion
// proof. The bool is false if the transaction is not in the chain — or if its
// block's body cannot be produced (pruned, or unreadable); FindTxProofErr says
// which. Found is never true without a proof. The lookup is a single index hit
// (see txindex.go), not a scan of every block body.
func (bc *Blockchain) FindTxProof(txHash string) (TxProof, bool) {
	p, err := bc.FindTxProofErr(txHash)
	if err != nil {
		return TxProof{Found: false}, false
	}
	return p, true
}

// ErrTxNotFound is returned by FindTxProofErr for a transaction the chain has
// never confirmed (or that a reorg has since disconnected).
var ErrTxNotFound = errors.New("transaction not found in the chain")

// FindTxProofErr is FindTxProof with the reason for a miss: ErrTxNotFound when
// the chain does not hold the transaction, ErrPrunedBody when it does but the
// block's body has been pruned, and ErrBodyUnavailable when the body should be
// readable and is not. An API can then tell "never confirmed" apart from "this
// node cannot prove it".
//
// Pruning removes a pruned block's transactions from the index, so a node with
// a pruned prefix cannot tell "never confirmed" from "confirmed below my
// bodies". Its miss wraps BOTH ErrTxNotFound and ErrPrunedBody, which is the
// honest answer: not here, and this node could not have known.
func (bc *Blockchain) FindTxProofErr(txHash string) (TxProof, error) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	loc, ok := bc.txIndex[txHash]
	if !ok || loc.Height >= uint64(len(bc.blocks)) {
		if from := bc.bodyHeightLocked(); from > 1 {
			return TxProof{}, fmt.Errorf("%w; %w (bodies below height %d are not held, it may be there)",
				ErrTxNotFound, ErrPrunedBody, from)
		}
		return TxProof{}, ErrTxNotFound
	}
	b, err := bc.bodyLockedErr(loc.Height)
	if err != nil {
		return TxProof{}, err
	}
	if b.IsPlaceholder() {
		return TxProof{}, fmt.Errorf("%w (height %d)", ErrPrunedBody, loc.Height)
	}
	if loc.Index >= len(b.Transactions) {
		return TxProof{}, ErrTxNotFound
	}
	tx := b.Transactions[loc.Index]
	proof, ok := MerkleProof(b.Transactions, loc.Index)
	if !ok {
		return TxProof{}, fmt.Errorf("%w (height %d): no merkle proof for index %d", ErrBodyUnavailable, loc.Height, loc.Index)
	}
	return TxProof{
		Found:         true,
		BlockIndex:    b.Index,
		BlockHash:     b.Hash,
		MerkleRoot:    b.MerkleRoot,
		Confirmations: bc.blocks[len(bc.blocks)-1].Index - b.Index + 1,
		Tx:            tx,
		Proof:         proof,
	}, nil
}

// AddBlock validates a block against the current tip and, if valid, appends it
// and updates account state in place. Application is incremental (no full-state
// clone): the block's changes are applied directly and an undo log is recorded
// so a later reorg can reverse them. On any validation error the state is left
// unchanged.
func (bc *Blockchain) AddBlock(block Block) error {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	if bc.closed {
		return ErrChainClosed
	}
	cc := bc.commitCtxAt(len(bc.blocks) - 1)
	undo, err := applyBlock(bc.state, bc.blocks, block, bc.sigCache, cc)
	if err != nil {
		return err
	}
	if bc.store != nil {
		if err := bc.store.append(block); err != nil {
			applyUndo(bc.state, undo) // keep memory consistent with disk
			return fmt.Errorf("persist block: %w", err)
		}
	}
	bc.blocks = append(bc.blocks, block)
	bc.byHash[block.Hash] = block.Index
	bc.undos = append(bc.undos, undo)
	bc.history = cc.history // cc worked on a clone; adopt it now the block is ours
	// A miner vote may have closed a window with this block, which fixes (or
	// withdraws) an activation height the NEXT block is validated against.
	bc.refreshDeploymentsLocked()
	bc.work.Add(bc.work, BlockWork(block.Bits))
	bc.indexBlock(block)
	bc.burned += blockBurned(block)
	bc.extendFilterHeadersLocked(block)
	bc.pruneLocked()   // a no-op unless this node prunes (see prune.go)
	bc.offloadLocked() // a no-op unless this node offloads bodies (see offload.go)
	bc.maybeFlushState()
	return nil
}

// ReplaceChain adopts an incoming chain when it wins the fork-choice rule and is
// fully valid from genesis. It returns whether it was adopted and, if so, the
// blocks the switch discarded (see ReorgFrom). The rule is:
//
//  1. more cumulative work wins;
//  2. on equal work, the chain with the lexicographically smaller tip hash wins.
//
// Rule 2 is a deterministic tie-break: because block hashes are effectively
// random, every node independently agrees on the same canonical chain, so
// equal-work forks (common here since difficulty is usually constant) converge
// immediately instead of lingering until one side happens to extend. It is also
// monotonic — a node only ever switches toward a smaller tip hash — so ties
// cannot cause it to flap back and forth.
func (bc *Blockchain) ReplaceChain(incoming []Block) (bool, []Block, error) {
	if len(incoming) == 0 {
		return false, nil, errors.New("empty chain")
	}
	bc.mu.Lock()
	defer bc.mu.Unlock()
	if bc.closed {
		return false, nil, ErrChainClosed
	}
	if incoming[0].Hash != GenesisBlock().Hash {
		return false, nil, errors.New("genesis mismatch")
	}
	fork := commonPrefix(bc.blocks, incoming) - 1 // last shared block (>= 0)
	return bc.reorgLocked(fork, incoming[fork+1:])
}

// ReorgFrom replaces the blocks above forkHeight with the given suffix (which
// must build on our block at forkHeight), adopting it if it wins the fork-choice
// rule. Block-locator sync uses this to transfer only the divergent suffix
// rather than a whole competing chain. Callers must not hold bc.mu.
//
// When a reorg is adopted it also returns the blocks it discarded, oldest first.
// Their transactions are not invalid — they simply lost the race — so the caller
// (the node) returns the still-spendable ones to the mempool rather than letting
// confirmed payments vanish with the losing branch.
func (bc *Blockchain) ReorgFrom(forkHeight uint64, suffix []Block) (bool, []Block, error) {
	if len(suffix) == 0 {
		return false, nil, nil
	}
	bc.mu.Lock()
	defer bc.mu.Unlock()
	if bc.closed {
		return false, nil, ErrChainClosed
	}
	if forkHeight >= uint64(len(bc.blocks)) {
		return false, nil, errors.New("fork height beyond tip")
	}
	// Skip the leading blocks we already hold at the same heights. A range
	// requested at height h can be answered after compact-block relay has
	// already carried our tip past h; without this the overlap was treated as
	// a competing branch, and the node disconnected its own blocks only to
	// reconnect identical copies — logging and recording a "reorg" each time
	// and pushing those blocks' transactions back through the mempool.
	fork := int(forkHeight)
	for len(suffix) > 0 && fork+1 < len(bc.blocks) && bc.blocks[fork+1].Hash == suffix[0].Hash {
		fork++
		suffix = suffix[1:]
	}
	if len(suffix) == 0 {
		return false, nil, nil // nothing we do not already have
	}
	return bc.reorgLocked(fork, suffix)
}

// ReorgRefusedError is returned when the finality guards refuse a reorg that
// fork choice would otherwise have adopted: it reaches below a checkpoint, or it
// would discard more than MaxReorgDepth committed blocks.
//
// It is a distinct type rather than a string because the two failures mean
// opposite things to an operator. An *invalid* chain means a peer sent garbage,
// which is that peer's problem. A *refused* reorg means this node has just
// declined to follow what may well be the network's real chain — the guard did
// its job, and the node may now be permanently diverged, because the same guard
// will refuse the same switch forever. That is the single most consequential
// thing a node can do quietly, and until this type existed it did exactly that:
// the error was discarded at the call site and counted nowhere.
type ReorgRefusedError struct {
	Depth      int    // blocks the reorg wanted to discard
	ForkHeight uint64 // last block the two chains shared
	Limit      int    // MaxReorgDepth, when the depth guard refused it
	Checkpoint uint64 // checkpoint height, when the checkpoint guard refused it
	// NoHistory is set when the fork point is below the state this node can
	// roll back to (a chain seeded from a snapshot, or pruned), and
	// HistoryFloor is the lowest fork height it could have followed.
	NoHistory    bool
	HistoryFloor uint64
}

func (e *ReorgRefusedError) Error() string {
	if e.Limit > 0 {
		return fmt.Sprintf("reorg too deep: would discard %d blocks (max %d)", e.Depth, e.Limit)
	}
	if e.NoHistory {
		return fmt.Sprintf("reorg forks at height %d, below the history this node kept (it can roll back no further than %d)",
			e.ForkHeight, e.HistoryFloor)
	}
	return fmt.Sprintf("reorg would discard the checkpointed block at height %d", e.Checkpoint)
}

// Reason is a short machine-ish label for reporting.
func (e *ReorgRefusedError) Reason() string {
	if e.Limit > 0 {
		return "too_deep"
	}
	if e.NoHistory {
		return "below_history"
	}
	return "below_checkpoint"
}

// AsReorgRefused reports whether err is a finality refusal, and which one.
func AsReorgRefused(err error) (*ReorgRefusedError, bool) {
	var e *ReorgRefusedError
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// reorgLocked replaces the blocks above `fork` with `suffix`, applying the
// fork-choice rule (most work; ties broken by the smaller tip hash). It
// validates the suffix on a rolled-back copy of state — so a bad suffix cannot
// corrupt the live chain — then persists and commits atomically. On success it
// returns the discarded blocks, oldest first. bc.mu held.
func (bc *Blockchain) reorgLocked(fork int, suffix []Block) (bool, []Block, error) {
	// Finality guards, checked before fork choice so a deep or checkpoint-violating
	// reorg is refused regardless of how much work it claims:
	//   - never roll back a block at or below the highest checkpoint;
	//   - never discard more than MaxReorgDepth already-committed blocks.
	// Neither affects initial sync or forward extension (fork == our tip, so
	// nothing is discarded).
	if hc := highestCheckpoint(); uint64(fork) < hc {
		return false, nil, &ReorgRefusedError{
			Depth: len(bc.blocks) - 1 - fork, ForkHeight: uint64(fork), Checkpoint: hc,
		}
	}
	if removed := len(bc.blocks) - 1 - fork; removed > MaxReorgDepth {
		return false, nil, &ReorgRefusedError{
			Depth: removed, ForkHeight: uint64(fork), Limit: MaxReorgDepth,
		}
	}

	// Candidate cumulative work = shared prefix + suffix.
	candWork := ChainWork(bc.blocks[:fork+1])
	for _, b := range suffix {
		candWork.Add(candWork, BlockWork(b.Bits))
	}
	switch candWork.Cmp(bc.work) {
	case -1: // less work
		return false, nil, nil
	case 0: // equal work: adopt only if the candidate tip hash is smaller
		candTip := bc.blocks[fork].Hash
		if len(suffix) > 0 {
			candTip = suffix[len(suffix)-1].Hash
		}
		if candTip >= bc.blocks[len(bc.blocks)-1].Hash {
			return false, nil, nil
		}
	}

	// Rolling back to the fork point needs the undo log of every block above
	// it, and a chain seeded from a snapshot (or pruned) has none at or below
	// undoFloor. Applying the missing logs is a silent no-op, so the suffix
	// would be validated against the wrong state and a perfectly good branch
	// refused as "state root mismatch" — reported as a peer's invalid block,
	// and retried with the same result forever. It is a refusal, and is
	// reported as one. (A fresh fast sync is exposed to this for its first
	// MaxReorgDepth blocks; a pruning node keeps more history than that.)
	if uint64(fork) < bc.undoFloor {
		return false, nil, &ReorgRefusedError{
			Depth: len(bc.blocks) - 1 - fork, ForkHeight: uint64(fork),
			NoHistory: true, HistoryFloor: bc.undoFloor,
		}
	}
	state := cloneState(bc.state)
	for i := len(bc.blocks) - 1; i > fork; i-- {
		applyUndo(state, bc.undos[i])
	}
	blocks := append([]Block(nil), bc.blocks[:fork+1]...)
	undos := append([][]undoEntry(nil), bc.undos[:fork+1]...)
	// Positioned at the fork point: a historical state root is as readable as
	// the tip's, which is what makes rolling back cost nothing there, and the
	// accumulator is rebuilt to that point once rather than per suffix block.
	cc := bc.commitCtxAt(fork)
	// Versionbits: each suffix block is judged by the activations ITS branch
	// implies, not the ones the chain being replaced does (installDeploymentsFor).
	// The real chain's table is put back on every exit; on success the refresh
	// below installs the new chain's, which is the same thing.
	var candHeaders []Header
	if len(Deployments()) > 0 {
		candHeaders = make([]Header, 0, fork+1+len(suffix))
		for _, b := range blocks {
			candHeaders = append(candHeaders, b.Header())
		}
		defer bc.refreshDeploymentsLocked()
	}
	for i, b := range suffix {
		if candHeaders != nil {
			installDeploymentsFor(candHeaders)
		}
		undo, err := applyBlock(state, blocks, b, bc.sigCache, cc)
		if err != nil {
			return false, nil, fmt.Errorf("block %d: %w", fork+1+i, err)
		}
		blocks = append(blocks, b)
		undos = append(undos, undo)
		if candHeaders != nil {
			candHeaders = append(candHeaders, b.Header())
		}
	}

	// Persist before committing in memory, so disk and memory stay consistent.
	//
	// The suffix is written to a side file and named by a commit record before
	// the main log is touched (see reorgcommit.go). A failure before that
	// record leaves the log as it was. A failure during the apply poisons the
	// store — the same containment as before — and the next open finishes the
	// reorg from the side file instead of needing a hand repair.
	if bc.store != nil {
		if err := bc.store.commitReorg(uint64(fork), blocks[fork+1:]); err != nil {
			return false, nil, err
		}
	}

	// Committed: swap the chain in and bring the derived indexes with it. Blocks
	// are unindexed from the tip down and the new suffix indexed from the fork up,
	// which keeps the "first occurrence wins" rule of the transaction index intact.
	disconnected := append([]Block(nil), bc.blocks[fork+1:]...)
	for i := len(bc.blocks) - 1; i > fork; i-- {
		bc.unindexBlock(bc.blocks[i])
		bc.burned -= blockBurned(bc.blocks[i])
	}
	for i := fork + 1; i < len(bc.blocks); i++ {
		delete(bc.byHash, bc.blocks[i].Hash)
	}
	for i := fork + 1; i < len(blocks); i++ {
		bc.byHash[blocks[i].Hash] = uint64(i)
	}
	bc.blocks = blocks
	bc.refreshDeploymentsLocked() // a reorg can undo a lock-in (see versionbits.go)
	bc.state = state
	bc.undos = undos
	bc.work = candWork
	bc.history = cc.history // the suffix advanced it block by block as it validated
	bc.truncateFilterHeadersLocked(uint64(fork))
	for i := fork + 1; i < len(blocks); i++ {
		bc.indexBlock(blocks[i])
		bc.burned += blockBurned(blocks[i])
		bc.extendFilterHeadersLocked(blocks[i])
	}
	// A reorg can advance the tip by many blocks at once, which moves the prune
	// cutoff with it.
	bc.pruneLocked()
	bc.offloadLocked()
	bc.maybeFlushState()
	return true, disconnected, nil
}

// Locator returns block hashes from the tip backwards at exponentially growing
// steps (dense near the tip, sparse toward genesis, always including it). A peer
// finds the most recent hash it also has to identify the fork point cheaply.
func (bc *Blockchain) Locator() []string {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return locatorOf(len(bc.blocks), func(i int) string { return bc.blocks[i].Hash })
}

// HeaderLocator is Locator for a client holding only a header chain from
// genesis — a light client asking a peer where its chain leaves this one.
func HeaderLocator(headers []Header) []string {
	if len(headers) == 0 {
		return nil
	}
	return locatorOf(len(headers), func(i int) string { return headers[i].Hash })
}

// locatorOf builds a block locator over n blocks: the ten most recent hashes,
// then exponentially sparser ones, then genesis.
func locatorOf(n int, hashAt func(int) string) []string {
	var loc []string
	step := 1
	for i := n - 1; i > 0; i -= step {
		loc = append(loc, hashAt(i))
		if len(loc) > 10 {
			step *= 2
		}
	}
	return append(loc, hashAt(0)) // genesis is always common
}

// MaxLocatorLen bounds how many locator hashes LocatorFork considers. Locator
// builds one with ten dense entries and then doubles its step, so a real one is
// about 11 + log2(height) long — under 64 for any chain that could exist.
// Entries past the bound are ignored.
const MaxLocatorLen = 128

// LocatorFork returns the height of the most recent block whose hash appears in
// the locator (the fork point). Genesis is always shared, so this is well-defined.
//
// Each locator hash is one lookup in the hash index, so the work is bounded by
// the locator — at most MaxLocatorLen entries — whatever the chain's length or
// the hashes' content. It used to build a hash map of the WHOLE chain per
// request, and after that walk the chain down from the tip, which a locator of
// junk hashes still drove all the way to genesis.
func (bc *Blockchain) LocatorFork(locator []string) uint64 {
	if len(locator) > MaxLocatorLen {
		locator = locator[:MaxLocatorLen]
	}
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	var best uint64
	for _, h := range locator {
		if height, ok := bc.byHash[h]; ok && height > best {
			best = height
		}
	}
	return best
}

// commonPrefix returns the number of leading blocks a and b share (by hash).
// Both chains start at the same genesis, so this is always >= 1.
func commonPrefix(a, b []Block) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i].Hash == b[i].Hash {
		i++
	}
	return i
}

// ValidateHeaderDifficulty checks that every header from index `from` on
// commits to the difficulty the chain REQUIRES at its height (the LWMA retarget
// over the headers before it), not merely one its own hash happens to meet.
//
// ValidateHeaderChain checks each header's work against the target that header
// states, and the only floor on that is PowLimit — about one hash in four
// thousand. A light client that stopped there would accept a chain forged at
// the easiest possible target: fifty headers in a fraction of a second, each
// carrying whatever state root the forger liked. Binding Bits to the retarget
// makes a forged header chain cost what the real one cost.
//
// headers must be the contiguous chain from genesis (headers[i].Index == i).
// The check reads only headers, so it works for a light client that never sees
// a body.
func ValidateHeaderDifficulty(headers []Header, from int) error {
	if from < 1 {
		from = 1 // genesis is a constant, checked by hash
	}
	for i, h := range headers {
		if h.Index != uint64(i) {
			return fmt.Errorf("header %d: index %d, want a contiguous chain from genesis", i, h.Index)
		}
	}
	at := func(h uint64) Header { return headers[h] }
	for i := from; i < len(headers); i++ {
		if want := expectedBitsFrom(at, uint64(i)); headers[i].Bits != want {
			return fmt.Errorf("header %d: bits %#x, but the chain requires %#x at that height", i, headers[i].Bits, want)
		}
	}
	return nil
}

// ValidateHeaderRunDifficulty is ValidateHeaderDifficulty for a contiguous run
// of headers that need not start at genesis — what a verifier anchored at some
// trusted header holds. The retarget at a height reads the lwmaWindow+1
// headers below it, so only the headers that have that much of the run beneath
// them (and any at or below lwmaWindow, whose target is fixed) can be checked.
// It returns how many were; the first few of a mid-chain run are not, and a
// caller that needs them covered must start the run lwmaWindow+1 headers
// earlier.
func ValidateHeaderRunDifficulty(headers []Header) (checked int, err error) {
	if len(headers) == 0 {
		return 0, nil
	}
	base := headers[0].Index
	for i, h := range headers {
		if h.Index != base+uint64(i) {
			return 0, fmt.Errorf("header %d: index %d, want %d (a contiguous run)", i, h.Index, base+uint64(i))
		}
	}
	at := func(h uint64) Header { return headers[h-base] }
	for i, h := range headers {
		height := h.Index
		if height == 0 {
			continue // genesis is a constant, checked by hash
		}
		if !NoRetarget && height > lwmaWindow && height < base+lwmaWindow+1 {
			continue // its window reaches below the run
		}
		if want := expectedBitsFrom(at, height); h.Bits != want {
			return checked, fmt.Errorf("header %d: bits %#x, but the chain requires %#x at that height", i, h.Bits, want)
		}
		checked++
	}
	return checked, nil
}

// ValidateHeaderChain checks that headers form a contiguous, proof-of-work-valid
// sequence whose first header builds on (prevHash, prevIndex). It is a cheap
// pre-filter for headers-first sync — run before downloading bodies — and does
// not verify the difficulty retarget (bodies are fully validated by AddBlock;
// a client that never sees bodies adds ValidateHeaderDifficulty).
func ValidateHeaderChain(headers []Header, prevHash string, prevIndex uint64) error {
	ph, pi := prevHash, prevIndex
	for i, h := range headers {
		if h.Index != pi+1 {
			return fmt.Errorf("header %d: bad index %d after %d", i, h.Index, pi)
		}
		if h.PrevHash != ph {
			return fmt.Errorf("header %d: prev hash mismatch", i)
		}
		if !h.HasValidPoW() {
			return fmt.Errorf("header %d: invalid proof of work", i)
		}
		ph, pi = h.Hash, h.Index
	}
	return nil
}

// ErrSaveRaced is returned by Save when a reorg replaced a block it had not
// written yet. The export would mix two branches, so it is abandoned; retry.
var ErrSaveRaced = errors.New("the chain reorganized while it was being saved; retry")

// Save writes the chain to a JSON file (the import/export format Load reads).
//
// It refuses rather than export something Load cannot replay: a pruned height
// (ErrPrunedBody) or an offloaded body that cannot be read back
// (ErrBodyUnavailable) fails the save. It used to write the header-only
// placeholder in either case, which produced a file that looked complete and
// failed only on import.
//
// It streams. The block list is snapshotted under the read lock (a slice copy;
// blocks are values), the lock is released, and each block is encoded and
// written in turn — the lock is retaken briefly only to read an offloaded body
// back, and then it is checked that the height still holds the same block.
// The old implementation marshalled the whole chain into one buffer while
// holding the read lock, which stalled every block connect behind the export
// and needed the chain's full JSON size in memory. The file is fsynced before
// the rename and the directory after it, so a crash leaves either the old
// file or the complete new one.
func (bc *Blockchain) Save(path string) error {
	bc.mu.RLock()
	snap := append([]Block(nil), bc.blocks...)
	bc.mu.RUnlock()

	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	if _, err := w.WriteString("[\n  "); err != nil {
		return fail(err)
	}
	for i := range snap {
		b := snap[i]
		if b.IsPlaceholder() {
			bc.mu.RLock()
			if i >= len(bc.blocks) || bc.blocks[i].Hash != b.Hash {
				bc.mu.RUnlock()
				return fail(ErrSaveRaced)
			}
			b, err = bc.bodyLockedErr(uint64(i))
			bc.mu.RUnlock()
			if err != nil {
				return fail(fmt.Errorf("save: %w", err))
			}
			if b.IsPlaceholder() {
				return fail(fmt.Errorf("save: %w (height %d): a pruned chain cannot be exported in a form Load can replay",
					ErrPrunedBody, i))
			}
		}
		data, err := json.MarshalIndent(b, "  ", "  ")
		if err != nil {
			return fail(err)
		}
		if i > 0 {
			if _, err := w.WriteString(",\n  "); err != nil {
				return fail(err)
			}
		}
		if _, err := w.Write(data); err != nil {
			return fail(err)
		}
	}
	if _, err := w.WriteString("\n]"); err != nil {
		return fail(err)
	}
	if err := w.Flush(); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	_ = syncDir(filepath.Dir(path))
	return nil
}

// Open returns a blockchain backed by an append-only block log at path,
// replaying and validating whatever is stored. Once open, AddBlock appends
// incrementally (O(1) on disk) and reorgs commit through a side file — no
// whole-file rewrite of the log. A fresh file is initialized with the genesis
// block. Account state is the in-memory ledger; OpenDisk is the same open
// with accounts in a file.
func Open(path string) (*Blockchain, error) {
	return openChain(path, nil, 0)
}

// OpenOptions are the ways a chain can be opened beyond the defaults.
type OpenOptions struct {
	// StatePath, when set, keeps the account ledger in a file (see OpenDisk).
	StatePath string
	// Offload, when non-zero, keeps only that many recent block bodies in memory
	// and reads older ones back from the log on demand (see offload.go). It is
	// raised to MinPruneKeep if lower. The open itself streams the log, so the
	// peak is the window rather than the chain.
	Offload uint64
}

// OpenWith opens the block log at path with the given options.
func OpenWith(path string, opts OpenOptions) (*Blockchain, error) {
	var st StateDB
	if opts.StatePath != "" {
		d, err := NewDiskState(opts.StatePath)
		if err != nil {
			return nil, err
		}
		st = d
	}
	if opts.Offload != 0 && opts.Offload < MinPruneKeep {
		opts.Offload = MinPruneKeep
	}
	return openChain(path, st, opts.Offload)
}

// OpenDisk is Open with the account ledger in a file at statePath. The file
// is rebuilt by replaying the block log (which stays authoritative) and
// flushed as the overlay grows, so steady state does not hold every account.
func OpenDisk(blockPath, statePath string) (*Blockchain, error) {
	if statePath == "" {
		return nil, errors.New("disk state path is empty")
	}
	st, err := NewDiskState(statePath)
	if err != nil {
		return nil, err
	}
	return openChain(blockPath, st, 0)
}

// errStreamFallback is returned by the streaming replay when the store turns
// out to be pruned or snapshot-seeded, which needs the collecting open.
var errStreamFallback = errors.New("store is header-only below a snapshot: not streamable")

// openChainStreaming replays the block log one record at a time with body
// offloading armed, so each body is dropped from memory as soon as it is
// deeper than the window. ok is false (and nothing has been applied) when the
// store has a header-only prefix; the caller then uses the collecting open.
func openChainStreaming(path string, state StateDB, keep uint64) (*Blockchain, bool, error) {
	if err := recoverReorg(path); err != nil {
		return nil, false, err
	}
	bc := newChain(state)
	bc.armOffloadLocked(keep) // goneBelow = 1: a streamable store has every body
	store, _, err := openStoreFileSink(path, func(i int, b Block) error {
		if i == 0 {
			if b.Hash != GenesisBlock().Hash {
				return errors.New("genesis mismatch (incompatible store)")
			}
			return nil
		}
		if i == 1 && b.IsPlaceholder() {
			return errStreamFallback
		}
		if err := bc.AddBlock(b); err != nil {
			return fmt.Errorf("replay block %d: %w", i, err)
		}
		return nil
	})
	if errors.Is(err, errStreamFallback) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(store.offsets) == 0 {
		if err := store.append(GenesisBlock()); err != nil {
			store.close()
			return nil, false, err
		}
	}
	bc.store = store // future writes now persist, and cold reads have a file
	bc.storePath = path
	if ds, ok := bc.state.(*diskState); ok && ds.dirtyCount() > 0 {
		if err := ds.Flush(); err != nil {
			store.close()
			return nil, false, err
		}
	}
	return bc, true, nil
}

func openChain(path string, state StateDB, offload uint64) (*Blockchain, error) {
	if offload > 0 {
		bc, ok, err := openChainStreaming(path, state, offload)
		if err != nil {
			return nil, err
		}
		if ok {
			return bc, nil
		}
		// A header-only prefix (pruned or fast-synced store): open it the usual
		// way, then arm the window over what it holds.
		bc, err = openChain(path, state, 0)
		if err != nil {
			return nil, err
		}
		if _, err := bc.EnableOffload(offload); err != nil {
			bc.Close()
			return nil, err
		}
		return bc, nil
	}
	store, blocks, err := openStore(path)
	if err != nil {
		return nil, err
	}
	bc := newChain(state) // store stays nil during replay, so it is not written twice
	if len(blocks) == 0 {
		if err := store.append(GenesisBlock()); err != nil {
			store.close()
			return nil, err
		}
	} else {
		if blocks[0].Hash != GenesisBlock().Hash {
			store.close()
			return nil, errors.New("genesis mismatch (incompatible store)")
		}
		// A pruned store holds header-only records for the heights whose bodies
		// were dropped. Those cannot be replayed — the transactions that produced
		// the balances are gone — so state comes from the snapshot written beside
		// the store, verified against the state root in a header the chain's own
		// proof of work covers. This is the same bootstrap a fast-synced node
		// does, from a local file rather than a peer.
		if from, pruned := firstPlaceholder(blocks); pruned {
			seeded, err := openPrunedStore(path, blocks, from)
			if err != nil {
				store.close()
				return nil, err
			}
			if state != nil {
				// The snapshot landed in a map. Move it into the caller's ledger
				// and flush, so the map does not stay resident after open returns.
				transferState(state, seeded.state)
				seeded.state = state
				if ds, ok := state.(*diskState); ok {
					if err := ds.Flush(); err != nil {
						store.close()
						return nil, err
					}
				}
			}
			bc = seeded
		} else {
			for i := 1; i < len(blocks); i++ {
				if err := bc.AddBlock(blocks[i]); err != nil {
					store.close()
					return nil, fmt.Errorf("replay block %d: %w", i, err)
				}
			}
		}
	}
	bc.store = store // future writes now persist
	bc.storePath = path
	if ds, ok := bc.state.(*diskState); ok && ds.dirtyCount() > 0 {
		// The tail of the replay was under the flush threshold. Flushing here
		// means the overlay does not hold the ledger the replay just built.
		if err := ds.Flush(); err != nil {
			store.close()
			return nil, err
		}
	}
	return bc, nil
}

// newChain is NewBlockchain with an optional ledger. A nil state is the
// in-memory one. An empty disk ledger commits the same genesis root: both
// ranges are empty.
func newChain(state StateDB) *Blockchain {
	bc := NewBlockchain()
	if state != nil {
		bc.state = state
	}
	return bc
}

// transferState copies every account from src into dst. Used once, when a
// pruned open built its ledger in a map and the caller asked for disk.
func transferState(dst, src StateDB) {
	src.Range(func(addr string, acc Account) bool {
		dst.Put(addr, acc)
		return true
	})
}

// maybeFlushState rewrites the account file when the overlay has grown past
// the threshold. It is a no-op for the in-memory ledger. A flush error leaves
// the overlay in place — the accounts are still right — and the next flush
// retries. Failing the block would be a lie: the block is already in the log.
//
// "Retries" is not the same as "is fine": a flush that keeps failing (a full
// disk, a permission change) grows the overlay — RAM — without bound while
// every block still connects. So each outcome is recorded and exported through
// StateFlushStatus, for a health check or a metric to alarm on.
func (bc *Blockchain) maybeFlushState() {
	ds, ok := bc.state.(*diskState)
	if !ok || ds.dirtyCount() < diskFlushEvery {
		return
	}
	bc.noteStateFlush(ds.Flush())
}

// noteStateFlush records a disk-state flush outcome. bc.mu held for writing.
func (bc *Blockchain) noteStateFlush(err error) {
	if err == nil {
		bc.flushOK++
		bc.flushConsecutiveFails = 0
		return
	}
	bc.flushFailures++
	bc.flushConsecutiveFails++
	bc.flushLastErr = err.Error()
}

// StateFlushStatus reports how the disk-backed account ledger's flushes are
// going. Disk is false (and the rest zero) for the in-memory ledger.
type StateFlushStatus struct {
	Disk bool `json:"disk"`
	// Dirty is how many accounts sit in the in-memory overlay, unflushed. It
	// stays below the flush threshold while flushes succeed; a value climbing
	// past it means they are failing.
	Dirty int `json:"dirty"`
	// Flushes and Failures count outcomes since open; ConsecutiveFailures is
	// how many of the most recent attempts failed in a row (0 = healthy).
	Flushes             uint64 `json:"flushes"`
	Failures            uint64 `json:"failures"`
	ConsecutiveFailures uint64 `json:"consecutive_failures"`
	LastError           string `json:"last_error,omitempty"`
}

// Healthy reports whether the most recent flush attempt (if any) succeeded.
func (s StateFlushStatus) Healthy() bool { return s.ConsecutiveFailures == 0 }

// StateFlushStatus returns the disk-state flush counters, for health checks
// and metrics.
func (bc *Blockchain) StateFlushStatus() StateFlushStatus {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	ds, ok := bc.state.(*diskState)
	if !ok {
		return StateFlushStatus{}
	}
	return StateFlushStatus{
		Disk:                true,
		Dirty:               ds.dirtyCount(),
		Flushes:             bc.flushOK,
		Failures:            bc.flushFailures,
		ConsecutiveFailures: bc.flushConsecutiveFails,
		LastError:           bc.flushLastErr,
	}
}

// openPrunedStore rebuilds a chain whose early bodies were pruned from disk,
// using the state snapshot written alongside it.
func openPrunedStore(path string, blocks []Block, firstPruned int) (*Blockchain, error) {
	snap, ok, err := readStateSnapshot(path)
	if err != nil {
		return nil, fmt.Errorf("pruned store at %s: %w", path, err)
	}
	if !ok {
		return nil, fmt.Errorf(
			"store %s is pruned (block %d has no body) but its state snapshot %s is missing; "+
				"the balances cannot be rebuilt from headers alone — restore the snapshot, "+
				"or re-sync from a peer",
			path, firstPruned, statePath(path))
	}
	if snap.Height >= uint64(len(blocks)) {
		return nil, fmt.Errorf("state snapshot claims height %d but the store holds %d blocks",
			snap.Height, len(blocks))
	}
	// Every height at or below the snapshot must be covered by it: a body-less
	// block above the snapshot could never be replayed.
	for i := int(snap.Height) + 1; i < len(blocks); i++ {
		if blocks[i].IsPlaceholder() {
			return nil, fmt.Errorf(
				"block %d has no body but sits above the state snapshot at height %d; "+
					"this store cannot be replayed", i, snap.Height)
		}
	}
	headers := make([]Header, snap.Height+1)
	for i := range headers {
		headers[i] = blocks[i].Header()
	}
	// NewFromSnapshot re-derives the state root from the accounts and checks it
	// against the header, so a tampered or stale snapshot is caught here rather
	// than becoming this node's idea of everyone's balances.
	recent := recentBodies(blocks, snap.Height)
	bc, err := NewFromSnapshotWithBodies(snap, headers, recent)
	if err != nil {
		return nil, fmt.Errorf("state snapshot for %s: %w", path, err)
	}
	for i := int(snap.Height) + 1; i < len(blocks); i++ {
		if err := bc.AddBlock(blocks[i]); err != nil {
			return nil, fmt.Errorf("replay block %d above the snapshot: %w", i, err)
		}
	}
	// The reopened chain is pruned by construction; remember how far, so the next
	// compaction does not redo work it has already done.
	bc.storeCompactedTo = snap.Height + 1
	if recent != nil {
		bc.storeCompactedTo = SnapshotBodiesFrom(snap.Height)
	}
	return bc, nil
}

// Close flushes the account file, compacts the address index, and releases
// the block log.
// ErrChainClosed is returned by a write to a chain after Close. Close releases
// the block store and the account file, so a block applied afterwards would be
// persisted nowhere — and, on a disk ledger, validated against an account file
// that can no longer be read.
var ErrChainClosed = errors.New("chain is closed")

func (bc *Blockchain) Close() error {
	bc.mu.Lock()
	defer bc.mu.Unlock()
	if bc.closed {
		return nil
	}
	bc.closed = true
	var err error
	if ds, ok := bc.state.(*diskState); ok {
		if ferr := ds.Flush(); ferr != nil {
			err = ferr
		}
		// The account file stays open for the life of the chain so reads do not
		// reopen it per lookup. Close is the end of that life.
		if ds.base != nil && ds.base.f != nil {
			if cerr := ds.base.f.Close(); cerr != nil && err == nil {
				err = cerr
			}
			ds.base.f = nil
		}
	}
	if bc.addrLog != nil && len(bc.blocks) > 0 {
		tip := bc.blocks[len(bc.blocks)-1]
		if aerr := bc.addrLog.compact(tip.Index, tip.Hash); aerr != nil && err == nil {
			err = aerr
		}
		if cerr := bc.addrLog.close(); cerr != nil && err == nil {
			err = cerr
		}
		bc.addrLog = nil
	}
	if bc.store != nil {
		if serr := bc.store.close(); serr != nil && err == nil {
			err = serr
		}
		bc.store = nil
	}
	return err
}

// Load reads a chain from a JSON snapshot (as written by Save) and revalidates
// it end to end. This is the import/export format; runtime persistence uses Open.
func Load(path string) (*Blockchain, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var blocks []Block
	if err := json.Unmarshal(data, &blocks); err != nil {
		return nil, err
	}
	if len(blocks) == 0 {
		return nil, errors.New("empty chain file")
	}
	if blocks[0].Hash != GenesisBlock().Hash {
		return nil, errors.New("genesis mismatch (incompatible chain file)")
	}
	bc := NewBlockchain()
	if len(blocks) == 1 {
		return bc, nil // just genesis
	}
	ok, _, err := bc.ReplaceChain(blocks)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("failed to load chain")
	}
	return bc, nil
}

// expectedBits deterministically derives the required proof-of-work target for
// the block at `height` using an LWMA-1 (linearly-weighted moving average)
// retarget over the last `lwmaWindow` blocks. Unlike a step retarget it adjusts
// every block and weights recent blocks more, so it tracks the target block time
// smoothly. Per-block solve times are clamped to [1, 6·TargetBlockTime], which
// also neutralises the huge first gap from the far-past genesis timestamp (it no
// longer collapses the target on the first window).
//
// The target is clamped to PowLimit on the EASY side only — there is no hard
// ceiling on difficulty, so it rises without bound to match whatever hashpower
// shows up (this is what gives proof of work its economic security: rewriting
// history must redo that work). When NoRetarget is set (regtest and the test
// suite, like Bitcoin's fPowNoRetargeting) it instead holds the genesis target so
// blocks stay instant; a real network leaves it off.
func expectedBits(blocks []Block, height uint64) uint32 {
	return expectedBitsFrom(func(h uint64) Header {
		return Header{Timestamp: blocks[h].Timestamp, Bits: blocks[h].Bits}
	}, height)
}

// expectedBitsFrom is expectedBits over any source of headers. It reads only
// heights height-lwmaWindow-1 .. height-1 (Timestamp and Bits), which is what
// lets a verifier holding a run of headers — not the chain from genesis —
// check the difficulty of every header past the run's first lwmaWindow+1.
func expectedBitsFrom(at func(uint64) Header, height uint64) uint32 {
	if NoRetarget || height <= lwmaWindow {
		return GenesisBits
	}
	N := lwmaWindow
	maxSolve := 6 * TargetBlockTime
	var weightedSolve int64
	sumTarget := new(big.Int)
	for i := 1; i <= N; i++ {
		cur := height - uint64(N) - 1 + uint64(i) // window blocks: height-N .. height-1
		hc, hp := at(cur), at(cur-1)
		st := hc.Timestamp - hp.Timestamp
		if st < 1 {
			st = 1
		} else if st > maxSolve {
			st = maxSolve
		}
		weightedSolve += int64(i) * st
		sumTarget.Add(sumTarget, CompactToBig(hc.Bits))
	}
	// nextTarget = avgTarget · weightedSolve / (T · N(N+1)/2). If blocks arrive at
	// exactly TargetBlockTime the two factors cancel and the target is unchanged;
	// faster blocks shrink it (harder, without bound), slower blocks grow it (easier).
	avgTarget := new(big.Int).Div(sumTarget, big.NewInt(int64(N)))
	next := new(big.Int).Mul(avgTarget, big.NewInt(weightedSolve))
	denom := big.NewInt(TargetBlockTime * int64(N) * int64(N+1) / 2)
	next.Div(next, denom)

	if next.Sign() <= 0 {
		next = big.NewInt(1) // never zero/negative (would be an unsatisfiable target)
	}
	if next.Cmp(PowLimit) > 0 {
		next = new(big.Int).Set(PowLimit) // easiest allowed; no hard cap on the difficulty side
	}
	return BigToCompact(next)
}

// expectedBaseFee deterministically derives the base fee for the block at
// `height` from its parent's fullness (EIP-1559 style): if the parent was fuller
// than the target the fee rises, if emptier it falls, each by at most
// 1/BaseFeeMaxChangeDenominator of the distance. It is clamped to MinBaseFee so
// it can never reach zero and can always recover. Every node derives the same
// value.
//
// Fullness is the parent's non-coinbase transaction COUNT against
// BaseFeeTargetTxs, or — from UpgradeByteBaseFee on — its transaction BYTES
// against BaseFeeTargetBytes (see the upgrade for why).
func expectedBaseFee(blocks []Block, height uint64) uint64 {
	if height == 0 {
		return InitialBaseFee
	}
	parent := blocks[height-1]
	base := parent.BaseFee
	if base < MinBaseFee {
		base = MinBaseFee
	}
	var used, target uint64
	if IsUpgradeActive(UpgradeByteBaseFee, height) {
		used, target = uint64(blockWeight(parent)), uint64(BaseFeeTargetBytes)
	} else {
		if len(parent.Transactions) > 0 {
			used = uint64(len(parent.Transactions) - 1) // exclude the coinbase
		}
		target = uint64(BaseFeeTargetTxs)
	}
	switch {
	case used == target:
		return base
	case used > target:
		delta := scaledDelta(base, used-target, target)
		if delta == 0 {
			delta = 1 // always move at least one unit when off-target
		}
		if base+delta < base {
			return math.MaxUint64
		}
		return base + delta
	default: // used < target
		delta := scaledDelta(base, target-used, target)
		if delta >= base || base-delta < MinBaseFee {
			return MinBaseFee
		}
		return base - delta
	}
}

// scaledDelta is base·distance/target/BaseFeeMaxChangeDenominator, computed
// with a 128-bit intermediate. With a byte target the distance is up to half a
// megabyte, so base·distance overflows 64 bits once the base fee passes ~3.7e13
// — far off, but a consensus formula that silently wraps is not one to leave
// lying around. The result is identical to the plain uint64 expression whenever
// that one does not overflow, so the count-based history replays unchanged.
func scaledDelta(base, distance, target uint64) uint64 {
	hi, lo := bits.Mul64(base, distance)
	if hi >= target {
		return math.MaxUint64 / BaseFeeMaxChangeDenominator // saturate; cannot happen at real values
	}
	q, _ := bits.Div64(hi, lo, target)
	return q / BaseFeeMaxChangeDenominator
}

// NextBaseFee is the base fee the next mined block must commit to.
func (bc *Blockchain) NextBaseFee() uint64 {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return expectedBaseFee(bc.blocks, uint64(len(bc.blocks)))
}

// immatureCoinbase sums the coinbase amounts paid to addr in blocks that have
// not yet matured for a spend at the given height: a coinbase mined at height C
// is spendable only once height >= C + CoinbaseMaturity. Computed from block
// history, so it needs no extra state and reverses naturally on reorg.
func immatureCoinbase(blocks []Block, height uint64, addr string) uint64 {
	var start uint64 = 1
	if height > CoinbaseMaturity {
		start = height - CoinbaseMaturity + 1
	}
	var sum uint64
	for i := start; i < height && i < uint64(len(blocks)); i++ {
		if len(blocks[i].Transactions) == 0 {
			// A pruned/placeholder body. Below the reach of the next block's
			// maturity window this is harmless; INSIDE it, it would read an
			// immature coinbase as mature — which is why a snapshot bootstrap
			// keeps the last CoinbaseMaturity bodies (see SnapshotBodiesFrom) and
			// pruning never drops a body that close to the tip.
			continue
		}
		cb := blocks[i].Transactions[0]
		if cb.IsCoinbase() && cb.To == addr {
			sum += cb.Amount
		}
	}
	return sum
}

// blockWeight is the total serialized size of a block's non-coinbase
// transactions — the metered quantity bounded by MaxBlockBytes and priced by the
// per-byte base fee.
func blockWeight(b Block) int {
	w := 0
	for i := 1; i < len(b.Transactions); i++ {
		w += b.Transactions[i].Size()
	}
	return w
}

// medianTimePast returns the median timestamp of the last up-to-11 blocks. A new
// block must be strictly greater than this (not merely greater than its parent),
// which bounds how far a miner can backdate a block to game the retarget while
// still tolerating small out-of-order timestamps.
func medianTimePast(blocks []Block) int64 {
	k := 11
	if len(blocks) < k {
		k = len(blocks)
	}
	ts := make([]int64, k)
	for i := 0; i < k; i++ {
		ts[i] = blocks[len(blocks)-1-i].Timestamp
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i] < ts[j] })
	return ts[k/2]
}

// applyBlock fully validates `block` as the successor to blocks[len-1] and, if
// valid, applies it to `state` in place, returning an undo log that reverses it.
// On any error the state is rolled back so it is left exactly as it was. It also
// verifies the committed state root: the post-block account state must hash to
// block.StateRoot.
func applyBlock(state StateDB, blocks []Block, block Block, cache *ValidationCache, cc *commitCtx) ([]undoEntry, error) {
	if err := validateBlockStructure(blocks, block, cc); err != nil {
		return nil, err
	}
	// Warm the signature cache across all cores before the serial pass below, so
	// initial sync is not bound to one core verifying one signature at a time.
	cache.verifyAllAuthorized(block.Transactions)
	undo, err := applyTxsAndCoinbase(state, blocks, block, cache)
	if err != nil {
		return nil, err
	}
	if err := stateReadError(state); err != nil {
		applyUndo(state, undo)
		return nil, err
	}
	root := commitStateRoot(cc, state, undo)
	if err := stateReadError(state); err != nil {
		applyUndo(state, undo)
		return nil, err
	}
	if block.StateRoot != root {
		applyUndo(state, undo)
		return nil, fmt.Errorf("state root mismatch: got %q, want %q", block.StateRoot, root)
	}
	cc.advance(block)
	return undo, nil
}

// validateBlockStructure checks everything about a block that does not depend on
// account state: linkage, timestamps, difficulty, proof of work, the merkle root,
// and the coinbase's shape. It is separated from state application so the miner
// can compute the resulting state root (NextStateRoot) before a block is mined.
func validateBlockStructure(blocks []Block, block Block, cc *commitCtx) error {
	prev := blocks[len(blocks)-1]
	if block.Index != prev.Index+1 {
		return fmt.Errorf("bad index %d after %d", block.Index, prev.Index)
	}
	if block.PrevHash != prev.Hash {
		return errors.New("prev hash mismatch")
	}
	if block.Timestamp <= medianTimePast(blocks) {
		return errors.New("timestamp not after median-time-past")
	}
	// NetworkTime, not time.Now: a node whose own clock is skewed would
	// otherwise reject every block its peers produce (see nettime.go).
	if block.Timestamp > NetworkTime()+FutureDrift() {
		return errors.New("timestamp too far in the future")
	}
	if cp, ok := checkpointAt(block.Index); ok && block.Hash != cp {
		return fmt.Errorf("block %d violates checkpoint (hash does not match the pinned value)", block.Index)
	}
	if block.Bits != expectedBits(blocks, block.Index) {
		return fmt.Errorf("wrong pow target: bits %#x, want %#x", block.Bits, expectedBits(blocks, block.Index))
	}
	if block.BaseFee != expectedBaseFee(blocks, block.Index) {
		return fmt.Errorf("wrong base fee %d, want %d", block.BaseFee, expectedBaseFee(blocks, block.Index))
	}
	if err := checkCommitments(prev, block, cc); err != nil {
		return err
	}
	if !block.HasValidPoW() {
		return errors.New("invalid proof of work")
	}
	if MerkleRoot(block.Transactions) != block.MerkleRoot {
		return errors.New("merkle root mismatch")
	}
	if len(block.Transactions) == 0 {
		return errors.New("block has no coinbase transaction")
	}
	if len(block.Transactions) > MaxBlockTxs+1 {
		return errors.New("too many transactions")
	}
	if w := blockWeight(block); w > MaxBlockBytes {
		return fmt.Errorf("block too large: %d transaction bytes (max %d)", w, MaxBlockBytes)
	}
	// Bytes are not the only scarce resource a block spends: signature
	// verification is, and one multisig spend can cost as much of it as hundreds
	// of ordinary payments. Without a budget a block could take longer to check
	// than to produce, which every node on the network pays for (Bitcoin meters
	// the same thing as sigops).
	if ops := BlockVerifyOps(block.Transactions); ops > MaxBlockVerifyOps {
		return fmt.Errorf("block too expensive to verify: %d signature operations (max %d)", ops, MaxBlockVerifyOps)
	}
	coinbase := block.Transactions[0]
	if !coinbase.IsCoinbase() {
		return errors.New("first transaction must be coinbase")
	}
	if coinbase.To == "" {
		return errors.New("coinbase has no recipient")
	}
	return validateCoinbaseShape(coinbase, block.Index)
}

// validateCoinbaseShape pins the coinbase to the one form it is allowed to take:
// a recipient and an amount, nothing else. The coinbase is exempt from the
// per-byte base fee and from MaxBlockBytes (both meter the paid transactions), so
// its size needs its own cap or a miner could bloat every node's storage for
// free. The unused fields must be empty for the same reason a transaction may
// carry only one kind of authorization — they are committed by the block hash but
// mean nothing, so leaving them free only invites divergence between
// implementations. Every coinbase this code has ever produced (NewCoinbase sets
// exactly From/To/Amount) satisfies this.
func validateCoinbaseShape(cb Transaction, height uint64) error {
	if n := cb.Size(); n > MaxCoinbaseBytes {
		return fmt.Errorf("coinbase too large: %d bytes (max %d)", n, MaxCoinbaseBytes)
	}
	if len(cb.To) > MaxAddressBytes {
		return fmt.Errorf("coinbase recipient too long (%d > %d)", len(cb.To), MaxAddressBytes)
	}
	// The reward may not be paid INTO a name record or an asset supply record.
	// CheckTxSanity forbids every other transaction from naming a reserved state
	// key, but it never sees the coinbase, so a miner could credit a balance to
	// one. The next write to that record (a register, a renewal, a mint) stores
	// it without the balance, the block stops conserving supply, and every
	// candidate carrying such a transaction is refused — for a reason that
	// names no transaction, so the miner cannot drop the offender and try again.
	//
	// Unconditional rather than height-activated, on the same argument as the
	// rule in CheckTxSanity: such a key contains a NUL byte, which no wallet
	// produces, so no chain has a block this changes the validity of.
	if isReservedKey(cb.To) {
		return errors.New("coinbase may not pay a name record's or an asset supply record's state key")
	}
	// From UpgradeCheckedAddresses the coinbase recipient is held to the same
	// rule as every other recipient (checkTxAddresses defers it to here).
	if IsUpgradeActive(UpgradeCheckedAddresses, height) {
		if err := wallet.ValidateAddress(cb.To); err != nil {
			return fmt.Errorf("coinbase recipient address %q: %w", cb.To, err)
		}
	}
	if cb.Fee != 0 || cb.Expiry != 0 || cb.LockUntil != 0 {
		return errors.New("coinbase must not set fee, expiry or lock_until")
	}
	// The Nonce field is where the block height is bound once BIP34 is active; it
	// is the only field of the coinbase whose legal value depends on the block
	// carrying it (see UpgradeUniqueCoinbase).
	if IsUpgradeActive(UpgradeUniqueCoinbase, height) {
		if cb.Nonce != height {
			return fmt.Errorf("coinbase nonce %d must equal the block height %d", cb.Nonce, height)
		}
	} else if cb.Nonce != 0 {
		return errors.New("coinbase must not set nonce")
	}
	if cb.AssetID != "" || cb.Issue != nil || cb.AssetOp != nil {
		return errors.New("coinbase must not carry an asset")
	}
	if len(cb.PubKey) > 0 || len(cb.Signature) > 0 || len(cb.Signatures) > 0 {
		return errors.New("coinbase must not carry signatures")
	}
	if cb.Multisig != nil || cb.HTLC != nil || cb.Vault != nil || len(cb.Preimage) > 0 {
		return errors.New("coinbase must not carry an authorization script")
	}
	if cb.FeePayer != "" || len(cb.FeePayerPubKey) > 0 || len(cb.FeePayerSig) > 0 {
		return errors.New("coinbase must not carry a fee sponsor (it pays no fee)")
	}
	if len(cb.Memo) > MaxMemoBytes {
		return fmt.Errorf("coinbase memo too long (%d > %d)", len(cb.Memo), MaxMemoBytes)
	}
	return nil
}

// TxRejection identifies which transaction in a candidate block consensus
// refused, and why. Returning the position rather than just a message is what
// lets a miner recover: if a mempool transaction turns out to be unmineable,
// every block built on it is invalid, so the miner must be able to find and drop
// the offender instead of rebuilding the same doomed candidate forever.
type TxRejection struct {
	Index int // position in the block's transaction list
	Err   error
}

func (e *TxRejection) Error() string { return fmt.Sprintf("tx %d: %v", e.Index, e.Err) }
func (e *TxRejection) Unwrap() error { return e.Err }

// checkTxAtHeight applies the consensus rules that depend on the height a
// transaction is being included at, as opposed to the context-free ones in
// CheckTxSanity. Mempool.Select mirrors these for the block it is building, so
// the miner never selects a transaction its own rules would reject.
func checkTxAtHeight(tx Transaction, height uint64) error {
	if tx.IsExpiredAt(height) {
		return fmt.Errorf("expired (expiry %d < height %d)", tx.Expiry, height)
	}
	if tx.IsLockedAt(height) {
		return fmt.Errorf("not yet valid (lock_until %d > height %d)", tx.LockUntil, height)
	}
	if tx.HTLCRefundNotReady(height) {
		return fmt.Errorf("htlc refund before timeout (timeout %d > height %d)", tx.HTLC.Timeout, height)
	}
	if tx.HTLC != nil && tx.HTLC.Delay != 0 && !IsUpgradeActive(UpgradeCSV, height) {
		return errors.New("relative htlc delays are not active at this height")
	}
	if tx.IsScript() && !IsUpgradeActive(UpgradeCSV, height) {
		if seq, err := tx.ScriptSequence(); err == nil && seq != 0 {
			return errors.New("relative script delays are not active at this height")
		}
	}
	if tx.ScriptNotReady(height) {
		min, _ := tx.ScriptMinHeight()
		return fmt.Errorf("script height constraint unmet (needs height %d, this is %d)", min, height)
	}
	if tx.VaultHotNotReady(height) {
		return fmt.Errorf("vault hot-key spend before unlock (unlock %d > height %d)", tx.Vault.Unlock, height)
	}
	// Height-activated rule (consensus upgrade): vault-authorized spends.
	if tx.IsVault() && !IsUpgradeActive(UpgradeVault, height) {
		return errors.New("vault spends are not active at this height")
	}
	// Height-activated rule (consensus upgrade): minting and burning an existing
	// asset. Before this, a supply is fixed at issuance and holders can rely on
	// that, so switching it on changes what they are trusting.
	if tx.IsAssetOp() && !IsUpgradeActive(UpgradeAssetOps, height) {
		return errors.New("asset mint/burn operations are not active at this height")
	}
	// Height-activated rule (consensus upgrade): giving up minting (seal).
	if tx.IsAssetOp() && tx.AssetOp.Op == AssetOpSeal && !IsUpgradeActive(UpgradeAssetSupply, height) {
		return errors.New("sealing an asset's supply is not active at this height")
	}
	// A mint names the nonce of the issuance it derives its authority from, and
	// that issuance must already be behind the sender. Without this an issuer
	// could mint units of an id whose issuance is still ahead of it — minting a
	// million, moving them on, and only then issuing "a supply of 1" — and the
	// supply record created by that issuance would commit a total the real
	// holdings already exceed, which is the one thing the record is for.
	//
	// Tied to UpgradeAssetSupply because that is where the committed total
	// begins; below it a chain replays as it always did. An issuance at nonce N
	// leaves the account above N, so no mint of an issued asset is affected.
	if tx.IsAssetOp() && tx.AssetOp.Op == AssetOpMint && IsUpgradeActive(UpgradeAssetSupply, height) &&
		tx.AssetOp.IssueNonce >= tx.Nonce {
		return fmt.Errorf("mint names issuing nonce %d, which is not before this transaction's nonce %d",
			tx.AssetOp.IssueNonce, tx.Nonce)
	}
	// Height-activated rule (consensus upgrade): script-authorized spends.
	if tx.IsScript() && !IsUpgradeActive(UpgradeScript, height) {
		return errors.New("script-authorized spends are not active at this height")
	}
	// One id per script spend is not a rule here: a witness is held as bytes,
	// so it has no second spelling to mutate (see UpgradeCanonicalWitness).
	// Height-activated rule (consensus upgrade): name-service operations.
	if tx.IsNameOp() && !IsUpgradeActive(UpgradeNameService, height) {
		return errors.New("name-service operations are not active at this height")
	}
	// Height-activated rule (consensus upgrade): non-fungible issuance.
	if tx.Issue.IsNonFungible() && !IsUpgradeActive(UpgradeNonFungible, height) {
		return errors.New("non-fungible asset issuance is not active at this height")
	}
	if tx.Issue != nil && tx.Issue.Fixed && !IsUpgradeActive(UpgradeIssueFixed, height) {
		return errors.New("fixed-supply issuance is not active at this height")
	}
	if (tx.Confidential != nil || len(tx.Stealth) > 0) && !IsUpgradeActive(UpgradeConfidential, height) {
		return errors.New("confidential amounts and stealth addresses are not active at this height")
	}
	// Height-activated rule (consensus upgrade): fee sponsorship.
	if tx.IsSponsored() && !IsUpgradeActive(UpgradeFeeSponsor, height) {
		return errors.New("fee sponsorship is not active at this height")
	}
	// Height-activated rule (consensus upgrade): multi-recipient transfers are
	// only valid from their activation height, so the whole network starts
	// accepting them together rather than splitting over whether a block is valid.
	if tx.IsMultiOutput() && !IsUpgradeActive(UpgradeMultiOutput, height) {
		return errors.New("multi-output transfers are not active at this height")
	}
	// Height-activated rule (consensus upgrade): every address must be a
	// well-formed, checksummed one. This is the only rule that stops a client bug
	// from burning coin to a typo — client-side validation is a convention, and
	// consensus has never enforced it (see UpgradeCheckedAddresses).
	if IsUpgradeActive(UpgradeCheckedAddresses, height) {
		if err := checkTxAddresses(tx); err != nil {
			return err
		}
	}
	// Height-activated rule (consensus upgrade): once UpgradeDustLimit is in
	// force, coin transfers below DustThreshold are rejected. Off until an
	// activation height is scheduled, and never applies to asset/issue txs.
	if IsUpgradeActive(UpgradeDustLimit, height) && !tx.IsIssue() && !tx.IsAssetTransfer() {
		for _, amount := range tx.coinAmounts() {
			if amount > 0 && amount < DustThreshold {
				return fmt.Errorf("dust output: amount %d below dust threshold %d", amount, DustThreshold)
			}
		}
	}
	return nil
}

// applyTxsAndCoinbase applies a structurally-valid block's transactions and
// coinbase to `state` in place, returning an undo log. It performs the
// state-dependent checks (nonces, balances, coinbase amount) but NOT the
// structural ones (see validateBlockStructure) — so it can also be run on a
// state copy to compute a candidate block's resulting state root before mining.
func applyTxsAndCoinbase(state StateDB, blocks []Block, block Block, cache *ValidationCache) ([]undoEntry, error) {
	height := block.Index
	coinbase := block.Transactions[0]

	// set records the pre-change value before every mutation, so the undo log
	// (applied in reverse) restores the exact pre-block state.
	var undo []undoEntry
	set := func(addr string, acc Account) {
		prevAcc, existed := state.Lookup(addr)
		undo = append(undo, undoEntry{addr: addr, prev: prevAcc, existed: existed})
		// A released NAME is removed rather than stored empty, so a chain where
		// a name was claimed and given up commits the same state root as one
		// where it never existed. An empty record left behind would be
		// permanent state committing to nothing, and every node would carry it
		// forever.
		//
		// Only name keys: an ACCOUNT drained to exactly zero stays, because
		// dropping it would change the state root of every existing chain that
		// has one. The undo log records existence either way, so a reorg
		// restores whichever it was.
		if isNameKey(addr) && acc.isEmpty() {
			state.Delete(addr)
			return
		}
		state.Put(addr, acc)
	}
	fail := func(err error) ([]undoEntry, error) {
		applyUndo(state, undo)
		return nil, err
	}

	baseFee := block.BaseFee
	seen := make(map[string]bool)
	var tips, burned uint64
	for i := 1; i < len(block.Transactions); i++ {
		tx := block.Transactions[i]
		if tx.IsCoinbase() {
			return fail(&TxRejection{Index: i, Err: errors.New("only one coinbase transaction allowed")})
		}
		if err := CheckTxSanity(tx); err != nil {
			return fail(&TxRejection{Index: i, Err: err})
		}
		if err := checkTxAtHeight(tx, height); err != nil {
			return fail(&TxRejection{Index: i, Err: err})
		}
		if err := checkRelativeLocks(state, tx, height); err != nil {
			return fail(&TxRejection{Index: i, Err: err})
		}
		minFee := BaseFeeFor(tx, baseFee)
		if tx.Fee < minFee {
			return fail(&TxRejection{Index: i, Err: fmt.Errorf("fee %d below per-byte base fee %d (%d bytes × %d)", tx.Fee, minFee, tx.Size(), baseFee)})
		}
		h := tx.Hash()
		if seen[h] {
			return fail(&TxRejection{Index: i, Err: errors.New("duplicate transaction in block")})
		}
		seen[h] = true
		reserve := immatureCoinbase(blocks, height, tx.From)
		// A fee sponsor spends coin too, so its own immature coinbase is reserved
		// exactly as the sender's is — otherwise a miner could pay everyone's fees
		// out of a reward a reorg may yet take away.
		var payerReserve uint64
		if tx.IsSponsored() {
			payerReserve = immatureCoinbase(blocks, height, tx.FeePayer)
		}
		if err := applyTxTo(state, tx, height, reserve, payerReserve, set, cache); err != nil {
			return fail(&TxRejection{Index: i, Err: err})
		}
		tips += tx.Fee - minFee // base fee × size is burned; miner keeps only the tip
		burned += minFee
	}

	// Miner is paid the subsidy plus tips; the base-fee portion of every fee is
	// burned (never credited), permanently reducing the money supply.
	reward := BlockReward(height)
	if coinbase.Amount != reward+tips {
		return fail(fmt.Errorf("bad coinbase amount: got %d, want %d (reward %d + tips %d)",
			coinbase.Amount, reward+tips, reward, tips))
	}
	acc := state.Get(coinbase.To)
	if acc.Balance+coinbase.Amount < acc.Balance {
		return fail(errors.New("coinbase amount overflow"))
	}
	prev := acc.Balance
	acc.Balance += coinbase.Amount
	noteCredit(&acc, prev, height)
	set(coinbase.To, acc)

	// Everything above checks that each transaction is individually legal. This
	// checks the block as a whole: that applying it created exactly the subsidy
	// and destroyed exactly the base fees, and moved no asset into or out of
	// existence. An arithmetic slip anywhere in the application path shows up
	// here as a rejected block rather than as silent inflation (see
	// conservation.go).
	if err := checkConservation(state, undo, block.Transactions, reward, burned); err != nil {
		return fail(err)
	}
	return undo, nil
}

// NextStateRoot computes the state root a candidate block would commit to, by
// applying its transactions to a copy of current state. The miner calls it to
// fill block.StateRoot before mining (the root is part of the proof-of-work
// commitment). Errors if the candidate's transactions don't apply cleanly.
func (bc *Blockchain) NextStateRoot(candidate Block) (string, error) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	s := cloneState(bc.state)
	undo, err := applyTxsAndCoinbase(s, bc.blocks, candidate, bc.sigCache)
	if err != nil {
		return "", err
	}
	// A speculative root, so the committer is a throwaway positioned at the tip:
	// the nodes it writes are shared (they are content-addressed, so a candidate
	// that becomes the next block has already warmed the cache) but the
	// committer's own cursor must not move the chain's.
	if err := stateReadError(s); err != nil {
		return "", err
	}
	root := commitStateRoot(bc.commitCtxAt(len(bc.blocks)-1), s, undo)
	if err := stateReadError(s); err != nil {
		return "", err
	}
	return root, nil
}

// applyTxTo validates a single signed transfer against state and applies it via
// set (which records undo information). reserve is the sender's immature
// coinbase amount that must remain unspent (coinbase maturity).
func applyTxTo(state StateDB, tx Transaction, height, reserve, payerReserve uint64, set func(string, Account), cache *ValidationCache) error {
	if err := cache.Verify(tx); err != nil {
		return err
	}
	if tx.IsNameOp() {
		return applyNameOp(state, tx, height, reserve, payerReserve, set)
	}
	if tx.IsIssue() {
		return applyIssue(state, tx, height, reserve, payerReserve, set)
	}
	if tx.IsAssetOp() {
		return applyAssetOp(state, tx, height, reserve, payerReserve, set)
	}
	if tx.IsAssetTransfer() {
		return applyAssetTransfer(state, tx, reserve, payerReserve, set)
	}
	if tx.Confidential != nil {
		return applyConfidential(state, tx, height, reserve, payerReserve, set)
	}
	out, ok := tx.TotalOut()
	if !ok {
		return errors.New("outputs overflow")
	}
	if out == 0 && tx.Fee == 0 {
		return errors.New("empty transfer")
	}
	total := out + senderFee(tx)
	if total < out {
		return errors.New("amount+fee overflow")
	}
	sender := state.Get(tx.From)
	if tx.Nonce != sender.Nonce {
		return fmt.Errorf("bad nonce for %s: got %d, want %d", tx.From, tx.Nonce, sender.Nonce)
	}
	need := total + reserve
	if need < total {
		return errors.New("amount+fee+reserve overflow")
	}
	if sender.Balance < need {
		return fmt.Errorf("insufficient spendable balance for %s: have %d, need %d (%d immature)", tx.From, sender.Balance, total, reserve)
	}
	sender.Balance -= total
	sender.Nonce++
	noteDebit(&sender)
	set(tx.From, sender)
	if err := chargeSponsor(state, tx, payerReserve, set); err != nil {
		return err
	}

	// Credit each recipient in turn, reading state back every time so a repeated
	// recipient accumulates and a transaction paying its own sender nets correctly.
	for _, o := range tx.outputs() {
		recip := state.Get(o.To)
		if recip.Balance+o.Amount < recip.Balance {
			return errors.New("recipient balance overflow")
		}
		prev := recip.Balance
		recip.Balance += o.Amount
		noteCredit(&recip, prev, height)
		set(o.To, recip)
	}
	return nil
}

// applyIssue mints a new asset to the sender: it pays the coin fee (respecting
// coinbase maturity via reserve) and is credited Supply units of a fresh asset
// whose id is bound to (issuer, ticker, nonce).
func applyIssue(state StateDB, tx Transaction, height, reserve, payerReserve uint64, set func(string, Account)) error {
	if err := validTicker(tx.Issue.Ticker); err != nil {
		return err
	}
	if tx.Issue.Supply == 0 || tx.Issue.Supply > MaxAssetSupply {
		return fmt.Errorf("asset supply must be in 1..%d", MaxAssetSupply)
	}
	if tx.Issue.IsNonFungible() {
		if err := validMetadata(tx.Issue.Metadata.String()); err != nil {
			return err
		}
		if tx.Issue.Supply != 1 {
			return fmt.Errorf("a non-fungible asset has a supply of exactly 1, got %d", tx.Issue.Supply)
		}
	}
	sender := state.Get(tx.From)
	if tx.Nonce != sender.Nonce {
		return fmt.Errorf("bad nonce for %s: got %d, want %d", tx.From, tx.Nonce, sender.Nonce)
	}
	fee := senderFee(tx)
	need := fee + reserve
	if need < fee {
		return errors.New("fee+reserve overflow")
	}
	if sender.Balance < need {
		return fmt.Errorf("insufficient spendable balance for %s: have %d, need fee %d (%d immature)", tx.From, sender.Balance, fee, reserve)
	}
	sender.Balance -= fee
	sender.Nonce++
	noteDebit(&sender)
	id := IssuedAssetID(tx.From, tx.Nonce, tx.Issue)
	sender = sender.withAssetDelta(id, int64(tx.Issue.Supply))
	set(tx.From, sender)
	if IsUpgradeActive(UpgradeAssetSupply, height) {
		// From the upgrade on, the total is committed state (assetsupply.go).
		// A non-fungible token is fixed from birth; a fungible asset is open
		// until its issuer seals it.
		fixed := tx.Issue.IsNonFungible() || (tx.Issue.Fixed && IsUpgradeActive(UpgradeIssueFixed, height))
		set(assetSupplyKey(id), Account{Owner: tx.From, Supply: tx.Issue.Supply, Fixed: fixed})
	}
	return chargeSponsor(state, tx, payerReserve, set)
}

// applyAssetOp mints or burns units of an asset the sender issued.
//
// Authority is checked by reproducing the asset id from the sender and the
// operation's stated ticker and issuing nonce: an id that matches can only have
// been produced by that issuer (see asset.go). Nothing is looked up, so this is
// a pure function of the transaction and the sender's account, exactly like
// every other rule here.
func applyAssetOp(state StateDB, tx Transaction, height, reserve, payerReserve uint64, set func(string, Account)) error {
	op := tx.AssetOp
	if err := op.Validate(); err != nil {
		return err
	}
	if !op.AuthorizedBy(tx.From, tx.AssetID) {
		return fmt.Errorf("%s did not issue asset %s (the stated ticker and nonce do not derive it)", tx.From, tx.AssetID)
	}

	sender := state.Get(tx.From)
	if tx.Nonce != sender.Nonce {
		return fmt.Errorf("bad nonce for %s: got %d, want %d", tx.From, tx.Nonce, sender.Nonce)
	}
	fee := senderFee(tx)
	need := fee + reserve
	if need < fee {
		return errors.New("fee+reserve overflow")
	}
	if sender.Balance < need {
		return fmt.Errorf("insufficient coin for fee for %s: have %d, need %d (%d immature)", tx.From, sender.Balance, fee, reserve)
	}

	held := sender.Assets[tx.AssetID]
	// The committed total (assetsupply.go). Only an asset issued at or after
	// UpgradeAssetSupply has one; an older asset keeps the holding-only rule.
	var rec Account
	tracked := false
	if IsUpgradeActive(UpgradeAssetSupply, height) {
		rec, tracked = state.Lookup(assetSupplyKey(tx.AssetID))
	}
	var delta int64
	switch op.Op {
	case AssetOpMint:
		if tracked {
			if rec.Fixed {
				return fmt.Errorf("asset %s has a fixed supply: its issuer gave up minting", tx.AssetID)
			}
			if rec.Supply+op.Amount < rec.Supply || rec.Supply+op.Amount > MaxAssetSupply {
				return fmt.Errorf("minting %d would take asset %s's TOTAL supply (%d) past the %d cap",
					op.Amount, tx.AssetID, rec.Supply, MaxAssetSupply)
			}
		}
		// The cap is on the issuer's HOLDING, not the asset's total supply: units
		// the issuer transferred away are no longer counted, so this alone does
		// not bound the total. What it and the matching check on every transfer
		// credit (applyAssetTransfer) do guarantee is that no single holding can
		// pass MaxAssetSupply — which is what keeps the signed per-asset
		// arithmetic (withAssetDelta, conservation) from wrapping.
		if held+op.Amount < held || held+op.Amount > MaxAssetSupply {
			return fmt.Errorf("minting %d would take asset %s past the %d cap", op.Amount, tx.AssetID, MaxAssetSupply)
		}
		delta = int64(op.Amount)
	case AssetOpBurn:
		// An issuer may only burn what it HOLDS. Burning someone else's units
		// would be confiscation, which is a different feature and not this one.
		if held < op.Amount {
			return fmt.Errorf("cannot burn %d of asset %s: the issuer holds %d", op.Amount, tx.AssetID, held)
		}
		delta = -int64(op.Amount)
	case AssetOpSeal:
		// checkTxAtHeight refuses a seal below the activation height; this is
		// the state half of the rule.
		if !tracked {
			return fmt.Errorf("asset %s has no committed supply record (issued before %s), so it cannot be sealed",
				tx.AssetID, UpgradeAssetSupply)
		}
		if rec.Fixed {
			return fmt.Errorf("asset %s is already fixed", tx.AssetID)
		}
	default:
		return fmt.Errorf("unknown asset operation %q", op.Op)
	}

	sender.Balance -= fee
	sender.Nonce++
	noteDebit(&sender)
	if delta != 0 {
		sender = sender.withAssetDelta(tx.AssetID, delta)
	}
	set(tx.From, sender)
	if tracked {
		switch op.Op {
		case AssetOpMint:
			rec.Supply += op.Amount
		case AssetOpBurn:
			// Cannot underflow: the total includes the issuer's holding, which
			// covered the burn.
			rec.Supply -= op.Amount
		case AssetOpSeal:
			rec.Fixed = true
		}
		set(assetSupplyKey(tx.AssetID), rec)
	}
	return chargeSponsor(state, tx, payerReserve, set)
}

// applyAssetTransfer moves tx.Amount of asset tx.AssetID from sender to
// recipient. The fee is paid in coin (respecting coinbase maturity); the asset
// amount is checked against the sender's asset balance. Supplies are capped
// (MaxAssetSupply) so the arithmetic can't overflow.
func applyAssetTransfer(state StateDB, tx Transaction, reserve, payerReserve uint64, set func(string, Account)) error {
	if tx.Amount == 0 {
		return errors.New("empty asset transfer")
	}
	sender := state.Get(tx.From)
	if tx.Nonce != sender.Nonce {
		return fmt.Errorf("bad nonce for %s: got %d, want %d", tx.From, tx.Nonce, sender.Nonce)
	}
	fee := senderFee(tx)
	need := fee + reserve
	if need < fee {
		return errors.New("fee+reserve overflow")
	}
	if sender.Balance < need {
		return fmt.Errorf("insufficient coin for fee for %s: have %d, need %d (%d immature)", tx.From, sender.Balance, fee, reserve)
	}
	if sender.Assets[tx.AssetID] < tx.Amount {
		return fmt.Errorf("insufficient asset for %s: have %d, need %d", tx.From, sender.Assets[tx.AssetID], tx.Amount)
	}
	// The credit must not take the recipient's holding past MaxAssetSupply.
	// Without this an issuer could mint to the cap, transfer it all away, mint
	// again, and pile the units onto one holder until the balance wrapped mod
	// 2^64 — to any value the issuer liked, including zero. A self-transfer
	// nets to nothing and is exempt.
	if tx.To != tx.From {
		if have := state.Get(tx.To).Assets[tx.AssetID]; have+tx.Amount < have || have+tx.Amount > MaxAssetSupply {
			return fmt.Errorf("transfer of %d would take %s's holding of asset %s past the %d cap", tx.Amount, tx.To, tx.AssetID, MaxAssetSupply)
		}
	}
	sender.Balance -= fee
	sender.Nonce++
	noteDebit(&sender)
	sender = sender.withAssetDelta(tx.AssetID, -int64(tx.Amount))
	set(tx.From, sender)
	if err := chargeSponsor(state, tx, payerReserve, set); err != nil {
		return err
	}

	recip := state.Get(tx.To) // reflects the sender update when From == To
	recip = recip.withAssetDelta(tx.AssetID, int64(tx.Amount))
	set(tx.To, recip)
	return nil
}

// senderFee is the part of a transaction's fee that comes out of the SENDER's
// balance: all of it normally, none of it when a sponsor pays (see
// chargeSponsor). The fee itself is unchanged either way — the base-fee portion
// is still burned and the tip still goes to the miner; only who is debited moves.
func senderFee(tx Transaction) uint64 {
	if tx.IsSponsored() {
		return 0
	}
	return tx.Fee
}

// chargeSponsor debits a sponsored transaction's fee from the fee payer, subject
// to the payer's own coinbase-maturity reserve. It is a no-op for an unsponsored
// transaction.
//
// The sponsor's NONCE is deliberately untouched: it is not the sponsor's
// transaction. Replay is already impossible because the sponsor's signature
// covers the sender and the sender's nonce, which the ledger consumes exactly
// once — so a sponsorship is spent along with the transfer it paid for. Leaving
// the nonce alone also means sponsoring does not disturb transactions the payer
// has of its own in flight.
func chargeSponsor(state StateDB, tx Transaction, reserve uint64, set func(string, Account)) error {
	if !tx.IsSponsored() {
		return nil
	}
	payer := state.Get(tx.FeePayer)
	need := tx.Fee + reserve
	if need < tx.Fee {
		return errors.New("fee+reserve overflow")
	}
	if payer.Balance < need {
		return fmt.Errorf("fee sponsor %s cannot cover the fee: have %d, need %d (%d immature)",
			tx.FeePayer, payer.Balance, tx.Fee, reserve)
	}
	payer.Balance -= tx.Fee
	noteDebit(&payer)
	set(tx.FeePayer, payer)
	return nil
}

// applyUndo reverses a block's state changes by restoring recorded prior values
// in reverse order.
func applyUndo(state StateDB, undo []undoEntry) {
	for i := len(undo) - 1; i >= 0; i-- {
		u := undo[i]
		if u.existed {
			state.Put(u.addr, u.prev)
		} else {
			state.Delete(u.addr)
		}
	}
}

// cloneState is an independent copy of the ledger, for applying a block
// speculatively (a candidate's state root, a reorg checked before it is
// committed) without touching the live one.
func cloneState(s StateDB) StateDB { return s.Snapshot() }

// checkCommitments validates the two header commitments that are scheduled
// rather than always-on: the compact-filter root and the history accumulator.
//
// Both are checked BEFORE the proof of work, deliberately. The proof of work
// covers them, so a block whose commitment is wrong cannot have valid work
// either — but saying "wrong filter root" is a far more useful rejection than
// "invalid proof of work", and a peer sending the former is making a different
// mistake from one sending the latter.
func checkCommitments(prev, block Block, cc *commitCtx) error {
	if IsUpgradeActive(UpgradeFilterCommit, block.Index) {
		want, err := BlockFilterRoot(prev.FilterRoot, block)
		if err != nil {
			return fmt.Errorf("compute filter root: %w", err)
		}
		if block.FilterRoot != want {
			return fmt.Errorf("wrong filter root %s, want %s", short12(block.FilterRoot), short12(want))
		}
	} else if block.FilterRoot != "" {
		// A field nobody validates is a field anyone may fill. Rejecting it
		// before activation keeps the pre-upgrade block hash exactly what it was.
		return errors.New("filter root set before the commitment upgrade activates")
	}

	if IsUpgradeActive(UpgradeHistoryRoot, block.Index) {
		// An empty expectation means the accumulator was unavailable to this
		// caller, not that the root should be empty — skip rather than reject,
		// the same way a missing trie node falls back instead of failing.
		if want := cc.expectedHistoryRoot(); want != "" && block.HistoryRoot != want {
			return fmt.Errorf("wrong history root %s, want %s", short12(block.HistoryRoot), short12(want))
		}
	} else if block.HistoryRoot != "" {
		return errors.New("history root set before the accumulator upgrade activates")
	}
	return nil
}

// NextCommitments returns the filter root and history root a candidate block
// must carry, for a miner to fill in before it starts hashing.
//
// Both depend only on fields fixed before the nonce search — the candidate's
// transactions, its merkle root and its parent — which is precisely why they
// can be inside the proof-of-work preimage at all. Set MerkleRoot on the
// candidate before calling: the filter is keyed on it (see filterKeyFor).
//
// Either value is "" when its upgrade is not active at the candidate's height,
// which is also what the header must then carry.
func (bc *Blockchain) NextCommitments(candidate Block) (filterRoot, historyRoot string, err error) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	tip := bc.blocks[len(bc.blocks)-1]
	if IsUpgradeActive(UpgradeFilterCommit, candidate.Index) {
		filterRoot, err = BlockFilterRoot(tip.FilterRoot, candidate)
		if err != nil {
			return "", "", err
		}
	}
	if IsUpgradeActive(UpgradeHistoryRoot, candidate.Index) && bc.history != nil {
		historyRoot = bc.history.Root()
	}
	return filterRoot, historyRoot, nil
}

// HistoryRoot is the accumulator root as of the tip — the value the NEXT block
// commits. Exposed so a client can check a proof it was served against a value
// it computed, and for /info.
func (bc *Blockchain) HistoryRoot() string {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if bc.history == nil {
		return EmptyMMRRoot
	}
	return bc.history.Root()
}

// ProveAncestry proves that the block at `height` is in the chain committed by
// the header at `asOf`, in O(log n) hashes rather than the O(n) headers the
// chain itself would take.
//
// The accumulator a header commits covers the blocks BELOW it, so asOf must be
// strictly greater than height. The proof is checked against
// blocks[asOf].HistoryRoot, which a light client takes from a header whose
// proof of work it has verified.
func (bc *Blockchain) ProveAncestry(height, asOf uint64) (AncestryProof, error) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if asOf >= uint64(len(bc.blocks)) {
		return AncestryProof{}, fmt.Errorf("height %d is above the tip", asOf)
	}
	if height >= asOf {
		return AncestryProof{}, fmt.Errorf("a header commits the blocks BELOW it: %d is not below %d", height, asOf)
	}
	if !IsUpgradeActive(UpgradeHistoryRoot, asOf) {
		return AncestryProof{}, errors.New("the history accumulator is not active at that height")
	}
	if !inHistory(height) {
		// Genesis is not a leaf (see inHistory): it is the chain's axiom, already
		// known to every node, so there is nothing for a proof to establish.
		if height == 0 {
			return AncestryProof{}, errors.New("genesis is not in the accumulator: every node has it already")
		}
		return AncestryProof{}, errors.New("that block is below the accumulator's activation height")
	}
	// The range the header at asOf commits covers the activated blocks strictly
	// below it, in order; the leaf's position is its offset within that run.
	var leaves []string
	var position uint64
	found := false
	for i := uint64(0); i < asOf; i++ {
		b := bc.blocks[i]
		if !inHistory(b.Index) {
			continue
		}
		if b.Index == height {
			position = uint64(len(leaves))
			found = true
		}
		leaves = append(leaves, b.Hash)
	}
	if !found {
		return AncestryProof{}, fmt.Errorf("block %d is not in the range committed at %d", height, asOf)
	}
	p, err := BuildAncestryProof(leaves, position)
	if err != nil {
		return AncestryProof{}, err
	}
	p.Height = height
	return p, nil
}

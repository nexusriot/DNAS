package core

import (
	"errors"
	"fmt"
	"math/big"
)

// Snapshot is the full account state as of a block height, together with that
// block's header. Because the header commits a StateRoot (a merkle root of the
// sorted account set) and is covered by proof of work, a snapshot is verifiable
// *trustlessly*: recompute the state root from the accounts and check it equals
// the (PoW-verified, ideally checkpointed) header's StateRoot. This lets a new
// node bootstrap from a recent trusted point — its balances proven, not trusted —
// without replaying the whole chain from genesis.
type Snapshot struct {
	Height   uint64             `json:"height"`
	Header   Header             `json:"header"`
	Accounts map[string]Account `json:"accounts"`
}

// SnapshotAt returns the account state as of the given height, rolling current
// state back through the undo logs on a copy (the live chain is untouched). ok is
// false if height is beyond the tip.
func (bc *Blockchain) SnapshotAt(height uint64) (Snapshot, bool) {
	s, err := bc.SnapshotAtChecked(height)
	return s, err == nil
}

// ErrSnapshotTooOld is returned when a snapshot is asked for at a height whose
// undo history this node has discarded (pruned, offloaded, or below a snapshot
// it was itself seeded from).
var ErrSnapshotTooOld = errors.New("this node no longer holds the undo history needed to reconstruct that height")

// SnapshotAtChecked is SnapshotAt that says why it cannot answer.
//
// It rolls the current state back through the undo logs, and a node that prunes
// or offloads has dropped the undo logs below its window. Rolling back through
// a nil one is not an error to the loop — it simply changes nothing — so the
// old version returned a snapshot of the WRONG state for such a height, which a
// fast-syncing client would then reject against the header's state root at best.
// It now refuses instead.
func (bc *Blockchain) SnapshotAtChecked(height uint64) (Snapshot, error) {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if height >= uint64(len(bc.blocks)) {
		return Snapshot{}, errors.New("no such height")
	}
	if height < bc.undoFloor {
		return Snapshot{}, fmt.Errorf("%w (height %d, undo history starts above %d)", ErrSnapshotTooOld, height, bc.undoFloor)
	}
	state := cloneState(bc.state)
	for i := len(bc.blocks) - 1; i > int(height); i-- {
		applyUndo(state, bc.undos[i])
	}
	return Snapshot{Height: height, Header: bc.blocks[height].Header(), Accounts: stateAsMap(state)}, nil
}

// VerifySnapshot checks a snapshot is internally consistent and trustworthy: the
// header carries valid proof of work, its index matches the claimed height, and
// the account set hashes to the header's committed StateRoot. It does not prove
// the header is on the most-work chain — a caller pairs it with a PoW-verified
// header chain and, ideally, a checkpoint pinned at that height.
func VerifySnapshot(s Snapshot) error {
	if s.Header.Index != s.Height {
		return fmt.Errorf("snapshot height %d does not match header index %d", s.Height, s.Header.Index)
	}
	if !s.Header.HasValidPoW() {
		return errors.New("snapshot header fails proof of work")
	}
	if root := stateRoot(memStateOf(s.Accounts)); root != s.Header.StateRoot {
		return errors.New("account set does not hash to the header state root")
	}
	// Hashing to the root does not by itself pin the accounts: the leaf
	// encoding is only unambiguous over well-formed ones (accountIsCanonical).
	for addr, acc := range s.Accounts {
		if err := accountIsCanonical(acc); err != nil {
			return fmt.Errorf("account %q: %w", addr, err)
		}
	}
	return nil
}

// NewFromSnapshot builds an in-memory chain seeded at a verified snapshot without
// replaying history. Blocks 0..height are header-only placeholders taken from the
// PoW-verified header chain — enough for linkage, timestamps and the LWMA
// retarget — while account state is the snapshot's, and cumulative work is summed
// over the placeholder headers. Normal AddBlock/sync then extends it above the
// snapshot. `headers` must be the contiguous, valid header chain from genesis
// through the snapshot height, with headers[height] == snapshot.Header. Because
// reorgs below the snapshot are refused by the finality guards (MaxReorgDepth /
// checkpoints), the pruned bodies below it are never needed.
func NewFromSnapshot(s Snapshot, headers []Header) (*Blockchain, error) {
	return NewFromSnapshotWithBodies(s, headers, nil)
}

// SnapshotBodiesFrom is the first height whose body a chain bootstrapped from a
// snapshot at `height` needs in order to validate the next block exactly as a
// full node would: the range SnapshotBodiesFrom(height)..height.
//
// Two consensus rules read BODIES below the block being validated, not just
// headers. The coinbase-maturity reserve sums the coinbases of the last
// CoinbaseMaturity blocks, and the base fee is derived from the parent's
// fullness. A header-only placeholder answers both with "nothing": an immature
// coinbase reads as mature (so a block spending it is accepted here and
// refused everywhere else) and a non-empty parent reads as empty (so the next
// base fee is derived differently and the network's next block is refused
// here). Either is a fork off the network on the very first block above the
// snapshot.
func SnapshotBodiesFrom(height uint64) uint64 {
	if height+1 <= CoinbaseMaturity {
		return 1 // genesis has no coinbase to reserve and is never a parent body that matters
	}
	return height + 1 - CoinbaseMaturity
}

// NewFromSnapshotWithBodies is NewFromSnapshot with the recent block bodies a
// faithful bootstrap needs (see SnapshotBodiesFrom): `recent` must be exactly
// the blocks SnapshotBodiesFrom(s.Height)..s.Height, in order. Each is checked
// against the proof-of-work-verified header at its height — same header, and
// transactions that hash to its merkle root — so a body is exactly as
// trustworthy as the header chain, and installed in place of the placeholder.
//
// nil is accepted for callers that have no bodies to give, and yields the old
// placeholder-only chain: correct for answering balance queries at the
// snapshot, but not guaranteed to validate the next few blocks the way the rest
// of the network does.
func NewFromSnapshotWithBodies(s Snapshot, headers []Header, recent []Block) (*Blockchain, error) {
	if err := VerifySnapshot(s); err != nil {
		return nil, err
	}
	// The emptiness check is separate because s.Height+1 wraps to zero at the top
	// of the range, where an empty slice would pass the length test below and
	// then be indexed.
	if len(headers) == 0 || uint64(len(headers)) != s.Height+1 {
		return nil, fmt.Errorf("need %d headers through the snapshot height, got %d", s.Height+1, len(headers))
	}
	if headers[0].Hash != GenesisBlock().Hash {
		return nil, errors.New("header chain does not start at the canonical genesis")
	}
	if err := ValidateHeaderChain(headers[1:], headers[0].Hash, 0); err != nil {
		return nil, fmt.Errorf("invalid header chain: %w", err)
	}
	// ValidateHeaderChain checks each header against the target it STATES,
	// whose only floor is PowLimit. A snapshot is a claim about balances that
	// nothing below it re-derives, so the chain carrying it must have cost
	// what the real one cost: every header's Bits must be the retarget's. This
	// used to be left to the CLI caller, so any other caller of the library
	// accepted a chain forged at the easiest target in a fraction of a second.
	if err := ValidateHeaderDifficulty(headers, 1); err != nil {
		return nil, fmt.Errorf("invalid header chain difficulty: %w", err)
	}
	if headers[s.Height].Hash != s.Header.Hash {
		return nil, errors.New("header at the snapshot height does not match the snapshot")
	}

	blocks := make([]Block, len(headers))
	undos := make([][]undoEntry, len(headers))
	work := new(big.Int)
	for i, h := range headers {
		blocks[i] = BlockFromHeader(h) // header-only placeholder (pruned body)
		work.Add(work, BlockWork(h.Bits))
	}
	if recent != nil {
		from := SnapshotBodiesFrom(s.Height)
		want := 0
		if s.Height >= from {
			want = int(s.Height - from + 1)
		}
		if len(recent) != want {
			return nil, fmt.Errorf("need the %d block bodies %d..%d below the snapshot, got %d", want, from, s.Height, len(recent))
		}
		for i, b := range recent {
			h := from + uint64(i)
			if b.Index != h || b.Header() != headers[h] {
				return nil, fmt.Errorf("body at height %d does not match the verified header there", h)
			}
			if len(b.Transactions) == 0 || MerkleRoot(b.Transactions) != b.MerkleRoot {
				return nil, fmt.Errorf("body at height %d: transactions do not hash to the header's merkle root", h)
			}
			blocks[h] = b
		}
	}
	state := cloneState(memStateOf(s.Accounts))
	// The bodies below the snapshot are pruned, so the burn they contain cannot be
	// summed directly. It is implied instead: everything minted that is no longer
	// held by an account was burned. The accounts come from the snapshot, whose
	// state root the caller has already verified against a PoW-checked header, so
	// this seed is as trustworthy as the balances themselves.
	var burned uint64
	if minted := CumulativeSubsidy(s.Height); minted > totalBalance(state) {
		burned = minted - totalBalance(state)
	}
	bc := &Blockchain{
		blocks:  blocks,
		state:   state,
		work:    work,
		undos:   undos, // all nil: no reorg below the snapshot is permitted
		txIndex: buildTxIndex(blocks),
		byHash:  buildHashIndex(blocks),
		assets:  buildAssetIndex(blocks),
		burned:  burned,
		// The bodies below the snapshot were never seen, so their filter
		// commitments cannot be folded: this node's filter-header chain starts
		// above the snapshot, and it says so rather than serving values that would
		// match no other node (see cfilter.go).
		undoFloor:     s.Height,
		filterBase:    s.Height + 1,
		filterHeaders: nil,
		sigCache:      NewValidationCache(DefaultValidationCacheSize),
		nodes:         NewBoundedNodeStore(DefaultTrieCacheNodes),
		history:       &MMR{},
	}
	// The snapshot's headers carry the votes that were cast below it, so a
	// deployment that locked in before the snapshot stays locked in after it.
	bc.refreshDeploymentsLocked()
	// The accumulator is over block HASHES, which the header-only placeholders
	// carry — so a fast-synced node rebuilds it in full even though it never saw
	// the bodies. Ancestry stays provable below the snapshot; only the bodies,
	// and what is derived from them, are missing.
	bc.history = bc.rebuildHistoryTo(len(bc.blocks) - 1)
	return bc, nil
}

// BlockFromHeader returns a header-only block: every header field is set, and
// Transactions is empty.
//
// It is exported because it is the ONE place that knows how to widen a Header
// back into a Block, and getting that wrong is silent. Two callers used to
// spell it out by hand — the pruning placeholder here, and compact-block
// reconstruction in the node — and both forgot the scheduled commitments, so
// both produced a block whose stored hash no longer recomputed: a pruned height
// whose header failed its own proof-of-work check, and a compactly-relayed
// block every node rejected. A header field added later must only have to be
// added here.
func BlockFromHeader(h Header) Block {
	return Block{
		Version:    h.Version,
		Index:      h.Index,
		Timestamp:  h.Timestamp,
		PrevHash:   h.PrevHash,
		MerkleRoot: h.MerkleRoot,
		StateRoot:  h.StateRoot,
		BaseFee:    h.BaseFee,
		Bits:       h.Bits,
		Nonce:      h.Nonce,
		Hash:       h.Hash,
		// The scheduled commitments are part of the proof-of-work preimage from
		// their activation height on, so a placeholder that dropped them would
		// carry a header whose stored Hash no longer recomputes — HasValidPoW
		// false on a block the chain had already accepted. Every pruned height
		// on a chain running these upgrades was that: a snapshot taken there was
		// rejected by the node that wrote it, `db verify` failed, and a header
		// served to a light client did not match its own hash.
		FilterRoot:  h.FilterRoot,
		HistoryRoot: h.HistoryRoot,
	}
}

package core

import (
	"fmt"
	"os"
	"path/filepath"
)

// CreateFromSnapshot is NewFromSnapshotWithBodies that also PERSISTS what it
// built, so a fast-synced node does not have to be fast-synced again.
//
// Until this existed `dnas fastsync` verified a snapshot, validated the blocks
// above it, printed the balances and discarded all of it: a pruning node's
// compacted store already had exactly the right shape, and the work of
// establishing it was thrown away every run. The store written here IS that
// shape — header-only records below the snapshot, the bodies the next block
// needs to validate the way every full node does (SnapshotBodiesFrom), and the
// verified state in a sidecar — so `dnas node -db path` opens it through the
// ordinary pruned-store path and carries on.
//
// The returned chain is attached to the store: every block added to it is
// appended, which is how the blocks above the snapshot get written.
//
// Order is what makes it crash-safe, and it is the order a compaction uses. The
// sidecar is made durable first; the log is staged beside the real path and
// renamed into place last, so a crash leaves either nothing at path (retry) or
// a complete store. A store left holding a log and no sidecar cannot happen.
//
// path must not already hold a chain: installing a snapshot over history would
// be a reorg with no fork choice behind it, so it is refused rather than
// guessed at.
func CreateFromSnapshot(path string, s Snapshot, headers []Header, recent []Block) (*Blockchain, error) {
	if fi, err := os.Stat(path); err == nil && fi.Size() > 0 {
		return nil, fmt.Errorf("%s already holds a chain; fast-sync into a fresh store (or delete it first)", path)
	}
	bc, err := NewFromSnapshotWithBodies(s, headers, recent)
	if err != nil {
		return nil, err
	}
	if recent == nil {
		// The store must carry the bodies a reopen needs; a placeholder-only
		// seed would reopen as a chain that validates differently from the
		// network on its first block (see SnapshotBodiesFrom).
		return nil, fmt.Errorf("a persisted snapshot needs the %d..%d block bodies below it",
			SnapshotBodiesFrom(s.Height), s.Height)
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	if err := writeStateSnapshotFile(path, s); err != nil {
		return nil, err
	}
	offsets, size, err := writeCompacted(path, bc.blocks)
	if err != nil {
		return nil, err
	}
	if err := os.Rename(compactionTmp(path), path); err != nil {
		discardCompaction(path)
		return nil, fmt.Errorf("install the store: %w", err)
	}
	_ = syncDir(filepath.Dir(path))
	f, err := os.OpenFile(path, os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("reopen the store: %w", err)
	}
	bc.store = &blockStore{path: path, f: f, offsets: offsets, size: size}
	bc.storePath = path
	// Everything below the snapshot is already header-only on disk, so the
	// first compaction need not redo it (the same bookkeeping openPrunedStore does).
	bc.storeCompactedTo = SnapshotBodiesFrom(s.Height)
	return bc, nil
}

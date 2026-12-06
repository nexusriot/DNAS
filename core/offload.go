package core

import (
	"container/list"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
)

// Block bodies off the heap.
//
// A Blockchain holds its blocks in a slice, so a long chain costs its whole
// size in RAM: roughly a megabyte a block at the relay limit. Pruning bounds
// that by THROWING AWAY old bodies, which is the right trade for a node that
// only validates and the wrong one for a node that serves history — an archive,
// an explorer, a node backing an exchange.
//
// Offloading is the other trade. The block log already holds every body, and it
// is already indexed by height (blockStore.offsets), so a body does not need to
// ALSO be resident to be available. A node with an offload window keeps the
// last `offloadKeep` bodies in memory and replaces every older one with the same
// header-only placeholder a pruned node uses; the difference is that the record
// on disk stays whole and a read of a cold height fetches it.
//
// What stays resident, and why that is the bound rather than a loophole:
//
//   - every header — linkage, median-time-past, the retarget and the header
//     commitments all read them, and they are what a light client is served;
//   - the transaction index (txid -> height, position): one entry per
//     transaction, no body, which is what makes "where is this transaction?" a
//     map hit instead of a scan of a disk log;
//   - the account state (a ledger choice of its own: -diskstate moves it).
//
// What does not: the transactions of every block below the window, and the undo
// log for them. No reorg may reach below MaxReorgDepth, and MinPruneKeep is
// above it, so nothing validation needs is ever cold — a cold body is only ever
// READ, to serve a peer, an API call or a filter, never replayed.
//
// It is exclusive with pruning. Pruning compacts the log down to header-only
// records, which would destroy exactly what this reads back.

// coldCacheEntries bounds how many cold blocks stay decoded after a read. A
// peer catching up asks for ranges, a explorer page asks for a handful: this
// is enough that the second request for the same block does not touch the disk,
// and small enough that it cannot be mistaken for the thing being removed.
const coldCacheEntries = 64

// coldCache is a small LRU of decoded cold blocks.
type coldCache struct {
	mu    sync.Mutex
	cap   int
	byH   map[uint64]*list.Element
	order *list.List // front = most recently used
	reads uint64     // blocks fetched from disk
	hits  uint64     // reads served from the cache
	fails uint64     // reads that failed or did not match the header
}

type coldEntry struct {
	height uint64
	block  Block
}

func newColdCache(capacity int) *coldCache {
	return &coldCache{cap: capacity, byH: map[uint64]*list.Element{}, order: list.New()}
}

func (c *coldCache) get(h uint64) (Block, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byH[h]; ok {
		c.order.MoveToFront(el)
		c.hits++
		return el.Value.(*coldEntry).block, true
	}
	return Block{}, false
}

func (c *coldCache) put(h uint64, b Block) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	if el, ok := c.byH[h]; ok {
		el.Value.(*coldEntry).block = b
		c.order.MoveToFront(el)
		return
	}
	c.byH[h] = c.order.PushFront(&coldEntry{height: h, block: b})
	for c.order.Len() > c.cap {
		last := c.order.Back()
		delete(c.byH, last.Value.(*coldEntry).height)
		c.order.Remove(last)
	}
}

func (c *coldCache) fail() {
	c.mu.Lock()
	c.fails++
	c.mu.Unlock()
}

// forgetFrom drops cached blocks at or above h, for a reorg that rewrote them.
func (c *coldCache) forgetFrom(h uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for height, el := range c.byH {
		if height >= h {
			delete(c.byH, height)
			c.order.Remove(el)
		}
	}
}

// OffloadStats reports how the cold store is being used. Without it "bodies are
// off the heap" is a claim; with it an operator can see whether the window is
// too small for their traffic (reads climbing while hits do not).
type OffloadStats struct {
	Keep   uint64 `json:"keep"`    // bodies kept resident; 0 = offloading is off
	ColdTo uint64 `json:"cold_to"` // heights below this have no resident body
	Reads  uint64 `json:"reads"`   // cold bodies fetched from the log
	Hits   uint64 `json:"hits"`    // cold reads served from the small cache
	Errors uint64 `json:"errors"`  // cold reads that failed or failed to match their header
}

// EnableOffload turns on body offloading, keeping the most recent `keep` bodies
// resident. A keep below MinPruneKeep is raised to it, for the reason pruning
// raises it: a reorg replays the bodies it disconnects, so a node whose window
// is shallower than a reorg can reach could not follow the chain it must follow.
//
// It needs a block log to read from and refuses a chain that prunes, since
// pruning compacts the very records a cold read depends on. It offloads what
// already qualifies and stays on as blocks connect. The returned value is the
// window actually in force.
func (bc *Blockchain) EnableOffload(keep uint64) (uint64, error) {
	if keep < MinPruneKeep {
		keep = MinPruneKeep
	}
	bc.mu.Lock()
	defer bc.mu.Unlock()
	if bc.store == nil {
		return 0, errors.New("offloading bodies needs a block log (-db): there is nowhere to read them back from")
	}
	if bc.pruneKeep != 0 {
		return 0, errors.New("offloading bodies and pruning them are exclusive: pruning rewrites the log to header-only records")
	}
	bc.armOffloadLocked(keep)
	bc.offloadLocked()
	return keep, nil
}

// armOffloadLocked sets the window up. It records which heights genuinely have
// no body anywhere (a fast-synced or pruned store opens with a header-only
// prefix) BEFORE anything is offloaded, because after that a placeholder in
// memory no longer means a missing body. bc.mu held for writing.
func (bc *Blockchain) armOffloadLocked(keep uint64) {
	bc.goneBelow = bc.bodyHeightLocked()
	bc.offloadKeep = keep
	if bc.coldTo < bc.goneBelow {
		bc.coldTo = bc.goneBelow
	}
	if bc.cold == nil {
		bc.cold = newColdCache(coldCacheEntries)
	}
}

// OffloadKeep reports the resident body window, or 0 when offloading is off.
func (bc *Blockchain) OffloadKeep() uint64 {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	return bc.offloadKeep
}

// OffloadStats returns the cold-store counters (zero value when off).
func (bc *Blockchain) OffloadStats() OffloadStats {
	bc.mu.RLock()
	defer bc.mu.RUnlock()
	if bc.offloadKeep == 0 || bc.cold == nil {
		return OffloadStats{}
	}
	bc.cold.mu.Lock()
	defer bc.cold.mu.Unlock()
	return OffloadStats{
		Keep: bc.offloadKeep, ColdTo: bc.coldTo,
		Reads: bc.cold.reads, Hits: bc.cold.hits, Errors: bc.cold.fails,
	}
}

// offloadLocked drops the resident body of every block deeper than the window,
// leaving the record on disk and every index entry in place. bc.mu held for
// writing; a no-op when offloading is off.
func (bc *Blockchain) offloadLocked() {
	if bc.offloadKeep == 0 {
		return
	}
	tip := bc.blocks[len(bc.blocks)-1].Index
	if tip < bc.offloadKeep {
		return
	}
	cutoff := tip - bc.offloadKeep
	start := bc.coldTo
	if start < 1 {
		start = 1
	}
	for i := start; i < cutoff && i < uint64(len(bc.blocks)); i++ {
		if b := bc.blocks[i]; !b.IsPlaceholder() {
			bc.blocks[i] = BlockFromHeader(b.Header())
		}
		bc.undos[i] = nil // no reorg may reach here (see MinPruneKeep)
		if i > bc.undoFloor {
			bc.undoFloor = i
		}
	}
	if cutoff > bc.coldTo {
		bc.coldTo = cutoff
	}
}

// ErrBodyUnavailable is returned when a block body this node SHOULD have —
// one offloaded to the block log rather than pruned — cannot be read back: the
// read failed, or the record does not match the header the chain holds.
//
// It is deliberately distinct from ErrPrunedBody (the body is gone by design)
// and from "not found" (no such block or transaction): a caller serving a peer
// or an API client should report it as a local storage fault, not as an answer
// about the chain.
var ErrBodyUnavailable = errors.New("block body unavailable: reading it back from the block log failed")

// bodyLockedErr returns the block at height with its body, fetching it from
// the log when it is cold.
//
// A height that has no body ANYWHERE — pruned, or below a fast-sync snapshot —
// comes back as the header-only placeholder with a nil error: that is the
// node's documented shape, and callers test IsPlaceholder for it. A cold body
// whose record cannot be read, or does not match the header the chain holds,
// is an error wrapping ErrBodyUnavailable (and is counted). It used to come
// back as the placeholder too, which every caller then treated as "pruned":
// BlocksRange served empty bodies to a syncing peer, FindTxProof could answer
// Found with no proof, and Save exported a chain Load could not replay.
//
// bc.mu held (read is enough). height must be < len(bc.blocks).
func (bc *Blockchain) bodyLockedErr(height uint64) (Block, error) {
	b := bc.blocks[height]
	if bc.offloadKeep == 0 || height == 0 || height >= bc.coldTo || !b.IsPlaceholder() {
		return b, nil
	}
	if height < bc.goneBelow || bc.store == nil {
		return b, nil // no body exists to fetch
	}
	if got, ok := bc.cold.get(height); ok {
		return got, nil
	}
	got, err := bc.store.readBlock(height)
	if err == nil && (got.Hash != b.Hash || got.Index != height) {
		err = fmt.Errorf("record is block %d/%.16s, the chain holds %.16s", got.Index, got.Hash, b.Hash)
	}
	if err != nil {
		bc.cold.fail()
		return b, fmt.Errorf("%w (height %d): %v", ErrBodyUnavailable, height, err)
	}
	bc.cold.put(height, got)
	return got, nil
}

// bodyLocked is bodyLockedErr for the callers whose answer is ADVISORY and for
// which a placeholder is already an honest "no body here": a statistics window,
// a filter (served only from a body; see BlockFilterAt), an address-history
// page. A failed read is still counted in OffloadStats.Errors. Anything that
// hands a body to someone who will rely on it — a peer, a proof, an export —
// uses bodyLockedErr instead. bc.mu held.
func (bc *Blockchain) bodyLocked(height uint64) Block {
	b, _ := bc.bodyLockedErr(height)
	return b
}

// readBlock decodes the record for the block at the given height.
//
// It takes the store's lock only to read where the record is; the read itself
// is a positioned read, which is safe beside an append (appends write past
// every offset this can ask for) and beside other reads. A reorg or a
// compaction rewrites the file, but both run under the chain's write lock and
// this runs under its read lock, so the two never overlap.
func (s *blockStore) readBlock(height uint64) (Block, error) {
	s.mu.Lock()
	if height >= uint64(len(s.offsets)) {
		s.mu.Unlock()
		return Block{}, fmt.Errorf("no record for height %d", height)
	}
	off := s.offsets[height]
	f := s.f
	s.mu.Unlock()

	var lenBuf [4]byte
	if _, err := f.ReadAt(lenBuf[:], off); err != nil {
		return Block{}, err
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	if n == 0 || uint64(n) > maxStoredBlockBytes {
		return Block{}, fmt.Errorf("record at %d has an impossible length %d", off, n)
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, off+4); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return Block{}, err
	}
	return decodeStoredBlock(buf)
}

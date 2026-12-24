package node

import (
	"fmt"
	"time"

	"github.com/nexusriot/DNAS/core"
)

// Catching up used to be entirely reactive: a peer's announcement triggered a
// headers request, the headers triggered a block request, and the blocks were
// applied. Nothing watched whether the answers ever came. A peer that replies to
// pings — so the idle timeout never fires — but silently stops serving bodies
// would stall a node's sync indefinitely, and a mining node in that state keeps
// building on its stale tip, forking itself off the network.
//
// This file adds the missing half: what we asked for, from whom, when, and what
// to do when the answer does not arrive. It also downloads several ranges at once
// from different peers, with out-of-order arrivals parked in the orphan pool
// until their parents land.
const (
	// syncTickInterval is how often the sync state machine re-examines itself.
	syncTickInterval = 2 * time.Second
	// blockRequestTimeout is how long a peer has to answer a ranged block request
	// before we give up on it. Generous next to a batch download, but far below the
	// forever the node used to wait.
	blockRequestTimeout = 20 * time.Second
	// maxSyncPeers is how many ranged block requests may be outstanding at once,
	// each with a different peer, so catch-up is not limited by one peer's upload.
	maxSyncPeers = 3
	// orphanPoolCapacity bounds how many parentless blocks are buffered, and
	// orphanPoolBytes how much they may weigh in total — a count alone does not
	// bound memory, since 512 full blocks is ~512 MB (see orphan.go).
	orphanPoolCapacity = 512
	orphanPoolBytes    = 64 << 20
)

// blockRequest is one outstanding ranged block download.
type blockRequest struct {
	from, to uint64
	sent     time.Time
	// stolen marks a range that has been re-asked of a second peer (one side
	// of the pair is the original, the other the steal; see blocksched.go), so
	// it is not stolen again.
	stolen bool
}

// bestKnownHeight is the network's best height as far as this node can tell:
// the maximum, over CONNECTED peers, of the height each has PROVEN (peer.best:
// raised only by header batches that validate against our chain, including
// the expected difficulty, or by blocks that connect).
//
// It used to be one node-wide high-water mark raised by any announcement — a
// bare inv, or a block whose proof of work met the target it claimed for
// itself, which costs nothing at the easiest target. One such message left the
// node believing it was behind for the rest of its uptime: mempool
// reconciliation never ran, /health reported blocks_behind forever, and the
// sync loop re-sent getheaders every tick. Now a claim must be proven, and it
// goes away with the peer that made it.
func (n *Node) bestKnownHeight() uint64 {
	n.peersMu.Lock()
	defer n.peersMu.Unlock()
	var best uint64
	for p := range n.peers {
		if b := p.best.Load(); b > best {
			best = b
		}
	}
	return best
}

// BlocksBehind is how many blocks the best height a connected peer has proven
// is ahead of our tip — 0 when we are caught up (or when nobody has shown us
// anything higher). It is a status indicator and not a consensus input.
func (n *Node) BlocksBehind() uint64 {
	tip := n.chain.Height()
	if best := n.bestKnownHeight(); best > tip {
		return best - tip
	}
	return 0
}

// trackRequest records that we asked p for blocks [from, to].
func (n *Node) trackRequest(p *peer, from, to uint64) {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	n.inflight[p] = &blockRequest{from: from, to: to, sent: time.Now()}
	n.syncCtr.requests.Add(1)
}

// requestOutstanding reports whether p has a ranged block request in flight.
func (n *Node) requestOutstanding(p *peer) bool {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	_, ok := n.inflight[p]
	return ok
}

// matchRequest reports whether blocks answer the request outstanding with p
// — the batch starts where the request started, stays inside it and names one
// height after another — and if so clears it, returning how long the answer
// took. Anything else is unsolicited: it neither frees the slot (which would
// hide a peer that is stalling the range actually asked for) nor counts as
// progress.
//
// Every index is checked, not just the first and last: a batch of thousands of
// junk blocks between two plausible ends used to match, and was then credited
// to the peer's download rate block for block.
//
// Matching credits nothing. The peer's rate is fed by creditDelivery, with the
// blocks that turned out to be usable — a rate measured before anything was
// validated is one the peer chooses for itself.
func (n *Node) matchRequest(p *peer, blocks []core.Block) (time.Duration, bool) {
	if len(blocks) == 0 {
		return 0, false
	}
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	req, ok := n.inflight[p]
	if !ok {
		return 0, false
	}
	if blocks[0].Index != req.from || uint64(len(blocks)) > req.to-req.from+1 {
		return 0, false
	}
	for i := range blocks {
		if blocks[i].Index != req.from+uint64(i) {
			return 0, false
		}
	}
	delete(n.inflight, p)
	delete(n.lacking, p)
	return time.Since(req.sent), true
}

// creditDelivery feeds p's download rate with the blocks of an answer that
// were of use: connected, buffered for their parent, or already held.
func (n *Node) creditDelivery(p *peer, useful int, took time.Duration) {
	if useful <= 0 {
		return
	}
	n.syncMu.Lock()
	n.noteDeliveryLocked(p, useful, took)
	n.syncMu.Unlock()
}

// uselessRate is the download rate recorded for a peer whose answer held
// nothing usable: measured, and slower than any peer that delivers. It must not
// be zero, which means "not measured yet" and is ranked as well as the best.
const uselessRate = 0.01

// noteUselessDelivery records that p answered the request for blocks from
// `from` with a batch none of which connected or could be buffered. Whatever
// the reason — a peer on another branch, a tip that moved under the request,
// or a peer answering with junk — it is not the peer to ask for that range
// again right now, and its answer must not improve its standing.
//
// Without this such an answer cost nothing: the peer kept its place at the
// head of the ranking, was handed the range blocking the tip on every tick,
// and one peer could hold catch-up still indefinitely.
func (n *Node) noteUselessDelivery(p *peer, from uint64) {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	n.lacking[p] = lackMark{from: from, at: time.Now()}
	s := n.scoreLocked(p)
	if s.rate /= 2; s.rate < uselessRate {
		s.rate = uselessRate
	}
}

// clearRequest forgets any outstanding request to p (it answered, or it is gone).
// An answer with blocks in it also ends any "lacks this range" mark.
func (n *Node) clearRequest(p *peer) {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	delete(n.inflight, p)
	delete(n.lacking, p)
}

// lackMark records that a peer answered a block request with an empty batch:
// it has nothing from height `from` on. It is a hint with an expiry, not a
// verdict — the peer may catch up a moment later — so it only keeps the
// scheduler from re-asking that peer for the same window every tick.
type lackMark struct {
	from uint64
	at   time.Time
}

// lackMarkTTL is how long a "lacks this range" mark keeps a peer out of the
// rotation for that range. The same as the request timeout: an empty answer
// costs the peer no more of our patience than silence used to.
const lackMarkTTL = blockRequestTimeout

// onEmptyBlocks takes a peer's "I do not have that". It counts only as the
// answer to the request we actually have outstanding with it — an unsolicited
// empty batch must not free a slot that real bodies are still due on.
func (n *Node) onEmptyBlocks(p *peer, from uint64) {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	req, ok := n.inflight[p]
	if !ok || req.from != from {
		return
	}
	delete(n.inflight, p)
	n.lacking[p] = lackMark{from: from, at: time.Now()}
}

// lacksLocked reports whether p recently said it has nothing from a height at
// or below h. syncMu held.
func (n *Node) lacksLocked(p *peer, h uint64, now time.Time) bool {
	m, ok := n.lacking[p]
	if !ok {
		return false
	}
	if now.Sub(m.at) >= lackMarkTTL {
		delete(n.lacking, p)
		return false
	}
	return m.from <= h
}

// syncLoop drives catch-up: it times out unanswered requests and keeps enough
// ranges in flight to make progress. It runs until the node shuts down.
func (n *Node) syncLoop() {
	t := time.NewTicker(syncTickInterval)
	defer t.Stop()
	for {
		select {
		case <-n.quit:
			return
		case <-t.C:
			n.syncTick()
		}
	}
}

// syncTick is one pass of the sync state machine, exported to the package so
// tests can drive it deterministically instead of waiting on the ticker.
func (n *Node) syncTick() {
	n.dropStalledPeers()
	n.retireSatisfiedRequests()
	n.requestMoreBlocks()
	n.reconcileMempoolWithPeers()
	n.retryTxRequests()
	n.refreshFeeFilter()
	n.pruneValidHeaders()
}

// reconcileMempoolWithPeers asks each peer, once per connection, for the
// transactions it has pending (see MsgGetMempool).
//
// It waits until we are CAUGHT UP before asking, which is not a nicety: mempool
// admission is checked against confirmed state, so a node still downloading the
// chain would reject every transaction it was told about — the sender's coin
// does not exist yet as far as it knows. Asking after the blocks have landed is
// the difference between reconciliation working and silently doing nothing.
func (n *Node) reconcileMempoolWithPeers() {
	if n.chain.Height() < n.bestKnownHeight() {
		return
	}
	n.peersMu.Lock()
	var ask []*peer
	for p := range n.peers {
		if !p.askedMempool && p.supports(CapMempool) {
			p.askedMempool = true
			ask = append(ask, p)
		}
	}
	n.peersMu.Unlock()
	for _, p := range ask {
		p.send(Message{Type: MsgGetMempool})
	}
}

// dropStalledPeers disconnects peers that accepted a ranged block request and
// never answered it. Staying connected to them is worse than useless: the request
// slot is held, and while it is, nothing re-asks anyone else.
func (n *Node) dropStalledPeers() {
	n.syncMu.Lock()
	var stalled []*peer
	for p, req := range n.inflight {
		if time.Since(req.sent) > blockRequestTimeout {
			stalled = append(stalled, p)
			delete(n.inflight, p)
		}
	}
	n.syncMu.Unlock()
	for _, p := range stalled {
		Warnf("peer dropped", "peer", short(p.id), "reason", "no answer to a block request", "after", blockRequestTimeout.String())
		n.syncCtr.stalls.Add(1)
		n.bans.add(p.id, banStalling)
		p.close() // the read loop's defer removes it from the peer set
	}
}

// idlePeers returns connected peers with no outstanding block request that
// can be asked for blocks at all. A light client (no CapServesBlocks) is never
// one: assigning it a range only got it dropped and ban-scored for stalling on
// something it never offered.
func (n *Node) idlePeers(busy map[*peer]bool) []*peer {
	n.peersMu.Lock()
	defer n.peersMu.Unlock()
	out := make([]*peer, 0, len(n.peers))
	for p := range n.peers {
		if !busy[p] && p.servesBlocks() {
			out = append(out, p)
		}
	}
	return out
}

// difficultyAnchor is how many of our own headers are put beneath a peer's
// batch when checking its difficulty: comfortably more than the retarget
// window, so every header of the batch has a full window below it.
const difficultyAnchor = 64

// checkHeaderDifficulty checks that every header of a batch that links to our
// chain carries the difficulty the chain REQUIRES at its height, not merely
// one its own hash meets (core.ValidateHeaderChain checks only the latter, and
// the easiest legal target costs a few thousand hashes).
func (n *Node) checkHeaderDifficulty(headers []core.Header) error {
	first := headers[0].Index
	start := uint64(0)
	if first > difficultyAnchor {
		start = first - difficultyAnchor
	}
	run := n.chain.HeadersFrom(start, int(first-start))
	if len(run) != int(first-start) {
		return nil // our own history is not all here (cannot happen on a linked batch); AddBlock still checks
	}
	run = append(run, headers...)
	_, err := core.ValidateHeaderRunDifficulty(run)
	return err
}

// maxValidHeaders bounds the validated-header index (two full header batches
// ahead of the tip is more than sync ever has outstanding).
const maxValidHeaders = 2 * maxHeadersBatch

// noteValidHeaders records the hashes of headers that passed onHeaders' checks
// at heights above our tip, for the orphan pool to admit against.
func (n *Node) noteValidHeaders(headers []core.Header) {
	tip := n.chain.Height()
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	for _, h := range headers {
		if h.Index <= tip {
			continue
		}
		if _, ok := n.validHdrs[h.Index]; !ok && len(n.validHdrs) >= maxValidHeaders {
			continue
		}
		n.validHdrs[h.Index] = h.Hash
	}
}

// pruneValidHeaders drops validated headers our tip has passed.
func (n *Node) pruneValidHeaders() {
	tip := n.chain.Height()
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	for h := range n.validHdrs {
		if h <= tip {
			delete(n.validHdrs, h)
		}
	}
}

// bufferOrphan parks a block whose parent we do not have yet, so it can be
// connected the moment the parent arrives instead of being fetched again.
//
// Only a block that a VALIDATED header names is buffered: onHeaders checked
// that header's linkage to our chain, its proof of work and the difficulty the
// chain requires at its height, and it is what the ranges we request are cut
// from. So a buffered block is one we asked for, at a height we expect, with
// real work behind it. Proof of work against a block's own claimed target is
// not enough on its own — at the easiest target it is nearly free, which let a
// peer fill the pool with far-future junk and push real out-of-order windows
// out. Each peer may also hold at most maxOrphansPerPeer of the pool.
func (n *Node) bufferOrphan(b core.Block, from *peer) bool {
	if b.Index <= n.chain.Height() {
		return false // not ahead of us; it is a fork, not an orphan
	}
	n.syncMu.Lock()
	want, ok := n.validHdrs[b.Index]
	n.syncMu.Unlock()
	if !ok || want != b.Hash {
		return false
	}
	if blockSelfCheck(b) != nil {
		return false
	}
	src := ""
	if from != nil {
		src = from.id
	}
	return n.orphans.addFrom(b, src)
}

// blockSelfCheck is core's SelfValid plus one rule SelfValid does not have: no
// transaction appears twice.
//
// The merkle tree pairs an odd node with itself, so the lists [a b c] and
// [a b c c] have the same root — and therefore the same header and the same
// block hash. A body padded that way passed every self-check under the real
// block's hash while being unconnectable, and everything this node keys by
// that hash then worked against the real block: the seen-set dropped the
// genuine copy as a duplicate, and the orphan pool held the padded one in the
// slot the scheduler believed was filled. No valid block repeats a transaction
// (the second would reuse a nonce), so refusing one here costs nothing, and
// with it a body that passes is the only body that hash can have.
func blockSelfCheck(b core.Block) error {
	if err := b.SelfValid(); err != nil {
		return err
	}
	seen := make(map[string]struct{}, len(b.Transactions))
	for _, tx := range b.Transactions {
		h := tx.Hash()
		if _, dup := seen[h]; dup {
			return fmt.Errorf("transaction %s appears twice (a merkle-mutated body)", short(h))
		}
		seen[h] = struct{}{}
	}
	return nil
}

// connectOrphans applies every buffered block that now descends from the tip,
// repeating as each one moves the tip forward. It returns how many connected.
func (n *Node) connectOrphans() int {
	connected := 0
	for {
		children := n.orphans.takeChildren(n.chain.Tip().Hash)
		if len(children) == 0 {
			return connected
		}
		progress := false
		for _, b := range children {
			if err := n.chain.AddBlock(b); err != nil {
				continue // a losing sibling on a fork; it will be refetched if it wins
			}
			n.markSeenBlock(b.Hash)
			connected++
			progress = true
		}
		if !progress {
			return connected
		}
	}
}

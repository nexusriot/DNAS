package node

import (
	"sort"
	"sync/atomic"
	"time"
)

// Windowed, scored block download.
//
// sync.go made catch-up unstuck: requests are tracked, a peer that never answers
// is dropped, and a few ranges download at once. What it did not do is make it
// PREDICTABLE. The window was fixed at a full batch whoever it went to, peers were
// asked in map order however slow they had been, and a range was only ever
// re-asked once the peer holding it had timed out and been banned — so the
// slowest peer in the set set the pace for everyone, and a slow-but-honest peer on
// a long link was punished for it.
//
// This file is the scheduler that replaces that:
//
//   - Every peer is SCORED on what it delivers: an exponentially weighted average
//     of blocks per second, measured from request to answer. A peer that has not
//     been measured yet is rated optimistically (as good as the best measured
//     peer) so each new peer gets tried once and earns its own number.
//   - The WINDOW a peer is asked for is sized to its rate — roughly what it can
//     deliver in blockTargetRequestTime — clamped between minBlockWindow and a
//     full batch. A fast peer gets full batches; a slow one gets ranges it can
//     finish before anybody notices.
//   - The scheduler works from GAPS, not from a frontier. Every height above the
//     tip that a validated header names and that is neither in flight nor already
//     buffered is missing, whatever the reason: a short answer cut by an upload
//     budget, a peer that disconnected mid-range, a request that was retired. The
//     lowest gap — the one blocking the tip — goes to the fastest idle peer.
//   - A request that blocks the tip and is running well past what its peer's own
//     rate predicts is STOLEN: the same range is asked of a better idle peer, and
//     whichever answer lands first wins. The slow peer is not banned for it; once
//     its range has been filled from elsewhere its request is retired quietly and
//     its score takes the hit. Only a peer that answers nothing at all within
//     blockRequestTimeout is still treated as stalling.
const (
	// blockTargetRequestTime is how long one ranged request should take at the
	// peer's measured rate. Short enough that a stall is noticed well inside the
	// timeout, long enough that a fast peer still gets full batches.
	blockTargetRequestTime = 4 * time.Second
	// minBlockWindow is the smallest range a peer is asked for: below this the
	// per-request round trip dominates and a slow link gets slower.
	minBlockWindow = 16
	// initialBlockWindow is what an unmeasured peer is asked for first.
	initialBlockWindow = maxBlocksBatch / 2
	// dlRateAlpha weights a new throughput sample against the running average.
	dlRateAlpha = 0.3
	// minStealAfter is the least time a request is given before its range can be
	// handed to another peer; stealFactor multiplies what the peer's own rate
	// predicts for the window. Both must hold.
	minStealAfter = 3 * time.Second
	stealFactor   = 3
	// minSampleTime floors a measured round trip, so a reply that lands in the
	// same scheduler tick does not record an absurd rate.
	minSampleTime = 50 * time.Millisecond
	// gapScanLimit bounds how far above the tip the scheduler asks for bodies:
	// what the orphan pool can hold while the blocks below them are still on
	// their way. Asking further ahead only downloads blocks to throw away.
	gapScanLimit = orphanPoolCapacity
)

// dlScore is what a peer has shown about serving block ranges. syncMu guards it.
type dlScore struct {
	rate     float64 // blocks per second, EWMA; 0 means not measured yet
	served   uint64  // blocks delivered in answer to requests
	overtook uint64  // requests of this peer's that were filled from elsewhere first
}

// SyncStats are the scheduler's node-wide counters, for /metrics.
type SyncStats struct {
	Requests uint64 `json:"requests"` // ranged block requests sent
	Steals   uint64 `json:"steals"`   // ranges re-asked of a faster peer
	Retired  uint64 `json:"retired"`  // requests retired because their range was filled elsewhere
	Stalls   uint64 `json:"stalls"`   // peers dropped for not answering at all
	Buffered int    `json:"buffered"` // blocks waiting in the orphan pool for their parent
}

type syncCounters struct {
	requests, steals, retired, stalls atomic.Uint64
}

// SyncStats returns the scheduler's counters.
func (n *Node) SyncStats() SyncStats {
	return SyncStats{
		Requests: n.syncCtr.requests.Load(),
		Steals:   n.syncCtr.steals.Load(),
		Retired:  n.syncCtr.retired.Load(),
		Stalls:   n.syncCtr.stalls.Load(),
		Buffered: n.orphans.len(),
	}
}

// scoreLocked returns p's score, creating it. syncMu held.
func (n *Node) scoreLocked(p *peer) *dlScore {
	s := n.dlScores[p]
	if s == nil {
		s = &dlScore{}
		n.dlScores[p] = s
	}
	return s
}

// noteDelivery folds one answered request into p's score. syncMu held.
func (n *Node) noteDeliveryLocked(p *peer, blocks int, took time.Duration) {
	if took < minSampleTime {
		took = minSampleTime
	}
	sample := float64(blocks) / took.Seconds()
	s := n.scoreLocked(p)
	if s.rate == 0 {
		s.rate = sample
	} else {
		s.rate = dlRateAlpha*sample + (1-dlRateAlpha)*s.rate
	}
	s.served += uint64(blocks)
}

// rankRateLocked is the rate p is ranked by: its measured rate, or — unmeasured —
// the best measured rate among peers, so a new peer is tried rather than starved.
func (n *Node) rankRateLocked(p *peer, best float64) float64 {
	if s := n.dlScores[p]; s != nil && s.rate > 0 {
		return s.rate
	}
	return best
}

// windowForLocked is how many blocks p should be asked for in one request.
func (n *Node) windowForLocked(p *peer) uint64 {
	s := n.dlScores[p]
	if s == nil || s.rate == 0 {
		return initialBlockWindow
	}
	w := uint64(s.rate * blockTargetRequestTime.Seconds())
	if w < minBlockWindow {
		w = minBlockWindow
	}
	if w > maxBlocksBatch {
		w = maxBlocksBatch
	}
	return w
}

// expectedLocked is how long p should take to deliver `count` blocks at its
// measured rate (0 when unmeasured).
func (n *Node) expectedLocked(p *peer, count uint64) time.Duration {
	s := n.dlScores[p]
	if s == nil || s.rate == 0 {
		return 0
	}
	return time.Duration(float64(count) / s.rate * float64(time.Second))
}

// blockRange is an inclusive height range.
type blockRange struct{ from, to uint64 }

// missingRangesLocked returns the heights above tip, up to best, that a validated
// header names and that are neither requested from anyone nor buffered, as
// ascending contiguous ranges. syncMu held.
func (n *Node) missingRangesLocked(tip, best uint64) []blockRange {
	limit := best
	if limit > tip+gapScanLimit {
		limit = tip + gapScanLimit
	}
	var out []blockRange
	for h := tip + 1; h <= limit; h++ {
		hash, ok := n.validHdrs[h]
		if !ok {
			// Past what headers have told us: bodies fetched there could not be
			// buffered (bufferOrphan admits only against a validated header), so
			// asking for them would be wasted. Headers come first.
			break
		}
		if n.inFlightLocked(h) || n.orphans.holds(hash) {
			continue
		}
		if k := len(out); k > 0 && out[k-1].to == h-1 {
			out[k-1].to = h
		} else {
			out = append(out, blockRange{from: h, to: h})
		}
	}
	return out
}

// inFlightLocked reports whether some outstanding request covers height h.
func (n *Node) inFlightLocked(h uint64) bool {
	for _, req := range n.inflight {
		if req.from <= h && h <= req.to {
			return true
		}
	}
	return false
}

// retireSatisfiedRequests forgets requests whose whole range has already been
// connected or buffered from someone else. The peer is not penalised beyond its
// score: it was slow, not dishonest, and its late answer is simply ignored as
// unsolicited. Without this, a range that was stolen would still end with the
// slow peer being banned for "stalling" on blocks we no longer need.
func (n *Node) retireSatisfiedRequests() {
	tip := n.chain.Height()
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	for p, req := range n.inflight {
		satisfied := true
		for h := req.from; h <= req.to; h++ {
			if h <= tip {
				continue
			}
			hash, ok := n.validHdrs[h]
			if !ok || !n.orphans.holds(hash) {
				satisfied = false
				break
			}
		}
		if !satisfied {
			continue
		}
		delete(n.inflight, p)
		s := n.scoreLocked(p)
		s.overtook++
		if s.rate > 0 {
			s.rate /= 2 // overtaken: the next window it gets is smaller
		}
		n.syncCtr.retired.Add(1)
	}
}

// requestMoreBlocks keeps catch-up moving. With nothing in flight and no
// validated header above the tip it restarts the headers-first pipeline (a
// locator finds the fork point, and headers are proof-of-work-checked before any
// body is fetched). Otherwise it hands every missing range to the best idle peer
// for it, sized to that peer, and steals the range blocking the tip from a peer
// that is running well behind its own rate.
func (n *Node) requestMoreBlocks() {
	tip := n.chain.Height()
	best := n.bestKnownHeight()
	if best <= tip {
		return
	}
	now := time.Now()

	n.syncMu.Lock()
	_, haveNext := n.validHdrs[tip+1]
	if len(n.inflight) == 0 && !haveNext {
		n.syncMu.Unlock()
		if idle := n.rankedIdlePeers(tip + 1); len(idle) > 0 {
			idle[0].send(n.getHeadersMsg())
		}
		return
	}
	gaps := n.missingRangesLocked(tip, best)
	slots := maxSyncPeers - len(n.inflight)
	n.syncMu.Unlock()

	idle := n.rankedIdlePeers(tip + 1)
	for len(idle) > 0 && slots > 0 && len(gaps) > 0 {
		g := &gaps[0]
		// The fastest idle peer takes the lowest gap: it is the one blocking the
		// tip, so its latency is everyone's latency.
		pick := -1
		var window uint64
		n.syncMu.Lock()
		for i, p := range idle {
			if n.lacksLocked(p, g.from, now) {
				continue
			}
			window = n.windowForLocked(p)
			if g.from > tip+1 {
				// These blocks cannot connect on arrival; they wait in the orphan
				// pool, which holds at most maxOrphansPerPeer from any one peer.
				// Asking for more than fits got the excess dropped on arrival and
				// asked for again at once, in a loop, until the tip caught up.
				room := maxOrphansPerPeer - n.orphans.fromSource(p.id)
				if room <= 0 {
					continue
				}
				if window > uint64(room) {
					window = uint64(room)
				}
			}
			pick = i
			break
		}
		if pick < 0 {
			n.syncMu.Unlock()
			break // no idle peer can take this range now
		}
		p := idle[pick]
		to := g.from + window - 1
		if to > g.to {
			to = g.to
		}
		n.inflight[p] = &blockRequest{from: g.from, to: to, sent: now}
		n.syncMu.Unlock()

		p.send(Message{Type: MsgGetBlocks, From: g.from, To: to})
		n.syncCtr.requests.Add(1)
		Debugf("requested blocks", "from", g.from, "to", to, "peer", short(p.id))
		idle = append(idle[:pick], idle[pick+1:]...)
		slots--
		if to == g.to {
			gaps = gaps[1:]
		} else {
			g.from = to + 1
		}
	}
	if len(idle) > 0 {
		n.maybeSteal(tip, idle, now)
	}
}

// maybeSteal re-asks the range blocking the tip of a better idle peer when the
// peer holding it is running well behind what its own rate predicts. It may use
// one slot beyond maxSyncPeers: the whole point is to act when the slots are
// full of a request that is not moving.
func (n *Node) maybeSteal(tip uint64, idle []*peer, now time.Time) {
	p, from, to := n.pickSteal(tip, idle, now)
	if p != nil {
		p.send(Message{Type: MsgGetBlocks, From: from, To: to})
	}
}

// pickSteal decides on (and records) a steal, returning whom to ask for what.
func (n *Node) pickSteal(tip uint64, idle []*peer, now time.Time) (*peer, uint64, uint64) {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	if len(n.inflight) > maxSyncPeers {
		return nil, 0, 0 // a steal is already running
	}
	var owner *peer
	var req *blockRequest
	for p, r := range n.inflight {
		if r.from <= tip+1 && tip+1 <= r.to {
			owner, req = p, r
			break
		}
	}
	if req == nil || req.stolen {
		return nil, 0, 0
	}
	age := now.Sub(req.sent)
	if age < minStealAfter || age < stealFactor*n.expectedLocked(owner, req.to-req.from+1) {
		return nil, 0, 0
	}
	ownerRate := 0.0
	if s := n.dlScores[owner]; s != nil {
		ownerRate = s.rate
	}
	remaining := req.to - tip
	for _, p := range idle {
		if n.lacksLocked(p, tip+1, now) {
			continue
		}
		if s := n.dlScores[p]; s != nil && s.rate > 0 && s.rate <= ownerRate {
			continue // no faster than the peer already holding it
		}
		w := n.windowForLocked(p)
		if w > remaining {
			w = remaining
		}
		from, to := tip+1, tip+w
		req.stolen = true
		n.inflight[p] = &blockRequest{from: from, to: to, sent: now, stolen: true}
		n.syncCtr.steals.Add(1)
		n.syncCtr.requests.Add(1)
		Debugf("re-asked a slow range", "from", from, "to", to, "slow_peer", short(owner.id), "peer", short(p.id), "after", age.Round(time.Millisecond).String())
		return p, from, to
	}
	return nil, 0, 0
}

// rankedIdlePeers returns peers that can be asked for blocks and have nothing
// outstanding, best first: peers that have proven they hold height `need`
// before those that have not, then by download rate (unmeasured peers are
// ranked as good as the best measured one, so they get tried).
func (n *Node) rankedIdlePeers(need uint64) []*peer {
	n.syncMu.Lock()
	busy := make(map[*peer]bool, len(n.inflight))
	for p := range n.inflight {
		busy[p] = true
	}
	n.syncMu.Unlock()
	idle := n.idlePeers(busy)

	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	top := 0.0
	for _, p := range idle {
		if s := n.dlScores[p]; s != nil && s.rate > top {
			top = s.rate
		}
	}
	rate := make(map[*peer]float64, len(idle))
	rtt := make(map[*peer]time.Duration, len(idle))
	for _, p := range idle {
		rate[p] = n.rankRateLocked(p, top)
		p.stats.mu.Lock()
		rtt[p] = p.stats.minRTT
		p.stats.mu.Unlock()
	}
	sort.SliceStable(idle, func(i, j int) bool {
		hi, hj := idle[i].best.Load() >= need, idle[j].best.Load() >= need
		if hi != hj {
			return hi
		}
		if rate[idle[i]] != rate[idle[j]] {
			return rate[idle[i]] > rate[idle[j]]
		}
		// Equal rates (in practice: both unmeasured): the nearer peer first. A
		// peer with no round trip measured yet goes after those with one.
		ri, rj := rtt[idle[i]], rtt[idle[j]]
		if (ri == 0) != (rj == 0) {
			return ri != 0
		}
		if ri != rj {
			return ri < rj
		}
		return idle[i].id < idle[j].id
	})
	return idle
}

// forgetScore drops a departed peer's score.
func (n *Node) forgetScore(p *peer) {
	n.syncMu.Lock()
	delete(n.dlScores, p)
	n.syncMu.Unlock()
}

// highestValidHeader is the highest height a validated header names (0 if none).
func (n *Node) highestValidHeader() uint64 {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	var top uint64
	for h := range n.validHdrs {
		if h > top {
			top = h
		}
	}
	return top
}

// downloadView is p's scheduler state for /peers.
func (n *Node) downloadViewLocked(p *peer) (rate float64, window uint64) {
	if s := n.dlScores[p]; s != nil {
		rate = s.rate
	}
	return rate, n.windowForLocked(p)
}

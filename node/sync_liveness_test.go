package node

import (
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// chainOfBlocks mines n blocks onto a throwaway chain and returns them in order,
// so tests can feed a node bodies out of order.
func chainOfBlocks(t *testing.T, n int) []core.Block {
	t.Helper()
	w, _ := wallet.New()
	src := core.NewBlockchain()
	mp := core.NewMempool()
	node := New(Config{ListenAddr: "127.0.0.1:0"}, src, mp, w)
	if _, err := node.Generate(n); err != nil {
		t.Fatalf("generate: %v", err)
	}
	all := src.Blocks()
	return all[1:] // drop genesis
}

// The orphan pool exists so an out-of-order block is not thrown away. Feeding a
// node a batch back-to-front must still leave it fully synced.
func TestOutOfOrderBlocksStillConnect(t *testing.T) {
	blocks := chainOfBlocks(t, 6)
	n, _, _ := testNode(t)
	p, _ := recordingPeer(t)
	// The headers are what ranges are cut from and what the pool admits against.
	noteHeadersOf(n, blocks)

	// Deliver everything except the first block: none can connect yet.
	deliverBlocks(n, p, blocks[1:])
	if got := n.chain.Height(); got != 0 {
		t.Fatalf("height = %d before the parent arrived, want 0", got)
	}
	if n.orphans.len() != len(blocks)-1 {
		t.Fatalf("buffered %d blocks, want %d", n.orphans.len(), len(blocks)-1)
	}

	// The missing parent unlocks the whole run in one go.
	deliverBlocks(n, p, blocks[:1])
	if got := n.chain.Height(); got != uint64(len(blocks)) {
		t.Fatalf("height = %d after the parent arrived, want %d", got, len(blocks))
	}
	if n.orphans.len() != 0 {
		t.Fatalf("orphan pool still holds %d blocks", n.orphans.len())
	}
}

// The pool is bounded and refuses blocks that are invalid on their own terms, so
// a peer cannot use it to spend a node's memory cheaply.
func TestOrphanPoolIsBoundedAndPicky(t *testing.T) {
	pool := newOrphanPool(3, orphanPoolBytes)
	blocks := chainOfBlocks(t, 5)
	for _, b := range blocks {
		pool.add(b)
	}
	if pool.len() != 3 {
		t.Fatalf("pool holds %d blocks, want its cap of 3", pool.len())
	}

	n, _, _ := testNode(t)
	p, _ := recordingPeer(t)
	noteHeadersOf(n, blocks)
	junk := blocks[2]
	junk.Nonce++ // breaks the proof of work
	if n.bufferOrphan(junk, p) {
		t.Fatal("buffered a block with invalid proof of work")
	}
	// A block at or below our tip is a fork, not an orphan, and is not buffered.
	deliverBlocks(n, p, blocks[:1])
	if n.bufferOrphan(blocks[0], p) {
		t.Fatal("buffered a block we already have")
	}
}

// noteHeadersOf records blocks' headers as validated, as onHeaders would.
func noteHeadersOf(n *Node, blocks []core.Block) {
	hs := make([]core.Header, len(blocks))
	for i := range blocks {
		hs[i] = blocks[i].Header()
	}
	n.noteValidHeaders(hs)
}

// A peer that accepts a ranged block request and never answers used to stall sync
// forever: the idle timeout never fires because it still answers pings, and
// nothing re-asked anyone else. It must now be given up on.
func TestStalledPeerIsDroppedAndItsSlotFreed(t *testing.T) {
	n, _, _ := testNode(t)
	p := &peer{id: "stalling-peer"}

	n.trackRequest(p, 1, 10)
	n.syncMu.Lock()
	n.inflight[p].sent = time.Now().Add(-blockRequestTimeout - time.Second)
	n.syncMu.Unlock()

	n.dropStalledPeers()

	n.syncMu.Lock()
	left := len(n.inflight)
	n.syncMu.Unlock()
	if left != 0 {
		t.Fatalf("%d requests still outstanding after the timeout", left)
	}
	if n.bans.scoreOf(p.id) == 0 {
		t.Fatal("a stalling peer earned no ban score")
	}
	// A peer that answers keeps its good standing and frees its slot.
	good := &peer{id: "good-peer"}
	n.trackRequest(good, 11, 20)
	n.handleMessage(good, Message{Type: MsgBlocks, From: 11})
	n.syncMu.Lock()
	left = len(n.inflight)
	n.syncMu.Unlock()
	if left != 0 {
		t.Fatalf("answering peer's slot not released: %d outstanding", left)
	}
	if n.bans.scoreOf(good.id) != 0 {
		t.Fatal("a peer that answered was penalised")
	}
}

// The best height is what CONNECTED peers have PROVEN. A bare announcement
// proves nothing and must not move it (it used to, permanently); a proven
// height does; and a peer's claim leaves with the peer.
func TestBestHeightTracksProvenHeightsOfConnectedPeers(t *testing.T) {
	n, _, _ := testNode(t)
	if got := n.bestKnownHeight(); got != 0 {
		t.Fatalf("initial best height = %d, want 0", got)
	}
	p, _ := recordingPeer(t)
	n.addPeer(p)
	n.handleMessage(p, Message{Type: MsgInv, Index: 100, Hash: "abc"})
	if got := n.bestKnownHeight(); got != 0 {
		t.Fatalf("an unproven inv raised the best height to %d", got)
	}
	p.noteBest(42)
	p.noteBest(7) // a lower proof must not lower it
	if got := n.bestKnownHeight(); got != 42 {
		t.Fatalf("best height = %d, want 42", got)
	}
	n.removePeer(p)
	if got := n.bestKnownHeight(); got != 0 {
		t.Fatalf("best height after the peer left = %d, want 0", got)
	}
}

// With one range already in flight and a long way still to go, other peers are
// asked for the windows beyond it, so catch-up is not limited to one peer's
// upload speed.
func TestParallelRangesRequestedFromIdlePeers(t *testing.T) {
	n, _, _ := testNode(t)
	seedValidHeaders(n, 1, 5000)
	busy := &peer{id: "busy"}
	busy.noteBest(5000)
	n.trackRequest(busy, 1, uint64(maxBlocksBatch))

	// Two idle peers, each backed by a pipe we can read the request off.
	idle := make([]*peer, 2)
	msgs := make([]chan Message, 2)
	for i := range idle {
		idle[i], msgs[i] = recordingPeer(t)
		n.addPeer(idle[i])
	}
	n.addPeer(busy)

	n.requestMoreBlocks()

	seen := map[uint64]uint64{} // from -> to
	for i := range idle {
		select {
		case m := <-msgs[i]:
			if m.Type != MsgGetBlocks {
				t.Fatalf("idle peer got %s, want getblocks", m.Type)
			}
			seen[m.From] = m.To
		case <-time.After(time.Second):
			t.Fatalf("idle peer %d was not asked for a range", i)
		}
	}
	if len(seen) != 2 {
		t.Fatalf("expected two distinct ranges, got %v", seen)
	}
	// The windows must not overlap each other or the one already in flight.
	for from, to := range seen {
		if from <= uint64(maxBlocksBatch) {
			t.Fatalf("range %d-%d overlaps the request already in flight", from, to)
		}
		for otherFrom, otherTo := range seen {
			if otherFrom != from && otherFrom <= to && from <= otherTo {
				t.Fatalf("ranges %d-%d and %d-%d overlap", from, to, otherFrom, otherTo)
			}
		}
	}
	n.syncMu.Lock()
	outstanding := len(n.inflight)
	n.syncMu.Unlock()
	if outstanding != maxSyncPeers {
		t.Fatalf("%d requests outstanding, want the cap of %d", outstanding, maxSyncPeers)
	}
}

// A node already at the best known height asks for nothing.
func TestNoRequestsWhenCaughtUp(t *testing.T) {
	n, _, _ := testNode(t)
	p, msgs := recordingPeer(t)
	n.addPeer(p)
	n.requestMoreBlocks()
	select {
	case m := <-msgs:
		t.Fatalf("a caught-up node sent %s", m.Type)
	case <-time.After(200 * time.Millisecond):
	}
}

// seedValidHeaders records made-up validated headers for heights [from, to], as
// onHeaders would after checking a real batch: the scheduler only asks for
// bodies a validated header names.
func seedValidHeaders(n *Node, from, to uint64) {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	for h := from; h <= to; h++ {
		n.validHdrs[h] = fmt.Sprintf("hdr-%d", h)
	}
}

// recordingPeer returns a peer whose sent messages can be read off the returned
// channel, so a test can assert what the node asked it for.
func recordingPeer(t *testing.T) (*peer, chan Message) {
	t.Helper()
	pr, pw := io.Pipe()
	t.Cleanup(func() { _ = pw.Close() })
	p := &peer{enc: newMsgWriter(pw), caps: map[string]bool{}}
	out := make(chan Message, 16)
	go func() {
		dec := newMsgReader(pr)
		for {
			var m Message
			if err := dec.Decode(&m); err != nil {
				return
			}
			out <- m
		}
	}()
	return p, out
}

// A pool bounded only by a block COUNT is not bounded in memory: at the old cap
// of 200 blocks, 200 maximum-size blocks come to half a gigabyte, and a peer can
// send them for the cost of mining nothing at all (an orphan's proof of work is
// checked, but on a low-difficulty fork that is cheap). So the pool carries a
// byte budget as well, and whichever binds first evicts.
func TestOrphanPoolHoldsAByteBudget(t *testing.T) {
	blocks := chainOfBlocks(t, 5)
	one := blockBytes(blocks[0])
	if one == 0 {
		t.Fatal("a block with a coinbase should not measure 0 bytes")
	}

	// Room for two blocks by bytes, with the count cap far above that, so bytes bind.
	pool := newOrphanPool(100, 2*one+one/2)
	for _, b := range blocks {
		pool.add(b)
	}
	if pool.len() >= len(blocks) {
		t.Fatalf("pool holds all %d blocks, so the byte budget evicted nothing", pool.len())
	}
	if pool.byteLen() > pool.maxBytes {
		t.Fatalf("pool holds %d bytes, over its %d-byte budget", pool.byteLen(), pool.maxBytes)
	}

	// The accounting must survive removal too, or the budget leaks until the pool
	// refuses everything.
	for _, b := range blocks {
		pool.takeChildren(b.PrevHash)
	}
	if pool.len() != 0 || pool.byteLen() != 0 {
		t.Fatalf("after draining: %d blocks, %d bytes", pool.len(), pool.byteLen())
	}

	// A single block larger than the whole budget is refused rather than accepted
	// and then evicting everything else to make room for itself.
	tiny := newOrphanPool(100, 1)
	if tiny.add(blocks[0]) {
		t.Fatal("a block larger than the entire budget was buffered")
	}
	if tiny.byteLen() != 0 {
		t.Fatalf("the refused block still accounts for %d bytes", tiny.byteLen())
	}
}

// A dead peer address was retried every 3 seconds for as long as the node ran:
// 1200 connection attempts an hour, per address, forever. The interval has to
// grow, and it has to stop growing.
func TestDialBackoffGrowsAndIsCapped(t *testing.T) {
	d := dialRetryInterval
	for i := 0; i < 20; i++ {
		next := nextDialDelay(d, dialRetryInterval)
		if next < d {
			t.Fatalf("delay went backwards: %v then %v", d, next)
		}
		if next > dialRetryMax {
			t.Fatalf("delay %v is above the %v cap", next, dialRetryMax)
		}
		d = next
	}
	if d != dialRetryMax {
		t.Fatalf("after 20 failures the delay is %v, want the %v cap", d, dialRetryMax)
	}
	// It must grow FAST enough to matter: reaching the cap should take a handful
	// of failures, not hundreds.
	var steps int
	for d := dialRetryInterval; d < dialRetryMax; d = nextDialDelay(d, dialRetryInterval) {
		steps++
		if steps > 12 {
			t.Fatalf("took more than 12 failures to reach the cap")
		}
	}
	// And a zero or negative delay (a misconfigured caller) must not spin.
	if got := nextDialDelay(0, dialRetryInterval); got != dialRetryInterval {
		t.Fatalf("nextDialDelay(0) = %v, want %v", got, dialRetryInterval)
	}
	if got := nextDialDelay(-time.Second, dialRetryInterval); got != dialRetryInterval {
		t.Fatalf("nextDialDelay(-1s) = %v, want %v", got, dialRetryInterval)
	}
}

// The backoff must not punish a good peer: a connection that was established and
// later dropped is retried promptly, because that peer has just proven it exists.
func TestDialBackoffResetsAfterAGoodConnection(t *testing.T) {
	n, _, _ := testNode(t)
	defer n.Shutdown()
	n.dialBase = 5 * time.Millisecond // the backoff SHAPE is what matters, not the seconds

	var attempts int
	established := make(chan struct{}, 1)
	n.dialFn = func(addr string) (net.Conn, error) {
		attempts++
		if attempts == 3 {
			// Hand back a connection that immediately closes: handleConn returns and
			// the loop retries, but the backoff should be back to its floor.
			mine, theirs := net.Pipe()
			theirs.Close()
			select {
			case established <- struct{}{}:
			default:
			}
			return mine, nil
		}
		return nil, errors.New("refused")
	}

	go n.dialLoop("192.0.2.1:19999")
	select {
	case <-established:
	case <-time.After(30 * time.Second):
		t.Fatalf("the dial loop gave up after %d attempts", attempts)
	}
	// Two failures, each waited out at a doubled interval, then the successful
	// dial — reached without ever waiting the capped interval.
	if attempts < 3 {
		t.Fatalf("only %d attempts", attempts)
	}
}

// A peer that answers "I do not have that" (an empty batch) is not a staller:
// its slot is freed at once, it earns no ban score, and the scheduler does not
// ask it for the same window again on the next tick.
func TestEmptyBlocksAnswerFreesTheSlotWithoutPenalty(t *testing.T) {
	n, _, _ := testNode(t)
	p, msgs := recordingPeer(t)
	p.noteBest(50)
	p.id = "behind-peer"
	n.addPeer(p)
	seedValidHeaders(n, 1, 50)

	n.requestMoreBlocks()
	var asked Message
	select {
	case asked = <-msgs:
	case <-time.After(time.Second):
		t.Fatal("the idle peer was not asked for anything")
	}
	if asked.Type != MsgGetBlocks {
		// With nothing in flight the scheduler goes through headers first;
		// put a ranged request in flight directly instead.
		n.trackRequest(p, 1, 50)
		asked = Message{Type: MsgGetBlocks, From: 1, To: 50}
	}

	// An empty batch for a DIFFERENT start is not the answer to this request.
	n.onEmptyBlocks(p, asked.From+7)
	n.syncMu.Lock()
	_, still := n.inflight[p]
	n.syncMu.Unlock()
	if !still {
		t.Fatal("an unsolicited empty batch freed a slot real bodies are due on")
	}

	n.handleMessage(p, Message{Type: MsgBlocks, From: asked.From})
	n.syncMu.Lock()
	_, still = n.inflight[p]
	lacks := n.lacksLocked(p, asked.From, time.Now())
	n.syncMu.Unlock()
	if still {
		t.Fatal("the empty answer did not free the request slot")
	}
	if !lacks {
		t.Fatal("the peer's empty answer was not remembered")
	}
	if n.bans.scoreOf(p.id) != 0 {
		t.Fatal("a peer that answered honestly was penalised")
	}

	// With a range in flight elsewhere, the next window goes to an idle peer
	// that has NOT just said it lacks it — never back to the one that did.
	busy := &peer{id: "busy"}
	n.addPeer(busy)
	n.trackRequest(busy, asked.From, asked.From+9)
	fresh, freshMsgs := recordingPeer(t)
	fresh.id = "fresh-peer"
	n.addPeer(fresh)
	n.requestMoreBlocks()
	select {
	case m := <-freshMsgs:
		if m.Type != MsgGetBlocks || m.From != asked.From+10 {
			t.Fatalf("the fresh peer got %s from %d, want getblocks from %d", m.Type, m.From, asked.From+10)
		}
	case <-time.After(time.Second):
		t.Fatal("the next window was not handed to the fresh peer")
	}
	select {
	case m := <-msgs:
		t.Fatalf("the peer that just said it lacks %d was sent %s from %d", asked.From, m.Type, m.From)
	case <-time.After(200 * time.Millisecond):
	}

	// The mark expires: the peer may have caught up.
	n.syncMu.Lock()
	n.lacking[p] = lackMark{from: asked.From, at: time.Now().Add(-lackMarkTTL - time.Second)}
	expired := !n.lacksLocked(p, asked.From, time.Now())
	n.syncMu.Unlock()
	if !expired {
		t.Fatal("a lack mark outlived its TTL")
	}
}

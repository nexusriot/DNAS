package node

import (
	"bytes"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/core"
)

// drain returns every message a recording peer has been sent so far.
func drain(ch chan Message, wait time.Duration) []Message {
	var out []Message
	deadline := time.After(wait)
	for {
		select {
		case m := <-ch:
			out = append(out, m)
		case <-deadline:
			return out
		}
	}
}

func onlyGetBlocks(ms []Message) []Message {
	var out []Message
	for _, m := range ms {
		if m.Type == MsgGetBlocks {
			out = append(out, m)
		}
	}
	return out
}

// A peer's window follows its measured rate: an unmeasured peer gets the
// initial window, a fast one a full batch, a slow one the floor — never less.
func TestWindowFollowsMeasuredRate(t *testing.T) {
	n, _, _ := testNode(t)
	p := &peer{id: "p"}
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	if w := n.windowForLocked(p); w != initialBlockWindow {
		t.Fatalf("unmeasured window = %d, want %d", w, initialBlockWindow)
	}
	n.noteDeliveryLocked(p, 256, 100*time.Millisecond) // 2560 blocks/s
	if w := n.windowForLocked(p); w != maxBlocksBatch {
		t.Fatalf("fast peer window = %d, want a full batch", w)
	}
	slow := &peer{id: "slow"}
	n.noteDeliveryLocked(slow, 1, 10*time.Second) // 0.1 blocks/s
	if w := n.windowForLocked(slow); w != minBlockWindow {
		t.Fatalf("slow peer window = %d, want the floor %d", w, minBlockWindow)
	}
	mid := &peer{id: "mid"}
	n.noteDeliveryLocked(mid, 40, 4*time.Second) // 10 blocks/s -> 40 over the target time
	if w := n.windowForLocked(mid); w != 40 {
		t.Fatalf("mid peer window = %d, want 40", w)
	}
	// The average moves toward new samples rather than jumping to them.
	before := n.dlScores[mid].rate
	n.noteDeliveryLocked(mid, 400, 4*time.Second)
	if after := n.dlScores[mid].rate; after <= before || after >= 100 {
		t.Fatalf("rate went %.1f -> %.1f, want a weighted step toward 100", before, after)
	}
}

// The lowest missing range — the one blocking the tip — goes to the fastest idle
// peer, and each peer's range is sized to that peer.
func TestFastestIdlePeerGetsTheLowestGap(t *testing.T) {
	n, _, _ := testNode(t)
	seedValidHeaders(n, 1, 1000)
	slow, slowMsgs := recordingPeer(t)
	slow.id = "slow"
	fast, fastMsgs := recordingPeer(t)
	fast.id = "fast"
	for _, p := range []*peer{slow, fast} {
		p.noteBest(1000)
		n.addPeer(p)
	}
	n.syncMu.Lock()
	n.noteDeliveryLocked(slow, 10, 5*time.Second)         // 2 blocks/s -> floor window
	n.noteDeliveryLocked(fast, 256, 500*time.Millisecond) // full batches
	n.syncMu.Unlock()

	n.requestMoreBlocks()
	f := onlyGetBlocks(drain(fastMsgs, 200*time.Millisecond))
	s := onlyGetBlocks(drain(slowMsgs, 50*time.Millisecond))
	if len(f) != 1 || f[0].From != 1 || f[0].To != uint64(maxBlocksBatch) {
		t.Fatalf("fast peer got %+v, want the first full batch 1-%d", f, maxBlocksBatch)
	}
	if len(s) != 1 || s[0].From != uint64(maxBlocksBatch)+1 || s[0].To != uint64(maxBlocksBatch+minBlockWindow) {
		t.Fatalf("slow peer got %+v, want the next %d-block window", s, minBlockWindow)
	}
}

// An unmeasured peer is ranked as good as the best measured one, so a newcomer
// is tried instead of being starved by peers that already have a number.
func TestUnmeasuredPeerIsTried(t *testing.T) {
	n, _, _ := testNode(t)
	known := &peer{id: "a-known"}
	fresh := &peer{id: "b-fresh"}
	worse := &peer{id: "c-worse"}
	for _, p := range []*peer{known, fresh, worse} {
		p.caps = map[string]bool{}
		n.addPeer(p)
	}
	n.syncMu.Lock()
	n.noteDeliveryLocked(known, 100, time.Second)
	n.noteDeliveryLocked(worse, 10, time.Second)
	n.syncMu.Unlock()
	got := n.rankedIdlePeers(1)
	if len(got) != 3 || got[2] != worse {
		t.Fatalf("ranking = %v, want the slow measured peer last", ids(got))
	}
	if got[0] != known && got[0] != fresh || got[1] != known && got[1] != fresh {
		t.Fatalf("ranking = %v, want the unmeasured peer level with the best", ids(got))
	}
	// Proving the height matters more than speed.
	worse.noteBest(1)
	if got := n.rankedIdlePeers(1); got[0] != worse {
		t.Fatalf("ranking = %v, want the only peer that proved height 1 first", ids(got))
	}
}

func ids(ps []*peer) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.id
	}
	return out
}

// A short answer — an upload budget cut the batch — leaves the rest of the range
// missing, and the scheduler asks for exactly that rest rather than losing it
// until the whole pipeline drains.
func TestShortAnswerRemainderIsReRequested(t *testing.T) {
	blocks := chainOfBlocks(t, 40)
	n, _, _ := testNode(t)
	noteHeadersOf(n, blocks)
	p, msgs := recordingPeer(t)
	p.id = "short"
	p.noteBest(40)
	n.addPeer(p)

	n.trackRequest(p, 1, 40)
	n.onBlocks(p, blocks[:10]) // the peer's budget ran out after ten
	if h := n.chain.Height(); h != 10 {
		t.Fatalf("height = %d, want 10", h)
	}
	got := onlyGetBlocks(drain(msgs, 300*time.Millisecond))
	if len(got) != 1 || got[0].From != 11 || got[0].To != 40 {
		t.Fatalf("follow-up requests = %+v, want 11-40", got)
	}
}

// A range that is not moving is re-asked of a faster idle peer once it has run
// well past what its holder's own rate predicts; the slow peer is not banned, and
// once the range is filled elsewhere its request is retired quietly.
func TestSlowRangeIsStolenAndRetiredWithoutABan(t *testing.T) {
	blocks := chainOfBlocks(t, 30)
	n, _, _ := testNode(t)
	noteHeadersOf(n, blocks)

	slow, _ := recordingPeer(t)
	slow.id = "slow"
	fast, fastMsgs := recordingPeer(t)
	fast.id = "fast"
	for _, p := range []*peer{slow, fast} {
		p.noteBest(30)
		n.addPeer(p)
	}
	n.syncMu.Lock()
	n.noteDeliveryLocked(slow, 20, time.Second)           // 20 blocks/s
	n.noteDeliveryLocked(fast, 256, 500*time.Millisecond) // much faster
	// The slow peer has held 1-30 for 6 s: past minStealAfter and well past
	// the 1.5 s its rate predicts.
	n.inflight[slow] = &blockRequest{from: 1, to: 30, sent: time.Now().Add(-6 * time.Second)}
	n.syncMu.Unlock()

	n.requestMoreBlocks()
	got := onlyGetBlocks(drain(fastMsgs, 300*time.Millisecond))
	if len(got) != 1 || got[0].From != 1 || got[0].To != 30 {
		t.Fatalf("fast peer got %+v, want the stolen range 1-30", got)
	}
	if st := n.SyncStats(); st.Steals != 1 {
		t.Fatalf("steals = %d, want 1", st.Steals)
	}
	// Not stolen twice.
	n.syncMu.Lock()
	delete(n.inflight, fast)
	n.syncMu.Unlock()
	n.requestMoreBlocks()
	if again := onlyGetBlocks(drain(fastMsgs, 200*time.Millisecond)); len(again) != 0 {
		t.Fatalf("range stolen again: %+v", again)
	}

	// The fast peer delivers; the slow peer's request is now satisfied by
	// someone else and is retired at the next tick, without a ban.
	n.trackRequest(fast, 1, 30)
	n.onBlocks(fast, blocks)
	if h := n.chain.Height(); h != 30 {
		t.Fatalf("height = %d, want 30", h)
	}
	n.retireSatisfiedRequests()
	n.dropStalledPeers()
	if n.requestOutstanding(slow) {
		t.Fatal("the overtaken request is still outstanding")
	}
	if n.bans.scoreOf(slow.id) != 0 {
		t.Fatal("a slow but honest peer was ban-scored")
	}
	if st := n.SyncStats(); st.Retired != 1 || st.Stalls != 0 {
		t.Fatalf("stats = %+v, want one retired request and no stalls", st)
	}
	// Its late answer is unsolicited now and changes nothing.
	n.onBlocks(slow, blocks)
	if h := n.chain.Height(); h != 30 {
		t.Fatalf("height = %d after the late answer, want 30", h)
	}
}

// captureLog swaps the standard logger's output for the duration of fn.
func captureLog(fn func()) string {
	var mu sync.Mutex
	var buf bytes.Buffer
	w := writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	})
	prev := log.Writer()
	log.SetOutput(w)
	defer log.SetOutput(prev)
	fn()
	mu.Lock()
	defer mu.Unlock()
	return buf.String()
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A batch that overlaps our tip — the range was also asked of a second peer, or a
// block was pushed meanwhile — is an extension, not a fork. It used to take the
// fork path and be logged as connecting "out-of-order blocks", which over a slow
// link happened on nearly every batch.
func TestOverlappingBatchExtendsWithoutTheForkPath(t *testing.T) {
	blocks := chainOfBlocks(t, 12)
	n, _, _ := testNode(t)
	noteHeadersOf(n, blocks)
	p, _ := recordingPeer(t)
	p.id = "overlap"
	deliverBlocks(n, p, blocks[:5])

	out := captureLog(func() { deliverBlocks(n, p, blocks) })
	if h := n.chain.Height(); h != 12 {
		t.Fatalf("height = %d, want 12", h)
	}
	if strings.Contains(out, "out-of-order") || strings.Contains(out, "reorg") {
		t.Fatalf("an overlapping batch took the fork path:\n%s", out)
	}
	if !strings.Contains(out, "synced blocks count=7") {
		t.Fatalf("want the 7 new blocks synced as an extension; log:\n%s", out)
	}
	// Entirely-held batches are a no-op, not a re-sync.
	n.trackRequest(p, 1, 12)
	n.onBlocks(p, blocks)
	if r := n.Reorgs(); r.Total != 0 {
		t.Fatalf("reorgs = %d, want 0", r.Total)
	}
}

// Headers we already hold need no bodies: only the part of a batch above what
// we have is requested.
func TestHeadersOverlappingOurChainRequestOnlyNewBodies(t *testing.T) {
	blocks := chainOfBlocks(t, 8)
	n, _, _ := testNode(t)
	p, msgs := recordingPeer(t)
	p.id = "headers"
	n.addPeer(p)
	deliverBlocks(n, p, blocks[:3])
	_ = drain(msgs, 50*time.Millisecond)

	headers := make([]core.Header, 0, len(blocks))
	for _, b := range blocks {
		headers = append(headers, b.Header())
	}
	n.onHeaders(p, headers)
	got := onlyGetBlocks(drain(msgs, 300*time.Millisecond))
	if len(got) != 1 || got[0].From != 4 || got[0].To != 8 {
		t.Fatalf("requests = %+v, want 4-8", got)
	}
}

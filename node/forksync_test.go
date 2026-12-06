package node

import (
	"testing"

	"github.com/nexusriot/DNAS/core"
)

// forkedNode returns a node `ours` blocks above genesis and a competing branch
// of `theirs` blocks from the same genesis.
func forkedNode(t *testing.T, ours, theirs int) (*Node, []core.Block) {
	t.Helper()
	n, _, _ := testNode(t)
	if _, err := n.Generate(ours); err != nil {
		t.Fatalf("generate: %v", err)
	}
	return n, chainOfBlocks(t, theirs)
}

func hasType(msgs []Message, typ MsgType) bool {
	for _, m := range msgs {
		if m.Type == typ {
			return true
		}
	}
	return false
}

// The whole-chain exchange is gone in both directions: a node asked for its
// chain says nothing, and a node handed one does not adopt it.
func TestWholeChainMessagesAreIgnored(t *testing.T) {
	n, theirs := forkedNode(t, 2, 6)
	p, buf := bufPeer()
	n.handleMessage(p, Message{Type: MsgType("getchain")})
	if got := sentMsgs(t, buf); len(got) != 0 {
		t.Fatalf("getchain was answered: %+v", got)
	}
	before := n.chain.Tip().Hash
	n.handleMessage(p, Message{Type: MsgType("chain"), Blocks: theirs})
	if n.chain.Tip().Hash != before {
		t.Fatal("an unsolicited whole chain moved the tip")
	}
}

// Re-sending the locator is throttled per peer, so a peer answering every
// locator with headers that do not link cannot keep the exchange going.
func TestNonLinkingHeadersResyncIsThrottled(t *testing.T) {
	n, _, _ := testNode(t)
	p, buf := bufPeer()
	batch := []core.Header{{Index: 1, PrevHash: "some-other-parent", Hash: "x", Bits: core.GenesisBits}}
	n.onHeaders(p, batch)
	n.onHeaders(p, batch)
	n.onHeaders(p, batch)
	if got := sentMsgs(t, buf); len(got) != 1 || got[0].Type != MsgGetHeaders {
		t.Fatalf("want exactly one locator re-sent, got %+v", got)
	}
}

// A fork that loses the fork choice, from a peer with nothing more to send,
// ends there: nothing is requested and nothing is held.
func TestLosingForkAsksForNothing(t *testing.T) {
	n, theirs := forkedNode(t, 6, 3)
	p, buf := bufPeer()
	before := n.chain.Tip().Hash
	deliverBlocks(n, p, theirs)
	if n.chain.Tip().Hash != before {
		t.Fatal("a shorter fork replaced the chain")
	}
	if got := sentMsgs(t, buf); len(got) != 0 {
		t.Fatalf("a losing fork triggered a request: %+v", got)
	}
	if n.forkAsm != nil {
		t.Fatal("a losing fork with nothing more to come was held")
	}
}

// A suffix whose first range does not win is held, the next range is requested
// from the same peer, and the reorg succeeds once enough of it has arrived.
func TestForkSuffixIsAssembledAcrossRanges(t *testing.T) {
	n, theirs := forkedNode(t, 5, 9)
	p, buf := bufPeer()
	first, rest := theirs[:3], theirs[3:]

	n.tryFork(p, 0, first, first, true) // 3 blocks against our 5: loses, more to come
	if n.chain.Height() != 5 {
		t.Fatalf("height = %d after a losing range, want 5", n.chain.Height())
	}
	got := sentMsgs(t, buf)
	if len(got) != 1 || got[0].Type != MsgGetBlocks || got[0].From != 4 {
		t.Fatalf("want a request for the range from height 4, got %+v", got)
	}
	if req := n.inflight[p]; req == nil || req.from != 4 {
		t.Fatalf("the continuation request is not tracked: %+v", req)
	}

	deliverBlocks(n, p, rest)
	if tip := n.chain.Tip(); tip.Hash != theirs[len(theirs)-1].Hash {
		t.Fatalf("tip = %d/%s, want the fork's tip at %d", tip.Index, short(tip.Hash), len(theirs))
	}
	if n.forkAsm != nil {
		t.Fatal("the assembly outlived the reorg it produced")
	}
	if hasType(sentMsgs(t, buf), MsgGetBlocks) {
		t.Fatal("a completed fork asked for another range")
	}
}

// A batch from the assembling peer that is not the next range ends the
// assembly rather than being glued onto it.
func TestForkAssemblyDroppedOnUnrelatedBatch(t *testing.T) {
	n, theirs := forkedNode(t, 5, 9)
	p, _ := bufPeer()
	n.tryFork(p, 0, theirs[:3], theirs[:3], true)
	if n.forkAsm == nil {
		t.Fatal("setup: the first range was not held")
	}
	deliverBlocks(n, p, theirs[5:]) // skips heights 4 and 5
	if n.forkAsm != nil {
		t.Fatal("a non-contiguous batch left the assembly in place")
	}
	if n.chain.Height() != 5 {
		t.Fatalf("height = %d, want the original 5", n.chain.Height())
	}
}

// What is held while a suffix is still losing is bounded, and only blocks
// carrying their own proof of work are held at all.
func TestForkAssemblyIsBounded(t *testing.T) {
	n, theirs := forkedNode(t, 5, 3)
	p, _ := bufPeer()
	if n.holdFork(p, 0, make([]core.Block, maxForkBlocks+1), nil) {
		t.Fatal("a suffix past maxForkBlocks was held")
	}
	junk := append([]core.Block(nil), theirs...)
	junk[1].Nonce++ // no longer hashes to what it claims
	if n.holdFork(p, 0, junk, junk) {
		t.Fatal("a range with an invalid block was held")
	}
	n.tryFork(p, 0, theirs, theirs, true)
	if n.forkAsm == nil {
		t.Fatal("setup: a valid losing range was not held")
	}
	n.dropFork(&peer{}) // a different peer leaving changes nothing
	if n.forkAsm == nil {
		t.Fatal("another peer's departure dropped the assembly")
	}
	n.dropFork(p)
	if n.forkAsm != nil {
		t.Fatal("the assembling peer's departure left the assembly behind")
	}
}

// A reorg the finality guard refuses is counted when the SUFFIX is refused.
// That accounting used to hang off the whole-chain fallback, so removing the
// fallback without moving it would have made a diverged node silent again.
func TestRefusedForkSuffixIsCounted(t *testing.T) {
	n, theirs := forkedNode(t, core.MaxReorgDepth+2, 1)
	p, buf := bufPeer()
	deliverBlocks(n, p, theirs)
	if got := n.Reorgs().Refused; got != 1 {
		t.Fatalf("refused reorgs = %d, want 1", got)
	}
	if got := sentMsgs(t, buf); len(got) != 0 {
		t.Fatalf("a refused reorg triggered a request: %+v", got)
	}
}

package node

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// Regression tests for the peer-to-peer review. Each one is a thing a remote
// peer could do to this node, and what the node must do instead.

// frameOf wraps a binary payload in the wire's 5-byte header.
func frameOf(payload []byte) *bytes.Buffer {
	var f bytes.Buffer
	n := len(payload)
	f.Write([]byte{wireBinary, byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)})
	f.Write(payload)
	return &f
}

// A peer that relays the real headers and then answers every block request
// with junk used to be ranked first for ever: the batch was credited to its
// download rate before anything was validated, and an answer nothing could be
// done with cost it nothing. One such peer held catch-up at the first window.
func TestJunkBlockAnswersDoNotWedgeSync(t *testing.T) {
	src := core.NewBlockchain()
	w, _ := wallet.New()
	mineBlocks(t, src, w, 300)

	n, _, _ := testNode(t)
	atk, atkMsgs := recordingPeer(t)
	atk.id = "attacker"
	hon, honMsgs := recordingPeer(t)
	hon.id = "honest"
	n.addPeer(atk)
	n.addPeer(hon)
	hdrs := src.HeadersFrom(1, 1000)
	n.onHeaders(hon, hdrs)
	n.onHeaders(atk, hdrs)

	// Well-formed blocks that are simply not the chain's: an honest copy of
	// each requested block with its link cut. They pass every self-check, so
	// nothing about them is bannable — which is the hard case.
	// They are prepared up front, so that answering with them is as quick as
	// it would be for a peer that had them ready: quicker than the honest one.
	forged := map[uint64]core.Block{}
	for _, b := range src.BlocksRange(1, src.Height(), 1000) {
		b.PrevHash = strings.Repeat("0", 64)
		mined, _ := core.Mine(b, nil)
		forged[b.Index] = mined
	}
	junk := func(from, to uint64) []core.Block {
		var out []core.Block
		for h := from; h <= to && h <= src.Height(); h++ {
			out = append(out, forged[h])
		}
		return out
	}
	serve := func(p *peer, ch chan Message, honest bool) {
		for _, m := range onlyGetBlocks(drain(ch, 50*time.Millisecond)) {
			if honest {
				time.Sleep(2 * minSampleTime) // the honest peer is the slower one
				n.onBlocks(p, src.BlocksRange(m.From, m.To, maxBlocksBatch))
			} else {
				n.onBlocks(p, junk(m.From, m.To))
			}
		}
	}
	for round := 0; round < 12 && n.chain.Height() < src.Height(); round++ {
		n.syncTick()
		serve(atk, atkMsgs, false)
		serve(hon, honMsgs, true)
	}
	if got := n.chain.Height(); got != src.Height() {
		t.Fatalf("sync stopped at height %d of %d with a junk-serving peer connected", got, src.Height())
	}
	n.syncMu.Lock()
	atkRate, honRate := n.dlScores[atk], n.dlScores[hon]
	n.syncMu.Unlock()
	if atkRate != nil && honRate != nil && atkRate.rate >= honRate.rate {
		t.Fatalf("the junk-serving peer is rated %.2f blocks/s, the honest one %.2f", atkRate.rate, honRate.rate)
	}
}

// A requested range answered with blocks that fail their own checks is
// misbehaviour, and scored as such; padding a batch past the range asked for
// makes it not an answer at all.
func TestRequestedRangeAnswersAreCheckedBlockByBlock(t *testing.T) {
	src := core.NewBlockchain()
	w, _ := wallet.New()
	mineBlocks(t, src, w, 20)
	n, _, _ := testNode(t)
	p, _ := bufPeer()
	p.id = "padder"
	n.addPeer(p)
	n.onHeaders(p, src.HeadersFrom(1, 100))

	real := src.BlocksRange(1, 8, maxBlocksBatch)
	padded := append(append([]core.Block(nil), real[:7]...), make([]core.Block, 5000)...)
	padded = append(padded, real[7])
	n.trackRequest(p, 1, 8)
	n.onBlocks(p, padded)
	if n.chain.Height() != 0 {
		t.Fatalf("a batch of %d blocks was taken as the answer to a request for 8", len(padded))
	}
	if !n.requestOutstanding(p) {
		t.Fatal("a padded batch cleared the request it did not answer")
	}
	n.syncMu.Lock()
	s := n.dlScores[p]
	n.syncMu.Unlock()
	if s != nil && s.rate > 0 {
		t.Fatalf("a padded batch earned the peer a download rate of %.0f blocks/s", s.rate)
	}

	// Gaps are not an answer either.
	n.onBlocks(p, []core.Block{real[0], real[2], real[7]})
	if n.chain.Height() != 0 {
		t.Fatal("a batch with gaps in it was applied")
	}

	// Blocks that are wrong on their own terms earn ban points.
	bad := make([]core.Block, 8)
	for i := range bad {
		bad[i] = core.Block{Index: uint64(i + 1), Hash: fmt.Sprintf("junk%d", i)}
	}
	n.onBlocks(p, bad)
	if got := n.bans.scoreOf("padder"); got < banInvalidBlock {
		t.Fatalf("ban score after a range of malformed blocks = %d, want at least %d", got, banInvalidBlock)
	}
	n.syncMu.Lock()
	lacks := n.lacksLocked(p, 1, time.Now())
	n.syncMu.Unlock()
	if !lacks {
		t.Fatal("a peer that answered a range with nothing usable is still first in line for it")
	}

	// And the honest answer still works, and is what the rate is built from.
	q, _ := bufPeer()
	q.id = "honest"
	n.addPeer(q)
	n.trackRequest(q, 1, 8)
	n.onBlocks(q, real)
	if n.chain.Height() != 8 {
		t.Fatalf("height after the honest answer = %d, want 8", n.chain.Height())
	}
	n.syncMu.Lock()
	served := n.dlScores[q].served
	n.syncMu.Unlock()
	if served != 8 {
		t.Fatalf("honest peer credited with %d blocks, want 8", served)
	}
}

// The merkle tree pairs an odd node with itself, so [a b c] and [a b c c] hash
// to the same block. A padded copy of a real block used to be marked seen under
// the real hash, fail to connect, and leave the genuine block to be dropped as
// a duplicate on every path.
func TestMerklePaddedBlockDoesNotPoisonTheSeenSet(t *testing.T) {
	n, real, _ := blockWithPending(t, 2) // coinbase + 2: an odd layer
	before := n.Chain().Height()
	mut := real
	mut.Transactions = append(append([]core.Transaction(nil), real.Transactions...),
		real.Transactions[len(real.Transactions)-1])
	if mut.Hash != real.Hash || core.MerkleRoot(mut.Transactions) != real.MerkleRoot {
		t.Fatal("test setup: the padded body does not share the real block's commitment")
	}
	if err := blockSelfCheck(mut); err == nil {
		t.Fatal("a body with a repeated transaction passed the self-check")
	}
	if err := blockSelfCheck(real); err != nil {
		t.Fatalf("the real block failed the self-check: %v", err)
	}

	attacker, _ := bufPeer()
	attacker.id = "attacker"
	n.onBlockReceived(attacker, mut)
	if n.seenBlk.has(real.Hash) {
		t.Fatal("a padded body marked the real block's hash as seen")
	}
	if got := n.bans.scoreOf("attacker"); got < banInvalidBlock {
		t.Fatalf("ban score for a padded block = %d, want at least %d", got, banInvalidBlock)
	}
	honest, _ := bufPeer()
	honest.id = "honest"
	n.onBlockReceived(honest, real)
	if n.Chain().Height() != before+1 {
		t.Fatal("the genuine block was dropped after a padded copy of it arrived first")
	}
}

// ...and the padded copy must not take the real block's place in the orphan
// pool, where the scheduler would count the height as delivered.
func TestMerklePaddedBlockIsNotBufferedAsAnOrphan(t *testing.T) {
	n, real, _ := blockWithPending(t, 2)
	mut := real
	mut.Transactions = append(append([]core.Transaction(nil), real.Transactions...),
		real.Transactions[len(real.Transactions)-1])
	// The block is one a validated header names, which is what makes a body
	// under its hash eligible for the pool at all.
	n.syncMu.Lock()
	n.validHdrs[real.Index] = real.Hash
	n.syncMu.Unlock()
	p, _ := bufPeer()
	if n.bufferOrphan(mut, p) {
		t.Fatal("a padded body was buffered under the real block's hash")
	}
	if !n.bufferOrphan(real, p) {
		t.Fatal("the real block was not buffered")
	}
}

// Message counters are keyed by a string the peer chooses. Every made-up type
// name used to become a map entry kept for the life of the process.
func TestUnknownMessageTypesShareOneCounter(t *testing.T) {
	n, _, _ := testNode(t)
	p, _ := bufPeer()
	for i := 0; i < 50; i++ {
		p.stats.noteIn(MsgType(fmt.Sprintf("%s%d", strings.Repeat("z", 10_000), i)))
	}
	p.stats.noteIn(MsgPing)
	n.totals.fold(p)
	n.totals.mu.Lock()
	defer n.totals.mu.Unlock()
	if got := len(n.totals.msgsIn); got != 2 {
		t.Fatalf("node-wide counters hold %d message types after 50 made-up ones and a ping, want 2", got)
	}
	if n.totals.msgsIn[msgTypeUnknown] != 50 || n.totals.msgsIn[MsgPing] != 1 {
		t.Fatalf("counters = %v", n.totals.msgsIn)
	}
}

// An address is bounded where gossip is accepted AND where it is stored: one
// megabyte-long "address" in the table made every later getpeers answer too
// large for the asker to accept.
func TestOversizedGossipAddressesAreRefused(t *testing.T) {
	n, _, _ := testNode(t)
	n.cfg.MaxPeers = 0
	atk, _ := bufPeer()
	atk.version, atk.ip, atk.verified, atk.caps = protoV3, "10.0.0.9", "10.0.0.9:1", map[string]bool{}
	now := time.Now().Unix()
	for i := 0; i < 3; i++ {
		a := strings.Repeat("a", 500_000) + fmt.Sprintf("%d.example:3000", i)
		n.onPeers(atk, Message{Type: MsgPeers, Peers: []string{a}, Addrs: []PeerAddr{{Addr: a, Time: now}}})
	}
	n.handleMessage(atk, Message{Type: MsgHello, Addr: strings.Repeat("h", 900_000) + ".example:3000"})
	if nw, tr := n.addrs.Size(); nw+tr != 0 {
		t.Fatalf("address table holds %d oversized entries", nw+tr)
	}
	if n.addrs.Add(strings.Repeat("b", maxPeerAddrLen)+":3000", "config") {
		t.Fatal("addrman.Add took an address longer than an address can be")
	}

	// Capabilities ride along with an address and are bounded with it.
	caps := []string{CapServesBlocks, strings.Repeat("c", 100_000)}
	for i := 0; i < 100; i++ {
		caps = append(caps, fmt.Sprintf("cap%d", i))
	}
	n.onPeers(atk, Message{Type: MsgPeers, Addrs: []PeerAddr{{Addr: "10.0.0.7:3000", Time: now, Caps: caps}}})
	var got []string
	for _, e := range n.addrs.Snapshot() {
		if e.Addr == "10.0.0.7:3000" {
			got = e.Caps
		}
	}
	if len(got) == 0 || len(got) > maxAddrCaps {
		t.Fatalf("entry carries %d capabilities, want 1..%d", len(got), maxAddrCaps)
	}
	for _, c := range got {
		if len(c) > maxCapLen {
			t.Fatalf("entry kept a %d-byte capability", len(c))
		}
	}

	// A saved table is held to the same bounds when it is loaded.
	n.addrs.Restore([]addrEntry{{Addr: strings.Repeat("r", 1<<20) + ":1"}, {Addr: "10.0.0.8:3000", Caps: caps}})
	for _, e := range n.addrs.Snapshot() {
		if len(e.Addr) > maxPeerAddrLen || len(e.Caps) > maxAddrCaps {
			t.Fatalf("Restore kept an out-of-bounds entry (%d-byte address, %d caps)", len(e.Addr), len(e.Caps))
		}
	}

	// What an honest peer is then told fits in the message it is told in.
	var out bytes.Buffer
	h := &peer{id: "h", version: protoV3, caps: map[string]bool{}, enc: newMsgWriter(&out)}
	h.enc.binary = true
	n.onGetPeers(h)
	var reply Message
	if err := newMsgReader(&out).Decode(&reply); err != nil {
		t.Fatalf("an honest peer cannot decode this node's getpeers answer: %v", err)
	}
}

// A count is bounded by the bytes remaining, but an element in memory is far
// larger than its smallest encoding: a one-megabyte frame claiming a million
// elements reserved hundreds of megabytes before the first one failed.
func TestDecoderDoesNotPreallocateOnAClaimedCount(t *testing.T) {
	for _, tag := range []byte{fTxs, fBlocks, fHeaders} {
		w := &wbuf{}
		w.field(fType)
		w.str("txs")
		w.field(tag)
		w.u64(1 << 20)
		w.b = append(w.b, make([]byte, 1<<20)...)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		var m Message
		err := decodeMessageBinary(w.b, &m)
		runtime.ReadMemStats(&after)
		if err == nil {
			t.Fatalf("tag %d: a frame of zero bytes decoded as a million elements", tag)
		}
		if mib := (after.TotalAlloc - before.TotalAlloc) >> 20; mib > 8 {
			t.Fatalf("tag %d: decoding a 1 MiB frame allocated %d MiB", tag, mib)
		}
	}
}

// The per-type size cap is read from the type at the head of the frame. A
// frame that named a second type at its end was capped as the first and
// handled as the second.
func TestBinaryFrameTypeIsFirstAndOnly(t *testing.T) {
	w := &wbuf{}
	w.field(fType)
	w.str("blocks")
	w.field(fReason)
	w.blob(make([]byte, 8<<20))
	w.field(fType)
	w.str("ping")
	w.field(fEnd)
	var m Message
	if err := newMsgReader(frameOf(w.b)).Decode(&m); err == nil {
		t.Fatalf("an 8 MiB frame decoded as a %q", m.Type)
	}

	// No leading type: nothing to be capped by, so only a small frame is read.
	w = &wbuf{}
	w.field(fReason)
	w.blob(make([]byte, 2<<20))
	w.field(fType)
	w.str("ping")
	w.field(fEnd)
	if err := newMsgReader(frameOf(w.b)).Decode(&m); err == nil {
		t.Fatal("a 2 MiB binary frame with no leading type was decoded")
	}

	// A type name too long to be peeked gets the small cap after decoding.
	w = &wbuf{}
	w.field(fType)
	w.str(strings.Repeat("t", 40))
	w.field(fReason)
	w.blob(make([]byte, 2<<20))
	w.field(fEnd)
	if err := newMsgReader(frameOf(w.b)).Decode(&m); err == nil {
		t.Fatal("a 2 MiB frame of an unknown type was decoded")
	}

	// What this node writes still round-trips.
	var buf bytes.Buffer
	enc := newMsgWriter(&buf)
	enc.binary = true
	if err := enc.Encode(Message{Type: MsgPing, Nonce: 7}); err != nil {
		t.Fatal(err)
	}
	if err := newMsgReader(&buf).Decode(&m); err != nil || m.Type != MsgPing || m.Nonce != 7 {
		t.Fatalf("round trip = %+v, %v", m, err)
	}
}

// A second compact announcement of the same block, from another peer, replaced
// the reconstruction already waiting on the first: the first peer's answer was
// then refused, and a peer that re-announced and never answered held the block
// back.
func TestCompactReconstructionIsPerPeer(t *testing.T) {
	a := newBlockAssembly()
	honest, other := &peer{id: "h"}, &peer{id: "m"}
	now := time.Now()
	if !a.put("B", &pendingBlock{from: honest, deadline: now.Add(time.Minute)}, now) {
		t.Fatal("first reconstruction refused")
	}
	if !a.put("B", &pendingBlock{from: other, deadline: now.Add(time.Minute)}, now) {
		t.Fatal("a second announcer was not given its own reconstruction")
	}
	if a.put("B", &pendingBlock{from: honest, deadline: now.Add(time.Hour)}, now) {
		t.Fatal("re-announcing restarted a reconstruction already waiting on that peer")
	}
	if _, ok := a.take("B", now, honest); !ok {
		t.Fatal("the first announcer can no longer complete its reconstruction")
	}
	if _, ok := a.take("B", now, honest); ok {
		t.Fatal("a reconstruction was taken twice")
	}
	if _, ok := a.take("B", now, other); !ok {
		t.Fatal("the second announcer's reconstruction is gone")
	}

	// A peer that leaves mid-reconstruction: its blocks are asked for elsewhere.
	n, _, _ := testNode(t)
	gone, _ := bufPeer()
	gone.id = "gone"
	stays, staysBuf := bufPeer()
	stays.id, stays.caps = "stays", map[string]bool{CapServesBlocks: true}
	n.addPeer(gone)
	n.addPeer(stays)
	n.assembly.put("H", &pendingBlock{header: core.Header{Index: 5, Hash: "H"}, from: gone, deadline: now.Add(time.Minute)}, now)
	n.refetchPending(gone)
	if n.assembly.len() != 0 {
		t.Fatal("a departed peer's reconstruction is still pending")
	}
	asked := false
	for _, m := range sentMsgs(t, staysBuf) {
		if m.Type == MsgGetData && m.Hash == "H" {
			asked = true
		}
	}
	if !asked && stays.servesBlocks() {
		t.Fatal("the block a departed peer was supplying was not requested from anyone else")
	}
}

// getblocktxn names each missing position once, ascending. Naming one position
// a thousand times bought a thousand copies of the largest transaction.
func TestGetBlockTxnRefusesRepeatedPositions(t *testing.T) {
	n, blk, _ := blockWithPending(t, 3)
	if err := n.chain.AddBlock(blk); err != nil {
		t.Fatal(err)
	}
	p, buf := bufPeer()
	n.onGetBlockTxn(p, blk.Index, blk.Hash, []uint32{1, 1, 1, 1})
	if got := sentMsgs(t, buf); len(got) != 0 {
		t.Fatalf("a request repeating one position was answered with %d transactions", len(got[0].Txs))
	}
	n.onGetBlockTxn(p, blk.Index, blk.Hash, []uint32{1, 3})
	got := sentMsgs(t, buf)
	if len(got) != 1 || len(got[0].Txs) != 2 {
		t.Fatalf("an honest request got %+v", got)
	}
}

// Answers much larger than their request are served only within the peer's
// upload budget — headers and filter data as well as bodies.
func TestHeaderAndFilterServingIsBudgeted(t *testing.T) {
	n, _, _ := testNode(t)
	if _, err := n.Generate(5); err != nil {
		t.Fatal(err)
	}
	p, buf := bufPeer()
	p.upload = newByteBudget(0, 1) // one byte, never refilled

	n.handleMessage(p, Message{Type: MsgGetHeaders, From: 1})
	if got := sentMsgs(t, buf); len(got) != 1 || len(got[0].Headers) != 5 {
		t.Fatalf("first getheaders = %+v, want the 5 headers", got)
	}
	// The budget is now spent; further requests of any of these kinds wait.
	n.handleMessage(p, Message{Type: MsgGetHeaders, From: 1})
	n.onGetCFilters(p, 1, 5)
	n.onGetCFHeaders(p, 1, 5)
	n.onGetBlockTxn(p, 1, n.chain.Tip().Hash, []uint32{0})
	if got := sentMsgs(t, buf); len(got) != 0 {
		t.Fatalf("a peer over its upload budget was still served %d answers (first: %s)", len(got), got[0].Type)
	}
	if _, denied := p.upload.counters(); denied < 3 {
		t.Fatalf("budget recorded %d denials, want at least 3", denied)
	}
}

// A fresh upload budget is as large as the largest frame, and admits one block
// past itself: a full window of large blocks encoded to more than a frame can
// carry, and the connection was closed on the write — every time.
func TestBlockBatchIsCutBelowTheFrameLimit(t *testing.T) {
	n, _, _ := testNode(t)
	big := core.Transaction{Memo: strings.Repeat("m", 100)}
	per := big.Size()
	var txs []core.Transaction
	for size := 0; size < 1<<20; size += per {
		txs = append(txs, big)
	}
	blocks := make([]core.Block, 100) // ~100 MiB of bodies
	for i := range blocks {
		blocks[i] = core.Block{Index: uint64(i + 1), Transactions: txs}
	}
	p, _ := bufPeer()
	p.upload = newByteBudget(uploadBytesPerSec, uploadBurstBytes)
	got := n.budgetBlocks(p, blocks)
	total := 0
	for i := range got {
		total += blockBytes(got[i])
	}
	if len(got) == 0 || total > maxFrame/2 {
		t.Fatalf("batch of %d blocks is %d bytes, want at least one block and at most %d", len(got), total, maxFrame/2)
	}
	// One block larger than the cut is still served on its own.
	if got := n.budgetBlocks(&peer{}, blocks[:1]); len(got) != 1 {
		t.Fatal("a single block was cut from its own batch")
	}
}

// A handshake that hands this node its own public key back is a reflection.
// It used to complete — the MAC is this node's own — and the node then read its
// own identity frame, concluded the address was itself, and never dialed it
// again.
func TestHandshakeRefusesItsOwnEcho(t *testing.T) {
	c1, c2 := net.Pipe()
	defer c1.Close()
	go func() {
		// The far end sends back exactly what it was sent.
		buf := make([]byte, handshakeLen)
		if _, err := io.ReadFull(c2, buf); err == nil {
			_, _ = c2.Write(buf)
		}
	}()
	done := make(chan error, 1)
	go func() { _, _, err := secureHandshake(c1, []byte("network-key")); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a handshake with our own echo succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handshake with an echo did not return")
	}
}

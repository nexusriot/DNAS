package node

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// deliverBlocks hands blocks to n as the answer to a request for exactly
// their range — the only kind of batch onBlocks now accepts.
func deliverBlocks(n *Node, p *peer, blocks []core.Block) {
	if len(blocks) > 0 {
		n.trackRequest(p, blocks[0].Index, blocks[len(blocks)-1].Index)
	}
	n.onBlocks(p, blocks)
}

// v3Peer is a recording peer that negotiated protocol version 3.
func v3Peer(t *testing.T, caps ...string) (*peer, chan Message) {
	t.Helper()
	p, msgs := recordingPeer(t)
	p.version = protoV3
	p.id = fmt.Sprintf("v3-%p", p)
	for _, c := range caps {
		p.caps[c] = true
	}
	return p, msgs
}

// next returns the next message sent to a recording peer, or fails.
func next(t *testing.T, msgs chan Message) Message {
	t.Helper()
	select {
	case m := <-msgs:
		return m
	case <-time.After(2 * time.Second):
		t.Fatal("no message sent")
		return Message{}
	}
}

// nothing asserts a recording peer is sent nothing for a short while.
func nothing(t *testing.T, msgs chan Message, what string) {
	t.Helper()
	select {
	case m := <-msgs:
		t.Fatalf("%s: got %s", what, m.Type)
	case <-time.After(150 * time.Millisecond):
	}
}

// ---------------------------------------------------------------------------
// Tier 0 #7: bounded dials, dial loops that end, no dialing from gossip
// ---------------------------------------------------------------------------

// A dial loop to an address that never answers used to retry forever and hold
// its outbound slot (pb.dialing) for the life of the node. It now gives up
// after maxDialLoopFailures and hands the slot back.
func TestDialLoopGivesUpAndFreesItsSlot(t *testing.T) {
	n, _, _ := testNode(t)
	t.Cleanup(n.Shutdown)
	var attempts atomic.Int32
	n.dialFn = func(string) (net.Conn, error) {
		attempts.Add(1)
		return nil, errors.New("unreachable")
	}
	n.dialBase = time.Millisecond
	const addr = "192.0.2.7:3000"
	if !n.book.shouldDial(addr) || !n.addrs.Reserve(addr) {
		t.Fatal("could not reserve the slot")
	}
	done := make(chan struct{})
	go func() { n.dialLoop(addr); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the dial loop to a dead address never ended")
	}
	if got := int(attempts.Load()); got != maxDialLoopFailures {
		t.Fatalf("dialed %d times, want %d", got, maxDialLoopFailures)
	}
	if c := n.book.dialCount(); c != 0 {
		t.Fatalf("%d outbound slots still held after the loop gave up", c)
	}
}

// Gossip only feeds the addrman. An address the addrman refuses (its group's
// table share is full) used to be dialed anyway, straight from MsgPeers.
func TestGossipedAddressesAreNotDialedDirectly(t *testing.T) {
	n, _, _ := testNode(t)
	t.Cleanup(n.Shutdown)
	var mu sync.Mutex
	dialed := map[string]bool{}
	n.dialFn = func(a string) (net.Conn, error) {
		mu.Lock()
		dialed[a] = true
		mu.Unlock()
		return nil, errors.New("unreachable")
	}
	n.dialBase = time.Hour // one attempt per loop is enough to observe
	// Fill group 10.1/16's share of the table without dialing anything.
	for i := 0; i < maxEntriesPerGroup; i++ {
		n.addrs.Add(fmt.Sprintf("10.1.%d.%d:3000", i/200, i%200+1), "test")
	}
	const gossiped = "10.1.250.250:3000"
	p, _ := recordingPeer(t)
	n.handleMessage(p, Message{Type: MsgPeers, Peers: []string{gossiped}})
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if dialed[gossiped] {
		t.Fatal("an address the addrman refused was dialed straight from gossip")
	}
	n.addrs.mu.Lock()
	defer n.addrs.mu.Unlock()
	for a := range dialed {
		if n.addrs.entries[a] == nil {
			t.Fatalf("dialed %s, which the addrman does not hold", a)
		}
	}
}

// ---------------------------------------------------------------------------
// Tier 0 #8: bans disconnect, decay, are bounded, and key IPv6 by /64
// ---------------------------------------------------------------------------

// Reaching the ban threshold used to only log: the peer stayed connected.
func TestBanThresholdDisconnectsThePeer(t *testing.T) {
	a, errA, b, errB := handshakePair(t, nil, nil)
	if errA != nil || errB != nil {
		t.Fatal(errA, errB)
	}
	n, _, _ := testNode(t)
	p := &peer{conn: a, enc: newMsgWriter(a), id: "liar", caps: map[string]bool{}}
	go func() { _, _ = io.Copy(io.Discard, b) }()
	n.addPeer(p)
	genesis := core.GenesisBlock()
	bad := []core.Header{{Index: 1, PrevHash: genesis.Hash, Hash: "bogus", Bits: core.GenesisBits}}
	for i := 0; i < (banThreshold+banBadHeaders-1)/banBadHeaders; i++ {
		n.onHeaders(p, bad)
	}
	if !n.bans.banned(p.id) {
		t.Fatal("peer not banned")
	}
	if _, err := a.Write([]byte("x")); err == nil {
		t.Fatal("a banned peer's connection is still open")
	}
	if n.P2PStats().MisbehaveDrops != 1 {
		t.Fatalf("misbehaviour drops = %d, want 1", n.P2PStats().MisbehaveDrops)
	}
}

func TestBanScoresDecayAndBansExpire(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	b := newBanbook(100)
	b.now = func() time.Time { return now }
	b.add("staller", banStalling)
	now = now.Add(5 * banDecayInterval)
	if got := b.scoreOf("staller"); got != banStalling-5 {
		t.Fatalf("score after 5 decay steps = %d, want %d", got, banStalling-5)
	}
	now = now.Add(10 * banDecayInterval)
	if got := b.scoreOf("staller"); got != 0 {
		t.Fatalf("score fully decayed = %d, want 0", got)
	}
	// An honest peer stalling once a day is never banned.
	for i := 0; i < 30; i++ {
		if b.add("sometimes-slow", banStalling) {
			t.Fatalf("banned on day %d for one stall a day", i)
		}
		now = now.Add(24 * time.Hour)
	}
	// A real ban holds for banDuration and then lifts entirely.
	if !b.add("bad", banThreshold) {
		t.Fatal("threshold did not ban")
	}
	now = now.Add(banDuration - time.Minute)
	if !b.banned("bad") {
		t.Fatal("ban lifted early")
	}
	now = now.Add(2 * time.Minute)
	if b.banned("bad") || b.scoreOf("bad") != 0 {
		t.Fatal("ban did not expire")
	}
}

func TestBanTableIsBoundedAndPersistsBounded(t *testing.T) {
	b := newBanbook(100)
	b.max = 16
	for i := 0; i < 1000; i++ {
		b.add(fmt.Sprintf("k%d", i), 1)
	}
	if got := len(b.snapshot()); got > 16 {
		t.Fatalf("table holds %d entries, cap 16", got)
	}
	if got := len(b.persist()); got > 16 {
		t.Fatalf("persisted %d entries, cap 16", got)
	}
	// Bans are evicted last.
	b.add("banned", banThreshold)
	for i := 0; i < 100; i++ {
		b.add(fmt.Sprintf("j%d", i), 1)
	}
	if !b.banned("banned") {
		t.Fatal("an active ban was evicted ahead of mere scores")
	}
	if b.stats().Evicted == 0 {
		t.Fatal("evictions not counted")
	}
}

func TestIPv6BansKeyedBySlash64(t *testing.T) {
	a, b := banKeyForIP("2001:db8:1:2::1"), banKeyForIP("2001:db8:1:2:ffff::9")
	if a != b {
		t.Fatalf("two addresses in one /64 got different keys: %s vs %s", a, b)
	}
	if banKeyForIP("2001:db8:1:3::1") == a {
		t.Fatal("different /64s share a key")
	}
	if banKeyForIP("203.0.113.9") != "203.0.113.9" {
		t.Fatal("IPv4 keys must be the address itself")
	}
	if normalizeBanKey("2001:db8:1:2::77") != a {
		t.Fatal("an operator's raw IPv6 address does not map to its /64 key")
	}
}

func TestBansPersistWithTimestampsAndLegacyFileLoads(t *testing.T) {
	dir := t.TempDir()
	w, _ := wallet.New()
	n1 := New(Config{ListenAddr: "127.0.0.1:0", StateDir: dir}, core.NewBlockchain(), core.NewMempool(), w)
	n1.bans.add("bad", banThreshold)
	n1.bans.add("meh", 30)
	n1.saveState()
	n2 := New(Config{ListenAddr: "127.0.0.1:0", StateDir: dir}, core.NewBlockchain(), core.NewMempool(), w)
	n2.loadState()
	if !n2.bans.banned("bad") || n2.bans.scoreOf("meh") != 30 {
		t.Fatalf("restored: bad banned=%v meh=%d", n2.bans.banned("bad"), n2.bans.scoreOf("meh"))
	}
	// A bans.json from before decay (a bare map) still loads.
	writeJSONFile(n1.statePath(bansFile), map[string]int{"old": 120, "older": 5})
	n3 := New(Config{ListenAddr: "127.0.0.1:0", StateDir: dir}, core.NewBlockchain(), core.NewMempool(), w)
	n3.loadState()
	if !n3.bans.banned("old") || n3.bans.scoreOf("older") != 5 {
		t.Fatal("legacy bans.json did not load")
	}
}

// ---------------------------------------------------------------------------
// Tier 0 #9: connectedTo does not trust the hello address
// ---------------------------------------------------------------------------

func TestInboundHelloCannotClaimAnotherNodesAddress(t *testing.T) {
	n, _, _ := testNode(t)
	in := &peer{inbound: true, ip: "198.51.100.7", remote: "198.51.100.7:51234", id: "in", caps: map[string]bool{}}
	in.verified = verifiedAddr(in, "")
	n.addPeer(in)
	const seed = "203.0.113.1:3000"
	n.handleMessage(in, Message{Type: MsgHello, Addr: seed})
	if n.connectedTo(seed) {
		t.Fatal("an inbound peer claiming a seed's address made the node think it is connected to the seed")
	}
	// Its own IP is a claim the connection backs up.
	n.handleMessage(in, Message{Type: MsgHello, Addr: "198.51.100.7:3000"})
	if !n.connectedTo("198.51.100.7:3000") {
		t.Fatal("a hello naming the connection's own IP should count")
	}
	// Outbound, the dialed address is what we are connected to, whatever the hello says.
	out := &peer{dialed: seed, ip: "203.0.113.1", id: "out", caps: map[string]bool{}}
	out.verified = verifiedAddr(out, "")
	n.addPeer(out)
	n.handleMessage(out, Message{Type: MsgHello, Addr: "elsewhere:1"})
	if !n.connectedTo(seed) || n.connectedTo("elsewhere:1") {
		t.Fatal("outbound connectedTo must follow the dialed address")
	}
}

// ---------------------------------------------------------------------------
// Tier 0 #10: best height only from validated headers
// ---------------------------------------------------------------------------

// A header whose work meets only the target it CLAIMS (the easiest legal one)
// passed ValidateHeaderChain and used to raise the node's best height for good.
func TestEasyForgedHeaderDoesNotRaiseBestHeight(t *testing.T) {
	n, _, w := testNode(t)
	p, _ := recordingPeer(t)
	p.id = "forger"
	n.addPeer(p)
	tip := n.chain.Tip()
	forged := core.Block{
		Index: 1, Timestamp: tip.Timestamp + 1, PrevHash: tip.Hash, Bits: core.PowLimitBits,
		Transactions: []core.Transaction{core.NewCoinbaseAt(w.Address(), core.BlockReward(1), 1)},
	}
	forged.MerkleRoot = core.MerkleRoot(forged.Transactions)
	forged, ok := core.Mine(forged, nil)
	if !ok || !forged.Header().HasValidPoW() {
		t.Fatal("could not forge a header")
	}
	n.onHeaders(p, []core.Header{forged.Header()})
	if got := n.bestKnownHeight(); got != 0 {
		t.Fatalf("a header at the wrong difficulty raised the best height to %d", got)
	}
	if n.bans.scoreOf(p.id) == 0 {
		t.Fatal("a header at the wrong difficulty went unpunished")
	}
	// A real header does raise it.
	blocks := chainOfBlocks(t, 3)
	hs := []core.Header{blocks[0].Header(), blocks[1].Header(), blocks[2].Header()}
	good, _ := recordingPeer(t)
	good.id = "good"
	n.addPeer(good)
	n.onHeaders(good, hs)
	if got := n.bestKnownHeight(); got != 3 {
		t.Fatalf("validated headers: best = %d, want 3", got)
	}
}

// ---------------------------------------------------------------------------
// Tier 0 #11: getmempool hides stem transactions, once per connection
// ---------------------------------------------------------------------------

func TestGetMempoolHidesStemTxsAndAnswersOnce(t *testing.T) {
	n, mp, w := fundedNode(t)
	t.Cleanup(n.dand.stopAll)
	bob, _ := wallet.New()
	stem := signed(t, w, bob.Address(), core.Coin, 0)
	public := signed(t, w, bob.Address(), core.Coin, 1)
	for _, tx := range []core.Transaction{stem, public} {
		if _, err := mp.Add(tx); err != nil {
			t.Fatal(err)
		}
	}
	n.dand.startEmbargo(stem.Hash(), func() {})

	p, msgs := recordingPeer(t)
	n.handleMessage(p, Message{Type: MsgGetMempool})
	m := next(t, msgs)
	if m.Type != MsgMempool || len(m.Txs) != 1 || m.Txs[0].Hash() != public.Hash() {
		t.Fatalf("getmempool answer: %s with %d txs; want only the fluffed one", m.Type, len(m.Txs))
	}
	n.handleMessage(p, Message{Type: MsgGetMempool})
	nothing(t, msgs, "a second getmempool on the same connection")
	// Asking for the stem tx by id does not reveal it either.
	q, qmsgs := v3Peer(t)
	n.handleMessage(q, Message{Type: MsgGetTx, Hashes: []string{stem.Hash()}})
	if m := next(t, qmsgs); m.Type != MsgNotFound {
		t.Fatalf("gettx for a stem tx answered %s, want notfound", m.Type)
	}
}

// ---------------------------------------------------------------------------
// Tier 1 #1: per-peer outbound queue
// ---------------------------------------------------------------------------

// A peer that stops reading used to hold every relay loop for peerWriteTimeout
// per message. Now its queue fills, it is dropped, and nobody else waits.
func TestStalledPeerDoesNotDelayRelayToOthers(t *testing.T) {
	n, _, _ := testNode(t)
	pr, pw := io.Pipe() // nobody reads pr: writes block forever
	t.Cleanup(func() { _ = pr.Close() })
	stuck := &peer{enc: newMsgWriter(pw), id: "stuck", caps: map[string]bool{}}
	stuck.startWriter()
	fast, fastMsgs := recordingPeer(t)
	fast.startWriter()
	t.Cleanup(fast.stopWriter)
	n.addPeer(stuck)
	n.addPeer(fast)

	start := time.Now()
	for i := 0; i < peerSendQueue+10; i++ {
		n.broadcast(Message{Type: MsgInv, Index: uint64(i + 1), Hash: "h"})
	}
	if el := time.Since(start); el > time.Second {
		t.Fatalf("broadcasting took %s with a stalled peer", el)
	}
	if m := next(t, fastMsgs); m.Type != MsgInv {
		t.Fatalf("fast peer got %s", m.Type)
	}
	select {
	case <-stuck.done:
	case <-time.After(time.Second):
		t.Fatal("a peer whose queue overflowed was not dropped")
	}
	if stuck.stats.queueDrops.Load() == 0 {
		t.Fatal("queue overflow not counted")
	}
}

// ---------------------------------------------------------------------------
// Tier 1 #2: block responses are matched to requests
// ---------------------------------------------------------------------------

func TestUnsolicitedBlocksDoNotClearTheRequest(t *testing.T) {
	blocks := chainOfBlocks(t, 4)
	n, _, _ := testNode(t)
	p, _ := recordingPeer(t)
	n.trackRequest(p, 3, 4)
	n.onBlocks(p, blocks[:2]) // heights 1-2: not what was asked
	if !n.requestOutstanding(p) {
		t.Fatal("an unsolicited batch cleared the outstanding request")
	}
	if n.chain.Height() != 0 || n.orphans.len() != 0 {
		t.Fatal("an unsolicited batch was applied or buffered")
	}
	n.onBlocks(p, blocks[2:]) // 3-4: the answer
	if n.requestOutstanding(p) {
		t.Fatal("the matching answer did not clear the request")
	}
}

// ---------------------------------------------------------------------------
// Tier 1 #3: bounded orphan pool
// ---------------------------------------------------------------------------

func TestOrphanPoolOnlyTakesBlocksNamedByValidatedHeaders(t *testing.T) {
	blocks := chainOfBlocks(t, 4)
	n, _, _ := testNode(t)
	p, _ := recordingPeer(t)
	p.id = "syncer"
	if n.bufferOrphan(blocks[2], p) {
		t.Fatal("buffered a far block no validated header names")
	}
	noteHeadersOf(n, blocks)
	if !n.bufferOrphan(blocks[2], p) {
		t.Fatal("refused a block a validated header names")
	}
	if got := n.orphans.fromSource(p.id); got != 1 {
		t.Fatalf("source accounting = %d, want 1", got)
	}
	// Per-peer cap.
	pool := newOrphanPool(100, orphanPoolBytes)
	pool.maxPerSource = 2
	for i := range blocks {
		pool.addFrom(blocks[i], "greedy")
	}
	if pool.fromSource("greedy") != 2 || pool.len() != 2 {
		t.Fatalf("one peer holds %d of the pool, cap 2", pool.fromSource("greedy"))
	}
	if !pool.addFrom(blocks[3], "other") {
		t.Fatal("another peer was crowded out")
	}
	pool.takeChildren(blocks[0].PrevHash)
	if pool.fromSource("greedy") != 1 {
		t.Fatal("taking a block did not release its source's share")
	}
}

// ---------------------------------------------------------------------------
// Tier 1 #4: announcer list and retry
// ---------------------------------------------------------------------------

func TestWithheldTxIsRequestedFromTheNextAnnouncer(t *testing.T) {
	n, _, _ := testNode(t)
	h := core.NewCoinbase("x", 1).Hash()
	a, aMsgs := v3Peer(t, CapTxInv)
	b, bMsgs := v3Peer(t, CapTxInv)
	c, cMsgs := v3Peer(t, CapTxInv)
	n.addPeer(a)
	n.addPeer(b)
	n.addPeer(c)
	n.handleMessage(a, Message{Type: MsgTxInv, Hashes: []string{h}})
	if m := next(t, aMsgs); m.Type != MsgGetTx {
		t.Fatalf("first announcer got %s", m.Type)
	}
	n.handleMessage(b, Message{Type: MsgTxInv, Hashes: []string{h}})
	n.handleMessage(c, Message{Type: MsgTxInv, Hashes: []string{h}})
	nothing(t, bMsgs, "a second announcer while the first request is fresh")

	// a withholds: on timeout the next announcer is asked.
	got := n.txReq.retry(time.Now().Add(txRequestTimeout+time.Second), n.isLive)
	for q, hs := range got {
		q.send(Message{Type: MsgGetTx, Hashes: hs})
	}
	if m := next(t, bMsgs); m.Type != MsgGetTx || m.Hashes[0] != h {
		t.Fatalf("next announcer got %s", m.Type)
	}
	// b says notfound: c is asked at once, without another timeout.
	n.handleMessage(b, Message{Type: MsgNotFound, Hashes: []string{h}})
	if m := next(t, cMsgs); m.Type != MsgGetTx || m.Hashes[0] != h {
		t.Fatalf("third announcer got %s", m.Type)
	}
}

// ---------------------------------------------------------------------------
// Tier 1 #5: notfound / reject / getdata by hash / sendheaders / feefilter
// ---------------------------------------------------------------------------

func TestV3MessagesRoundTripTheBinaryWire(t *testing.T) {
	in := []Message{
		{Type: MsgNotFound, Hashes: []string{"aa"}, Hash: "bb", Index: 3},
		{Type: MsgReject, Of: MsgTx, Hash: "cc", Reason: "too cheap"},
		{Type: MsgFeeFilter, FeeRate: 42},
		{Type: MsgPing, Nonce: 7},
		{Type: MsgPeers, Addrs: []PeerAddr{{Addr: "1.2.3.4:5", Time: 99, Caps: []string{CapServesBlocks}}}},
	}
	for _, m := range in {
		var out Message
		if err := decodeMessageBinary(encodeMessageBinary(m), &out); err != nil {
			t.Fatalf("%s: %v", m.Type, err)
		}
		if fmt.Sprint(out) != fmt.Sprint(m) {
			t.Fatalf("round trip changed %s:\n in  %+v\n out %+v", m.Type, m, out)
		}
	}
}

func TestGetDataByHashAndNotFound(t *testing.T) {
	n, _, _ := fundedNode(t)
	p, msgs := v3Peer(t)
	b3, _ := n.chain.BlockAt(3)
	n.handleMessage(p, Message{Type: MsgGetData, Index: 999, Hash: b3.Hash})
	if m := next(t, msgs); m.Type != MsgBlock || m.Block.Hash != b3.Hash {
		t.Fatalf("getdata by hash answered %s", m.Type)
	}
	n.handleMessage(p, Message{Type: MsgGetData, Index: 3, Hash: "f00d"})
	if m := next(t, msgs); m.Type != MsgNotFound || m.Hash != "f00d" {
		t.Fatalf("getdata for an unknown hash answered %s, want notfound", m.Type)
	}
	// An older peer is not sent a type it does not know.
	old, oldMsgs := recordingPeer(t)
	old.version = 2
	n.handleMessage(old, Message{Type: MsgGetData, Index: 1 << 40})
	nothing(t, oldMsgs, "notfound to a version-2 peer")
}

func TestRejectedTxIsRejectedToV3PeersOnly(t *testing.T) {
	n, _, _ := testNode(t)
	bogus := core.Transaction{From: "nobody", To: "x", Amount: 1, Nonce: 0}
	p, msgs := v3Peer(t)
	n.handleMessage(p, Message{Type: MsgTx, Tx: &bogus})
	if m := next(t, msgs); m.Type != MsgReject || m.Of != MsgTx || m.Hash != bogus.Hash() || m.Reason == "" {
		t.Fatalf("got %+v, want a reject naming the tx", m)
	}
	old, oldMsgs := recordingPeer(t)
	bogus.Nonce = 1
	n.handleMessage(old, Message{Type: MsgTx, Tx: &bogus})
	nothing(t, oldMsgs, "reject to an old peer")
}

func TestSendHeadersAndFeeFilterAreHonoured(t *testing.T) {
	n, _, w := fundedNode(t)
	p, msgs := v3Peer(t, CapTxInv)
	n.addPeer(p)
	n.handleMessage(p, Message{Type: MsgSendHeaders})
	if _, err := n.Generate(1); err != nil {
		t.Fatal(err)
	}
	if m := next(t, msgs); m.Type != MsgHeaders || len(m.Headers) != 1 || m.Headers[0].Index != n.chain.Height() {
		t.Fatalf("a sendheaders peer got %s for a new block", m.Type)
	}
	bob, _ := wallet.New()
	cheap := signed(t, w, bob.Address(), core.Coin, 0)
	n.handleMessage(p, Message{Type: MsgFeeFilter, FeeRate: cheap.Fee/uint64(cheap.Size()) + 1})
	n.announceTx(cheap, nil)
	nothing(t, msgs, "a tx below the peer's fee filter")
	n.handleMessage(p, Message{Type: MsgFeeFilter, FeeRate: 0})
	n.announceTx(cheap, nil)
	if m := next(t, msgs); m.Type != MsgTxInv {
		t.Fatalf("with the filter lifted got %s", m.Type)
	}
}

// ---------------------------------------------------------------------------
// Tier 1 #6: timestamped address gossip
// ---------------------------------------------------------------------------

func TestAddressGossipCarriesTimestampsForV3AndStringsForOld(t *testing.T) {
	n, _, _ := testNode(t)
	n.cfg.AdvertiseAddr = "203.0.113.5:3000"
	n.addrs.Add("198.51.100.1:3000", "test")
	n.addrs.Good("198.51.100.1:3000")

	p, msgs := v3Peer(t)
	n.handleMessage(p, Message{Type: MsgGetPeers})
	m := next(t, msgs)
	if len(m.Addrs) < 2 || len(m.Peers) != 0 {
		t.Fatalf("v3 getpeers answer: %d addrs, %d strings", len(m.Addrs), len(m.Peers))
	}
	for _, a := range m.Addrs {
		if a.Time == 0 {
			t.Fatalf("%s carries no timestamp", a.Addr)
		}
	}
	old, oldMsgs := recordingPeer(t)
	n.handleMessage(old, Message{Type: MsgGetPeers})
	if m := next(t, oldMsgs); len(m.Peers) == 0 || len(m.Addrs) != 0 {
		t.Fatal("an old peer must get the plain string list")
	}
}

func TestGossipedAddressesAreScreenedByAgeAndCapability(t *testing.T) {
	n, _, _ := testNode(t)
	t.Cleanup(n.Shutdown)
	n.dialFn = func(string) (net.Conn, error) { return nil, errors.New("no") }
	n.dialBase = time.Hour
	now := time.Now().Unix()
	p, _ := v3Peer(t)
	n.handleMessage(p, Message{Type: MsgPeers, Addrs: []PeerAddr{
		{Addr: "198.51.100.1:1", Time: now, Caps: []string{CapServesBlocks}},
		{Addr: "198.51.100.2:1", Time: now - int64(4*24*time.Hour/time.Second)}, // stale
		{Addr: "198.51.100.3:1", Time: now + 3600},                              // future
		{Addr: "198.51.100.4:1", Time: now, Caps: []string{CapClient}},          // a client
		{Addr: "198.51.100.5:1", Time: now, Caps: []string{CapMempool}},         // v3, not serving blocks
	}})
	n.addrs.mu.Lock()
	defer n.addrs.mu.Unlock()
	if e := n.addrs.entries["198.51.100.1:1"]; e == nil || e.Seen.IsZero() {
		t.Fatal("a fresh serving address was not recorded with its timestamp")
	}
	for _, a := range []string{"198.51.100.2:1", "198.51.100.3:1", "198.51.100.4:1", "198.51.100.5:1"} {
		if n.addrs.entries[a] != nil {
			t.Fatalf("%s should have been screened out", a)
		}
	}
}

// ---------------------------------------------------------------------------
// Tier 1 #7: clients are never assigned block ranges
// ---------------------------------------------------------------------------

func TestLightPeersAreNotAssignedBlockRanges(t *testing.T) {
	n, _, _ := testNode(t)
	client, cMsgs := v3Peer(t, CapClient)
	nonServer, nsMsgs := v3Peer(t, CapMempool)
	client.noteBest(500)
	nonServer.noteBest(500)
	n.addPeer(client)
	n.addPeer(nonServer)
	n.requestMoreBlocks()
	nothing(t, cMsgs, "a client asked for blocks")
	nothing(t, nsMsgs, "a v3 peer without CapServesBlocks asked for blocks")

	server, sMsgs := v3Peer(t, CapServesBlocks)
	n.addPeer(server)
	n.requestMoreBlocks()
	if m := next(t, sMsgs); m.Type != MsgGetHeaders {
		t.Fatalf("a serving peer got %s", m.Type)
	}
	// A pre-v3 peer that does not call itself a client is still used.
	old := &peer{version: 2, caps: map[string]bool{}}
	if !old.servesBlocks() {
		t.Fatal("an old peer must be assumed to serve blocks")
	}
}

// ---------------------------------------------------------------------------
// Tier 1 #8: per-peer upload budget
// ---------------------------------------------------------------------------

func TestUploadBudgetTruncatesBlockBatches(t *testing.T) {
	n, _, _ := fundedNode(t)
	p, msgs := v3Peer(t)
	one := blockBytes(n.chain.Tip())
	p.upload = newByteBudget(0, float64(2*one)) // two blocks' worth, no refill
	n.handleMessage(p, Message{Type: MsgGetBlocks, From: 1, To: 10})
	m := next(t, msgs)
	if m.Type != MsgBlocks || len(m.Blocks) == 0 || len(m.Blocks) > 3 {
		t.Fatalf("budgeted getblocks returned %d blocks", len(m.Blocks))
	}
	n.handleMessage(p, Message{Type: MsgGetBlocks, From: 5, To: 10})
	if m := next(t, msgs); len(m.Blocks) != 0 || m.From != 5 {
		t.Fatalf("an exhausted budget still served %d blocks", len(m.Blocks))
	}
	if spent, denied := p.upload.counters(); spent == 0 || denied == 0 {
		t.Fatalf("budget counters: spent %d denied %d", spent, denied)
	}
}

// ---------------------------------------------------------------------------
// Tier 1 #9: one session per identity
// ---------------------------------------------------------------------------

func TestDuplicateSessionsFromOneIdentity(t *testing.T) {
	n, _, _ := testNode(t)
	self := n.identity.PublicKeyHex()
	higher, lower := self+"z", "0"+self[1:] // ids sorting above and below ours
	if lower >= self {
		lower = ""
	}

	first := &peer{id: higher, inbound: true}
	if !n.admitPeer(first) {
		t.Fatal("first session refused")
	}
	// Same direction again: refused.
	if n.admitPeer(&peer{id: higher, inbound: true}) {
		t.Fatal("a second inbound session from one identity was admitted")
	}
	// Opposite direction: the canonical connection is the one the LOWER id
	// dialed. Ours is lower, so our outbound one wins and replaces theirs.
	ours := &peer{id: higher, inbound: false}
	if !n.admitPeer(ours) {
		t.Fatal("the canonical (lower-id-dialed) connection was refused")
	}
	if n.isLive(first) || !n.isLive(ours) {
		t.Fatal("the non-canonical session was not replaced")
	}
	if n.P2PStats().DupSessions != 1 {
		t.Fatalf("dup sessions = %d, want 1", n.P2PStats().DupSessions)
	}
	if lower != "" {
		theirs := &peer{id: lower, inbound: true}
		if !n.admitPeer(theirs) || n.admitPeer(&peer{id: lower, inbound: false}) {
			t.Fatal("with a lower peer id, its dial is canonical and ours must be refused")
		}
	}
}

// ---------------------------------------------------------------------------
// Tier 1 #10: per-peer metrics
// ---------------------------------------------------------------------------

func TestPingNonceMeasuresRTTAndPeerInfoCarriesCounters(t *testing.T) {
	n, _, _ := testNode(t)
	p, msgs := v3Peer(t)
	n.addPeer(p)
	n.ping(p)
	ping := next(t, msgs)
	if ping.Type != MsgPing || ping.Nonce == 0 {
		t.Fatalf("v3 ping carries no nonce: %+v", ping)
	}
	time.Sleep(5 * time.Millisecond)
	n.handleMessage(p, Message{Type: MsgPong, Nonce: ping.Nonce + 1}) // a wrong nonce is ignored
	p.stats.noteIn(MsgPong)
	n.handleMessage(p, Message{Type: MsgPong, Nonce: ping.Nonce})
	var info PeerInfo
	for _, pi := range n.Peers() {
		info = pi
	}
	if info.PingMS <= 0 || info.MinPingMS <= 0 {
		t.Fatalf("rtt not measured: %+v", info)
	}
	if info.MsgsOut[string(MsgPing)] != 1 || info.MsgsIn[string(MsgPong)] != 1 {
		t.Fatalf("message counts: in %v out %v", info.MsgsIn, info.MsgsOut)
	}
	// A pre-v3 peer gets a plain ping (no field it cannot decode).
	old, oldMsgs := recordingPeer(t)
	old.version = 2
	n.ping(old)
	if m := next(t, oldMsgs); m.Nonce != 0 {
		t.Fatal("an old peer was sent a nonce")
	}
	n.bans.add("x", banThreshold)
	if st := n.P2PStats(); st.Bans.Banned != 1 || st.Bans.Issued != 1 || st.MsgsOut[string(MsgPing)] < 1 {
		t.Fatalf("p2p stats: %+v", st)
	}
}

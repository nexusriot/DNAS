package node

import (
	"io"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// One connected peer: its negotiated session, its outbound queue and writer,
// what it has proven about its chain, and its traffic counters.
//
// Sending used to be synchronous: p.send encoded straight onto the socket
// under a 20-second write deadline, so a relay loop serving every peer
// (broadcastExcept, announceTx, announceBlock) waited on each peer in turn and
// one stalled peer delayed block relay to everyone after it by up to 20 s. Now
// every established peer has a bounded queue drained by its own writer
// goroutine: a send is a channel push, and a peer whose queue is full has
// stopped reading and is disconnected rather than waited for.

// peerSendQueue bounds how many messages may wait for one peer's writer. Far
// more than a healthy peer ever has outstanding; a peer that fills it is not
// reading.
const peerSendQueue = 1024

type peer struct {
	conn *secureConn
	enc  *msgWriter
	mu   sync.Mutex // serializes writes to enc

	// addr is the peer's ADVERTISED address, from its hello. It is the peer's
	// own unverified claim: shown to operators and gossiped (through the
	// addrman, which does not trust it), but never used to decide who we are
	// connected to — see verified.
	addr string
	// dialed is the address we dialed, for an outbound peer ("" inbound).
	dialed string
	// remote is the transport's remote host:port.
	remote string
	// verified is the address this connection is known to be: the dialed
	// address outbound; inbound, the hello address only when its host is the
	// very IP the connection came from (else the raw remote address). It is
	// what connectedTo compares against, so an inbound peer cannot claim a
	// seed's address and stop us from ever dialing the real one.
	verified string

	id            string          // peer's authenticated identity public key
	ip            string          // remote IP, for ban scoring
	version       int             // negotiated (highest common) protocol version
	caps          map[string]bool // advertised capabilities (e.g. Dandelion++)
	lastResync    time.Time       // throttles re-sending our locator after non-linking headers
	askedMempool  bool            // we have requested this peer's pending transactions
	servedMempool atomic.Bool     // we have answered this peer's getmempool (once per connection)
	inbound       bool            // they dialed us (rather than the other way round)
	since         time.Time       // when the connection was established
	// timeOffset is this peer's clock minus ours at handshake, in seconds. The
	// median across peers drives network-adjusted time (see core/nettime.go).
	timeOffset    int64
	hasTimeOffset bool

	// best is the highest height this peer has PROVEN: the top of a header
	// batch that linked to our chain and passed proof-of-work and expected-
	// difficulty checks, or a block that connected. Never a bare announcement.
	best atomic.Uint64

	// Relay preferences the peer asked for (protocol v3).
	sendHeaders atomic.Bool
	feeFilter   atomic.Uint64

	// Outbound queue (nil for a peer built without startWriter: tests, and the
	// handshake before it starts, write synchronously).
	out       chan Message
	done      chan struct{}
	closeOnce sync.Once

	upload *byteBudget
	stats  peerStats
}

// supports reports whether the peer advertised a capability.
func (p *peer) supports(cap string) bool { return p.caps[cap] }

// atLeast reports whether the negotiated protocol version is at least v.
func (p *peer) atLeast(v int) bool { return p.version >= v }

// servesBlocks reports whether block ranges may be requested from this peer.
// A version-3 peer says so with CapServesBlocks; an older one predates the
// capability and is assumed to, unless it calls itself a client.
func (p *peer) servesBlocks() bool {
	if p.supports(CapClient) {
		return false
	}
	if p.atLeast(protoV3) {
		return p.supports(CapServesBlocks)
	}
	return true
}

// noteBest raises the peer's proven best height.
func (p *peer) noteBest(h uint64) {
	for {
		cur := p.best.Load()
		if h <= cur || p.best.CompareAndSwap(cur, h) {
			return
		}
	}
}

// peerWriteTimeout bounds how long one message may take to reach a peer's
// socket. A peer that cannot take a message in this long is disconnected.
var peerWriteTimeout = 20 * time.Second

// send queues m for the peer. It never blocks on the network: with a writer
// running it is a channel push, and a full queue disconnects the peer.
func (p *peer) send(m Message) {
	if p.out == nil {
		p.writeNow(m)
		return
	}
	select {
	case <-p.done:
		return
	default:
	}
	select {
	case p.out <- m:
	case <-p.done:
	default:
		p.stats.queueDrops.Add(1)
		Warnf("peer dropped", "peer", short(p.id), "reason", "outbound queue full (peer not reading)")
		p.close()
	}
}

// writeNow encodes m onto the socket under the write deadline.
func (p *peer) writeNow(m Message) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.enc == nil {
		return // a bookkeeping-only peer (tests) has nowhere to write
	}
	if p.conn != nil && p.conn.conn != nil {
		_ = p.conn.conn.SetWriteDeadline(time.Now().Add(peerWriteTimeout))
	}
	if err := p.enc.Encode(m); err != nil {
		// A frame may be half-written: the stream is unusable. Closing it ends
		// the peer's read loop, which removes the peer.
		if p.conn != nil {
			_ = p.conn.Close()
		}
		return
	}
	p.stats.noteOut(m.Type)
}

// startWriter gives the peer its queue and writer goroutine. Called once,
// after the handshake and before the peer is shared with any other goroutine.
func (p *peer) startWriter() {
	p.out = make(chan Message, peerSendQueue)
	p.done = make(chan struct{})
	go func() {
		for {
			select {
			case <-p.done:
				return
			case m := <-p.out:
				p.writeNow(m)
			}
		}
	}()
}

// stopWriter ends the writer goroutine; queued messages are discarded.
func (p *peer) stopWriter() {
	if p.done == nil {
		return
	}
	p.closeOnce.Do(func() { close(p.done) })
}

// close drops the connection (the read loop then removes the peer).
func (p *peer) close() {
	if p.conn != nil {
		_ = p.conn.Close()
	}
	p.stopWriter()
}

// queueLen is how many messages wait for the writer.
func (p *peer) queueLen() int {
	if p.out == nil {
		return 0
	}
	return len(p.out)
}

// ---------------------------------------------------------------------------
// Per-peer counters
// ---------------------------------------------------------------------------

type peerStats struct {
	bytesIn, bytesOut atomic.Uint64
	queueDrops        atomic.Uint64

	mu       sync.Mutex
	msgsIn   map[MsgType]uint64
	msgsOut  map[MsgType]uint64
	pingNon  uint64
	pingSent time.Time
	rtt      time.Duration
	minRTT   time.Duration
}

// knownMsgTypes are the message types this build speaks. Traffic is counted
// per type only for these.
var knownMsgTypes = map[MsgType]bool{
	MsgIdentity: true, MsgHello: true, MsgGetPeers: true, MsgPeers: true,
	MsgTx: true, MsgTxInv: true, MsgGetTx: true, MsgTxs: true,
	MsgGetMempool: true, MsgMempool: true,
	MsgInv: true, MsgGetData: true, MsgBlock: true,
	MsgCmpctBlock: true, MsgGetBlockTxn: true, MsgBlockTxn: true,
	MsgGetHeaders: true, MsgHeaders: true, MsgGetBlocks: true, MsgBlocks: true,
	MsgGetCFilters: true, MsgCFilters: true, MsgGetCFHeaders: true, MsgCFHeaders: true,
	MsgPing: true, MsgPong: true, MsgVersion: true, MsgNotFound: true,
	MsgReject: true, MsgSendHeaders: true, MsgFeeFilter: true,
}

// msgTypeUnknown is the one counter every unrecognized type shares.
const msgTypeUnknown MsgType = "unknown"

// countedType is the key a message is counted under. The type is a string the
// PEER chose; keyed on it directly, each new name was a map entry kept for the
// life of the process (the per-peer counts are folded into the node's totals
// on disconnect), so a peer could grow this node's memory one made-up type
// name at a time.
func countedType(t MsgType) MsgType {
	if knownMsgTypes[t] {
		return t
	}
	return msgTypeUnknown
}

func (s *peerStats) noteIn(t MsgType) {
	t = countedType(t)
	s.mu.Lock()
	if s.msgsIn == nil {
		s.msgsIn = map[MsgType]uint64{}
	}
	s.msgsIn[t]++
	s.mu.Unlock()
}

func (s *peerStats) noteOut(t MsgType) {
	s.mu.Lock()
	if s.msgsOut == nil {
		s.msgsOut = map[MsgType]uint64{}
	}
	s.msgsOut[t]++
	s.mu.Unlock()
}

// pinged records an outstanding ping nonce.
func (s *peerStats) pinged(nonce uint64, at time.Time) {
	s.mu.Lock()
	s.pingNon, s.pingSent = nonce, at
	s.mu.Unlock()
}

// ponged matches a pong to the outstanding ping, recording the round trip.
// A pong with any other nonce (late, duplicated, or forged) is ignored.
func (s *peerStats) ponged(nonce uint64, at time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if nonce == 0 || nonce != s.pingNon {
		return false
	}
	s.rtt = at.Sub(s.pingSent)
	if s.minRTT == 0 || s.rtt < s.minRTT {
		s.minRTT = s.rtt
	}
	s.pingNon = 0
	return true
}

func copyCounts(m map[MsgType]uint64) map[string]uint64 {
	out := make(map[string]uint64, len(m))
	for k, v := range m {
		out[string(k)] = v
	}
	return out
}

// countingConn counts the bytes crossing a connection, for the per-peer
// traffic metrics. It counts the encrypted stream, which is what the link
// actually carries.
type countingReader struct {
	r io.Reader
	n *atomic.Uint64
}

func (c countingReader) Read(b []byte) (int, error) {
	k, err := c.r.Read(b)
	c.n.Add(uint64(k))
	return k, err
}

type countingWriter struct {
	w io.Writer
	n *atomic.Uint64
}

func (c countingWriter) Write(b []byte) (int, error) {
	k, err := c.w.Write(b)
	c.n.Add(uint64(k))
	return k, err
}

// ---------------------------------------------------------------------------
// Upload budget
// ---------------------------------------------------------------------------

// The message rate limit counts messages, and one `getblocks` is one message
// that can be answered with up to maxBlocksBatch full blocks. So serving is
// bounded separately, in BYTES: each peer has a token bucket of upload bytes,
// and what it asks for is served only while its bucket is positive. A
// truncated or empty answer is the honest "not now" — the asker re-requests
// the remainder, from this peer later or from another one.
var (
	uploadBytesPerSec = 4.0 * (1 << 20)  // sustained, per peer
	uploadBurstBytes  = 64.0 * (1 << 20) // enough for a full batch of typical blocks
)

type byteBudget struct {
	mu     sync.Mutex
	tokens float64
	rate   float64
	burst  float64
	last   time.Time
	spent  uint64 // bytes served, for metrics
	denied uint64 // requests truncated or refused
}

func newByteBudget(rate, burst float64) *byteBudget {
	return &byteBudget{tokens: burst, rate: rate, burst: burst}
}

func (b *byteBudget) refillLocked(now time.Time) {
	if !b.last.IsZero() {
		b.tokens += now.Sub(b.last).Seconds() * b.rate
		if b.tokens > b.burst {
			b.tokens = b.burst
		}
	}
	b.last = now
}

// take reports whether size bytes may be served now and, if so, charges them.
// The bucket may go negative by one item: a block larger than what is left is
// still served when the bucket is positive, so the largest legal block can
// always get through eventually — it just pushes the next request back.
func (b *byteBudget) take(size int, now time.Time) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refillLocked(now)
	if b.tokens <= 0 {
		b.denied++
		return false
	}
	b.tokens -= float64(size)
	b.spent += uint64(size)
	return true
}

func (b *byteBudget) counters() (spent, denied uint64) {
	if b == nil {
		return 0, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spent, b.denied
}

// ---------------------------------------------------------------------------
// Addresses
// ---------------------------------------------------------------------------

// verifiedAddr is the address an inbound connection is known to be: the
// peer's hello address when that address's host is the very IP the
// connection came from, and otherwise the raw remote host:port. An outbound
// connection is simply the address we dialed.
func verifiedAddr(p *peer, hello string) string {
	if p.dialed != "" {
		return p.dialed
	}
	if hello != "" {
		if host, _, err := net.SplitHostPort(hello); err == nil {
			if hip := net.ParseIP(host); hip != nil && p.ip != "" && hip.Equal(net.ParseIP(p.ip)) {
				return hello
			}
		}
	}
	return p.remote
}

// ---------------------------------------------------------------------------
// Node-level traffic totals
// ---------------------------------------------------------------------------

// p2pTotals accumulates the counters of peers that have disconnected, so
// node-wide totals do not go backwards when a peer leaves.
type p2pTotals struct {
	mu                sync.Mutex
	bytesIn, bytesOut uint64
	msgsIn, msgsOut   map[MsgType]uint64
	queueDrops        uint64
	misbehaveDrops    uint64 // peers disconnected for reaching the ban threshold
	dupSessions       uint64 // sessions refused as a duplicate of a connected identity
	uploadDenied      uint64
	uploadBytes       uint64
	rejectsIn         uint64 // MsgReject received
}

func (t *p2pTotals) fold(p *peer) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.bytesIn += p.stats.bytesIn.Load()
	t.bytesOut += p.stats.bytesOut.Load()
	t.queueDrops += p.stats.queueDrops.Load()
	spent, denied := p.upload.counters()
	t.uploadBytes += spent
	t.uploadDenied += denied
	if t.msgsIn == nil {
		t.msgsIn, t.msgsOut = map[MsgType]uint64{}, map[MsgType]uint64{}
	}
	p.stats.mu.Lock()
	for k, v := range p.stats.msgsIn {
		t.msgsIn[k] += v
	}
	for k, v := range p.stats.msgsOut {
		t.msgsOut[k] += v
	}
	p.stats.mu.Unlock()
}

// P2PStats is the node-wide traffic and peer-discipline picture: totals over
// every peer this process has talked to, live ones included.
type P2PStats struct {
	BytesIn         uint64            `json:"bytes_in"`
	BytesOut        uint64            `json:"bytes_out"`
	MsgsIn          map[string]uint64 `json:"msgs_in"`
	MsgsOut         map[string]uint64 `json:"msgs_out"`
	QueueDrops      uint64            `json:"queue_drops"`      // peers dropped for a full outbound queue
	MisbehaveDrops  uint64            `json:"misbehave_drops"`  // peers disconnected on reaching the ban threshold
	DupSessions     uint64            `json:"dup_sessions"`     // sessions refused as duplicates of a connected identity
	UploadBytes     uint64            `json:"upload_bytes"`     // bytes served against peers' upload budgets
	UploadDenied    uint64            `json:"upload_denied"`    // requests truncated or refused by the upload budget
	RejectsReceived uint64            `json:"rejects_received"` // reject messages peers sent us
	Bans            BanStats          `json:"bans"`
}

// P2PStats returns the node-wide counters.
func (n *Node) P2PStats() P2PStats {
	n.totals.mu.Lock()
	st := P2PStats{
		BytesIn: n.totals.bytesIn, BytesOut: n.totals.bytesOut,
		MsgsIn: map[string]uint64{}, MsgsOut: map[string]uint64{},
		QueueDrops: n.totals.queueDrops, MisbehaveDrops: n.totals.misbehaveDrops,
		DupSessions: n.totals.dupSessions, UploadBytes: n.totals.uploadBytes,
		UploadDenied: n.totals.uploadDenied, RejectsReceived: n.totals.rejectsIn,
	}
	for k, v := range n.totals.msgsIn {
		st.MsgsIn[string(k)] += v
	}
	for k, v := range n.totals.msgsOut {
		st.MsgsOut[string(k)] += v
	}
	n.totals.mu.Unlock()

	for _, p := range n.peerList() {
		st.BytesIn += p.stats.bytesIn.Load()
		st.BytesOut += p.stats.bytesOut.Load()
		st.QueueDrops += p.stats.queueDrops.Load()
		spent, denied := p.upload.counters()
		st.UploadBytes += spent
		st.UploadDenied += denied
		p.stats.mu.Lock()
		for k, v := range p.stats.msgsIn {
			st.MsgsIn[string(k)] += v
		}
		for k, v := range p.stats.msgsOut {
			st.MsgsOut[string(k)] += v
		}
		p.stats.mu.Unlock()
	}
	st.Bans = n.bans.stats()
	return st
}

// peerList snapshots the connected peers.
func (n *Node) peerList() []*peer {
	n.peersMu.Lock()
	defer n.peersMu.Unlock()
	out := make([]*peer, 0, len(n.peers))
	for p := range n.peers {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}

// addrScope ranks how far an IP reaches: loopback < link-local < private
// (RFC 1918 / ULA) < public. Unspecified and multicast are scopeNone.
type addrScope int

const (
	scopeNone addrScope = iota
	scopeLoopback
	scopeLinkLocal
	scopePrivate
	scopePublic
)

func ipScope(ip net.IP) addrScope {
	switch {
	case ip == nil, ip.IsUnspecified(), ip.IsMulticast():
		return scopeNone
	case ip.IsLoopback():
		return scopeLoopback
	case ip.IsLinkLocalUnicast():
		return scopeLinkLocal
	case ip.IsPrivate():
		return scopePrivate
	default:
		return scopePublic
	}
}

// acceptablePeerAddr reports whether an address a peer told us about (its
// hello, or gossip) is one we may record and later dial. An address is only
// taken if it is reachable at least as widely as the peer itself: a peer on
// the internet may not point us at 127.0.0.1, a LAN range or a link-local
// address. Otherwise a remote peer could make a public node dial services on
// its own loopback or private network (and a node behind NAT that advertises
// its loopback listen address got dialed by every peer that heard it).
// Unspecified, multicast and port-0 addresses are never taken, nor is anything
// longer than an address can be.
//
// A host NAME cannot be held to that rule without resolving it, and nothing
// resolved it: the comment here used to say the result was "checked when
// dialed", and no such check existed, so "localhost:6379" — or a name the peer
// controls that resolves to a metadata address or the LAN — went straight
// through the guard the IP rule is there to provide. So a peer on the public
// internet may only name IP literals. A peer on a private or loopback network
// may still gossip names (that is how a compose-file testnet finds itself, and
// such a peer is already allowed to name private addresses), except the one
// name that always means loopback. Names the OPERATOR supplies — -peers,
// seeds, DNS seeds — do not come through here.
func acceptablePeerAddr(addr, fromIP string) bool {
	if len(addr) > maxPeerAddrLen {
		return false
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || port == "" || port == "0" {
		return false
	}
	from := ipScope(net.ParseIP(fromIP))
	if from == scopeNone {
		from = scopePublic // unknown source: hold it to the strictest rule
	}
	ip := net.ParseIP(host)
	if ip == nil {
		// A DNS name.
		name := strings.TrimSuffix(strings.ToLower(host), ".")
		if name == "localhost" || strings.HasSuffix(name, ".localhost") {
			return from == scopeLoopback
		}
		// A hidden-service name cannot be resolved onto this node's LAN, so
		// the SSRF rule that refuses names from the internet does not apply.
		if IsOnionHost(name) {
			return true
		}
		return from < scopePublic
	}
	s := ipScope(ip)
	if s == scopeNone {
		return false
	}
	return s >= from
}

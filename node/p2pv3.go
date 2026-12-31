package node

import (
	"slices"
	"time"

	"github.com/nexusriot/DNAS/core"
)

// Handlers for the protocol-version-3 additions (see protocol.go): block
// requests by hash with notfound answers, rejects, fee filters, upload
// budgeting, and timestamped address gossip. Every message here that an older
// peer could not decode is sent only to a peer that negotiated protoV3.

// onGetData serves one block body. A request carrying a Hash is answered by
// hash — asking by height is ambiguous across a reorg, where the block at a
// height is not the one that was announced. A request with only an Index (an
// older peer) is answered by height as before.
func (n *Node) onGetData(p *peer, m Message) {
	var (
		b  core.Block
		ok bool
	)
	if m.Hash != "" {
		if h, found := n.chain.HeightOf(m.Hash); found {
			b, ok = n.chain.BlockAt(h)
		}
	} else {
		b, ok = n.chain.BlockAt(m.Index)
	}
	if !ok || b.IsPlaceholder() || !n.chargeUpload(p, blockBytes(b)) {
		if p.atLeast(protoV3) {
			p.send(Message{Type: MsgNotFound, Hash: m.Hash, Index: m.Index})
		}
		return
	}
	p.send(Message{Type: MsgBlock, Block: &b})
}

// onNotFound takes a peer's "I do not have that". For transactions it moves
// each request on to the next peer that announced it, at once, instead of
// waiting out the request timeout.
func (n *Node) onNotFound(p *peer, m Message) {
	if len(m.Hashes) > maxTxInvBatch {
		m.Hashes = m.Hashes[:maxTxInvBatch]
	}
	now := time.Now()
	next := map[*peer][]string{}
	for _, h := range m.Hashes {
		if q := n.txReq.notFound(h, p, now, n.isLive); q != nil {
			next[q] = append(next[q], h)
		}
	}
	for q, hs := range next {
		q.send(Message{Type: MsgGetTx, Hashes: hs})
	}
	if m.Hash != "" || m.Index != 0 {
		Debugf("peer does not have a block we asked for", "peer", short(p.id), "hash", short(m.Hash), "index", m.Index)
	}
}

// reject tells a version-3 peer that something it sent was refused.
func (n *Node) reject(p *peer, of MsgType, hash string, err error) {
	if !p.atLeast(protoV3) || err == nil {
		return
	}
	reason := err.Error()
	if len(reason) > 256 {
		reason = reason[:256]
	}
	p.send(Message{Type: MsgReject, Of: of, Hash: hash, Reason: reason})
}

// chargeUpload charges size bytes against p's upload budget, reporting
// whether the answer may be sent.
func (n *Node) chargeUpload(p *peer, size int) bool {
	if p.upload.take(size, time.Now()) {
		return true
	}
	Debugf("upload budget exhausted", "peer", short(p.id), "bytes", size)
	return false
}

// budgetBlocks cuts a block batch to what p's upload budget allows now. An
// empty result is answered as "I do not have that range" (an empty batch),
// which the asker treats as a lack mark and re-asks after its TTL.
//
// The batch is also cut at half the frame limit, whatever the budget says. A
// fresh budget is as large as the largest frame and admits one block past
// itself, so a full window of large blocks used to encode to more than a frame
// can carry: the write failed, the connection closed, and the asker's next
// connection — with a fresh budget — failed the same way. The asker re-asks
// for what a short answer left out, so cutting early costs a round trip.
func (n *Node) budgetBlocks(p *peer, blocks []core.Block) []core.Block {
	now := time.Now()
	sent := 0
	for i := range blocks {
		size := blockBytes(blocks[i])
		if i > 0 && sent+size > maxFrame/2 {
			return blocks[:i]
		}
		if !p.upload.take(size, now) {
			return blocks[:i]
		}
		sent += size
	}
	return blocks
}

// uploadOpen reports whether p's upload budget has anything left, without
// charging it: the check made BEFORE doing the work of building an answer
// whose size is only known afterwards.
func (n *Node) uploadOpen(p *peer) bool { return n.chargeUpload(p, 0) }

// Nominal sizes for answers that are served from memory rather than from
// stored bodies, so they can be charged to the upload budget like bodies are.
const (
	headerUploadBytes   = 256  // one header on the wire, roughly
	cfheaderUploadBytes = 64   // one filter header: a digest
	cfilterUploadBytes  = 1024 // building one filter reads a block body
)

func txsBytes(txs []core.Transaction) int {
	n := 0
	for i := range txs {
		n += txs[i].Size()
	}
	return n
}

// refreshFeeFilter tells version-3 peers when our relay-fee floor changes, so
// they stop announcing what we would refuse (and start again when it falls).
func (n *Node) refreshFeeFilter() {
	fr := n.mempool.MinFee()
	if n.lastFeeFilter.Swap(fr) == fr {
		return
	}
	for _, p := range n.peerList() {
		if p.atLeast(protoV3) {
			p.send(Message{Type: MsgFeeFilter, FeeRate: fr})
		}
	}
}

// Address gossip.
const (
	// maxAddrAge is how old a gossiped address may be and still be taken:
	// an address nobody has vouched for in three days is probably gone.
	maxAddrAge = 3 * 24 * time.Hour
	// maxAddrFuture tolerates clock skew on a gossiped timestamp; anything
	// further ahead is a lie meant to make an address look fresher than any
	// other, and is refused.
	maxAddrFuture = 10 * time.Minute
)

// onGetPeers answers a request for addresses. A version-3 peer gets
// timestamped entries with capabilities (Addrs); an older one the plain list
// (Peers) it has always had. Either way a bounded sample: a tiny request must
// not buy a reply the size of everything this node has ever heard of.
func (n *Node) onGetPeers(p *peer) {
	if !p.atLeast(protoV3) {
		peers := append(n.book.sample(maxGossipPeers-1), n.advertisedAddrs()...)
		p.send(Message{Type: MsgPeers, Peers: peers})
		return
	}
	now := time.Now()
	out := make([]PeerAddr, 0, maxGossipPeers)
	for _, addr := range n.advertisedAddrs() {
		out = append(out, PeerAddr{Addr: addr, Time: now.Unix(), Caps: n.caps()})
	}
	for _, e := range n.addrs.gossipSample(maxGossipPeers - 1) {
		if n.isAdvertised(e.Addr) || n.book.isSelf(e.Addr) {
			continue
		}
		t := e.lastKnownGood()
		if t.IsZero() {
			t = e.Added
		}
		if now.Sub(t) > maxAddrAge {
			continue
		}
		out = append(out, PeerAddr{Addr: e.Addr, Time: t.Unix(), Caps: e.Caps})
	}
	p.send(Message{Type: MsgPeers, Addrs: out})
}

// onPeers takes gossiped addresses. Gossip is attacker-controlled, so it only
// ever ADDS to the addrman's `new` table — nothing is dialed straight from a
// peers message any more. It used to be: every gossiped address got a dial
// loop on the spot, so a peer gossiping unreachable addresses in distinct /16s
// could fill every outbound slot with loops that never connected. Now the
// addrman chooses what to dial (fillOutbound -> addrman.Select), tried
// addresses first, under the per-group cap.
func (n *Node) onPeers(p *peer, m Message) {
	src := p.verified
	if len(m.Peers) > maxGossipPeers {
		m.Peers = m.Peers[:maxGossipPeers]
	}
	for _, addr := range m.Peers {
		if !acceptablePeerAddr(addr, p.ip) {
			continue
		}
		n.book.note(addr)
		n.addrs.Add(addr, src)
	}
	if len(m.Addrs) > maxGossipPeers {
		m.Addrs = m.Addrs[:maxGossipPeers]
	}
	now := time.Now()
	for _, a := range m.Addrs {
		if a.Addr == "" || n.isAdvertised(a.Addr) || !acceptablePeerAddr(a.Addr, p.ip) {
			continue
		}
		seen := time.Unix(a.Time, 0)
		if seen.After(now.Add(maxAddrFuture)) || now.Sub(seen) > maxAddrAge {
			continue // stale, or a timestamp from the future
		}
		// A client does not serve, and a v3 node that does not say it serves
		// blocks is not one to fill an outbound slot with.
		if slices.Contains(a.Caps, CapClient) || (len(a.Caps) > 0 && !slices.Contains(a.Caps, CapServesBlocks)) {
			continue
		}
		n.book.note(a.Addr)
		n.addrs.AddSeen(a.Addr, src, seen, a.Caps)
	}
	if n.book.dialCount() < n.cfg.MaxPeers {
		n.fillOutbound()
	}
}

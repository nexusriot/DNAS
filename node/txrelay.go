package node

import (
	"sync"
	"time"

	"github.com/nexusriot/DNAS/core"
)

// Announcement-based transaction relay.
//
// A transaction used to be pushed in full to every peer the moment it arrived,
// so a node with eight peers sent the same body eight times — seven of them to
// peers that, on a well-connected network, already had it. Blocks have been
// announced and pulled since the beginning (MsgInv/MsgGetData); this gives
// transactions the same treatment.
//
// The shape is Bitcoin's: announce the id, let a peer ask for what it lacks,
// send only that. Two details make it safe rather than merely smaller.
//
// An announcement is NOT recorded in the seen set. "Seen" means "we have it and
// have processed it"; marking a transaction on its announcement would mean that
// if the announcing peer never delivered — it disconnected, it was lying, the
// request was dropped — the transaction would be permanently unfetchable from
// anyone else, because every later announcement would look like a duplicate.
// That is the failure this design has to avoid, and it is why requests are
// tracked separately.
//
// So the in-flight set below records what has been ASKED FOR and from whom, with
// an expiry. One outstanding request per transaction stops eight peers announcing
// the same id from producing eight identical downloads; the expiry stops a peer
// that never answers from blocking the transaction forever.
//
// Dandelion++ is deliberately untouched. Its stem phase forwards a transaction to
// exactly one successor, where the bandwidth argument does not apply and the
// extra round trip would only widen the timing signal the stem exists to hide —
// so the stem still pushes the body, and only the fluff phase announces.

// txRequestTimeout is how long a request for a transaction body stays
// outstanding before another peer's announcement may be acted on instead.
var txRequestTimeout = 30 * time.Second

// maxTxInFlight bounds the in-flight table. It is a DoS bound, not a tuning
// knob: without it, a peer announcing endless fabricated ids would grow the map
// without limit for the cost of sending hashes.
const maxTxInFlight = 8192

// maxTxAnnouncers bounds how many alternative announcers are remembered per
// transaction. A handful is all that is needed to route around a withholder.
const maxTxAnnouncers = 8

// txRequest is one outstanding transaction download: who was asked, when, and
// who else announced it and can be asked next.
type txRequest struct {
	at   time.Time
	from *peer   // the peer the body was requested from (nil in unit tests)
	alts []*peer // other announcers, in the order they announced
}

// txRequests tracks which transaction bodies have been requested and from
// whom, so one announcement is acted on rather than all of them — and so a
// peer that announces and then withholds does not stall the transaction for
// good: every other announcer is remembered, and when the request times out
// (or the asked peer answers notfound, or disconnects) the next one is asked.
type txRequests struct {
	mu  sync.Mutex
	m   map[string]*txRequest
	ord []string // insertion order, for bounded eviction
}

func newTxRequests() *txRequests {
	return &txRequests{m: make(map[string]*txRequest)}
}

// claim is claimFrom with no peer attached.
func (r *txRequests) claim(h string, now time.Time) bool { return r.claimFrom(h, nil, now) }

// claimFrom reports whether the caller should request h from p now, recording
// the request if so. A hash already requested within txRequestTimeout belongs
// to someone else's in-flight download; p is then remembered as an alternative
// announcer to fall back on.
func (r *txRequests) claimFrom(h string, p *peer, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	req := r.m[h]
	if req != nil && now.Sub(req.at) < txRequestTimeout {
		if p != nil && p != req.from && !hasPeer(req.alts, p) && len(req.alts) < maxTxAnnouncers {
			req.alts = append(req.alts, p)
		}
		return false
	}
	if req == nil {
		if len(r.ord) >= maxTxInFlight {
			oldest := r.ord[0]
			r.ord = r.ord[1:]
			delete(r.m, oldest)
		}
		r.ord = append(r.ord, h)
		req = &txRequest{}
		r.m[h] = req
	}
	req.at, req.from = now, p
	req.alts = removePeerFrom(req.alts, p)
	return true
}

func hasPeer(ps []*peer, x *peer) bool {
	for _, p := range ps {
		if p == x {
			return true
		}
	}
	return false
}

func removePeerFrom(ps []*peer, x *peer) []*peer {
	for i, p := range ps {
		if p == x {
			return append(ps[:i], ps[i+1:]...)
		}
	}
	return ps
}

// done forgets a request, because the body arrived (or the transaction turned up
// some other way). Leaving it would make a re-broadcast of the same transaction
// wait out the timeout for no reason.
func (r *txRequests) done(h string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropLocked(h)
}

func (r *txRequests) dropLocked(h string) {
	if _, ok := r.m[h]; !ok {
		return
	}
	delete(r.m, h)
	for i, v := range r.ord {
		if v == h {
			r.ord = append(r.ord[:i], r.ord[i+1:]...)
			break
		}
	}
}

// advanceLocked moves h's request on to its next live announcer and returns
// it, or drops the request when there is none. r.mu held.
func (r *txRequests) advanceLocked(h string, req *txRequest, now time.Time, live func(*peer) bool) *peer {
	for len(req.alts) > 0 {
		next := req.alts[0]
		req.alts = req.alts[1:]
		if live == nil || live(next) {
			req.from, req.at = next, now
			return next
		}
	}
	r.dropLocked(h)
	return nil
}

// retry walks the requests that have timed out and moves each to its next
// announcer, returning what to ask whom. A request with no announcer left is
// dropped, so a later announcement can claim it afresh.
func (r *txRequests) retry(now time.Time, live func(*peer) bool) map[*peer][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[*peer][]string{}
	for _, h := range append([]string(nil), r.ord...) {
		req := r.m[h]
		if req == nil || now.Sub(req.at) < txRequestTimeout {
			continue
		}
		if next := r.advanceLocked(h, req, now, live); next != nil {
			out[next] = append(out[next], h)
		}
	}
	return out
}

// notFound handles p saying it does not have h: if p was the one asked, the
// request moves to the next announcer at once (returned), instead of waiting
// out the timeout; otherwise p is just struck off the list.
func (r *txRequests) notFound(h string, p *peer, now time.Time, live func(*peer) bool) *peer {
	r.mu.Lock()
	defer r.mu.Unlock()
	req := r.m[h]
	if req == nil {
		return nil
	}
	if req.from != p {
		req.alts = removePeerFrom(req.alts, p)
		return nil
	}
	return r.advanceLocked(h, req, now, live)
}

// forget strikes a disconnected peer from every request. One it was the asked
// peer for is marked expired, so the next retry pass moves it on.
func (r *txRequests) forget(p *peer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, req := range r.m {
		req.alts = removePeerFrom(req.alts, p)
		if req.from == p {
			req.from = nil
			req.at = time.Time{}
		}
	}
}

func (r *txRequests) len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.m)
}

// isLive reports whether p is still connected.
func (n *Node) isLive(p *peer) bool {
	n.peersMu.Lock()
	defer n.peersMu.Unlock()
	return n.peers[p]
}

// retryTxRequests asks the next announcer for every transaction whose request
// timed out (called from the sync tick).
func (n *Node) retryTxRequests() {
	for p, hs := range n.txReq.retry(time.Now(), n.isLive) {
		p.send(Message{Type: MsgGetTx, Hashes: hs})
	}
}

// announceTx tells peers a transaction exists without sending it. Peers that do
// not speak CapTxInv get the body, exactly as they always did, so this rolls out
// against an older network with no flag day and no loss of propagation.
func (n *Node) announceTx(tx core.Transaction, except *peer) {
	h := tx.Hash()
	inv := Message{Type: MsgTxInv, Hashes: []string{h}}
	full := Message{Type: MsgTx, Tx: &tx}

	n.peersMu.Lock()
	targets := make([]*peer, 0, len(n.peers))
	for p := range n.peers {
		if p != except {
			targets = append(targets, p)
		}
	}
	n.peersMu.Unlock()

	size := uint64(tx.Size())
	for _, p := range targets {
		// A peer that told us its fee floor (feefilter) would only refuse a
		// transaction paying less, so it is not told about one.
		if ff := p.feeFilter.Load(); ff > 0 && size > 0 && tx.Fee/size < ff {
			continue
		}
		if p.supports(CapTxInv) {
			p.send(inv)
		} else {
			p.send(full)
		}
	}
}

// onTxInv answers an announcement: request the ids we do not already hold and
// have not already asked someone else for.
func (n *Node) onTxInv(p *peer, hashes []string) {
	if len(hashes) > maxTxInvBatch {
		hashes = hashes[:maxTxInvBatch]
	}
	now := time.Now()
	want := make([]string, 0, len(hashes))
	for _, h := range hashes {
		if !looksLikeTxid(h) {
			continue
		}
		if n.seenTx.has(h) {
			continue
		}
		if _, ok := n.mempool.Get(h); ok {
			continue
		}
		if !n.txReq.claimFrom(h, p, now) {
			continue
		}
		want = append(want, h)
	}
	if len(want) > 0 {
		p.send(Message{Type: MsgGetTx, Hashes: want})
	}
}

// onGetTx serves the bodies a peer asked for. Unknown ids are simply omitted:
// the pool is a moving target and a transaction can be mined out of it between
// the announcement and the request, which is normal rather than misbehaviour.
func (n *Node) onGetTx(p *peer, hashes []string) {
	if len(hashes) > maxTxInvBatch {
		hashes = hashes[:maxTxInvBatch]
	}
	txs := make([]core.Transaction, 0, len(hashes))
	var missing []string
	for _, h := range hashes {
		// A transaction still on its Dandelion++ stem is not served by id
		// either: until it fluffs, saying we have it says it passed through us.
		if tx, ok := n.mempool.Get(h); ok && !n.dand.inStem(h) {
			txs = append(txs, tx)
			if len(txs) >= maxMempoolBatch {
				break
			}
		} else if looksLikeTxid(h) {
			missing = append(missing, h)
		}
	}
	if len(txs) > 0 && n.chargeUpload(p, txsBytes(txs)) {
		p.send(Message{Type: MsgTxs, Txs: txs})
	} else if len(txs) > 0 {
		missing = append(missing, hashesOf(txs)...)
	}
	// A version-3 peer is told what we could not serve, so it moves on to the
	// next announcer at once instead of waiting out its request timeout.
	if len(missing) > 0 && p.atLeast(protoV3) {
		p.send(Message{Type: MsgNotFound, Hashes: missing})
	}
}

func hashesOf(txs []core.Transaction) []string {
	out := make([]string, len(txs))
	for i := range txs {
		out[i] = txs[i].Hash()
	}
	return out
}

// looksLikeTxid screens an announced id before it is put in a request. A peer
// supplies these, so they are attacker-controlled: without the check, a peer
// could have us echo arbitrary strings back at it and hold them in the in-flight
// table. The bodies themselves are validated on arrival regardless.
func looksLikeTxid(h string) bool {
	if len(h) != 64 {
		return false
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

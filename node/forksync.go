package node

import (
	"time"

	"github.com/nexusriot/DNAS/core"
)

// A fork is resolved by its SUFFIX, in ranges. A peer's headers say where its
// chain leaves ours, the bodies above that point are downloaded maxBlocksBatch
// at a time, and the reorg is attempted on what has arrived.
//
// There used to be a second path behind this one: when a suffix was refused or
// did not win, the node asked for the peer's WHOLE chain (MsgGetChain) and
// tried again with ReplaceChain. It was the one message in the protocol with no
// natural size — every block the peer had, in one frame — and it bought almost
// nothing, because ReplaceChain runs the same fork choice and the same finality
// guards over the same blocks:
//
//   - a suffix that LOSES the fork choice loses it again as a whole chain;
//   - a reorg the finality guards REFUSE is refused again;
//   - an INVALID block is still invalid.
//
// The one case where the whole chain could succeed and a batch could not is a
// suffix longer than one batch whose first batch alone does not outweigh the
// blocks it would discard, while the full suffix does. That needs more of the
// suffix, not the chain below the fork point — so this file holds a losing
// batch and asks for the next range instead.
const (
	// maxForkBlocks and maxForkBytes bound a suffix held while it is still
	// losing. The reorg itself may discard at most core.MaxReorgDepth of our
	// blocks, so a competing suffix that has not out-worked them within eight
	// batches is carrying a small fraction of our difficulty per block, and
	// continuing would be downloading on a peer's say-so. The byte bound is the
	// orphan pool's, for the same reason that pool has one: a count alone does
	// not bound memory.
	maxForkBlocks = 8 * maxBlocksBatch
	maxForkBytes  = orphanPoolBytes

	// headerResyncCooldown throttles re-sending our locator to a peer whose
	// headers did not link to our chain. That is normally a race — our tip
	// moved between the request and the answer — and one fresh locator settles
	// it; without the throttle a peer answering every locator with junk would
	// have us answer every junk batch with a locator.
	headerResyncCooldown = 2 * time.Second
)

// forkAssembly is a fork suffix that has not won yet and may still be growing.
// Only one is held at a time: it is a bounded courtesy to one peer's claim, not
// a second chain.
type forkAssembly struct {
	peer   *peer
	fork   uint64       // height of the last block we share with the suffix
	blocks []core.Block // the suffix so far, in order, starting at fork+1
	bytes  int
}

// continueFork reports whether blocks is the next range of the suffix being
// assembled from p, and if so returns the whole suffix including it. A batch
// from that peer which is NOT the continuation ends the assembly: the peer has
// moved on, and so do we.
func (n *Node) continueFork(p *peer, blocks []core.Block) (fork uint64, suffix []core.Block, ok bool) {
	n.syncMu.Lock()
	defer n.syncMu.Unlock()
	asm := n.forkAsm
	if asm == nil || asm.peer != p {
		return 0, nil, false
	}
	last := asm.blocks[len(asm.blocks)-1]
	if blocks[0].Index != last.Index+1 || blocks[0].PrevHash != last.Hash {
		n.forkAsm = nil
		return 0, nil, false
	}
	suffix = make([]core.Block, 0, len(asm.blocks)+len(blocks))
	suffix = append(append(suffix, asm.blocks...), blocks...)
	return asm.fork, suffix, true
}

// holdFork keeps a suffix that lost the fork choice so the next range can be
// added to it, and reports whether it was kept. batch is the part of suffix
// that just arrived: only blocks valid on their own terms are worth holding,
// since proof of work is the one thing that makes filling this buffer cost the
// peer something.
func (n *Node) holdFork(p *peer, fork uint64, suffix, batch []core.Block) bool {
	if len(suffix) > maxForkBlocks {
		return false
	}
	for i := range batch {
		if blockSelfCheck(batch[i]) != nil {
			return false
		}
	}
	size := 0
	for i := range suffix {
		size += blockBytes(suffix[i])
	}
	if size > maxForkBytes {
		return false
	}
	n.syncMu.Lock()
	n.forkAsm = &forkAssembly{peer: p, fork: fork, blocks: suffix, bytes: size}
	n.syncMu.Unlock()
	return true
}

// dropFork forgets the suffix being assembled from p, if there is one.
func (n *Node) dropFork(p *peer) {
	n.syncMu.Lock()
	if n.forkAsm != nil && n.forkAsm.peer == p {
		n.forkAsm = nil
	}
	n.syncMu.Unlock()
}

// tryFork attempts a reorg onto suffix, which builds on our block at height
// fork. batch is the range that just arrived (the tail of suffix) and more
// says the peer filled it, so its chain may continue past what we hold. It
// reports whether the batch was of use — adopted, or held for the rest of the
// suffix — which is what the peer's download rate is credited for.
func (n *Node) tryFork(p *peer, fork uint64, suffix, batch []core.Block, more bool) bool {
	adopted, disconnected, err := n.chain.ReorgFrom(fork, suffix)
	switch {
	case err != nil:
		n.dropFork(p)
		// A refused reorg is not a peer problem and must not be swallowed: the
		// finality guard has just declined a chain that fork choice preferred,
		// and it will decline the same one every time. If that chain is the
		// network's, this node is now diverged and will stay diverged until an
		// operator intervenes — so it is counted, logged loudly, and surfaced
		// by /health, /reorgs and /metrics.
		if ref, ok := core.AsReorgRefused(err); ok {
			n.noteRefusedReorg(ref)
		} else {
			Debugf("fork suffix rejected", "peer", short(p.id), "fork_height", fork, "err", err)
		}
		return false
	case !adopted:
		// It does not win on what we hold. If the peer has more of it, the rest
		// may change that; if this was the end of its chain, ours is the better
		// one and there is nothing further to ask.
		if !more || !n.holdFork(p, fork, suffix, batch) {
			n.dropFork(p)
			return false
		}
		from := suffix[len(suffix)-1].Index + 1
		to := from + uint64(maxBlocksBatch) - 1
		p.send(Message{Type: MsgGetBlocks, From: from, To: to})
		n.trackRequest(p, from, to)
		return true
	}
	n.dropFork(p)
	for i := range suffix {
		n.markSeenBlock(suffix[i].Hash)
	}
	n.noteReorg(disconnected, n.resurrectTxs(disconnected))
	n.afterNewBlock(true)
	tip := n.chain.Tip()
	if len(disconnected) == 0 {
		// The "fork" built on our tip: blocks that arrived out of order over a
		// slow link and were connected through this path. Nothing was
		// discarded, so calling it a reorg in the log sent operators looking
		// for a chain split that never happened (noteReorg already skips it).
		Infof("connected out-of-order blocks", "height", tip.Index, "added", len(suffix), "hash", short(tip.Hash))
	} else {
		Infof("reorged onto fork", "height", tip.Index, "depth", len(disconnected), "hash", short(tip.Hash))
	}
	n.broadcastExcept(Message{Type: MsgInv, Index: tip.Index, Hash: tip.Hash}, p)
	if more { // the fork may run past what has arrived
		p.send(n.getHeadersMsg())
	}
	return true
}

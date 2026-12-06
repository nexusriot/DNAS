package node

import (
	"net"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// freeAddr returns a currently-free loopback address (bind :0, read, release).
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// testEmptyBlockInterval all but removes the miner's idle throttle, so a test
// miner only pays for proof of work rather than a full TargetBlockTime per empty
// block. With the production default (5s) three blocks cost 15s of pure waiting,
// which under -race on a loaded CI runner does not fit in these deadlines.
const testEmptyBlockInterval = 10 * time.Millisecond

func startTestNode(t *testing.T, listen string, peers []string, mine bool) *Node {
	t.Helper()
	w, _ := wallet.New()
	n := New(Config{
		ListenAddr: listen, AdvertiseAddr: listen, Peers: peers, Mine: mine, MaxPeers: 8,
		EmptyBlockInterval: testEmptyBlockInterval,
	}, core.NewBlockchain(), core.NewMempool(), w)
	n.Start()
	t.Cleanup(n.Shutdown)
	return n
}

func waitFor(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cond()
}

// TestTwoNodeSync brings up a miner and a non-mining peer and asserts the peer
// syncs the miner's chain over real TCP (handshake, identity, inv/getdata,
// headers-first). It exercises the whole networking stack in one process.
func TestTwoNodeSync(t *testing.T) {
	if testing.Short() {
		t.Skip("networked integration test")
	}
	addrA := freeAddr(t)
	nodeA := startTestNode(t, addrA, nil, true)                    // miner
	nodeB := startTestNode(t, freeAddr(t), []string{addrA}, false) // syncs from A

	if !waitFor(40*time.Second, func() bool { return nodeA.chain.Height() >= 3 }) {
		t.Fatalf("miner did not produce blocks (height %d)", nodeA.chain.Height())
	}
	nodeA.SetMining(false) // freeze A's tip so B can converge to a stable target

	// Compare against A's live tip: a block already in flight when mining was
	// turned off may still land, which would strand a snapshotted target.
	if !waitFor(40*time.Second, func() bool { return nodeB.chain.Tip().Hash == nodeA.chain.Tip().Hash }) {
		t.Fatalf("peer did not sync: A tip @%d, B @%d", nodeA.chain.Height(), nodeB.chain.Height())
	}
}

// TestThreeNodeDiscoveryAndSync checks that a node seeded with only one peer
// discovers the third by gossip and still converges.
func TestThreeNodeDiscoveryAndSync(t *testing.T) {
	if testing.Short() {
		t.Skip("networked integration test")
	}
	addrA := freeAddr(t)
	addrB := freeAddr(t)
	nodeA := startTestNode(t, addrA, nil, true)                    // miner
	_ = startTestNode(t, addrB, []string{addrA}, false)            // knows A
	nodeC := startTestNode(t, freeAddr(t), []string{addrB}, false) // knows only B

	if !waitFor(40*time.Second, func() bool { return nodeA.chain.Height() >= 3 }) {
		t.Fatalf("miner did not produce blocks (height %d)", nodeA.chain.Height())
	}
	nodeA.SetMining(false)

	// C (seeded only with B) must still reach A's chain.
	if !waitFor(40*time.Second, func() bool { return nodeC.chain.Tip().Hash == nodeA.chain.Tip().Hash }) {
		t.Fatalf("node C did not converge: A @%d, C @%d", nodeA.chain.Height(), nodeC.chain.Height())
	}
}

// TestMutualDialKeepsOneSessionAndOneSlot: two nodes seeded with each other
// end with ONE session, and the side whose dial lost the tie-break gives its
// outbound slot back instead of re-dialing a peer it already holds.
func TestMutualDialKeepsOneSessionAndOneSlot(t *testing.T) {
	if testing.Short() {
		t.Skip("networked integration test")
	}
	addrA, addrB := freeAddr(t), freeAddr(t)
	a := startTestNode(t, addrA, []string{addrB}, false)
	b := startTestNode(t, addrB, []string{addrA}, false)
	ok := waitFor(40*time.Second, func() bool {
		return len(a.PeerAddrs()) == 1 && len(b.PeerAddrs()) == 1 &&
			a.book.dialCount()+b.book.dialCount() == 1
	})
	if !ok {
		t.Fatalf("peers a=%d b=%d, dial slots a=%d b=%d (want 1 session, 1 slot)",
			len(a.PeerAddrs()), len(b.PeerAddrs()), a.book.dialCount(), b.book.dialCount())
	}
}

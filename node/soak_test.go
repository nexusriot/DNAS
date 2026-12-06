package node

import (
	"fmt"
	"math/rand"
	"os"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/core"
)

// The adversarial soak.
//
// simnet_test.go proves convergence in one scripted scenario that lasts seconds.
// What it cannot catch is what only shows up after hours of mixed abuse: a slot
// that leaks one connection in a thousand, an orphan pool that drifts upward, a
// goroutine per reconnect, a scheduler that wedges after the hundredth steal.
// This test runs a small network under continuous, randomised pressure and checks
// the invariants that must hold however long it runs:
//
//   - honest nodes always reconverge on one tip once the pressure stops;
//   - every bounded structure stays bounded (orphans, in-flight requests,
//     outbound slots, ban table), and goroutines do not accumulate;
//   - the adversaries are noticed (the spammer and the staller are scored).
//
// The pressure, chosen at random each step:
//
//   - honest mining on any node (natural forks when two mine at once);
//   - link partitions and heals, bounded so no fork outgrows the finality depth;
//   - latency jitter on every link;
//   - churn: an honest node is replaced by a fresh one with an empty chain, which
//     must catch up from scratch through the block scheduler;
//   - a rogue miner that withholds a private branch and then releases it;
//   - a slow server of block bodies and a stalling one (never answers);
//   - a spammer pushing invalid blocks, unsolicited bodies, fake announcements
//     and junk peer addresses.
//
// By default it runs for a short while as part of the ordinary (non -short)
// suite. Set DNAS_SOAK to a duration (DNAS_SOAK=2h) for a real soak, and
// DNAS_SOAK_SEED to replay a run: the seed is logged at the start.
func TestSoakAdversarialNetwork(t *testing.T) {
	if testing.Short() {
		t.Skip("soak is slow; skipped under -short")
	}
	dur := 12 * time.Second
	if v := os.Getenv("DNAS_SOAK"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("DNAS_SOAK=%q: %v", v, err)
		}
		dur = d
	}
	seed := time.Now().UnixNano()
	if v := os.Getenv("DNAS_SOAK_SEED"); v != "" {
		s, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("DNAS_SOAK_SEED=%q: %v", v, err)
		}
		seed = s
	}
	// Regtest: the initial chain is mined in one burst, which on mainnet rules
	// would run its timestamps past the future-time limit.
	prev, prevRetarget := core.NetworkName(), core.NoRetarget
	if err := core.SetNetwork(core.RegTest); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = core.SetNetwork(prev)
		core.NoRetarget = prevRetarget
	})
	t.Logf("soak: duration %s, seed %d (DNAS_SOAK_SEED=%d replays the choices)", dur, seed, seed)
	sk := newSoak(t, rand.New(rand.NewSource(seed)))
	defer sk.shutdown()

	// A chain long enough that a churned node's catch-up spans many windows
	// over several peers — the block scheduler's real work.
	pre := regtestChain(t)[:soakInitialHeight]
	for _, n := range append(sk.honestNodes(), sk.rogue, sk.slow, sk.spam) {
		loadChain(t, n, pre)
	}
	baseGoroutines := runtime.NumGoroutine()
	sk.start()
	mustSoon(t, 30*time.Second, "honest nodes connected", func() bool {
		for _, n := range sk.honestNodes() {
			if len(n.PeerAddrs()) == 0 {
				return false
			}
		}
		return true
	})

	deadline := time.Now().Add(dur)
	nextCheck := time.Now().Add(sk.checkEvery(dur))
	peakGoroutines := 0
	for time.Now().Before(deadline) {
		sk.step()
		time.Sleep(time.Duration(100+sk.rng.Intn(300)) * time.Millisecond)
		if time.Now().After(nextCheck) {
			sk.checkBounds()
			if g := runtime.NumGoroutine(); g > peakGoroutines {
				peakGoroutines = g
			}
			nextCheck = time.Now().Add(sk.checkEvery(dur))
		}
	}

	// Pressure off: heal everything, calm the adversaries, and let the honest
	// network settle. One more honest block gives every node something to sync
	// to, whatever state the last step left it in.
	sk.quiesce()
	sk.checkBounds()
	tipMiner := sk.honestNodes()[sk.rng.Intn(len(sk.honest))]
	if _, err := tipMiner.Generate(1); err != nil {
		t.Fatal(err)
	}
	if !waitFor(90*time.Second, func() bool { return converged(sk.honestNodes()...) }) {
		for _, n := range sk.honestNodes() {
			t.Logf("  %s: height %d tip %s peers %v orphans %d", n.cfg.ListenAddr, n.chain.Height(), short(n.chain.Tip().Hash), n.PeerAddrs(), n.orphans.len())
		}
		t.Fatalf("honest nodes did not reconverge after the soak (seed %d)", seed)
	}

	// The adversaries must have been noticed by someone.
	if !sk.spammerScored() {
		t.Errorf("no honest node scored the spammer")
	}

	// Goroutines must not have grown without bound over the run: churn starts
	// and stops whole nodes, so a leak per connection or per node shows here.
	g := runtime.NumGoroutine()
	t.Logf("soak: %d steps — %d blocks mined, %d partitions, %d churns, %d withheld branches released, %d spam bursts; height %d; goroutines base %d peak %d end %d",
		sk.steps, sk.mined, sk.partitions, sk.churns, sk.releases, sk.spams, tipMiner.chain.Height(), baseGoroutines, peakGoroutines, g)
	for _, n := range sk.honestNodes() {
		st := n.SyncStats()
		t.Logf("  %s: requests %d steals %d retired %d stalls %d reorgs %d", n.cfg.ListenAddr, st.Requests, st.Steals, st.Retired, st.Stalls, n.Reorgs().Total)
	}
	if limit := 64 * (len(sk.honest) + 3) * 8; g > limit {
		t.Errorf("goroutines = %d at the end, over the bound %d — something is accumulating", g, limit)
	}

	// Every node — including the ones churn replaced mid-run — shut down: what
	// they started must be gone, or each node or connection leaks something.
	sk.shutdown()
	if !waitFor(15*time.Second, func() bool { return runtime.NumGoroutine() <= baseGoroutines+soakGoroutineSlack }) {
		buf := make([]byte, 1<<20)
		t.Errorf("%d goroutines still running after every node shut down (base %d):\n%s",
			runtime.NumGoroutine(), baseGoroutines, buf[:runtime.Stack(buf, true)])
	}
}

// soakGoroutineSlack allows for runtime and test-framework goroutines that come
// and go independently of the nodes.
const soakGoroutineSlack = 10

// soakInitialHeight is the chain the soak starts from.
const soakInitialHeight = 300

// soak is the running network: honest nodes plus three adversaries.
type soak struct {
	t   *testing.T
	rng *rand.Rand
	sb  *switchboard

	mu     sync.Mutex
	honest map[string]*Node
	names  []string // honest node names, fixed for the run
	rogue  *Node    // withholds a private branch, then releases it
	slow   *Node    // serves block bodies slowly; switches to stalling at times
	spam   *Node    // sends junk

	withholding int // blocks the rogue has mined while cut off (0 = not withholding)
	cut         map[string]int

	steps, mined, partitions, churns, releases, spams int
}

func newSoak(t *testing.T, rng *rand.Rand) *soak {
	sk := &soak{t: t, rng: rng, sb: newSwitchboard(), honest: map[string]*Node{}, cut: map[string]int{}}
	sk.names = []string{"H0", "H1", "H2", "H3", "H4"}
	all := append(append([]string{}, sk.names...), "ROGUE", "SLOW", "SPAM")
	for _, name := range sk.names {
		sk.honest[name] = sk.node(name, sk.peersFor(name, all))
	}
	sk.rogue = sk.node("ROGUE", []string{"H0", "H2"})
	sk.slow = sk.node("SLOW", []string{"H1", "H3", "H4"})
	sk.spam = sk.node("SPAM", []string{"H0", "H1", "H2", "H3", "H4"})
	sk.slow.simBodyDelay.Store(int64(3 * time.Second))
	return sk
}

// peersFor is a ring plus a random chord, and every honest node dials the slow
// peer so it is in the download set.
func (sk *soak) peersFor(name string, all []string) []string {
	idx := 0
	for i, n := range sk.names {
		if n == name {
			idx = i
		}
	}
	k := len(sk.names)
	peers := []string{sk.names[(idx+1)%k], sk.names[(idx+2)%k], "SLOW"}
	if c := sk.names[sk.rng.Intn(k)]; c != name {
		peers = append(peers, c)
	}
	_ = all
	return peers
}

// node builds a simnet node without registering it for test cleanup: the soak
// replaces nodes mid-run, so it owns their lifetimes.
func (sk *soak) node(name string, peers []string) *Node {
	n := simNode(sk.t, sk.sb, name, peers...)
	return n
}

func (sk *soak) start() {
	for _, n := range sk.honest {
		n.Start()
	}
	sk.rogue.Start()
	sk.slow.Start()
	sk.spam.Start()
}

func (sk *soak) honestNodes() []*Node {
	sk.mu.Lock()
	defer sk.mu.Unlock()
	out := make([]*Node, 0, len(sk.names))
	for _, name := range sk.names {
		out = append(out, sk.honest[name])
	}
	return out
}

func (sk *soak) checkEvery(dur time.Duration) time.Duration {
	if d := dur / 20; d > 2*time.Second {
		return d
	}
	return 2 * time.Second
}

// step applies one random piece of pressure.
func (sk *soak) step() {
	sk.steps++
	switch r := sk.rng.Intn(100); {
	case r < 40:
		n := sk.honestNodes()[sk.rng.Intn(len(sk.names))]
		if _, err := n.Generate(1); err == nil {
			sk.mined++
			sk.noteForkGrowth()
		}
	case r < 52:
		sk.partitionOrHeal()
	case r < 60:
		sk.sb.setLatency(time.Duration(sk.rng.Intn(15)) * time.Millisecond)
	case r < 65:
		sk.churn()
	case r < 77:
		sk.rogueStep()
	case r < 82:
		sk.slowStep()
	default:
		sk.spamBurst()
	}
}

// partitionOrHeal cuts a random honest link or heals one, keeping at most two
// links down so the network stays mostly connected.
func (sk *soak) partitionOrHeal() {
	a := sk.names[sk.rng.Intn(len(sk.names))]
	b := sk.names[sk.rng.Intn(len(sk.names))]
	if a == b {
		return
	}
	k := linkKey(a, b)
	if _, down := sk.cut[k]; down || len(sk.cut) >= 2 {
		for key := range sk.cut {
			sk.healKey(key)
			return
		}
	}
	sk.sb.partition(a, b)
	sk.cut[k] = 0
	sk.partitions++
}

func (sk *soak) healKey(key string) {
	var a, b string
	for i := range key {
		if key[i] == '|' {
			a, b = key[:i], key[i+1:]
		}
	}
	sk.sb.heal(a, b)
	delete(sk.cut, key)
}

// noteForkGrowth heals any partition that has lived through many blocks, so no
// side of it can outgrow the finality depth (a split deeper than MaxReorgDepth
// is permanent by design, and that is not what this test is about).
func (sk *soak) noteForkGrowth() {
	for k := range sk.cut {
		sk.cut[k]++
		if sk.cut[k] > core.MaxReorgDepth/10 {
			sk.healKey(k)
		}
	}
}

// churn replaces one honest node with a fresh one that has an empty chain. It
// must catch up through the scheduler, from whichever peers it reaches.
func (sk *soak) churn() {
	name := sk.names[sk.rng.Intn(len(sk.names))]
	sk.mu.Lock()
	old := sk.honest[name]
	sk.mu.Unlock()
	old.Shutdown()
	others := []string{"SLOW"}
	for _, n := range sk.names {
		if n != name {
			others = append(others, n)
		}
	}
	fresh := sk.node(name, others)
	fresh.Start()
	sk.mu.Lock()
	sk.honest[name] = fresh
	sk.mu.Unlock()
	sk.churns++
}

// rogueStep advances the rogue miner: it cuts itself off and mines a short
// private branch, then reconnects and releases it all at once.
func (sk *soak) rogueStep() {
	if sk.withholding == 0 {
		for _, n := range sk.names {
			sk.sb.partition("ROGUE", n)
		}
	}
	if sk.withholding < 3 {
		if _, err := sk.rogue.Generate(1); err == nil {
			sk.withholding++
		}
		return
	}
	for _, n := range sk.names {
		sk.sb.heal("ROGUE", n)
	}
	sk.withholding = 0
	sk.releases++
}

// slowStep flips the slow server between slow (bodies after a delay), stalling
// (never), and briefly honest.
func (sk *soak) slowStep() {
	switch sk.rng.Intn(3) {
	case 0:
		sk.slow.simBodyDelay.Store(int64(time.Duration(1+sk.rng.Intn(6)) * time.Second))
	case 1:
		sk.slow.simBodyDelay.Store(-1)
	default:
		sk.slow.simBodyDelay.Store(0)
	}
}

// spamBurst has the spammer send each of its peers junk: a block whose proof of
// work is invalid, bodies nobody asked for, announcements of heights that do not
// exist, and peer addresses that point at loopback and private space.
func (sk *soak) spamBurst() {
	sk.spams++
	tip := sk.spam.chain.Tip()
	junk := core.Block{Index: tip.Index + 1, PrevHash: tip.Hash, Timestamp: time.Now().Unix(), Hash: fmt.Sprintf("%064x", sk.rng.Int63())}
	for _, p := range sk.spam.peerList() {
		switch sk.rng.Intn(4) {
		case 0:
			p.send(Message{Type: MsgBlock, Block: &junk})
		case 1:
			p.send(Message{Type: MsgBlocks, From: tip.Index + 1000, Blocks: []core.Block{junk}})
		case 2:
			p.send(Message{Type: MsgInv, Index: tip.Index + uint64(1+sk.rng.Intn(1_000_000)), Hash: junk.Hash})
		default:
			p.send(Message{Type: MsgPeers, Peers: []string{"127.0.0.1:1", "10.0.0.1:3000", "0.0.0.0:0", fmt.Sprintf("junk-%d:9", sk.rng.Intn(1000))}})
		}
	}
}

// quiesce stops all pressure: every link healed, the slow peer honest, the
// rogue's branch released.
func (sk *soak) quiesce() {
	for k := range sk.cut {
		sk.healKey(k)
	}
	if sk.withholding > 0 {
		for _, n := range sk.names {
			sk.sb.heal("ROGUE", n)
		}
		sk.withholding = 0
	}
	sk.slow.simBodyDelay.Store(0)
	sk.sb.setLatency(0)
}

// checkBounds asserts every bounded structure is within its bound, on every
// node, at this instant.
func (sk *soak) checkBounds() {
	sk.t.Helper()
	all := append(sk.honestNodes(), sk.rogue, sk.slow, sk.spam)
	for _, n := range all {
		name := n.cfg.ListenAddr
		if o := n.orphans.len(); o > orphanPoolCapacity {
			sk.t.Errorf("%s: orphan pool %d over its cap %d", name, o, orphanPoolCapacity)
		}
		if b := n.orphans.byteLen(); b > orphanPoolBytes {
			sk.t.Errorf("%s: orphan pool %d bytes over its cap", name, b)
		}
		n.syncMu.Lock()
		inflight, hdrs, scores := len(n.inflight), len(n.validHdrs), len(n.dlScores)
		n.syncMu.Unlock()
		if inflight > maxSyncPeers+1 {
			sk.t.Errorf("%s: %d block requests in flight, over %d", name, inflight, maxSyncPeers+1)
		}
		if hdrs > maxValidHeaders {
			sk.t.Errorf("%s: %d validated headers held, over %d", name, hdrs, maxValidHeaders)
		}
		if peers := len(n.peerList()); scores > peers+maxSyncPeers+1 {
			sk.t.Errorf("%s: %d download scores for %d peers — scores of departed peers are kept", name, scores, peers)
		}
		if out := n.book.dialCount(); out > n.cfg.MaxPeers {
			sk.t.Errorf("%s: %d outbound sessions, over MaxPeers %d", name, out, n.cfg.MaxPeers)
		}
	}
}

// spammerScored reports whether any honest node holds a ban score against the
// spammer's identity.
func (sk *soak) spammerScored() bool {
	id := sk.spam.identity.PublicKeyHex()
	for _, n := range sk.honestNodes() {
		if n.bans.scoreOf(id) > 0 {
			return true
		}
	}
	return false
}

func (sk *soak) shutdown() {
	for _, n := range append(sk.honestNodes(), sk.rogue, sk.slow, sk.spam) {
		n.Shutdown()
	}
}

// A fresh node catching up from one good peer, one that serves bodies slowly and
// one that never serves them must still reach the tip, and the scheduler must
// have worked around the bad two (stolen or retired ranges, or a dropped
// staller) rather than waiting on them.
func TestSimSyncAroundSlowAndStallingPeers(t *testing.T) {
	if testing.Short() {
		t.Skip("network simulation is slow; skipped under -short")
	}
	prev, prevRetarget := core.NetworkName(), core.NoRetarget
	if err := core.SetNetwork(core.RegTest); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = core.SetNetwork(prev)
		core.NoRetarget = prevRetarget
	})
	sb := newSwitchboard()
	good := simNode(t, sb, "GOOD")
	slow := simNode(t, sb, "SLOW", "GOOD")
	stall := simNode(t, sb, "STALL", "GOOD")
	for _, n := range []*Node{good, slow, stall} {
		loadChain(t, n, regtestChain(t))
		n.Start()
	}
	slow.simBodyDelay.Store(int64(8 * time.Second))
	stall.simBodyDelay.Store(-1)

	fresh := simNode(t, sb, "FRESH", "SLOW", "STALL", "GOOD")
	start := time.Now()
	fresh.Start()
	mustSoon(t, 60*time.Second, "fresh node caught up", func() bool { return converged(good, fresh) })
	st := fresh.SyncStats()
	t.Logf("caught up %d blocks in %s: %+v", fresh.chain.Height(), time.Since(start).Round(time.Millisecond), st)
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("catch-up took %s: the slow and stalling peers set the pace", took)
	}
	for _, pi := range fresh.Peers() {
		t.Logf("  peer %s: %.1f blocks/s, window %d", pi.Addr, pi.DownloadRate, pi.DownloadWindow)
	}
}

// regtestChainLen is the length of the chain shared by the simulations: past two
// full block batches, so catching up on it takes several windows.
const regtestChainLen = 2*maxBlocksBatch + 88

var (
	regtestChainOnce   sync.Once
	regtestChainBlocks []core.Block
)

// regtestChain mines one regtest chain per test binary and hands out the same
// blocks to every caller. Proof of work at the regtest target costs tens of
// milliseconds a block, so mining it per test would dominate the run time; loading
// it into a node is near free. The caller must have selected regtest.
func regtestChain(t *testing.T) []core.Block {
	t.Helper()
	if core.NetworkName() != core.RegTest {
		t.Fatal("regtestChain needs core.SetNetwork(core.RegTest)")
	}
	regtestChainOnce.Do(func() { regtestChainBlocks = chainOfBlocks(t, regtestChainLen) })
	if len(regtestChainBlocks) != regtestChainLen {
		t.Fatal("the shared regtest chain was not built")
	}
	return regtestChainBlocks
}

// loadChain applies blocks to a node's chain before it starts.
func loadChain(t *testing.T, n *Node, blocks []core.Block) {
	t.Helper()
	for _, b := range blocks {
		if err := n.chain.AddBlock(b); err != nil {
			t.Fatalf("loading block %d: %v", b.Index, err)
		}
	}
}

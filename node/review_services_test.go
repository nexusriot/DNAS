package node

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// From the filtercommit upgrade the filter root is keyed on the merkle root. A
// Stratum job changes the merkle root (the extranonce goes in the coinbase
// memo), and it used to keep the shared template's filter root — so every block
// a Stratum miner found was refused by the chain, and counted as a plain share.
func TestStratumJobCommitsToItsOwnFilter(t *testing.T) {
	core.SetUpgradeHeight(core.UpgradeFilterCommit, 1)
	t.Cleanup(func() { core.ClearUpgradeHeight(core.UpgradeFilterCommit) })

	n := startStratumNode(t)
	miner, _ := wallet.New()
	c := dialStratum(t, n)
	c.call(1, "mining.subscribe", "dnas-test/1")
	c.next()
	c.call(2, "mining.authorize", miner.Address()+".rig1", "x")
	jobID, blk, _ := jobFrom(t, c.nextNotify("mining.notify"))

	want, _, err := n.Chain().NextCommitments(blk)
	if err != nil {
		t.Fatal(err)
	}
	if want == "" {
		t.Fatal("precondition: filtercommit is not active for the job's height")
	}
	if blk.FilterRoot != want {
		t.Fatalf("job carries filter root %q, its own transactions commit to %q", blk.FilterRoot, want)
	}

	// And the whole way through: a nonce that clears the block target becomes a
	// block, not a share the chain quietly refused.
	mined, ok := core.Mine(blk, nil)
	if !ok {
		t.Fatal("mining aborted")
	}
	height := n.Chain().Height()
	c.call(3, "mining.submit", miner.Address()+".rig1", jobID, fmt.Sprintf("%x", mined.Nonce))
	if got := c.reply(); got["result"] != true {
		t.Fatalf("submit refused: %+v", got)
	}
	if n.Chain().Height() != height+1 {
		t.Fatalf("a share meeting the block target did not extend the chain (height %d)", n.Chain().Height())
	}
	if n.Shares().Blocks != 1 {
		t.Fatalf("share ledger counts %d blocks, want 1", n.Shares().Blocks)
	}
}

// The stand-alone template path must agree with the per-session one.
func TestStratumTemplateCommitsToItsOwnFilter(t *testing.T) {
	core.SetUpgradeHeight(core.UpgradeFilterCommit, 1)
	t.Cleanup(func() { core.ClearUpgradeHeight(core.UpgradeFilterCommit) })
	n, _, _ := fundedNode(t)
	b, err := n.stratumTemplate("deadbeef")
	if err != nil {
		t.Fatal(err)
	}
	if want, _, _ := n.Chain().NextCommitments(b); want == "" || b.FilterRoot != want {
		t.Fatalf("template filter root %q, want %q", b.FilterRoot, want)
	}
}

// The window's running total is kept by float add and subtract. With weights
// 2^22 apart it drifts once heavy shares leave, and payouts computed against
// the drifted total summed to more than the reward.
func TestPayoutsNeverExceedTheRewardAfterWeightDrift(t *testing.T) {
	w := newShareWindow(pplnsWindow)
	heavy := float64(uint64(1)<<22) * 28.76
	for i := 0; i < pplnsWindow; i++ {
		w.add(PoolShare{Address: "whale", Weight: heavy})
	}
	for i := 0; i < pplnsWindow; i++ { // pushes every heavy share out
		w.add(PoolShare{Address: "slow" + string(rune('a'+i%7)), Weight: heavy / float64(uint64(1)<<22) * (1 + float64(i%13)/7)})
	}
	for _, reward := range []uint64{50 * core.Coin, 1, 999_999_999_999} {
		_, payouts := w.payouts(reward)
		var sum uint64
		for _, p := range payouts {
			if p.Address == "whale" {
				t.Fatal("a share that left the window is still being paid")
			}
			sum += p.Amount
		}
		if sum != reward {
			t.Fatalf("payouts sum to %d, want exactly the reward %d (off by %d)", sum, reward, int64(sum)-int64(reward))
		}
	}
}

// Even a total that is wrong must not hand out more than there is.
func TestPayoutsAreClampedToTheReward(t *testing.T) {
	w := newShareWindow(8)
	w.add(PoolShare{Address: "a", Weight: 1})
	w.add(PoolShare{Address: "b", Weight: 1})
	w.total = 0.5 // the drifted running total: a quarter of the truth
	const reward = 1000
	_, payouts := w.payouts(reward)
	var sum uint64
	for _, p := range payouts {
		sum += p.Amount
	}
	if sum != reward {
		t.Fatalf("payouts sum to %d of a reward of %d", sum, reward)
	}
}

// The share target is derived from the block's difficulty bits, which the
// submitter wrote. Unchecked, a block claiming the easiest target made the
// share target trivially easy whatever the chain's difficulty was.
func TestSubmitShareRejectsForeignDifficultyBits(t *testing.T) {
	n, _, w := fundedNode(t)
	tmpl, err := n.BuildTemplate(w.Address())
	if err != nil {
		t.Fatal(err)
	}
	tmpl.Bits++
	share := mineToShare(t, tmpl, core.ShareBits(tmpl.Bits, n.ShareFactor()))
	if _, err := n.SubmitShare(share); err == nil || !strings.Contains(err.Error(), "difficulty bits") {
		t.Fatalf("a share with its own difficulty bits: err = %v, want a refusal", err)
	}
	if r := n.Shares(); r.Accepted != 0 || len(r.Miners) != 0 {
		t.Fatalf("the share was credited anyway: %+v", r)
	}
}

// The coinbase recipient becomes a row in the share ledger (and in shares.json),
// so it has to be an address and not whatever string the submitter chose.
func TestSubmitShareRejectsACoinbaseThatPaysNoAddress(t *testing.T) {
	n, _, w := fundedNode(t)
	tmpl, err := n.BuildTemplate(w.Address())
	if err != nil {
		t.Fatal(err)
	}
	tmpl.Transactions = append([]core.Transaction(nil), tmpl.Transactions...)
	tmpl.Transactions[0].To = strings.Repeat("x", 80)
	share := mineToShare(t, tmpl, n.ShareBits())
	if _, err := n.SubmitShare(share); err == nil {
		t.Fatal("a share crediting a non-address was accepted")
	}
	if r := n.Shares(); len(r.Miners) != 0 {
		t.Fatalf("a non-address got a ledger row: %+v", r.Miners)
	}
}

// Go re-sends a POST's body and headers on a 307. Following one would hand the
// signed delivery to wherever the receiver points — this node's own loopback
// API included.
func TestWebhookDoesNotFollowRedirects(t *testing.T) {
	var inner int64
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&inner, 1)
	}))
	defer internal.Close()
	var attempts int64
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt64(&attempts, 1)
		http.Redirect(w, r, internal.URL+"/mine", http.StatusTemporaryRedirect)
	}))
	defer receiver.Close()

	quit := make(chan struct{})
	defer close(quit)
	s := newWebhookSender([]string{receiver.URL}, quit, func() string { return "regtest" }, func() uint64 { return 1 })
	s.secret = []byte("k")
	s.deliver(receiver.URL, []byte(`{"on":false}`))
	if n := atomic.LoadInt64(&inner); n != 0 {
		t.Fatalf("the delivery followed a redirect to another host (%d requests)", n)
	}
	if n := atomic.LoadInt64(&attempts); n != 1 {
		t.Fatalf("a redirect was retried: %d attempts", n)
	}
	if st := s.stats(); st.Failed != 1 || st.Sent != 0 {
		t.Fatalf("a redirect counted as a delivery: %+v", st)
	}
}

// A worker name is stored with every share and written to the log.
func TestStratumRefusesAFreeFormWorkerName(t *testing.T) {
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{"rig1", true}, {"default", true}, {"a.b_c-D9", true},
		{"rig\n2026/01/01 00:00:00 STATE AUDIT FAILED", false},
		{"rig 1", false}, {"", false}, {strings.Repeat("w", maxWorkerNameLen+1), false},
		{strings.Repeat("w", maxWorkerNameLen), true},
	} {
		if got := validWorkerName(tc.name); got != tc.ok {
			t.Errorf("validWorkerName(%q) = %v, want %v", tc.name, got, tc.ok)
		}
	}

	n := startStratumNode(t)
	miner, _ := wallet.New()
	c := dialStratum(t, n)
	c.call(1, "mining.subscribe", "dnas-test/1")
	c.next()
	c.call(2, "mining.authorize", miner.Address()+".rig\nforged line", "x")
	if got := c.reply(); errCode(got) != 24 {
		t.Fatalf("a worker name with a newline was authorized: %+v", got)
	}
	// An unknown method is echoed, but not at whatever length it arrived.
	c.call(3, strings.Repeat("m", 20_000))
	got := c.reply()
	if raw, _ := json.Marshal(got); len(raw) > 512 {
		t.Fatalf("an unknown method was echoed back in a %d-byte reply", len(raw))
	}
}

// One log call is one line, and one field is one field, whatever the value.
func TestLogValuesCannotForgeLines(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	prevJSON := logJSON.Load()
	defer logJSON.Store(prevJSON)

	hostile := "rig\n2026/01/01 00:00:00 STATE AUDIT FAILED height=1 \x01\a"
	logJSON.Store(false)
	Errorf("worker authorized", "worker", hostile, "address", "dnasabc")
	if got := strings.Count(strings.TrimRight(buf.String(), "\n"), "\n"); got != 0 {
		t.Fatalf("one log call produced %d extra lines:\n%s", got, buf.String())
	}
	if !strings.Contains(buf.String(), "address=dnasabc") {
		t.Fatalf("a plain value was not left as it was: %s", buf.String())
	}

	buf.Reset()
	logJSON.Store(true)
	Errorf("worker authorized", "worker", hostile)
	line := buf.String()
	line = line[strings.Index(line, "{"):]
	var rec map[string]any
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		t.Fatalf("JSON log line does not parse: %v\n%s", err, line)
	}
	if rec["worker"] != hostile {
		t.Fatalf("worker = %q, want the value round-tripped", rec["worker"])
	}
}

// The share ledger was written only by a graceful shutdown, so a crash lost
// every share since the node started.
func TestPoolAccountingIsSavedWhileRunning(t *testing.T) {
	dir := t.TempDir()
	n, _, _ := testNodeIn(t, dir)
	t.Cleanup(func() { n.stopOnce.Do(func() { close(n.quit) }) })
	go n.poolSaveLoop(5 * time.Millisecond)

	n.shares.mu.Lock()
	n.shares.submitted++
	n.shares.mu.Unlock()
	n.shares.record("alice", 7, false)
	n.window.add(PoolShare{Address: "alice", Weight: 5, Height: 7})

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, poolFile)); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pool accounting was not written while the node was running")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// No clean shutdown: a second node reading the directory still has it.
	restarted, _, _ := testNodeIn(t, dir)
	restarted.loadState()
	if r := restarted.Pool(); r.Window != 1 || r.Weight != 5 {
		t.Fatalf("payout window after a crash: %d shares / weight %v", r.Window, r.Weight)
	}
	if miners := restarted.Shares().Miners; len(miners) != 1 || miners[0].Address != "alice" {
		t.Fatalf("share ledger after a crash: %+v", miners)
	}
	// Nothing is left behind by the atomic writes.
	left, _ := filepath.Glob(filepath.Join(dir, ".dnas-tmp-*"))
	if len(left) != 0 {
		t.Fatalf("temp files left in the state directory: %v", left)
	}
}

// Stop must not leave a session it never saw: one accepted as the listener
// closes is closed too, and Stop returns.
func TestStratumStopReturnsPromptlyUnderConnects(t *testing.T) {
	n, _, _ := fundedNode(t)
	if err := n.StartStratum("127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	addr := n.StratumAddr()
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if c, err := (&netDialer{}).dial(addr); err == nil {
				defer c.Close()
			}
		}
	}()
	time.Sleep(20 * time.Millisecond)
	done := make(chan struct{})
	go func() { n.stratum.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return: a session accepted during shutdown was never closed")
	}
	close(stop)
}

type netDialer struct{}

func (*netDialer) dial(addr string) (net.Conn, error) {
	return net.DialTimeout("tcp", addr, time.Second)
}

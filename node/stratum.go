package node

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nexusriot/DNAS/core"
	"github.com/nexusriot/DNAS/wallet"
)

// A Stratum-shaped mining server.
//
// `dnas miner` polls GET /blocktemplate and POSTs to /submitshare, which works
// and is not how miners are actually connected to pools. Stratum is: one long
// TCP connection, the server PUSHES a job the moment the tip moves, the miner
// answers with nonces, and the server tells each miner how hard to work.
//
// What this is NOT is Bitcoin-compatible. Stratum V1's job encoding is built
// around Bitcoin's 80-byte header and its coinbase splicing; DNAS has neither, so
// a cgminer pointed at this port would hash the wrong bytes. Rather than pretend
// otherwise, the framing, the method names and the session lifecycle are
// Stratum's — line-delimited JSON-RPC, subscribe/authorize/notify/submit — and
// the job carries a DNAS candidate block. A miner written against this is a
// dozen lines; a miner written against Bitcoin's Stratum is not one of them.
//
// Three details make it a pool rather than a demo:
//
//   - Every connection gets its own EXTRANONCE, written into the coinbase memo.
//     That changes the merkle root, so two miners on the same job search
//     genuinely different spaces instead of racing over identical nonces.
//   - Every connection gets its own DIFFICULTY, retuned as it works (pool.go), so
//     a slow miner's work is still visible and a fast one does not flood us.
//   - Shares are weighted by their own difficulty and paid PPLNS (pool.go), so
//     what a miner earns tracks the work it did.
//
// Miners are authorized by the DNAS address they want paying. The coinbase pays
// the POOL's address — payouts are the pool's job, which is the whole point of
// running one — so the address a worker authorizes with is an accounting key, and
// it is validated as an address so a typo cannot silently accrue unpayable
// credit.

// stratumMaxLine bounds one request. Nothing a miner legitimately sends is large,
// and without a bound a connection could force an unbounded read.
const stratumMaxLine = 64 << 10

// stratumJobTTL is how long a job may be submitted against after it is replaced.
// Some grace matters: a share found microseconds before the tip moved is real
// work, and rejecting it would penalize the miner for the pool's timing.
const stratumJobTTL = 2 * time.Minute

// maxStratumJobs bounds the jobs remembered per connection.
const maxStratumJobs = 16

// Connection bounds. Each session costs a goroutine, a scanner buffer of up to
// stratumMaxLine and a job set, and the listener used to accept without limit
// and read without a deadline — so idle sockets alone could exhaust the node.
const (
	maxStratumConns      = 1024
	maxStratumConnsPerIP = 64
)

// Variables rather than constants only so the tests need not wait them out.
var (
	// stratumAuthTimeout is how long a session may take to authorize; a socket
	// that never does is not a miner.
	stratumAuthTimeout = 30 * time.Second
	// stratumIdleTimeout is how long an authorized miner may go without sending
	// anything. Vardiff aims for a share every few seconds, so this is generous.
	stratumIdleTimeout = 10 * time.Minute
	// stratumRefreshInterval is the periodic job refresh. It also re-checks the
	// tip, because the event bus drops events for a slow subscriber and a tip
	// change it dropped would otherwise leave every miner on a dead job until the
	// next block (see jobLoop).
	stratumRefreshInterval = 30 * time.Second

	// Submit rate limit, per session: a sustained rate and a burst (token
	// bucket). Vardiff aims for a share every few seconds, so a miner that needs
	// more than this is mis-tuned or hostile; every submit costs a hash and a
	// ledger write. A session whose submits keep being refused past
	// stratumSubmitStrikes is disconnected — that is no longer a burst.
	stratumSubmitRate = 5.0
	// stratumWriteTimeout is how long one write to a session may block before
	// the session is closed as not reading.
	stratumWriteTimeout  = 10 * time.Second
	stratumSubmitBurst   = 20.0
	stratumSubmitStrikes = 50
)

// stratumMaxAuthAttempts bounds failed mining.authorize calls per session (a
// typo deserves a retry; a dictionary of addresses does not). A session gets
// exactly one SUCCESSFUL authorize: re-authorizing mid-session would move
// credit for work already in flight to a different address.
const stratumMaxAuthAttempts = 3

// stratumRequest is one line from a miner.
type stratumRequest struct {
	ID     *json.RawMessage  `json:"id"`
	Method string            `json:"method"`
	Params []json.RawMessage `json:"params"`
}

// stratumResponse answers one request; stratumNotify is a server push.
type stratumResponse struct {
	ID     *json.RawMessage `json:"id"`
	Result any              `json:"result"`
	Error  any              `json:"error"`
}

type stratumNotify struct {
	ID     *json.RawMessage `json:"id"` // always null for a notification
	Method string           `json:"method"`
	Params []any            `json:"params"`
}

// stratumJob is a candidate handed to one miner.
type stratumJob struct {
	id        string
	block     core.Block
	shareBits uint32
	issued    time.Time
}

// stratumConn is one miner's session.
type stratumConn struct {
	srv        *StratumServer
	conn       net.Conn
	enc        *json.Encoder
	mu         sync.Mutex // serializes writes
	extranonce string
	// Read-loop-only state (serve's goroutine), so it needs no lock.
	subscribed   bool
	authFails    int
	submits      *rateLimiter
	submitStrike int

	stateMu sync.Mutex
	address string // the DNAS address this worker is credited to
	worker  string
	vd      *vardiff
	jobs    map[string]*stratumJob
	order   []string
	lastJob string
}

// StratumServer accepts miner connections and keeps them supplied with jobs.
type StratumServer struct {
	node *Node
	ln   net.Listener

	mu    sync.Mutex
	conns map[*stratumConn]bool

	// The shared job template. Building one selects from the mempool and
	// computes a state root, so it is done ONCE per tip change (and once per
	// periodic refresh) and every session derives its job from it by splicing in
	// its own extranonce, rather than each of up to maxStratumConns sessions
	// rebuilding the same block.
	tmplMu  sync.Mutex
	tmpl    core.Block
	tmplTip string // tip hash tmpl was built on ("" = none yet)
	builds  int    // templates built, for tests and debugging; tmplMu held

	quit chan struct{}
	wg   sync.WaitGroup
}

// StartStratum begins serving the Stratum-shaped protocol on addr. The node must
// have a wallet: the coinbase of every job pays it, and the pool distributes from
// there.
func (n *Node) StartStratum(addr string) error {
	if n.wallet == nil {
		return errors.New("stratum needs a wallet to pay the pool's coinbase to")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("stratum listen %s: %w", addr, err)
	}
	s := &StratumServer{node: n, ln: ln, conns: map[*stratumConn]bool{}, quit: make(chan struct{})}
	n.stratum = s
	s.wg.Add(2)
	go s.accept()
	go s.jobLoop()
	Infof("stratum listening", "addr", ln.Addr().String(), "pays", n.wallet.Address())
	return nil
}

// StratumAddr is the address the stratum server is listening on ("" if none).
func (n *Node) StratumAddr() string {
	if n.stratum == nil {
		return ""
	}
	return n.stratum.ln.Addr().String()
}

// Stop closes the listener and every session.
func (s *StratumServer) Stop() {
	select {
	case <-s.quit:
		return
	default:
	}
	close(s.quit)
	_ = s.ln.Close()
	s.mu.Lock()
	for c := range s.conns {
		_ = c.conn.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *StratumServer) sessions() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.conns)
}

func (s *StratumServer) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.quit:
				return
			default:
			}
			// A persistent failure (out of file descriptors, say) must not spin.
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if !s.admit(conn) {
			_ = conn.Close()
			continue
		}
		c := &stratumConn{
			srv: s, conn: conn, enc: json.NewEncoder(conn),
			extranonce: randomExtranonce(),
			vd:         newVardiff(s.node.ShareFactor()),
			jobs:       map[string]*stratumJob{},
			submits:    newRateLimiter(stratumSubmitRate, stratumSubmitBurst),
		}
		s.mu.Lock()
		select {
		case <-s.quit:
			// Stop has already closed every session it could see; one accepted
			// in that instant would be left open and Stop would wait on it.
			s.mu.Unlock()
			_ = conn.Close()
			return
		default:
		}
		s.conns[c] = true
		s.wg.Add(1)
		s.mu.Unlock()
		go func() {
			defer s.wg.Done()
			c.serve()
		}()
	}
}

// jobLoop pushes a fresh job to every authorized miner whenever the tip moves,
// which is the reason Stratum exists: a miner that learns of a new block by
// polling spends the gap hashing a template that is already dead.
func (s *StratumServer) jobLoop() {
	defer s.wg.Done()
	events, unsub := s.node.Subscribe()
	defer unsub()
	last := s.node.chain.Tip().Hash
	tick := time.NewTicker(stratumRefreshInterval)
	defer tick.Stop()
	for {
		select {
		case <-s.quit:
			return
		case <-s.node.quit:
			return
		case _, ok := <-events:
			if !ok {
				return
			}
			if tip := s.node.chain.Tip().Hash; tip != last {
				last = tip
				s.pushJobs(true)
			}
		case <-tick.C:
			last = s.refresh(last)
		}
	}
}

// refresh is the periodic tick. It checks the tip FIRST: the event bus drops
// events for a subscriber that falls behind, so a tip change can arrive here
// unannounced, and must then go out as a clean job (old work can no longer
// become a block) rather than as a routine refresh. Either way the shared
// template is rebuilt, which picks up transactions that arrived without the tip
// moving so a miner is not stuck on a job that pays no fees. It returns the tip
// it pushed for.
func (s *StratumServer) refresh(last string) string {
	tip := s.node.chain.Tip().Hash
	if tip != last {
		s.pushJobs(true)
		return tip
	}
	s.invalidateTemplate()
	s.pushJobs(false)
	return tip
}

// invalidateTemplate forces the next job to come from a fresh template.
func (s *StratumServer) invalidateTemplate() {
	s.tmplMu.Lock()
	s.tmplTip = ""
	s.tmplMu.Unlock()
}

// template returns the shared candidate for the current tip, building it only
// when the tip has moved (or a refresh invalidated it). Concurrent callers wait
// on the lock rather than each building their own copy.
func (s *StratumServer) template() (core.Block, error) {
	s.tmplMu.Lock()
	defer s.tmplMu.Unlock()
	tip := s.node.chain.Tip().Hash
	if s.tmplTip != "" && s.tmplTip == tip {
		return s.tmpl, nil
	}
	b, err := s.node.BuildTemplate(s.node.wallet.Address())
	if err != nil {
		return core.Block{}, err
	}
	s.builds++
	// Keyed by the parent the block was actually built on, not the tip read
	// above, in case the tip moved during the build.
	s.tmpl, s.tmplTip = b, b.PrevHash
	return b, nil
}

// templateBuilds reports how many templates have been built (tests).
func (s *StratumServer) templateBuilds() int {
	s.tmplMu.Lock()
	defer s.tmplMu.Unlock()
	return s.builds
}

func (s *StratumServer) pushJobs(clean bool) {
	s.mu.Lock()
	conns := make([]*stratumConn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	// Each session is written on its own goroutine: one that has stopped
	// reading holds only its own push until the write deadline, not the pushes
	// to every miner behind it in the loop.
	var wg sync.WaitGroup
	for _, c := range conns {
		if c.authorized() {
			wg.Add(1)
			go func(c *stratumConn) {
				defer wg.Done()
				c.sendJob(clean)
			}(c)
		}
	}
	wg.Wait()
}

// admit reports whether a new connection fits under the node-wide and per-IP
// session caps.
func (s *StratumServer) admit(conn net.Conn) bool {
	ip := remoteIP(conn)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.conns) >= maxStratumConns {
		Warnf("stratum connection refused", "ip", ip, "reason", "session limit")
		return false
	}
	same := 0
	for c := range s.conns {
		if remoteIP(c.conn) == ip {
			same++
		}
	}
	if same >= maxStratumConnsPerIP {
		Warnf("stratum connection refused", "ip", ip, "reason", "per-address session limit")
		return false
	}
	return true
}

func (s *StratumServer) drop(c *stratumConn) {
	s.mu.Lock()
	delete(s.conns, c)
	s.mu.Unlock()
	_ = c.conn.Close()
}

func randomExtranonce() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (c *stratumConn) authorized() bool {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.address != ""
}

func (c *stratumConn) write(v any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(stratumWriteTimeout))
	if err := c.enc.Encode(v); err != nil {
		// A session that does not take what it is sent is closed, not waited on
		// again: its read loop sees the close and drops it. Left open, every
		// later push would block on it for the full deadline.
		_ = c.conn.Close()
	}
}

func (c *stratumConn) reply(id *json.RawMessage, result any) {
	c.write(stratumResponse{ID: id, Result: result})
}

func (c *stratumConn) fail(id *json.RawMessage, code int, msg string) {
	c.write(stratumResponse{ID: id, Result: nil, Error: []any{code, msg, nil}})
}

func (c *stratumConn) notify(method string, params []any) {
	c.write(stratumNotify{Method: method, Params: params})
}

func (c *stratumConn) serve() {
	defer c.srv.drop(c)
	sc := bufio.NewScanner(c.conn)
	sc.Buffer(make([]byte, 0, 4096), stratumMaxLine)
	for {
		idle := stratumIdleTimeout
		if !c.authorized() {
			idle = stratumAuthTimeout
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(idle))
		if !sc.Scan() {
			return
		}
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var req stratumRequest
		if err := json.Unmarshal(line, &req); err != nil {
			c.fail(nil, 20, "malformed request")
			continue
		}
		if !c.handle(req) {
			return
		}
	}
}

// handle dispatches one request and reports whether the session continues.
func (c *stratumConn) handle(req stratumRequest) bool {
	switch req.Method {
	case "mining.subscribe":
		c.subscribed = true
		// The shape Stratum clients expect: the subscription list, this session's
		// extranonce, and how many bytes of it the miner may itself vary. DNAS
		// gives the whole extranonce to the server, so that size is 0.
		c.reply(req.ID, []any{
			[]any{[]any{"mining.set_difficulty", c.extranonce}, []any{"mining.notify", c.extranonce}},
			c.extranonce, 0,
		})
		return true

	case "mining.authorize":
		// Stratum's order is subscribe, then authorize: the subscription is what
		// hands the session its extranonce, and a job is meaningless without it.
		if !c.subscribed {
			c.fail(req.ID, 25, "not subscribed: call mining.subscribe first")
			return true
		}
		// One successful authorize per session. Re-authorizing would move credit
		// for shares already in flight to a different address, and a session
		// juggling identities is not one miner.
		if c.authorized() {
			c.fail(req.ID, 24, "already authorized")
			return true
		}
		user, _ := stratumString(req.Params, 0)
		addr, worker := splitWorker(user)
		err := wallet.ValidateAddress(addr)
		if err == nil && !validWorkerName(worker) {
			err = fmt.Errorf("worker name must be 1..%d characters of A-Z a-z 0-9 . _ -", maxWorkerNameLen)
		}
		if err != nil {
			c.fail(req.ID, 24, "unauthorized: "+err.Error())
			if c.authFails++; c.authFails >= stratumMaxAuthAttempts {
				Warnf("stratum session dropped", "ip", remoteIP(c.conn), "reason", "too many failed authorizations")
				return false
			}
			return true
		}
		c.stateMu.Lock()
		c.address, c.worker = addr, worker
		c.stateMu.Unlock()
		c.reply(req.ID, true)
		Infof("stratum worker authorized", "address", short(addr), "worker", worker)
		c.sendDifficulty()
		c.sendJob(true)
		return true

	case "mining.submit":
		return c.onSubmit(req)

	case "mining.extranonce.subscribe":
		c.reply(req.ID, true)
		return true

	default:
		// The name is echoed truncated: a request line may be 64 KiB, and an
		// echo that size is a way to fill one's own send buffer on demand.
		method := req.Method
		if len(method) > 64 {
			method = method[:64]
		}
		c.fail(req.ID, 20, "unknown method "+strconv.Quote(method))
		return true
	}
}

func (c *stratumConn) onSubmit(req stratumRequest) bool {
	if !c.subscribed {
		c.fail(req.ID, 25, "not subscribed: call mining.subscribe first")
		return true
	}
	// Rate-limit before any work is done on the share: a submit costs a hash and
	// a ledger write, and the limit exists to cap exactly that.
	if !c.submits.allow(time.Now()) {
		c.fail(req.ID, 26, "rate limited: too many submissions")
		if c.submitStrike++; c.submitStrike >= stratumSubmitStrikes {
			Warnf("stratum session dropped", "ip", remoteIP(c.conn), "reason", "submit flood")
			return false
		}
		return true
	}
	if !c.authorized() {
		c.fail(req.ID, 24, "unauthorized: authorize before submitting")
		return true
	}
	jobID, _ := stratumString(req.Params, 1)
	nonceStr, _ := stratumString(req.Params, 2)
	nonce, err := strconv.ParseUint(strings.TrimPrefix(nonceStr, "0x"), 16, 64)
	if err != nil {
		c.fail(req.ID, 20, "nonce is not hex")
		return true
	}

	c.stateMu.Lock()
	job := c.jobs[jobID]
	addr, worker := c.address, c.worker
	c.stateMu.Unlock()
	if job == nil {
		c.fail(req.ID, 21, "unknown job")
		return true
	}
	if time.Since(job.issued) > stratumJobTTL {
		c.fail(req.ID, 21, "job expired")
		return true
	}

	b := job.block
	b.Nonce = nonce
	b.Hash = b.ComputeHash()
	res, err := c.srv.node.submitShareAt(b, job.shareBits, addr, worker)
	if err != nil {
		c.fail(req.ID, 23, err.Error())
		return true
	}
	c.reply(req.ID, true)
	if res.Block {
		Infof("stratum miner found a block", "height", res.Height,
			"worker", worker, "address", short(addr))
	}
	// Retune only after the share is answered, so the miner is never told to
	// change difficulty in the middle of accounting for one.
	c.stateMu.Lock()
	next, changed := c.vd.observe(time.Now())
	c.stateMu.Unlock()
	if changed {
		Debugf("stratum difficulty retuned", "worker", worker, "factor", next)
		c.sendDifficulty()
		c.sendJob(false)
	}
	return true
}

func (c *stratumConn) sendDifficulty() {
	c.stateMu.Lock()
	f := c.vd.factor
	c.stateMu.Unlock()
	// Stratum's set_difficulty is "how many times harder than the easiest target";
	// DNAS's share factor is "how many times EASIER than a block", so the number a
	// miner needs in order to compute its own target is the factor itself.
	c.notify("mining.set_difficulty", []any{f})
}

// sendJob derives this connection's next candidate from the shared template
// (splicing in its extranonce) and pushes it. clean tells the
// miner to abandon earlier jobs, which is true whenever the tip moved: work on an
// old tip can no longer become a block.
func (c *stratumConn) sendJob(clean bool) {
	c.stateMu.Lock()
	factor := c.vd.factor
	c.stateMu.Unlock()

	base, err := c.srv.template()
	if err != nil {
		Debugf("stratum job unavailable", "err", err)
		return
	}
	b := withExtranonce(base, c.extranonce)
	// The filter commitment is keyed on the merkle root, which the extranonce
	// just changed, so the template's value is wrong for this job: recompute it.
	// (A job built on a tip that has since moved is not worth sending at all.)
	if b.PrevHash != c.srv.node.chain.Tip().Hash {
		return
	}
	b.FilterRoot, b.HistoryRoot, err = c.srv.node.chain.NextCommitments(b)
	if err != nil {
		Debugf("stratum job unavailable", "err", err)
		return
	}
	job := &stratumJob{
		id:        strconv.FormatUint(b.Index, 10) + "-" + b.MerkleRoot[:8] + "-" + randomExtranonce(),
		block:     b,
		shareBits: core.ShareBits(b.Bits, factor),
		issued:    time.Now(),
	}

	c.stateMu.Lock()
	if len(c.order) >= maxStratumJobs {
		delete(c.jobs, c.order[0])
		c.order = c.order[1:]
	}
	c.jobs[job.id] = job
	c.order = append(c.order, job.id)
	c.lastJob = job.id
	c.stateMu.Unlock()

	c.notify("mining.notify", []any{job.id, b, job.shareBits, clean})
}

// stratumTemplate builds a candidate paying the pool, with this connection's
// extranonce written into the coinbase memo so two miners on the same tip search
// different spaces rather than racing over identical nonces.
//
// The memo changes the coinbase's txid and therefore the merkle root; it does not
// touch any balance, so the state root the template already committed to stays
// correct and does not need recomputing. The FILTER root does: from the
// filtercommit upgrade it is keyed on the merkle root, so every caller of
// withExtranonce recomputes the header commitments afterwards.
func (n *Node) stratumTemplate(extranonce string) (core.Block, error) {
	b, err := n.BuildTemplate(n.wallet.Address())
	if err != nil {
		return core.Block{}, err
	}
	b = withExtranonce(b, extranonce)
	if b.FilterRoot, b.HistoryRoot, err = n.chain.NextCommitments(b); err != nil {
		return core.Block{}, err
	}
	return b, nil
}

// withExtranonce derives one session's job from the shared template. The
// transaction slice is copied before the coinbase is touched, so the shared
// template every other session derives from is left as it was.
func withExtranonce(base core.Block, extranonce string) core.Block {
	b := base
	b.Transactions = append([]core.Transaction(nil), base.Transactions...)
	b.Transactions[0].Memo = "xn" + extranonce
	b.MerkleRoot = core.MerkleRoot(b.Transactions)
	b.Hash = ""
	return b
}

// submitShareAt is SubmitShare against a per-connection share target, crediting
// the pool's PPLNS window as well as the plain share ledger.
func (n *Node) submitShareAt(b core.Block, shareBits uint32, addr, worker string) (ShareResult, error) {
	res, err := n.submitShareChecked(b, shareBits, addr)
	if err != nil {
		return res, err
	}
	n.window.add(PoolShare{
		Address: addr,
		Worker:  worker,
		Weight:  core.TargetDifficulty(shareBits),
		Height:  b.Index,
		At:      time.Now().Unix(),
	})
	return res, nil
}

// stratumString reads one positional parameter as a string.
func stratumString(params []json.RawMessage, i int) (string, bool) {
	if i >= len(params) {
		return "", false
	}
	var s string
	if err := json.Unmarshal(params[i], &s); err != nil {
		return "", false
	}
	return s, true
}

// maxWorkerNameLen bounds a worker name. It is stored with every share in the
// PPLNS window and written to the log, so it is neither unbounded nor free-form.
const maxWorkerNameLen = 64

// validWorkerName reports whether a worker name is short and made only of
// characters that cannot forge a log line or bloat the share ledger.
func validWorkerName(w string) bool {
	if w == "" || len(w) > maxWorkerNameLen {
		return false
	}
	for _, r := range w {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// splitWorker separates "address.worker" into its parts. A bare address is a
// worker named "default", which is what a miner that does not name one gets.
func splitWorker(user string) (address, worker string) {
	user = strings.TrimSpace(user)
	if addr, w, ok := strings.Cut(user, "."); ok {
		if w == "" {
			w = "default"
		}
		return addr, w
	}
	return user, "default"
}

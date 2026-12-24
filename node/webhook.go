package node

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Webhooks: getting told about a payment without holding a connection open.
//
// /events already streams blocks and transactions over SSE, and that works for
// anything with a process running and a socket open — an explorer page, a TUI, a
// watching wallet. It does not work for the thing most people actually want to
// build, which is a service that gets a request when a payment arrives: a shop
// backend, a bot, a script. Those need the node to call THEM.
//
//	dnas node -webhook https://shop.example/dnas-hook
//
// The delivery rules are the ones that make a webhook usable rather than a
// source of surprises:
//
//   - it never blocks the node. Each URL has its own bounded queue and its own
//     delivery goroutine, and a full queue drops events rather than stalling
//     block processing — the same rule the event bus already follows for slow
//     SSE clients. A dead or slow receiver therefore delays only itself; one
//     shared queue used to stall every receiver behind one dead URL's retries.
//   - a failed POST is retried with a growing delay, a few times, then dropped.
//     A receiver that is down for a minute does not lose the event; one that is
//     down for an hour is not worth an unbounded backlog.
//   - every delivery carries the network and the node's height, so a receiver
//     can tell a regtest event from a mainnet one and can spot a gap.
//   - with a secret configured (-webhooksecret or DNAS_WEBHOOK_SECRET) every
//     delivery is HMAC-SHA256 signed over its timestamp and exact body bytes
//     (see SignWebhook), so a receiver can tell the node's calls from anyone
//     else's and refuse a replayed one.
const (
	// webhookQueue is how many undelivered events are held PER URL. Small on
	// purpose: a receiver that is far enough behind to fill this has lost the
	// events either way, and a large queue only delays that discovery while
	// holding memory.
	webhookQueue = 256
	// webhookTimeout bounds one delivery attempt.
	webhookTimeout = 10 * time.Second
	// webhookRetries is how many times one event is re-POSTed before it is dropped.
	webhookRetries = 3
	// webhookRetryBase is the first retry delay; it doubles per attempt.
	webhookRetryBase = 2 * time.Second
)

// Webhook signing headers. When a secret is configured every delivery carries
//
//	X-DNAS-Timestamp: <unix seconds at the time of this attempt>
//	X-DNAS-Signature: sha256=<hex HMAC-SHA256(secret, timestamp + "." + body)>
//
// where body is the exact request body bytes. Covering the timestamp lets a
// receiver refuse a captured delivery replayed later (reject timestamps more
// than a few minutes from its own clock); covering the raw body rather than a
// re-encoding means the receiver verifies before it parses.
const (
	WebhookSignatureHeader = "X-DNAS-Signature"
	WebhookTimestampHeader = "X-DNAS-Timestamp"
)

// SignWebhook returns the X-DNAS-Signature value for a delivery body sent at
// unix time ts: "sha256=" followed by the hex HMAC-SHA256 of ts + "." + body.
func SignWebhook(secret []byte, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhook checks a delivery's timestamp and signature headers against
// the shared secret, refusing a timestamp further than maxSkew from now. It is
// what a Go receiver calls before trusting a body; the comparison is
// constant-time.
func VerifyWebhook(secret []byte, tsHeader, sigHeader string, body []byte, now time.Time, maxSkew time.Duration) bool {
	ts, err := strconv.ParseInt(tsHeader, 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(time.Unix(ts, 0)); d > maxSkew || d < -maxSkew {
		return false
	}
	return hmac.Equal([]byte(SignWebhook(secret, ts, body)), []byte(sigHeader))
}

// WebhookDelivery is the JSON body POSTed to a webhook URL.
type WebhookDelivery struct {
	Network string `json:"network"`
	Height  uint64 `json:"height"` // the node's height at delivery, so gaps are visible
	Event   Event  `json:"event"`
}

// webhookTarget is one receiver: its URL and its own bounded queue.
type webhookTarget struct {
	url   string
	queue chan Event
}

// webhookSender delivers events to a set of URLs.
type webhookSender struct {
	urls    []string
	targets []*webhookTarget
	client  *http.Client
	quit    <-chan struct{}
	network func() string
	height  func() uint64
	// secret, when set, HMAC-signs every delivery (see SignWebhook).
	secret []byte
	// retryBase is the first retry delay, doubling per attempt. A field rather
	// than the constant so a test can exercise the schedule without waiting it out.
	retryBase time.Duration

	mu      sync.Mutex
	sent    int
	dropped int
	failed  int
}

// newWebhookSender builds a sender for the given URLs. It returns nil when there
// are none, so the caller's hot path is a nil check rather than a channel send.
func newWebhookSender(urls []string, quit <-chan struct{}, network func() string, height func() uint64) *webhookSender {
	var clean []string
	for _, u := range urls {
		if u = strings.TrimSpace(u); u != "" {
			clean = append(clean, u)
		}
	}
	if len(clean) == 0 {
		return nil
	}
	s := &webhookSender{
		urls: clean,
		client: &http.Client{
			Timeout: webhookTimeout,
			// A redirect is not followed. Go re-sends a POST's body and headers
			// on a 307/308, so following one would hand the signed delivery to
			// wherever the receiver (or anyone on the path) points — this
			// node's own loopback API included. A 3xx counts as a failure.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		quit:      quit,
		network:   network,
		height:    height,
		retryBase: webhookRetryBase,
	}
	for _, u := range clean {
		s.targets = append(s.targets, &webhookTarget{url: u, queue: make(chan Event, webhookQueue)})
	}
	return s
}

// withSecret sets the HMAC signing secret ("" leaves deliveries unsigned). It is
// nil-safe and returns the sender, so construction stays one expression.
func (s *webhookSender) withSecret(secret string) *webhookSender {
	if s != nil && secret != "" {
		s.secret = []byte(secret)
	}
	return s
}

// notify enqueues an event for every receiver. It never blocks: a full queue
// means that receiver is too far behind for the events to be useful, and
// stalling the node to wait for somebody's shop backend would be the wrong trade
// in every direction. Each receiver drops independently of the others.
func (s *webhookSender) notify(e Event) {
	if s == nil {
		return
	}
	for _, t := range s.targets {
		select {
		case t.queue <- e:
		default:
			s.mu.Lock()
			s.dropped++
			s.mu.Unlock()
		}
	}
}

// run delivers queued events until the node stops, one goroutine per receiver.
func (s *webhookSender) run() {
	if s == nil {
		return
	}
	var wg sync.WaitGroup
	for _, t := range s.targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.runTarget(t)
		}()
	}
	wg.Wait()
}

// runTarget drains one receiver's queue until the node stops.
func (s *webhookSender) runTarget(t *webhookTarget) {
	for {
		select {
		case <-s.quit:
			return
		case e := <-t.queue:
			body := WebhookDelivery{Network: s.network(), Height: s.height(), Event: e}
			data, err := json.Marshal(body)
			if err != nil {
				continue
			}
			s.deliver(t.url, data)
		}
	}
}

// post makes one delivery attempt, signing it when a secret is configured. The
// timestamp is taken per attempt, so a retry is not mistaken for a replay.
func (s *webhookSender) post(url string, data []byte) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if len(s.secret) > 0 {
		ts := time.Now().Unix()
		req.Header.Set(WebhookTimestampHeader, strconv.FormatInt(ts, 10))
		req.Header.Set(WebhookSignatureHeader, SignWebhook(s.secret, ts, data))
	}
	return s.client.Do(req)
}

// deliver POSTs one event to one URL, retrying a few times. It returns as soon
// as the node is shutting down, so a receiver that is not answering cannot hold
// shutdown open for the whole retry schedule.
func (s *webhookSender) deliver(url string, data []byte) {
	delay := s.retryBase
	if delay <= 0 {
		delay = webhookRetryBase
	}
	for attempt := 0; attempt <= webhookRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-s.quit:
				return
			case <-time.After(delay):
			}
			delay *= 2
		}
		resp, err := s.post(url, data)
		if err == nil {
			code := resp.StatusCode
			resp.Body.Close()
			// Any 2xx is a delivery. A 4xx is the receiver saying the request itself
			// is wrong, which a retry cannot fix — retrying it would be a loop
			// neither side benefits from — so only 5xx and transport errors retry.
			if code >= 200 && code < 300 {
				s.mu.Lock()
				s.sent++
				s.mu.Unlock()
				return
			}
			if code >= 300 && code < 500 {
				Warnf("webhook rejected the delivery", "url", url, "status", code)
				s.mu.Lock()
				s.failed++
				s.mu.Unlock()
				return
			}
		}
	}
	Warnf("webhook delivery failed", "url", url, "attempts", webhookRetries+1)
	s.mu.Lock()
	s.failed++
	s.mu.Unlock()
}

// WebhookStats reports what a node's webhooks have done, for /info and for
// anyone wondering whether their receiver is actually being called. The
// counters are summed over every receiver.
type WebhookStats struct {
	URLs    int `json:"urls"`
	Sent    int `json:"sent"`
	Failed  int `json:"failed"`
	Dropped int `json:"dropped"` // events discarded because a receiver's queue was full
	Queued  int `json:"queued"`  // undelivered events, summed over every receiver's queue
}

func (s *webhookSender) stats() WebhookStats {
	if s == nil {
		return WebhookStats{}
	}
	queued := 0
	for _, t := range s.targets {
		queued += len(t.queue)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return WebhookStats{URLs: len(s.urls), Sent: s.sent, Failed: s.failed,
		Dropped: s.dropped, Queued: queued}
}

// WebhookStats is the node's view of the same.
func (n *Node) WebhookStats() WebhookStats { return n.webhooks.stats() }

// WebhooksEnabled reports whether this node pushes events anywhere.
func (n *Node) WebhooksEnabled() bool { return n.webhooks != nil }

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nexusriot/DNAS/wallet"
)

// The /events stream, with ids, replay and filters.
//
// The stream used to hand each client a channel straight off the node's event
// bus. That bus drops events for a subscriber that falls behind (it must never
// block block-connection on a slow browser), and SSE events carried no id — so
// a client that reconnected, or simply lagged, had no way to know it had missed
// anything. A wallet watching for a payment could miss the one block that
// mattered and never find out.
//
// Now the server keeps ONE subscription and copies every event into a bounded
// ring, stamping each with a monotonic id. A client reads the ring at its own
// pace; one that reconnects with Last-Event-ID is replayed everything after it
// that the ring still holds, and when the ring has already moved past that
// point the client is told so with an explicit `gap` event naming the ids it
// lost — so "nothing happened" and "you missed it" are no longer the same
// silence. A client that sees a gap re-reads state (/info, its balance) rather
// than trusting the stream.

// eventRingSize is how many recent events the server keeps for replay.
const eventRingSize = 1024

// streamEvent is one event as the stream carries it.
type streamEvent struct {
	ID    uint64
	Type  string
	Data  []byte   // the JSON payload
	Addrs []string // addresses the event concerns, for ?address=
}

// GapEvent is the payload of a `gap` event: the ids the client will never see.
type GapEvent struct {
	From uint64 `json:"from"` // first missed id
	To   uint64 `json:"to"`   // last missed id
}

// eventHub is the ring plus a broadcast signal for waiters.
type eventHub struct {
	mu     sync.Mutex
	ring   []streamEvent // circular; ring[(id-1)%len] holds id
	next   uint64        // id the next event gets; ids start at 1
	notify chan struct{} // closed and replaced on every publish
}

func newEventHub(size int) *eventHub {
	return &eventHub{ring: make([]streamEvent, size), next: 1, notify: make(chan struct{})}
}

// publish appends an event and wakes every reader.
func (h *eventHub) publish(typ string, payload any, addrs ...string) uint64 {
	data, err := json.Marshal(payload)
	if err != nil {
		return 0
	}
	h.mu.Lock()
	id := h.next
	h.next++
	h.ring[(id-1)%uint64(len(h.ring))] = streamEvent{ID: id, Type: typ, Data: data, Addrs: addrs}
	close(h.notify)
	h.notify = make(chan struct{})
	h.mu.Unlock()
	return id
}

// since returns the events with id > after that the ring still holds, the
// first id that was lost (0 if none), and a channel closed on the next publish.
func (h *eventHub) since(after uint64) (evs []streamEvent, lostFrom, lostTo uint64, wake <-chan struct{}) {
	h.mu.Lock()
	defer h.mu.Unlock()
	last := h.next - 1
	oldest := uint64(1)
	if last > uint64(len(h.ring)) {
		oldest = last - uint64(len(h.ring)) + 1
	}
	start := after + 1
	if start < oldest {
		lostFrom, lostTo = start, oldest-1
		start = oldest
	}
	for id := start; id <= last; id++ {
		evs = append(evs, h.ring[(id-1)%uint64(len(h.ring))])
	}
	return evs, lostFrom, lostTo, h.notify
}

// lastID is the id of the newest event.
func (h *eventHub) lastID() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.next - 1
}

// startHub subscribes to the node once and feeds the ring.
func (s *Server) startHub() {
	s.hubOnce.Do(func() {
		ch, _ := s.node.Subscribe()
		go func() {
			for e := range ch {
				addrs := []string{}
				if e.From != "" {
					addrs = append(addrs, e.From)
				}
				if e.To != "" {
					addrs = append(addrs, e.To)
				}
				s.hub.publish(e.Type, e, addrs...)
				if e.Type == "block" || e.Type == "reorg" {
					s.settleInvoices()
				}
			}
		}()
	})
}

// eventFilter is what a client asked to see.
type eventFilter struct {
	types map[string]bool
	addrs map[string]bool
}

func parseEventFilter(r *http.Request) (eventFilter, error) {
	var f eventFilter
	q := r.URL.Query()
	if v := q.Get("type"); v != "" {
		f.types = map[string]bool{}
		for _, t := range strings.Split(v, ",") {
			if t = strings.TrimSpace(t); t != "" {
				f.types[t] = true
			}
		}
	}
	if v := q.Get("address"); v != "" {
		f.addrs = map[string]bool{}
		for _, a := range strings.Split(v, ",") {
			a = strings.TrimSpace(a)
			if a == "" {
				continue
			}
			canonical, err := wallet.NormalizeAddress(a)
			if err != nil {
				return f, fmt.Errorf("bad address %q: %v", a, err)
			}
			f.addrs[canonical] = true
		}
	}
	return f, nil
}

// match reports whether the client wants e. A gap always passes: hiding the fact
// that events were lost behind a filter would defeat the point of reporting it.
func (f eventFilter) match(e streamEvent) bool {
	if f.types != nil && !f.types[e.Type] {
		return false
	}
	if f.addrs != nil {
		for _, a := range e.Addrs {
			if f.addrs[a] {
				return true
			}
		}
		return false
	}
	return true
}

// events streams live node events (new blocks, reorgs, mempool transactions,
// settled invoices) as Server-Sent Events. See the top of this file for ids,
// replay and gaps.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	filter, err := parseEventFilter(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Last-Event-ID is what EventSource sends on reconnect; ?since= is the same
	// thing for a client that cannot set headers (or a first connection that
	// wants history).
	cursor := s.hub.lastID()
	resume := r.Header.Get("Last-Event-ID")
	if resume == "" {
		resume = r.URL.Query().Get("since")
	}
	if resume != "" {
		n, err := strconv.ParseUint(resume, 10, 64)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "Last-Event-ID must be an event id")
			return
		}
		cursor = n
	}
	// A cursor ahead of the newest event belongs to another run of this node
	// (ids restart at 1). Waiting for the ids to catch up would be silence with
	// no way to tell it from "nothing happened", so say so and replay the ring.
	newest, asked := s.hub.lastID(), cursor
	stale := asked > newest
	if stale {
		cursor = 0
	}
	release, ok := s.acquireStream(clientKey(r))
	if !ok {
		w.Header().Set("Retry-After", "5")
		writeErr(w, http.StatusTooManyRequests, "too many open event streams")
		return
	}
	defer release()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	fmt.Fprint(w, ": connected\n\n") // open the stream immediately
	flusher.Flush()

	if stale {
		// The ids named are the ones the client's cursor claimed and this run
		// never issued; the gap's own id puts the client back on this run's ids.
		data, _ := json.Marshal(GapEvent{From: newest + 1, To: asked})
		fmt.Fprintf(w, "id: %d\nevent: gap\ndata: %s\n\n", newest, data)
		flusher.Flush()
	}
	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()
	ctx := r.Context()
	for {
		evs, lostFrom, lostTo, wake := s.hub.since(cursor)
		if lostFrom != 0 {
			data, _ := json.Marshal(GapEvent{From: lostFrom, To: lostTo})
			// The gap carries the id of the last event it covers, so a client that
			// reconnects after it does not get told about the same gap twice.
			fmt.Fprintf(w, "id: %d\nevent: gap\ndata: %s\n\n", lostTo, data)
			cursor = lostTo
		}
		for _, e := range evs {
			cursor = e.ID
			if !filter.match(e) {
				continue
			}
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.ID, e.Type, e.Data)
		}
		if lostFrom != 0 || len(evs) > 0 {
			flusher.Flush()
		}
		select {
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case <-wake:
		}
	}
}

// eventTypes are the event names the stream can carry, for the docs and ?type=.
var eventTypes = []string{"block", "reorg", "tx", "audit_failed", "paid", "gap"}

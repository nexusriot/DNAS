package api

import (
	"bytes"
	"crypto/sha256"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"
)

// Idempotency keys on the spending endpoints.
//
// A client that POSTs /send and loses the connection before the answer arrives
// cannot tell "the node never got it" from "the node sent the coin and the reply
// was lost". Retrying blind can pay twice — /send picks a fresh nonce each time,
// so the second request is a second, perfectly valid payment.
//
// With an Idempotency-Key header the first answer is remembered (for idemTTL,
// at most idemMaxEntries of them) and a retry with the same key gets that
// answer back, byte for byte, instead of a second payment. Reusing a key with a
// DIFFERENT body is a client bug and is refused with 422 rather than silently
// answered with the first request's result. A retry that arrives while the
// first is still being processed gets 409.

const (
	idemTTL        = 24 * time.Hour
	idemMaxEntries = 4096
	maxIdemKeyLen  = 255
)

type idemEntry struct {
	bodyHash [32]byte
	done     bool
	status   int
	header   http.Header
	body     []byte
	at       time.Time
}

type idemCache struct {
	mu      sync.Mutex
	ttl     time.Duration
	max     int
	entries map[string]*idemEntry
	order   []string // insertion order, for eviction
}

func newIdemCache(ttl time.Duration, max int) *idemCache {
	return &idemCache{ttl: ttl, max: max, entries: map[string]*idemEntry{}}
}

// evictLocked drops expired entries and, past the cap, the oldest ones.
func (c *idemCache) evictLocked(now time.Time) {
	keep := c.order[:0]
	for _, k := range c.order {
		e, ok := c.entries[k]
		if !ok {
			continue
		}
		if e.done && now.Sub(e.at) > c.ttl {
			delete(c.entries, k)
			continue
		}
		keep = append(keep, k)
	}
	c.order = keep
	for len(c.order) > c.max {
		delete(c.entries, c.order[0])
		c.order = c.order[1:]
	}
}

// idempotent wraps a POST handler with the replay cache. Without the header it
// is a pass-through.
func (s *Server) idempotent(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if key == "" || r.Method != http.MethodPost {
			h(w, r)
			return
		}
		if len(key) > maxIdemKeyLen {
			writeErr(w, http.StatusBadRequest, "Idempotency-Key is too long")
			return
		}
		// Read the body once (bounded by the largest body this endpoint takes) so
		// it can be both hashed and handed to the real handler.
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTxBody))
		if err != nil {
			writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		sum := sha256.Sum256(body)
		// The cache is scoped by endpoint and by the client's auth, so one client
		// cannot read another's answer by guessing its key.
		ck := r.URL.Path + "\x00" + r.Header.Get("Authorization") + "\x00" + key

		c := s.idem
		now := time.Now()
		c.mu.Lock()
		c.evictLocked(now)
		if e, ok := c.entries[ck]; ok {
			// Copy the answer out while the lock is held: the request that owns
			// this entry fills it in under the same lock, and reading the fields
			// after unlocking races with that write (a retry could see done with
			// the status still zero).
			sameBody, done, status, header, respBody := e.bodyHash == sum, e.done, e.status, e.header, e.body
			c.mu.Unlock()
			switch {
			case !sameBody:
				writeErr(w, http.StatusUnprocessableEntity,
					"this Idempotency-Key was already used with a different request body")
			case !done:
				writeErr(w, http.StatusConflict, "a request with this Idempotency-Key is still being processed")
			default:
				for k, v := range header {
					w.Header()[k] = v
				}
				w.Header().Set("Idempotent-Replayed", "true")
				w.WriteHeader(status)
				_, _ = w.Write(respBody)
			}
			return
		}
		e := &idemEntry{bodyHash: sum, at: now}
		c.entries[ck] = e
		c.order = append(c.order, ck)
		c.mu.Unlock()

		rec := httptest.NewRecorder()
		r.Body = io.NopCloser(bytes.NewReader(body))
		h(rec, r)

		c.mu.Lock()
		if rec.Code >= 500 {
			// A server error is not an answer worth pinning: the retry should run.
			delete(c.entries, ck)
		} else {
			e.done, e.status, e.header, e.body, e.at = true, rec.Code, rec.Header().Clone(), rec.Body.Bytes(), time.Now()
		}
		c.mu.Unlock()

		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	}
}

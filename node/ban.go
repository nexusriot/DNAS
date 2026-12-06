package node

import (
	"net"
	"sync"
	"time"
)

// Ban scoring: peers accumulate points for misbehaviour and are cut off once
// they reach the threshold. The key depends on when the misbehaviour is
// detectable: failed handshakes happen before a peer proves an identity, so they
// are keyed by remote IP (loopback exempt, see bannableIP; IPv6 by its /64, see
// banKeyForIP); protocol-level misbehaviour after authentication (bad headers,
// invalid blocks) is keyed by the peer's authenticated identity.
//
// Three properties keep the table honest about what it is for:
//
//   - Reaching the threshold DISCONNECTS (Node.misbehaving): a ban that only
//     logged left the peer connected and free to keep misbehaving.
//   - Scores below the threshold DECAY (one point per banDecayInterval), so an
//     honest peer that stalls once a day is not banned in its second week. A
//     ban itself lasts banDuration and then expires entirely.
//   - The table is BOUNDED (maxBanEntries, least-recently-touched evicted
//     first), and so is the file it persists to. An IPv6 attacker rotating
//     through its /64 used to add one entry per address; keying by /64 makes
//     that one entry, and the cap bounds whatever else gets through.
//
// Scores persist across a graceful restart (see persist.go).
const (
	banThreshold    = 100
	banHandshake    = 20 // failed secure/identity handshake (keyed by IP)
	banBadHeaders   = 34 // served an internally-invalid header chain (keyed by identity)
	banInvalidBlock = 20 // served a block that fails PoW/structure (keyed by identity)
	banStalling     = 10 // accepted a block request and never answered it (keyed by identity)

	// banDecayInterval is how long it takes one point of a below-threshold score
	// to decay away: 10 points an hour, so a stall (10) is forgiven in an hour
	// and a bad header batch (34) in under four.
	banDecayInterval = 6 * time.Minute
	// banDuration is how long a key stays banned once it reaches the threshold.
	banDuration = 24 * time.Hour
	// maxBanEntries bounds the table, and with it bans.json.
	maxBanEntries = 4096
)

type banEntry struct {
	score    int
	at       time.Time // last time the score was touched (decay is measured from here)
	bannedAt time.Time // zero unless the key is currently banned
}

type banbook struct {
	mu        sync.Mutex
	entries   map[string]*banEntry
	threshold int
	max       int
	now       func() time.Time // injectable, so decay tests need no sleeping

	// Counters, for metrics.
	bansIssued uint64 // keys that crossed the threshold
	evicted    uint64 // entries dropped by the size cap
}

func newBanbook(threshold int) *banbook {
	return &banbook{entries: map[string]*banEntry{}, threshold: threshold, max: maxBanEntries, now: time.Now}
}

// banKeyForIP is the ban-table key for an address-level offence. IPv4 is keyed
// by the address itself. IPv6 is keyed by its /64: a single host is routinely
// handed a whole /64, so a per-address key costs an attacker nothing to
// rotate out of and grows the table by one entry per address tried.
func banKeyForIP(ip string) string {
	p := net.ParseIP(ip)
	if p == nil || p.To4() != nil {
		return ip
	}
	return p.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// normalizeBanKey maps an operator-supplied key onto the table's keying: a
// raw IPv6 address becomes its /64. Anything else is returned unchanged.
func normalizeBanKey(key string) string {
	if net.ParseIP(key) != nil {
		return banKeyForIP(key)
	}
	return key
}

// refreshLocked applies decay and ban expiry to e as of now, reporting false
// when the entry has decayed to nothing and should be dropped. b.mu held.
func (b *banbook) refreshLocked(e *banEntry, now time.Time) bool {
	if !e.bannedAt.IsZero() {
		if now.Sub(e.bannedAt) < banDuration {
			return true
		}
		return false // the ban has run its course; the slate is clean
	}
	if el := now.Sub(e.at); el >= banDecayInterval {
		steps := int(el / banDecayInterval)
		e.score -= steps
		e.at = e.at.Add(time.Duration(steps) * banDecayInterval)
	}
	return e.score > 0
}

// getLocked returns key's live entry, or nil. b.mu held.
func (b *banbook) getLocked(key string, now time.Time) *banEntry {
	e := b.entries[key]
	if e == nil {
		return nil
	}
	if !b.refreshLocked(e, now) {
		delete(b.entries, key)
		return nil
	}
	return e
}

// evictLocked makes room for one more entry: the least recently touched key
// that is not banned goes first, then the oldest ban. b.mu held.
func (b *banbook) evictLocked() {
	var victim string
	var vAt time.Time
	victimBanned := true
	for k, e := range b.entries {
		banned := !e.bannedAt.IsZero()
		at := e.at
		if banned {
			at = e.bannedAt
		}
		better := victim == "" ||
			(victimBanned && !banned) ||
			(victimBanned == banned && at.Before(vAt))
		if better {
			victim, vAt, victimBanned = k, at, banned
		}
	}
	if victim != "" {
		delete(b.entries, victim)
		b.evicted++
	}
}

// add increases key's score and reports whether it is now banned.
func (b *banbook) add(key string, points int) bool {
	if key == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	e := b.getLocked(key, now)
	if e == nil {
		for len(b.entries) >= b.max {
			b.evictLocked()
		}
		e = &banEntry{at: now}
		b.entries[key] = e
	}
	if !e.bannedAt.IsZero() {
		return true
	}
	e.score += points
	e.at = now
	if e.score >= b.threshold {
		e.bannedAt = now
		b.bansIssued++
		return true
	}
	return false
}

// banned reports whether key has reached the ban threshold.
func (b *banbook) banned(key string) bool {
	if key == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.getLocked(key, b.now())
	return e != nil && !e.bannedAt.IsZero()
}

// scoreOf returns key's current score (for inspection/tests).
func (b *banbook) scoreOf(key string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.getLocked(key, b.now()); e != nil {
		return e.score
	}
	return 0
}

// snapshot returns a copy of the current (decayed) ban scores.
func (b *banbook) snapshot() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	out := make(map[string]int, len(b.entries))
	for k := range b.entries {
		if e := b.getLocked(k, now); e != nil {
			out[k] = e.score
		}
	}
	return out
}

// persistedBan is one entry as written to bans.json.
type persistedBan struct {
	Key      string    `json:"key"`
	Score    int       `json:"score"`
	At       time.Time `json:"at"`
	BannedAt time.Time `json:"banned_at,omitempty"`
}

// persist returns the table in its on-disk form. It is bounded by the same cap
// as the table, so the file cannot grow past it either.
func (b *banbook) persist() []persistedBan {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	out := make([]persistedBan, 0, len(b.entries))
	for k := range b.entries {
		if e := b.getLocked(k, now); e != nil {
			out = append(out, persistedBan{Key: k, Score: e.score, At: e.at, BannedAt: e.bannedAt})
		}
	}
	return out
}

// restorePersisted loads entries written by persist. Decay and expiry are
// applied against the saved timestamps, so a ban does not outlive its term by
// the length of the downtime.
func (b *banbook) restorePersisted(entries []persistedBan) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for _, pb := range entries {
		if pb.Key == "" || pb.Score <= 0 {
			continue
		}
		at := pb.At
		if at.IsZero() || at.After(now) {
			at = now
		}
		bannedAt := pb.BannedAt
		if bannedAt.After(now) {
			bannedAt = now
		}
		e := &banEntry{score: pb.Score, at: at, bannedAt: bannedAt}
		if !b.refreshLocked(e, now) {
			continue
		}
		for len(b.entries) >= b.max {
			b.evictLocked()
		}
		b.entries[pb.Key] = e
	}
}

// clear drops a key's score entirely, reporting whether there was one. Used by
// an operator overriding the scoring (see Node.Unban); the score is not merely
// lowered below the threshold, because a key left at threshold-1 would be
// re-banned by the next single infraction.
func (b *banbook) clear(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.getLocked(key, b.now()) == nil {
		return false
	}
	delete(b.entries, key)
	return true
}

// restore merges legacy (pre-decay) ban scores back in: the old bans.json was a
// bare key -> score map with no timestamps, so the scores start decaying now
// and a key at or over the threshold starts a fresh ban term.
func (b *banbook) restore(scores map[string]int) {
	now := b.now()
	entries := make([]persistedBan, 0, len(scores))
	for k, v := range scores {
		pb := persistedBan{Key: k, Score: v, At: now}
		if v >= b.threshold {
			pb.BannedAt = now
		}
		entries = append(entries, pb)
	}
	b.restorePersisted(entries)
}

// BanStats summarizes the ban table for metrics.
type BanStats struct {
	Entries int    `json:"entries"` // scored keys currently held
	Banned  int    `json:"banned"`  // of which over the threshold
	Issued  uint64 `json:"issued"`  // keys that crossed the threshold since start
	Evicted uint64 `json:"evicted"` // entries dropped by the table's size cap
	Max     int    `json:"max"`     // the cap
}

func (b *banbook) stats() BanStats {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	st := BanStats{Issued: b.bansIssued, Evicted: b.evicted, Max: b.max}
	for k := range b.entries {
		e := b.getLocked(k, now)
		if e == nil {
			continue
		}
		st.Entries++
		if !e.bannedAt.IsZero() {
			st.Banned++
		}
	}
	return st
}

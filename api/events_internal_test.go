package api

import "testing"

func TestEventHubReplayAndGap(t *testing.T) {
	h := newEventHub(4)
	for i := 0; i < 3; i++ {
		h.publish("block", map[string]int{"n": i})
	}
	evs, lostFrom, _, _ := h.since(1)
	if lostFrom != 0 || len(evs) != 2 || evs[0].ID != 2 || evs[1].ID != 3 {
		t.Fatalf("since(1) = %+v lost=%d, want ids 2,3 and no gap", evs, lostFrom)
	}
	// Overflow the ring: ids 1..3 fall out once 7 have been published.
	for i := 0; i < 4; i++ {
		h.publish("tx", nil, "dnasaddr")
	}
	evs, lostFrom, lostTo, _ := h.since(1)
	if lostFrom != 2 || lostTo != 3 {
		t.Fatalf("gap = %d..%d, want 2..3", lostFrom, lostTo)
	}
	if len(evs) != 4 || evs[0].ID != 4 || evs[3].ID != 7 {
		t.Fatalf("after the gap got %+v, want ids 4..7", evs)
	}
	if evs, lost, _, _ := h.since(7); len(evs) != 0 || lost != 0 {
		t.Fatalf("an up-to-date reader got %d events, gap %d", len(evs), lost)
	}
	// Ids are monotonic.
	if id := h.publish("block", nil); id != 8 {
		t.Fatalf("next id = %d, want 8", id)
	}
}

func TestEventFilter(t *testing.T) {
	f := eventFilter{types: map[string]bool{"tx": true}}
	if f.match(streamEvent{Type: "block"}) || !f.match(streamEvent{Type: "tx"}) {
		t.Fatal("type filter")
	}
	f = eventFilter{addrs: map[string]bool{"a": true}}
	if f.match(streamEvent{Type: "tx", Addrs: []string{"b"}}) || !f.match(streamEvent{Type: "tx", Addrs: []string{"b", "a"}}) {
		t.Fatal("address filter")
	}
}

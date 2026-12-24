package node

import (
	"testing"
	"time"
)

func TestAcceptablePeerAddrScopes(t *testing.T) {
	cases := []struct {
		addr, from string
		want       bool
	}{
		{"203.0.113.7:3000", "198.51.100.1", true},    // public from public
		{"127.0.0.1:3000", "198.51.100.1", false},     // loopback from the internet
		{"[::1]:3000", "198.51.100.1", false},         // v6 loopback from the internet
		{"10.0.0.5:3000", "198.51.100.1", false},      // RFC 1918 from the internet
		{"192.168.1.9:3000", "198.51.100.1", false},   // RFC 1918 from the internet
		{"169.254.169.254:80", "198.51.100.1", false}, // link-local (cloud metadata)
		{"[fd00::1]:3000", "198.51.100.1", false},     // ULA from the internet
		{"0.0.0.0:3000", "127.0.0.1", false},          // unspecified, never
		{"224.0.0.1:3000", "127.0.0.1", false},        // multicast, never
		{"203.0.113.7:0", "127.0.0.1", false},         // port 0, never
		{"not-an-addr", "127.0.0.1", false},           // no port
		{"10.0.0.5:3000", "10.0.0.9", true},           // a LAN peer may name LAN addresses
		{"127.0.0.1:3000", "10.0.0.9", false},         // ...but not our loopback
		{"127.0.0.1:3000", "127.0.0.1", true},         // local test networks keep working
		{"203.0.113.7:3000", "127.0.0.1", true},       // a local peer may name public addresses
		// A name cannot be held to the scope rule without resolving it, so a
		// peer on the internet may not gossip one at all; a peer on a private
		// network still may (a compose-file testnet finds itself by name).
		{"seed.example.org:3000", "198.51.100.1", false},
		{"localhost:6379", "198.51.100.1", false},
		{"node2:3000", "10.0.0.9", true},
		{"localhost:6379", "10.0.0.9", false},
		{"db.localhost:6379", "10.0.0.9", false},
		{"localhost:3000", "127.0.0.1", true},
		{"127.0.0.1:3000", "", false}, // unknown source is held to the public rule
	}
	for _, c := range cases {
		if got := acceptablePeerAddr(c.addr, c.from); got != c.want {
			t.Errorf("acceptablePeerAddr(%q from %q) = %v, want %v", c.addr, c.from, got, c.want)
		}
	}
}

// A peer on the internet must not be able to make this node record (and so
// later dial) its own loopback or private-network services, by hello or by
// either form of gossip.
func TestPublicPeerCannotPlantLocalAddresses(t *testing.T) {
	n, _, _ := testNode(t)
	p, _ := v3Peer(t, CapServesBlocks)
	p.ip = "198.51.100.1"
	n.handleMessage(p, Message{Type: MsgHello, Addr: "127.0.0.1:6379"})
	n.onPeers(p, Message{Type: MsgPeers,
		Peers: []string{"10.0.0.5:22", "203.0.113.7:3000"},
		Addrs: []PeerAddr{
			{Addr: "169.254.169.254:80", Time: time.Now().Unix(), Caps: []string{CapServesBlocks}},
			{Addr: "203.0.113.8:3000", Time: time.Now().Unix(), Caps: []string{CapServesBlocks}},
		}})
	got := map[string]bool{}
	for _, e := range n.addrs.Snapshot() {
		got[e.Addr] = true
	}
	for _, bad := range []string{"127.0.0.1:6379", "10.0.0.5:22", "169.254.169.254:80"} {
		if got[bad] {
			t.Errorf("a public peer planted %s", bad)
		}
	}
	for _, good := range []string{"203.0.113.7:3000", "203.0.113.8:3000"} {
		if !got[good] {
			t.Errorf("public address %s from a public peer was dropped", good)
		}
	}
}

package node

import (
	"context"
	"fmt"
	"net"
	"testing"

	"github.com/nexusriot/DNAS/core"
)

// withNetworkSeeds installs built-in seeds on the network in force for one test.
func withNetworkSeeds(t *testing.T, seeds, dnsSeeds []string) {
	t.Helper()
	name := core.NetworkName()
	prev := core.Network()
	if err := core.SetNetworkSeeds(name, seeds, dnsSeeds); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.SetNetworkSeeds(name, prev.Seeds, prev.DNSSeeds) })
}

// A node with no -peers and no -dnsseeds falls back on the network's static
// seeds, which arrive as ordinary `new` addresses.
func TestNetworkStaticSeedsBootstrap(t *testing.T) {
	withNetworkSeeds(t, []string{"203.0.113.5:4000", "seed.example"}, nil)
	n := &Node{cfg: Config{ListenAddr: ":3000"}, addrs: newAddrman()}
	if added := n.bootstrapFromStaticSeeds(); added != 2 {
		t.Fatalf("added %d static seeds, want 2", added)
	}
	known := map[string]bool{}
	for _, a := range n.addrs.Known() {
		known[a] = true
	}
	if !known["203.0.113.5:4000"] || !known["seed.example:3000"] {
		t.Fatalf("static seeds not in the addrman as expected: %v", n.addrs.Known())
	}
	if _, tried := n.addrs.Size(); tried != 0 {
		t.Fatal("a seed went in as `tried`: seeds get no special standing")
	}
}

// An operator who chose their own entry points is never sent to the network's
// built-in seeds behind their back.
func TestNetworkSeedsIgnoredWhenOperatorConfiguredPeers(t *testing.T) {
	withNetworkSeeds(t, []string{"203.0.113.5:4000"}, []string{"dns.example"})
	for _, cfg := range []Config{
		{ListenAddr: ":3000", Peers: []string{"10.1.1.1:3000"}},
		{ListenAddr: ":3000", DNSSeeds: []string{"own.example"}},
	} {
		n := &Node{cfg: cfg, addrs: newAddrman()}
		if added := n.bootstrapFromStaticSeeds(); added != 0 {
			t.Errorf("cfg %+v: network static seeds used despite operator configuration", cfg)
		}
		for _, s := range n.dnsSeeds() {
			if s == "dns.example" {
				t.Errorf("cfg %+v: network DNS seed used despite operator configuration", cfg)
			}
		}
	}
}

// -seeds overrides the built-in list, and works alongside -peers.
func TestSeedsFlagOverridesNetworkSeeds(t *testing.T) {
	withNetworkSeeds(t, []string{"203.0.113.5:4000"}, nil)
	n := &Node{cfg: Config{ListenAddr: ":3000", Peers: []string{"10.1.1.1:3000"},
		Seeds: []string{"198.51.100.9:5000"}}, addrs: newAddrman()}
	if added := n.bootstrapFromStaticSeeds(); added != 1 {
		t.Fatalf("added %d, want the one -seeds entry", added)
	}
	if got := n.addrs.Known(); len(got) != 1 || got[0] != "198.51.100.9:5000" {
		t.Fatalf("known = %v, want only the -seeds entry", got)
	}
}

// Like DNS seeds, static seeds are only consulted while the node is short.
func TestStaticSeedsSkippedWhenAddressesAreKnown(t *testing.T) {
	n := &Node{cfg: Config{ListenAddr: ":3000", Seeds: []string{"203.0.113.5:4000"}}, addrs: newAddrman()}
	for i := 0; i < dnsSeedThreshold; i++ {
		n.addrs.Add(fmt.Sprintf("10.%d.0.1:3000", i), "gossip")
	}
	if added := n.bootstrapFromStaticSeeds(); added != 0 {
		t.Fatalf("added %d static seeds despite knowing enough addresses", added)
	}
}

// The network's DNS seeds are resolved like the operator's.
func TestNetworkDNSSeedsUsedByDefault(t *testing.T) {
	withNetworkSeeds(t, nil, []string{"dns.example"})
	n := &Node{cfg: Config{ListenAddr: ":3000"}, addrs: newAddrman()}
	n.resolveSeed = func(_ context.Context, host string) ([]net.IP, error) {
		if host != "dns.example" {
			return nil, fmt.Errorf("unexpected %q", host)
		}
		return []net.IP{net.ParseIP("192.0.2.44")}, nil
	}
	if added := n.bootstrapFromDNSSeeds(); added != 1 {
		t.Fatalf("added %d from the network's DNS seed, want 1", added)
	}
}

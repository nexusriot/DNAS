package node

import (
	"net"
	"strconv"
	"time"
)

// NAT traversal and Tor hidden-service advertisement.
//
// A node behind NAT can listen, but nobody on the internet can dial the
// address it hears on. -upnp and -natpmp ask the gateway to forward the P2P
// port and, if the operator did not set -advertise, publish the mapped
// public address. A node that also (or instead) runs a Tor hidden service
// points -onion at Tor's hostname file; the onion address is gossiped
// alongside the clearnet one so peers with a SOCKS proxy can dial it.
//
// Mapping is best-effort: a gateway that refuses is logged and the node
// continues, because a node that can still dial out is useful even when it
// cannot be dialed.

const natRenewEvery = 30 * time.Minute
const natTimeout = 3 * time.Second

type natState struct {
	gateway    net.IP
	internal   uint16
	upnp       *upnpMapping
	natpmp     bool
	mappedPort uint16
}

func (n *Node) setupReachability() {
	n.applyOnion()
	n.applyNAT()
}

func (n *Node) applyOnion() {
	if n.cfg.OnionFile == "" {
		return
	}
	port := listenPort(n.cfg.ListenAddr)
	addr, err := ReadOnionHostname(n.cfg.OnionFile, port)
	if err != nil {
		Warnf("hidden service hostname not loaded", "err", err)
		return
	}
	n.cfg.OnionAddr = addr
	n.book.noteSelf(addr)
	Infof("hidden service", "advertise", addr,
		"note", "peers reach this via Tor; bind -listen to loopback if the clearnet port should stay closed")
	// A node listening only on loopback has no clearnet address worth
	// advertising; the onion is then the address peers should use.
	if n.advertiseDefaulted && listenIsLoopback(n.cfg.ListenAddr) {
		n.cfg.AdvertiseAddr = addr
		n.book.setSelf(addr)
	}
}

// advertisedAddrs is every address this node asks peers to dial: the primary
// advertise address, and the hidden-service address when one is configured
// and is not already the primary.
func (n *Node) advertisedAddrs() []string {
	var out []string
	if n.cfg.AdvertiseAddr != "" {
		out = append(out, n.cfg.AdvertiseAddr)
	}
	if n.cfg.OnionAddr != "" && n.cfg.OnionAddr != n.cfg.AdvertiseAddr {
		out = append(out, n.cfg.OnionAddr)
	}
	return out
}

func (n *Node) isAdvertised(addr string) bool {
	return addr != "" && (addr == n.cfg.AdvertiseAddr || addr == n.cfg.OnionAddr)
}

func listenIsLoopback(listen string) bool {
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return false
	}
	if host == "" {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (n *Node) applyNAT() {
	if !n.cfg.UPnP && !n.cfg.NATPMP {
		return
	}
	portStr := listenPort(n.cfg.ListenAddr)
	port64, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || port64 == 0 {
		Warnf("NAT traversal skipped", "reason", "listen address has no port", "listen", n.cfg.ListenAddr)
		return
	}
	port := uint16(port64)
	n.nat.internal = port

	tryAdvertise := func(ip string, mapped uint16) {
		if ip == "" || mapped == 0 {
			return
		}
		pub := net.JoinHostPort(ip, strconv.Itoa(int(mapped)))
		Infof("NAT mapped", "external", pub)
		if n.advertiseDefaulted {
			n.cfg.AdvertiseAddr = pub
			n.book.setSelf(pub)
			Infof("advertising the mapped address", "advertise", pub)
		}
	}

	if n.cfg.NATPMP {
		gw := defaultGatewayIPv4()
		if gw == nil {
			Warnf("NAT-PMP skipped", "reason", "no IPv4 default gateway")
		} else if ext, mapped, err := natpmpMap(gw, port, natTimeout); err != nil {
			Warnf("NAT-PMP failed", "err", err)
		} else {
			n.nat.gateway = gw
			n.nat.natpmp = true
			n.nat.mappedPort = mapped
			tryAdvertise(ext.String(), mapped)
		}
	}
	if n.cfg.UPnP && n.nat.mappedPort == 0 {
		m, err := upnpMap(portStr, natTimeout)
		if err != nil {
			Warnf("UPnP failed", "err", err)
		} else {
			n.nat.upnp = m
			mapped, _ := strconv.ParseUint(m.externalPort, 10, 16)
			n.nat.mappedPort = uint16(mapped)
			tryAdvertise(m.externalIP, n.nat.mappedPort)
		}
	}
	if n.nat.mappedPort != 0 {
		go n.natRenewLoop()
	}
}

func (n *Node) natRenewLoop() {
	t := time.NewTicker(natRenewEvery)
	defer t.Stop()
	for {
		select {
		case <-n.quit:
			return
		case <-t.C:
			n.renewNAT()
		}
	}
}

func (n *Node) renewNAT() {
	if n.nat.natpmp && n.nat.gateway != nil {
		if _, _, err := natpmpMap(n.nat.gateway, n.nat.internal, natTimeout); err != nil {
			Warnf("NAT-PMP renew failed", "err", err)
		}
	}
	if n.nat.upnp != nil {
		lan := localIPv4()
		if lan != "" {
			if err := n.nat.upnp.client.addMapping(lan, n.nat.upnp.internalPort, n.nat.upnp.externalPort); err != nil {
				Warnf("UPnP renew failed", "err", err)
			}
		}
	}
}

func (n *Node) teardownNAT() {
	if n.nat.natpmp && n.nat.gateway != nil {
		if err := natpmpUnmap(n.nat.gateway, n.nat.internal, natTimeout); err != nil {
			Debugf("NAT-PMP unmap", "err", err)
		}
	}
	if n.nat.upnp != nil {
		if err := n.nat.upnp.client.deleteMapping(n.nat.upnp.externalPort); err != nil {
			Debugf("UPnP unmap", "err", err)
		}
	}
}

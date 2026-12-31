package node

import (
	"fmt"
	"net"
	"sync"
	"time"
)

// Process-wide dial policy, used by the light client (which is not a Node) and
// as the default for a node's outbound connections.
//
// Onion destinations ALWAYS go through the proxy: they cannot be reached any
// other way. Clearnet destinations go through the proxy only when ProxyAll is
// set, so an operator can keep ordinary peers on the ordinary internet while
// still reaching hidden services.

var (
	dialPolicyMu sync.RWMutex
	dialProxy    *Proxy
	dialProxyAll bool
)

// SetDialProxy installs the process-wide SOCKS5 proxy. raw is a socks5:// URL
// (see ParseProxy); empty clears it. proxyAll sends every outbound dial through
// the proxy, not only .onion destinations.
func SetDialProxy(raw string, proxyAll bool) error {
	p, err := ParseProxy(raw)
	if err != nil {
		return err
	}
	dialPolicyMu.Lock()
	dialProxy, dialProxyAll = p, proxyAll && p != nil
	dialPolicyMu.Unlock()
	return nil
}

func currentDialPolicy() (*Proxy, bool) {
	dialPolicyMu.RLock()
	defer dialPolicyMu.RUnlock()
	return dialProxy, dialProxyAll
}

// DialTimeout opens a TCP connection to addr, honouring the process-wide proxy
// policy. It is what the light client and a node's default dialer use.
func DialTimeout(addr string, timeout time.Duration) (net.Conn, error) {
	return dialWithPolicy(addr, timeout, nil, false)
}

func dialWithPolicy(addr string, timeout time.Duration, nodeProxy *Proxy, nodeProxyAll bool) (net.Conn, error) {
	proxy, proxyAll := currentDialPolicy()
	if nodeProxy != nil {
		proxy, proxyAll = nodeProxy, nodeProxyAll
	}
	hostport := addr
	if h, _, err := ParsePeerAddr(addr); err == nil {
		hostport = h
	}
	needProxy := IsOnionAddr(hostport) || (proxyAll && proxy != nil)
	if IsOnionAddr(hostport) && proxy == nil {
		return nil, fmt.Errorf("dial %s: a .onion address needs -proxy socks5://127.0.0.1:9050 (Tor's SocksPort)", hostport)
	}
	if needProxy {
		return proxy.Dial(hostport, timeout)
	}
	return net.DialTimeout("tcp", hostport, timeout)
}

// defaultDial is the node's outbound dialer.
func (n *Node) defaultDial(addr string) (net.Conn, error) {
	return dialWithPolicy(addr, dialTimeout, n.proxy, n.cfg.ProxyAll)
}

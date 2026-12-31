package node

import (
	"fmt"
	"net"
	"os"
	"strings"
)

// Tor hidden-service addresses.
//
// A v3 onion hostname is 56 base32 characters plus ".onion". It does not
// resolve on the public DNS, cannot be reached without a Tor SOCKS proxy, and
// — unlike a gossiped DNS name — cannot be pointed at this node's loopback or
// LAN. That last property is why a public peer is allowed to advertise one:
// the SSRF rule that refuses names from the internet does not apply.

const onionV3Len = 56
const onionV2Len = 16

// IsOnionHost reports whether host is a Tor hidden-service name.
func IsOnionHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if !strings.HasSuffix(host, ".onion") {
		return false
	}
	name := strings.TrimSuffix(host, ".onion")
	if i := strings.LastIndex(name, "."); i >= 0 {
		// A subdomain of a hidden service is not itself an onion address we
		// will dial: Tor's SOCKS treats only the hostname.
		return false
	}
	switch len(name) {
	case onionV2Len, onionV3Len:
	default:
		return false
	}
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < '2' || c > '7') {
			return false
		}
	}
	return true
}

// IsOnionAddr reports whether addr is host:port with an onion host.
func IsOnionAddr(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || port == "0" {
		return false
	}
	return IsOnionHost(host)
}

// ReadOnionHostname reads a Tor HiddenServiceDir/hostname file and returns
// host:port. The file is a single line, the hostname, optionally with a
// trailing newline. port is the virtual port peers should dial, which is
// usually the node's P2P listen port.
func ReadOnionHostname(path, port string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("onion hostname %s: %w", path, err)
	}
	host := strings.TrimSpace(string(data))
	if i := strings.IndexByte(host, '\n'); i >= 0 {
		host = strings.TrimSpace(host[:i])
	}
	if !IsOnionHost(host) {
		return "", fmt.Errorf("onion hostname %s: %q is not a hidden-service name", path, host)
	}
	if port == "" || port == "0" {
		return "", fmt.Errorf("onion hostname %s: no listen port to advertise", path)
	}
	return net.JoinHostPort(strings.ToLower(host), port), nil
}

// listenPort extracts the port from a listen address, defaulting a missing
// host (":3000") the way net.Listen does.
func listenPort(listen string) string {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return ""
	}
	return port
}

package node

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SOCKS5 outbound dials (RFC 1928, optional username/password RFC 1929).
//
// A node that wants to reach a Tor hidden service cannot resolve .onion on the
// public DNS, and a node that wants its own traffic to leave through Tor must
// not open a TCP connection to the destination itself. Both go through a local
// SOCKS5 proxy — typically Tor's SocksPort at 127.0.0.1:9050.
//
// The destination is sent as a DOMAIN NAME (ATYP 0x03), never resolved here:
// resolving .onion locally is impossible, and resolving a clearnet name locally
// would leak the lookup the proxy is there to hide.

// Proxy is a parsed SOCKS5 proxy URL.
type Proxy struct {
	Host     string // host:port of the proxy
	Username string
	Password string
}

// ParseProxy parses socks5://[user:pass@]host:port. An empty string is no proxy.
func ParseProxy(raw string) (*Proxy, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("proxy %q: %w", raw, err)
	}
	if u.Scheme != "socks5" && u.Scheme != "socks5h" {
		return nil, fmt.Errorf("proxy %q: scheme must be socks5://", raw)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("proxy %q: missing host:port", raw)
	}
	if _, _, err := net.SplitHostPort(u.Host); err != nil {
		return nil, fmt.Errorf("proxy %q: %w", raw, err)
	}
	p := &Proxy{Host: u.Host}
	if u.User != nil {
		p.Username = u.User.Username()
		p.Password, _ = u.User.Password()
		if len(p.Username) > 255 || len(p.Password) > 255 {
			return nil, fmt.Errorf("proxy %q: username and password must be at most 255 bytes", raw)
		}
	}
	return p, nil
}

// Dial opens a TCP connection to dest through the proxy, bounded by timeout.
// dest is host:port; host may be a name (including .onion) or an IP literal.
func (p *Proxy) Dial(dest string, timeout time.Duration) (net.Conn, error) {
	if p == nil {
		return net.DialTimeout("tcp", dest, timeout)
	}
	host, portStr, err := net.SplitHostPort(dest)
	if err != nil {
		return nil, fmt.Errorf("dial %s: %w", dest, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return nil, fmt.Errorf("dial %s: bad port", dest)
	}
	if len(host) == 0 || len(host) > 255 {
		return nil, fmt.Errorf("dial %s: host name length %d is not 1..255", dest, len(host))
	}

	conn, err := net.DialTimeout("tcp", p.Host, timeout)
	if err != nil {
		return nil, fmt.Errorf("proxy %s: %w", p.Host, err)
	}
	_ = conn.SetDeadline(time.Now().Add(timeout))
	if err := p.handshake(conn, host, uint16(port)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func (p *Proxy) handshake(conn net.Conn, host string, port uint16) error {
	// Greeting: version 5, methods. Offer no-auth, and user/pass when we have
	// credentials. A Tor SocksPort typically accepts no-auth.
	methods := []byte{0x00}
	if p.Username != "" {
		methods = append(methods, 0x02)
	}
	greet := append([]byte{0x05, byte(len(methods))}, methods...)
	if _, err := conn.Write(greet); err != nil {
		return fmt.Errorf("proxy %s: greet: %w", p.Host, err)
	}
	var chosen [2]byte
	if _, err := io.ReadFull(conn, chosen[:]); err != nil {
		return fmt.Errorf("proxy %s: greet reply: %w", p.Host, err)
	}
	if chosen[0] != 0x05 {
		return fmt.Errorf("proxy %s: not SOCKS5 (version %d)", p.Host, chosen[0])
	}
	switch chosen[1] {
	case 0x00:
		// no authentication
	case 0x02:
		if err := p.userPass(conn); err != nil {
			return err
		}
	case 0xff:
		return fmt.Errorf("proxy %s: no acceptable authentication method", p.Host)
	default:
		return fmt.Errorf("proxy %s: unsupported authentication method %d", p.Host, chosen[1])
	}

	// CONNECT, ATYP=domain.
	req := make([]byte, 0, 7+len(host))
	req = append(req, 0x05, 0x01, 0x00, 0x03, byte(len(host)))
	req = append(req, host...)
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], port)
	req = append(req, pb[:]...)
	if _, err := conn.Write(req); err != nil {
		return fmt.Errorf("proxy %s: connect: %w", p.Host, err)
	}

	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return fmt.Errorf("proxy %s: connect reply: %w", p.Host, err)
	}
	if hdr[0] != 0x05 {
		return fmt.Errorf("proxy %s: connect reply is not SOCKS5", p.Host)
	}
	if hdr[1] != 0x00 {
		return fmt.Errorf("proxy %s: connect refused (%s)", p.Host, socks5Status(hdr[1]))
	}
	if err := discardSocksBind(conn, hdr[3]); err != nil {
		return fmt.Errorf("proxy %s: connect bind address: %w", p.Host, err)
	}
	return nil
}

func (p *Proxy) userPass(conn net.Conn) error {
	buf := make([]byte, 0, 3+len(p.Username)+len(p.Password))
	buf = append(buf, 0x01, byte(len(p.Username)))
	buf = append(buf, p.Username...)
	buf = append(buf, byte(len(p.Password)))
	buf = append(buf, p.Password...)
	if _, err := conn.Write(buf); err != nil {
		return fmt.Errorf("proxy %s: auth: %w", p.Host, err)
	}
	var reply [2]byte
	if _, err := io.ReadFull(conn, reply[:]); err != nil {
		return fmt.Errorf("proxy %s: auth reply: %w", p.Host, err)
	}
	if reply[1] != 0x00 {
		return fmt.Errorf("proxy %s: authentication failed", p.Host)
	}
	return nil
}

func discardSocksBind(conn net.Conn, atyp byte) error {
	var n int
	switch atyp {
	case 0x01:
		n = 4 + 2
	case 0x04:
		n = 16 + 2
	case 0x03:
		var l [1]byte
		if _, err := io.ReadFull(conn, l[:]); err != nil {
			return err
		}
		n = int(l[0]) + 2
	default:
		return fmt.Errorf("unknown address type %d", atyp)
	}
	_, err := io.CopyN(io.Discard, conn, int64(n))
	return err
}

func socks5Status(code byte) string {
	switch code {
	case 0x01:
		return "general failure"
	case 0x02:
		return "connection not allowed"
	case 0x03:
		return "network unreachable"
	case 0x04:
		return "host unreachable"
	case 0x05:
		return "connection refused"
	case 0x06:
		return "TTL expired"
	case 0x07:
		return "command not supported"
	case 0x08:
		return "address type not supported"
	default:
		return fmt.Sprintf("status %d", code)
	}
}

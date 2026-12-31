package node

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

// NAT-PMP (RFC 6886): ask the default gateway to map a TCP port and to report
// the external address. Smaller than UPnP and common on Apple and many home
// routers; UPnP is tried as well because many others speak only that.

const (
	natpmpPort     = 5351
	natpmpLifetime = 3600 // seconds
)

// natpmpMap asks gateway to map internalPort and returns the external IP and
// mapped external port.
func natpmpMap(gateway net.IP, internalPort uint16, timeout time.Duration) (extIP net.IP, extPort uint16, err error) {
	if gateway == nil || gateway.To4() == nil {
		return nil, 0, fmt.Errorf("NAT-PMP needs an IPv4 gateway")
	}
	conn, err := net.DialTimeout("udp", net.JoinHostPort(gateway.String(), fmt.Sprintf("%d", natpmpPort)), timeout)
	if err != nil {
		return nil, 0, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	extIP, err = natpmpExternal(conn)
	if err != nil {
		return nil, 0, err
	}
	extPort, err = natpmpMapTCP(conn, internalPort, internalPort, natpmpLifetime)
	if err != nil {
		return nil, 0, err
	}
	return extIP, extPort, nil
}

func natpmpUnmap(gateway net.IP, internalPort uint16, timeout time.Duration) error {
	if gateway == nil || gateway.To4() == nil {
		return nil
	}
	conn, err := net.DialTimeout("udp", net.JoinHostPort(gateway.String(), fmt.Sprintf("%d", natpmpPort)), timeout)
	if err != nil {
		return err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	_, err = natpmpMapTCP(conn, internalPort, 0, 0) // lifetime 0 deletes
	return err
}

func natpmpExternal(conn net.Conn) (net.IP, error) {
	if _, err := conn.Write([]byte{0, 0}); err != nil { // version 0, opcode 0
		return nil, err
	}
	var buf [12]byte
	n, err := conn.Read(buf[:])
	if err != nil {
		return nil, err
	}
	if n < 12 || buf[0] != 0 || buf[1] != 128 {
		return nil, fmt.Errorf("NAT-PMP external-address reply malformed")
	}
	if code := binary.BigEndian.Uint16(buf[2:4]); code != 0 {
		return nil, fmt.Errorf("NAT-PMP external-address refused (%d)", code)
	}
	return net.IPv4(buf[8], buf[9], buf[10], buf[11]), nil
}

func natpmpMapTCP(conn net.Conn, internal, external uint16, lifetime uint32) (uint16, error) {
	var req [12]byte
	req[1] = 2 // map TCP
	binary.BigEndian.PutUint16(req[4:6], internal)
	binary.BigEndian.PutUint16(req[6:8], external)
	binary.BigEndian.PutUint32(req[8:12], lifetime)
	if _, err := conn.Write(req[:]); err != nil {
		return 0, err
	}
	var buf [16]byte
	n, err := conn.Read(buf[:])
	if err != nil {
		return 0, err
	}
	if n < 16 || buf[0] != 0 || buf[1] != 130 {
		return 0, fmt.Errorf("NAT-PMP map reply malformed")
	}
	if code := binary.BigEndian.Uint16(buf[2:4]); code != 0 {
		return 0, fmt.Errorf("NAT-PMP map refused (%d)", code)
	}
	return binary.BigEndian.Uint16(buf[10:12]), nil
}

// defaultGatewayIPv4 reads the IPv4 default gateway from the Linux routing
// table. Empty if none is found — NAT-PMP then cannot run, and UPnP's SSDP
// discovery is the remaining path.
func defaultGatewayIPv4() net.IP {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return nil
	}
	for i, line := range strings.Split(string(data), "\n") {
		if i == 0 || strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if fields[1] != "00000000" {
			continue
		}
		var g uint32
		if _, err := fmt.Sscanf(fields[2], "%X", &g); err != nil {
			continue
		}
		return net.IPv4(byte(g), byte(g>>8), byte(g>>16), byte(g>>24))
	}
	return nil
}

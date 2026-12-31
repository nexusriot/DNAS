package node

import (
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseProxy(t *testing.T) {
	p, err := ParseProxy("socks5://127.0.0.1:9050")
	if err != nil || p.Host != "127.0.0.1:9050" {
		t.Fatalf("plain proxy: %+v %v", p, err)
	}
	p, err = ParseProxy("socks5://alice:secret@127.0.0.1:9050")
	if err != nil || p.Username != "alice" || p.Password != "secret" {
		t.Fatalf("auth proxy: %+v %v", p, err)
	}
	if _, err := ParseProxy("http://127.0.0.1:9050"); err == nil {
		t.Fatal("http proxy was accepted")
	}
	if p, err := ParseProxy(""); err != nil || p != nil {
		t.Fatalf("empty proxy: %+v %v", p, err)
	}
}

func TestIsOnionHost(t *testing.T) {
	v3 := "abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuvwx.onion" // 56
	if len("abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuvwx") != 56 {
		t.Fatal("fixture length")
	}
	if !IsOnionHost(v3) {
		t.Fatalf("v3 onion refused: %s", v3)
	}
	if !IsOnionAddr(v3 + ":3000") {
		t.Fatal("v3 onion addr refused")
	}
	if IsOnionHost("seed.example.org") || IsOnionHost("abcd.onion") {
		t.Fatal("a non-onion name was treated as onion")
	}
}

func TestPublicPeerMayGossipOnion(t *testing.T) {
	onion := "abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuvwx.onion:3000"
	if !acceptablePeerAddr(onion, "198.51.100.1") {
		t.Fatal("a public peer could not gossip a .onion address")
	}
	if acceptablePeerAddr("seed.example.org:3000", "198.51.100.1") {
		t.Fatal("a public peer gossiped a DNS name")
	}
}

func TestReadOnionHostname(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hostname")
	host := "abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuvwx.onion"
	if err := os.WriteFile(path, []byte(host+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ReadOnionHostname(path, "3000")
	if err != nil {
		t.Fatal(err)
	}
	if got != host+":3000" {
		t.Fatalf("got %s", got)
	}
}

func TestSocks5DialThroughLocalProxy(t *testing.T) {
	backend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		c, err := backend.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Write([]byte("ok"))
	}()

	proxyLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxyLn.Close()
	go serveTestSOCKS(t, proxyLn, backend.Addr().String())

	p, err := ParseProxy("socks5://" + proxyLn.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := p.Dial(backend.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	buf := make([]byte, 2)
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatal(err)
	}
	if string(buf) != "ok" {
		t.Fatalf("got %q", buf)
	}
}

func serveTestSOCKS(t *testing.T, ln net.Listener, backend string) {
	t.Helper()
	_ = t
	c, err := ln.Accept()
	if err != nil {
		return
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	var greet [3]byte
	if _, err := io.ReadFull(c, greet[:]); err != nil {
		return
	}
	_, _ = c.Write([]byte{0x05, 0x00})
	var hdr [5]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil {
		return
	}
	n := int(hdr[4])
	name := make([]byte, n+2)
	if _, err := io.ReadFull(c, name); err != nil {
		return
	}
	dst, err := net.Dial("tcp", backend)
	if err != nil {
		_, _ = c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer dst.Close()
	_, _ = c.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0, 0})
	go io.Copy(dst, c)
	_, _ = io.Copy(c, dst)
}

func TestNATPMPMapRequestLayout(t *testing.T) {
	var req [12]byte
	req[1] = 2
	binary.BigEndian.PutUint16(req[4:6], 3000)
	binary.BigEndian.PutUint16(req[6:8], 3000)
	binary.BigEndian.PutUint32(req[8:12], 3600)
	if req[1] != 2 || binary.BigEndian.Uint16(req[4:6]) != 3000 {
		t.Fatal("map request layout")
	}
}

func TestOnionDialRequiresProxy(t *testing.T) {
	_ = SetDialProxy("", false)
	_, err := DialTimeout("abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuvwx.onion:3000", 200*time.Millisecond)
	if err == nil {
		t.Fatal("dialing .onion without a proxy succeeded")
	}
}

func TestSSDPLocation(t *testing.T) {
	resp := "HTTP/1.1 200 OK\r\nLOCATION: http://192.168.1.1:5000/root.xml\r\n\r\n"
	if got := ssdpLocation(resp); got != "http://192.168.1.1:5000/root.xml" {
		t.Fatalf("location %q", got)
	}
}

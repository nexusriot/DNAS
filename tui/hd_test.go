package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// HD derivation is local: the mnemonic goes to the dnas binary on STDIN (not
// argv, where `ps` would show it) and no request reaches the node at all.
func TestClientHDWalletDerivesLocally(t *testing.T) {
	hit := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer srv.Close()

	dir := t.TempDir()
	stdinFile := filepath.Join(dir, "stdin")
	argsFile := filepath.Join(dir, "args")
	bin := fakeDNAS(t, "printf '%s\\n' \"$@\" > "+argsFile+"\ncat > "+stdinFile+"\n"+
		"echo 'mnemonic: alpha bravo charlie'\necho \"m/44'/9999'/0'/0'/0'\"\necho '  [0] dnas0'\necho '  [1] dnas1'\n")
	c := NewClient(srv.URL)
	c.UseBinary(bin)

	phrase, addrs, err := c.HDWallet("alpha bravo charlie", 2)
	if err != nil || phrase != "alpha bravo charlie" || len(addrs) != 2 || addrs[1] != "dnas1" {
		t.Fatalf("HDWallet = %q %v err=%v", phrase, addrs, err)
	}
	args, _ := os.ReadFile(argsFile)
	if got := strings.Fields(string(args)); strings.Join(got, " ") != "wallet hd -n 2" {
		t.Fatalf("binary called with %q", got)
	}
	if strings.Contains(string(args), "alpha") {
		t.Fatal("the mnemonic was passed on the command line")
	}
	in, _ := os.ReadFile(stdinFile)
	if strings.TrimSpace(string(in)) != "alpha bravo charlie" {
		t.Fatalf("stdin = %q", in)
	}
	if hit {
		t.Fatal("HD derivation contacted the node")
	}
}

func TestClientHDWalletSurfacesErrors(t *testing.T) {
	bin := fakeDNAS(t, "cat >/dev/null\necho '15:04:05 mnemonic checksum mismatch' >&2\nexit 1\n")
	c := NewClient("http://127.0.0.1:1")
	c.UseBinary(bin)
	if _, _, err := c.HDWallet("bad", 1); err == nil || err.Error() != "mnemonic checksum mismatch" {
		t.Fatalf("err = %v", err)
	}
}

func TestParseHDOutput(t *testing.T) {
	if _, _, err := parseHDOutput("nothing useful"); err == nil {
		t.Fatal("garbage parsed")
	}
}

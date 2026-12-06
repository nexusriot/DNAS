package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexusriot/DNAS/wallet"
)

// A signed export verifies, records its birth height, and refuses to import
// once an address in it has been swapped.
func TestWatchOnlyExportSignedAndTamperEvident(t *testing.T) {
	sw := newSPVWallet()
	own, _ := wallet.New()
	sw.addAddress(own.Address())
	sw.Scanned = 42
	signer, _ := wallet.New()

	path := filepath.Join(t.TempDir(), "watch.json")
	if err := sw.writeWatchOnly(path, signer); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", info.Mode().Perm())
	}
	exp, err := readWatchOnlyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if exp.BirthHeight != 42 || exp.Version != watchOnlyVersion {
		t.Fatalf("birth=%d version=%d", exp.BirthHeight, exp.Version)
	}
	who, err := exp.verify()
	if err != nil || who != signer.Address() {
		t.Fatalf("verify = %q, %v; want %s", who, err, signer.Address())
	}
	if _, err := newSPVWallet().importWatchOnly(exp); err != nil {
		t.Fatalf("import of a good signed export: %v", err)
	}

	attacker, _ := wallet.New()
	exp.Addresses[0].Address = attacker.Address()
	if _, err := newSPVWallet().importWatchOnly(exp); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("a swapped address imported anyway: %v", err)
	}
}

// Files written by the version-1 format (no birth height, no signature) still
// import.
func TestWatchOnlyImportsVersion1(t *testing.T) {
	a, _ := wallet.New()
	data, _ := json.Marshal(map[string]any{"version": 1, "network": "",
		"addresses": []map[string]string{{"address": a.Address(), "label": "old"}}})
	path := filepath.Join(t.TempDir(), "v1.json")
	_ = os.WriteFile(path, data, 0o600)
	sw := newSPVWallet()
	if n, err := sw.readWatchOnly(path); err != nil || n != 1 || sw.label(a.Address()) != "old" {
		t.Fatalf("v1 import: n=%d err=%v", n, err)
	}
}

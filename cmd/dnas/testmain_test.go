package main

import (
	"os"
	"testing"

	"github.com/nexusriot/DNAS/core"
)

// TestMain holds difficulty fixed so blocks mined by the CLI tests are instant.
//
// It also keeps the key-file rules (keys.go) from reaching for a terminal: `go
// test` run from a shell can have one on stdin, and a test that stopped to ask
// for a passphrase would hang. Tests create throwaway keys, so they opt out of
// encryption the way a harness would; the tests OF that rule turn it back on.
func TestMain(m *testing.M) {
	core.NoRetarget = true
	promptAvailable = func() bool { return false }
	os.Setenv("DNAS_WALLET_PLAINTEXT", "1")
	os.Exit(m.Run())
}
